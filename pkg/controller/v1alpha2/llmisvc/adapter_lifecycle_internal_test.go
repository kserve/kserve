/*
Copyright 2026 The KServe Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package llmisvc

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func TestAdapterWarmCopyTrackerUpdatesSnapshotsAndOperationResults(t *testing.T) {
	tracker := newAdapterWarmCopyTracker()
	known := []string{"adapter-a", "adapter-b"}

	tracker.UpdatePodSnapshot("pod-1", known, []string{"adapter-a"})
	if got := tracker.WarmCopyCount("adapter-a"); got != 1 {
		t.Fatalf("adapter-a warm copies = %d, want 1", got)
	}
	if got := tracker.WarmCopyCount("adapter-b"); got != 0 {
		t.Fatalf("adapter-b warm copies = %d, want 0", got)
	}

	// Reapplying a complete snapshot must be idempotent.
	tracker.UpdatePodSnapshot("pod-1", known, []string{"adapter-a"})
	if got := tracker.WarmCopyCount("adapter-a"); got != 1 {
		t.Fatalf("adapter-a warm copies after duplicate snapshot = %d, want 1", got)
	}

	tracker.UpdatePodSnapshot("pod-2", known, []string{"adapter-a"})
	if got := tracker.WarmCopyCount("adapter-a"); got != 2 {
		t.Fatalf("adapter-a warm copies after second pod = %d, want 2", got)
	}

	tracker.UpdatePodSnapshot("pod-1", known, nil)
	if got := tracker.WarmCopyCount("adapter-a"); got != 1 {
		t.Fatalf("adapter-a warm copies after unload snapshot = %d, want 1", got)
	}

	tracker.MarkPodUnknown("pod-2", known...)
	if got := tracker.WarmCopyCount("adapter-a"); got != 0 {
		t.Fatalf("adapter-a warm copies after unknown observation = %d, want 0", got)
	}
	if state, ok := tracker.Registration("adapter-a", "pod-2"); !ok || state != adapterRegistrationUnknown {
		t.Fatalf("pod-2 registration = (%v, %t), want unknown and present", state, ok)
	}

	tracker.RecordOperationResult("pod-1", "adapter-a", true)
	if got := tracker.WarmCopyCount("adapter-a"); got != 1 {
		t.Fatalf("adapter-a warm copies after successful load = %d, want 1", got)
	}
	tracker.RecordOperationResult("pod-1", "adapter-a", false)
	if got := tracker.WarmCopyCount("adapter-a"); got != 0 {
		t.Fatalf("adapter-a warm copies after successful unload = %d, want 0", got)
	}
}

func TestAdapterWarmCopyTrackerRemovesDeletedPods(t *testing.T) {
	tracker := newAdapterWarmCopyTracker()
	tracker.UpdatePodSnapshot("pod-1", []string{"adapter-a"}, []string{"adapter-a"})
	tracker.UpdatePodSnapshot("pod-2", []string{"adapter-a"}, []string{"adapter-a"})

	tracker.RemovePodsNotIn(map[types.UID]struct{}{"pod-2": {}})
	if got := tracker.WarmCopyCount("adapter-a"); got != 1 {
		t.Fatalf("adapter-a warm copies after pod removal = %d, want 1", got)
	}
	if _, ok := tracker.Registration("adapter-a", "pod-1"); ok {
		t.Fatal("deleted pod registration is still tracked")
	}
	if state, ok := tracker.Registration("adapter-a", "pod-2"); !ok || state != adapterRegistrationPresent {
		t.Fatalf("remaining pod registration = (%v, %t), want present and tracked", state, ok)
	}
}

func TestAdapterWarmCopyTrackerPrunesRemovedAdapters(t *testing.T) {
	tracker := newAdapterWarmCopyTracker()
	tracker.UpdatePodSnapshot("pod-1", []string{"adapter-a", "adapter-b"}, []string{"adapter-a", "adapter-b"})

	tracker.PruneAdapters([]string{"adapter-b"})

	if got := tracker.WarmCopyCount("adapter-a"); got != 0 {
		t.Fatalf("removed adapter warm copies = %d, want 0", got)
	}
	if _, ok := tracker.Registration("adapter-a", "pod-1"); ok {
		t.Fatal("removed adapter registration is still tracked")
	}
	if got := tracker.WarmCopyCount("adapter-b"); got != 1 {
		t.Fatalf("remaining adapter warm copies = %d, want 1", got)
	}
}

func TestAdapterLifecycleEventsEmitsOnlyTransitions(t *testing.T) {
	target := adapterRegistrationTarget{name: "adapter-a", minReplicas: 2}

	t.Run("warm and registration transitions", func(t *testing.T) {
		before := adapterWarmSnapshot{
			registrations: map[string]map[types.UID]adapterRegistrationState{
				"adapter-a": {"pod-1": adapterRegistrationPresent},
			},
			warmCopies: map[string]int{"adapter-a": 1},
		}
		after := adapterWarmSnapshot{
			registrations: map[string]map[types.UID]adapterRegistrationState{
				"adapter-a": {
					"pod-1": adapterRegistrationPresent,
					"pod-2": adapterRegistrationPresent,
				},
			},
			warmCopies: map[string]int{"adapter-a": 2},
		}
		got := adapterLifecycleEvents(before, after, []adapterRegistrationTarget{target}, true, map[types.UID]string{"pod-2": "worker-2"})
		want := []adapterLifecycleEvent{
			{
				eventType: corev1.EventTypeNormal,
				reason:    "AdapterWarm",
				message:   `LoRA adapter "adapter-a" reached its minReplicas warm-copy target (2/2)`,
			},
			{
				eventType: corev1.EventTypeNormal,
				reason:    "AdapterRegistered",
				message:   `LoRA adapter "adapter-a" registered on pod worker-2`,
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %#v, want %#v", got, want)
		}
	})

	t.Run("below-target transition", func(t *testing.T) {
		before := adapterWarmSnapshot{
			registrations: map[string]map[types.UID]adapterRegistrationState{
				"adapter-a": {"pod-1": adapterRegistrationPresent},
			},
			warmCopies: map[string]int{"adapter-a": 2},
		}
		after := adapterWarmSnapshot{
			registrations: map[string]map[types.UID]adapterRegistrationState{
				"adapter-a": {"pod-1": adapterRegistrationAbsent},
			},
			warmCopies: map[string]int{"adapter-a": 0},
		}
		got := adapterLifecycleEvents(before, after, []adapterRegistrationTarget{target}, true, nil)
		want := []adapterLifecycleEvent{
			{
				eventType: corev1.EventTypeWarning,
				reason:    "AdapterBelowTarget",
				message:   `LoRA adapter "adapter-a" dropped below its minReplicas warm-copy target (0/2)`,
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %#v, want %#v", got, want)
		}
	})

	t.Run("lifecycle disabled only reports registration", func(t *testing.T) {
		before := adapterWarmSnapshot{}
		after := adapterWarmSnapshot{
			registrations: map[string]map[types.UID]adapterRegistrationState{
				"adapter-a": {"pod-1": adapterRegistrationPresent},
			},
			warmCopies: map[string]int{"adapter-a": 1},
		}
		got := adapterLifecycleEvents(before, after, []adapterRegistrationTarget{target}, false, map[types.UID]string{"pod-1": "worker-1"})
		want := []adapterLifecycleEvent{
			{
				eventType: corev1.EventTypeNormal,
				reason:    "AdapterRegistered",
				message:   `LoRA adapter "adapter-a" registered on pod worker-1`,
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %#v, want %#v", got, want)
		}
	})
}

func TestRegisteredAdapterNamesMatchesShortAndQualifiedAliases(t *testing.T) {
	qualifiedName := fullyQualifiedModelName("test-ns", "adapter-a")
	targets := []adapterRegistrationTarget{{
		name:    "adapter-a",
		aliases: []string{"adapter-a", qualifiedName},
	}}

	got := registeredAdapterNames(targets, []string{qualifiedName, "adapter-a", "unrelated-adapter"})
	want := []string{"adapter-a"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registered adapters = %v, want %v", got, want)
	}
}

func TestRegisteredAdapterNamesIgnoresAmbiguousAliases(t *testing.T) {
	overlappingAlias := fullyQualifiedModelName("test-ns", "adapter-a")
	targets := []adapterRegistrationTarget{
		{name: "adapter-a", aliases: []string{"adapter-a", overlappingAlias}},
		{name: overlappingAlias, aliases: []string{overlappingAlias, fullyQualifiedModelName("test-ns", overlappingAlias)}},
	}

	got := registeredAdapterNames(targets, []string{overlappingAlias})
	if len(got) != 0 {
		t.Fatalf("ambiguous alias registered adapters = %v, want none", got)
	}
}

func TestFormerBaseModelDoesNotSatisfyAdapterRegistration(t *testing.T) {
	const namespace = "test-ns"
	const adapter = "former-base"
	targets := []adapterRegistrationTarget{{
		name:    adapter,
		aliases: []string{adapter, fullyQualifiedModelName(namespace, adapter)},
	}}
	known := []string{adapter}
	tracker := newAdapterWarmCopyTracker()
	pods := []corev1.Pod{
		{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "old", UID: "old"},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "127.0.0.1"},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "new", UID: "new"},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "127.0.0.2"},
		},
	}
	httpClient := &http.Client{Transport: adapterTestRoundTripper(func(request *http.Request) (*http.Response, error) {
		body := `{"data":[{"id":"former-base","parent":null},{"id":"publishers/test-ns/models/former-base"}]}`
		if request.URL.Hostname() == "127.0.0.2" {
			body = `{"data":[{"id":"replacement-base","parent":null},{"id":"publishers/test-ns/models/former-base","parent":"replacement-base"}]}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})}
	fetchModels := func(ctx context.Context, pod *corev1.Pod) ([]string, error) {
		return fetchAdapterModelIDs(ctx, httpClient, adapterModelsEndpoint("https", pod.Status.PodIP, 8000))
	}

	if errs := observeAdapterPods(t.Context(), pods[:1], targets, known, tracker, fetchModels); len(errs) != 0 {
		t.Fatalf("old pod observation errors = %v, want none", errs)
	}
	if got := tracker.WarmCopyCount(adapter); got != 0 {
		t.Fatalf("warm copies from the old base-only pod = %d, want 0", got)
	}

	if errs := observeAdapterPods(t.Context(), pods, targets, known, tracker, fetchModels); len(errs) != 0 {
		t.Fatalf("observation errors = %v, want none", errs)
	}
	if got := tracker.WarmCopyCount(adapter); got != 1 {
		t.Fatalf("warm copies across the rollout = %d, want 1", got)
	}
	if state, ok := tracker.Registration(adapter, "new"); !ok || state != adapterRegistrationPresent {
		t.Fatalf("new pod registration = (%v, %t), want present and tracked", state, ok)
	}
}

func TestObserveAdapterPodsUpdatesWarmCopyCount(t *testing.T) {
	tracker := newAdapterWarmCopyTracker()
	known := []string{"adapter-a"}
	targets := []adapterRegistrationTarget{{
		name:    "adapter-a",
		aliases: []string{"adapter-a", fullyQualifiedModelName("test-ns", "adapter-a")},
	}}
	pods := []corev1.Pod{
		{
			ObjectMeta: metav1.ObjectMeta{Namespace: "test-ns", Name: "pod-1", UID: "pod-1"},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "127.0.0.1"},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Namespace: "test-ns", Name: "pod-2", UID: "pod-2"},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "127.0.0.2"},
		},
	}

	fetchModels := func(_ context.Context, pod *corev1.Pod) ([]string, error) {
		if pod.Name == "pod-1" {
			return []string{fullyQualifiedModelName("test-ns", "adapter-a")}, nil
		}
		return nil, nil
	}
	if errs := observeAdapterPods(context.Background(), pods, targets, known, tracker, fetchModels); len(errs) != 0 {
		t.Fatalf("observeAdapterPods returned errors: %v", errs)
	}
	if got := tracker.WarmCopyCount("adapter-a"); got != 1 {
		t.Fatalf("adapter-a warm copies = %d, want 1", got)
	}
	if state, ok := tracker.Registration("adapter-a", "pod-2"); !ok || state != adapterRegistrationAbsent {
		t.Fatalf("pod-2 registration = (%v, %t), want absent and tracked", state, ok)
	}

	fetchModels = func(_ context.Context, pod *corev1.Pod) ([]string, error) {
		if pod.Name == "pod-1" {
			return nil, context.DeadlineExceeded
		}
		return nil, nil
	}
	if errs := observeAdapterPods(context.Background(), pods, targets, known, tracker, fetchModels); len(errs) != 1 {
		t.Fatalf("observeAdapterPods errors = %d, want 1", len(errs))
	}
	if got := tracker.WarmCopyCount("adapter-a"); got != 0 {
		t.Fatalf("adapter-a warm copies after failed observation = %d, want 0", got)
	}
	if state, ok := tracker.Registration("adapter-a", "pod-1"); !ok || state != adapterRegistrationUnknown {
		t.Fatalf("pod-1 registration = (%v, %t), want unknown and tracked", state, ok)
	}
}

func TestObserveAdapterPodsBoundsSweepAndConcurrency(t *testing.T) {
	const podCount = 100
	const concurrency = 4

	pods := make([]corev1.Pod, podCount)
	tracker := newAdapterWarmCopyTracker()
	known := []string{"adapter-a"}
	for i := range pods {
		uid := types.UID(fmt.Sprintf("pod-%d", i))
		pods[i] = corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "test-ns", Name: string(uid), UID: uid},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "127.0.0.1"},
		}
		tracker.UpdatePodSnapshot(uid, known, known)
	}
	var active, maximum, calls atomic.Int32
	fetchModels := func(ctx context.Context, _ *corev1.Pod) ([]string, error) {
		calls.Add(1)
		current := active.Add(1)
		for {
			observed := maximum.Load()
			if current <= observed || maximum.CompareAndSwap(observed, current) {
				break
			}
		}
		defer active.Add(-1)
		<-ctx.Done()
		return nil, ctx.Err()
	}

	start := time.Now()
	errs := observeAdapterPodsWithLimits(
		context.Background(),
		pods,
		[]adapterRegistrationTarget{{name: "adapter-a", aliases: []string{"adapter-a"}}},
		known,
		tracker,
		fetchModels,
		50*time.Millisecond,
	)
	elapsed := time.Since(start)

	if elapsed > time.Second {
		t.Fatalf("poll sweep took %s for %d pods, want under one second", elapsed, podCount)
	}
	if got := maximum.Load(); got > concurrency {
		t.Fatalf("maximum concurrent fetches = %d, want at most %d", got, concurrency)
	}
	if got := calls.Load(); got < 1 || got > concurrency {
		t.Fatalf("fetch calls = %d, want between 1 and %d after deadline", got, concurrency)
	}
	if len(errs) != podCount {
		t.Fatalf("observation errors = %d, want %d", len(errs), podCount)
	}
	if got := tracker.WarmCopyCount("adapter-a"); got != podCount {
		t.Fatalf("warm copies after bounded sweep = %d, want %d from fresh snapshots", got, podCount)
	}

	tracker.expireStaleObservations(time.Now().Add(adapterLifecycleObservationMaxAge+time.Second), adapterLifecycleObservationMaxAge)
	if got := tracker.WarmCopyCount("adapter-a"); got != 0 {
		t.Fatalf("warm copies after freshness window = %d, want 0", got)
	}
}

func TestObserveAdapterPodsRotatesDeferredPodsAcrossSweeps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const podCount = 100
		const completedPerSweep = 64

		pods := make([]corev1.Pod, podCount)
		tracker := newAdapterWarmCopyTracker()
		known := []string{"adapter-a"}
		targets := []adapterRegistrationTarget{{name: "adapter-a", aliases: known}}
		for i := range pods {
			uid := types.UID(fmt.Sprintf("pod-%03d", i))
			pods[i] = corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "test-ns", Name: string(uid), UID: uid},
				Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "127.0.0.1"},
			}
		}

		var active atomic.Int32
		fetchModels := func(ctx context.Context, _ *corev1.Pod) ([]string, error) {
			if got := active.Add(1); got > adapterLifecyclePollConcurrency {
				t.Errorf("concurrent probes = %d, want at most %d", got, adapterLifecyclePollConcurrency)
			}
			defer active.Add(-1)
			select {
			case <-time.After(300 * time.Millisecond):
				return known, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		for sweep := range 6 {
			if sweep > 0 {
				<-time.After(adapterLifecyclePollInterval)
			}
			start := time.Now()
			errs := observeAdapterPods(t.Context(), pods, targets, known, tracker, fetchModels)
			synctest.Wait()
			if elapsed := time.Since(start); elapsed != adapterLifecycleSweepTimeout {
				t.Fatalf("sweep %d took %s, want %s", sweep+1, elapsed, adapterLifecycleSweepTimeout)
			}
			if got := podCount - len(errs); got != completedPerSweep {
				t.Fatalf("sweep %d completed %d observations, want %d", sweep+1, got, completedPerSweep)
			}
			want := podCount
			if sweep == 0 {
				want = completedPerSweep
			}
			if got := tracker.WarmCopyCount("adapter-a"); got != want {
				t.Fatalf("sweep %d left %d warm copies, want %d", sweep+1, got, want)
			}
		}
	})
}

func TestFetchAdapterModelIDs(t *testing.T) {
	httpClient := &http.Client{Transport: adapterTestRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.URL.Path != "/v1/models" {
			t.Errorf("request = %s %s, want GET /v1/models", request.Method, request.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"base-model","parent":null},{"id":"adapter-a","parent":"base-model"},{"id":"","parent":"base-model"}]}`)),
			Header:     make(http.Header),
			Request:    request,
		}, nil
	})}
	got, err := fetchAdapterModelIDs(context.Background(), httpClient, "http://model-server/v1/models")
	if err != nil {
		t.Fatalf("fetchAdapterModelIDs returned error: %v", err)
	}
	want := []string{"adapter-a"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("model IDs = %v, want %v", got, want)
	}
}

func TestFetchAdapterModelIDsRejectsRedirect(t *testing.T) {
	requests := 0
	httpClient := &http.Client{
		Transport: adapterTestRoundTripper(func(request *http.Request) (*http.Response, error) {
			requests++
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"http://other-pod/v1/models"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    request,
			}, nil
		}),
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	_, err := fetchAdapterModelIDs(context.Background(), httpClient, "https://127.0.0.1/v1/models")
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect response error = %v, want HTTP 302 rejection", err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want 1 (redirect must not be followed)", requests)
	}
}

func TestAdapterModelAPIClientRequiresTLSServiceAndTrust(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{
		Namespace: "test-ns",
		Name:      "adapter-service",
	}}
	serviceKey := client.ObjectKey{Namespace: llmSvc.Namespace, Name: workloadServiceName(llmSvc)}
	tlsService := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: serviceKey.Namespace, Name: serviceKey.Name},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
			Name:        "https",
			Port:        8000,
			TargetPort:  intstr.FromInt32(8000),
			AppProtocol: ptr.To("https"),
		}}},
	}
	httpService := tlsService.DeepCopy()
	httpService.Spec.Ports[0].Name = "http"
	httpService.Spec.Ports[0].AppProtocol = ptr.To("http")
	secretKey := client.ObjectKey{Namespace: llmSvc.Namespace, Name: llmSvc.Name + "-kserve-self-signed-certs"}

	tests := []struct {
		name    string
		objects []client.Object
	}{
		{name: "missing service"},
		{name: "HTTP-only service", objects: []client.Object{httpService}},
		{name: "missing trust material", objects: []client.Object{tlsService}},
		{name: "unusable trust material", objects: []client.Object{
			tlsService,
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: secretKey.Namespace, Name: secretKey.Name},
				Data:       map[string][]byte{"ca.crt": []byte("not a certificate")},
			},
		}},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(testCase.objects...).Build()
			reconciler := &LLMISVCReconciler{Client: k8sClient}

			schemeName, port, httpClient, err := reconciler.adapterModelAPIClient(context.Background(), llmSvc)
			if err == nil {
				t.Fatal("adapterModelAPIClient returned no error, want unavailable observation")
			}
			if schemeName != "" || port != 0 || httpClient != nil {
				t.Fatalf("client result = (%q, %d, %v), want empty unavailable result", schemeName, port, httpClient)
			}
		})
	}
}

func TestAdapterModelAPIClientPreservesTLSVerificationAndRejectsRedirects(t *testing.T) {
	tlsServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsServer.Close()
	certificatePEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: tlsServer.Certificate().Raw,
	})

	llmSvc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{
		Namespace: "test-ns",
		Name:      "adapter-service",
	}}
	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: llmSvc.Namespace, Name: workloadServiceName(llmSvc)},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
			Name:        "https",
			Port:        8000,
			TargetPort:  intstr.FromInt32(8000),
			AppProtocol: ptr.To("https"),
		}}},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: llmSvc.Namespace, Name: llmSvc.Name + "-kserve-self-signed-certs"},
		Data:       map[string][]byte{"ca.crt": certificatePEM},
	}
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(service, secret).Build()
	reconciler := &LLMISVCReconciler{Client: k8sClient}

	schemeName, port, httpClient, err := reconciler.adapterModelAPIClient(context.Background(), llmSvc)
	if err != nil {
		t.Fatalf("adapterModelAPIClient returned error: %v", err)
	}
	defer httpClient.CloseIdleConnections()
	if schemeName != "https" || port != 8000 {
		t.Fatalf("endpoint = (%q, %d), want HTTPS port 8000", schemeName, port)
	}
	transport, ok := httpClient.Transport.(*http.Transport)
	if !ok || transport.TLSClientConfig == nil {
		t.Fatalf("TLS transport = %#v, want configured TLS client", httpClient.Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("production client must connect directly to the selected PodIP")
	}
	tlsConfig := transport.TLSClientConfig
	if tlsConfig.InsecureSkipVerify || tlsConfig.RootCAs == nil {
		t.Fatalf("TLS config = %#v, want trusted roots with certificate verification enabled", tlsConfig)
	}
	wantServerName := service.Name + "." + llmSvc.Namespace + ".svc"
	if tlsConfig.ServerName != wantServerName {
		t.Fatalf("TLS server name = %q, want %q", tlsConfig.ServerName, wantServerName)
	}
	if httpClient.CheckRedirect == nil {
		t.Fatal("production client has no redirect rejection policy")
	}
	if err := httpClient.CheckRedirect(&http.Request{}, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("redirect policy error = %v, want ErrUseLastResponse", err)
	}
}

func TestReconcileAdapterLifecycleSkipsPollingWithoutConfiguredAdapters(t *testing.T) {
	for _, removeLastAdapter := range []bool{false, true} {
		name := "existing LoRA without adapters"
		if removeLastAdapter {
			name = "last adapter removed"
		}
		t.Run(name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			if err := v1alpha2.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "test-ns",
					Name:      "adapter-service",
					UID:       types.UID("service-uid"),
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						LoRA: &v1alpha2.LoRASpec{},
					},
				},
			}
			key := client.ObjectKeyFromObject(llmSvc)
			defer forgetAdapterLifecycleStateByKey(key)

			if removeLastAdapter {
				llmSvc.Spec.Model.LoRA.Adapters = []v1alpha2.LoRAAdapterSpec{{Name: ptr.To("adapter-a")}}
				tracker := adapterLifecycleTrackerFor(llmSvc)
				tracker.RecordOperationResult("pod-1", "adapter-a", true)
				llmSvc.Spec.Model.LoRA.Adapters = nil
			}

			counted := &adapterLifecycleCountingClient{Client: fake.NewClientBuilder().WithScheme(scheme).Build()}
			reconciler := &LLMISVCReconciler{Client: counted}
			result := reconciler.reconcileAdapterLifecycle(context.Background(), llmSvc)

			if result.RequeueAfter != 0 {
				t.Fatalf("result = %#v, want no polling requeue", result)
			}
			if counted.getCalls != 0 || counted.listCalls != 0 {
				t.Fatalf("polling API calls = get:%d list:%d, want none", counted.getCalls, counted.listCalls)
			}
			adapterLifecycleStates.Lock()
			_, tracked := adapterLifecycleStates.byService[key]
			adapterLifecycleStates.Unlock()
			if tracked {
				t.Fatal("tracker state remains after adapters were removed")
			}
		})
	}
}

func TestReconcileCleansAdapterLifecycleStateOnDeleteAndNotFound(t *testing.T) {
	for _, testCase := range []struct {
		name           string
		createService  bool
		serviceUID     types.UID
		trackedUID     types.UID
		apiReaderUID   types.UID
		preserveNewUID bool
	}{
		{name: "not found", trackedUID: "gone"},
		{name: "stale NotFound does not clear recreated service", trackedUID: "old", apiReaderUID: "new", preserveNewUID: true},
		{name: "deletion", createService: true, serviceUID: "deleting", trackedUID: "deleting"},
		{name: "stale deletion does not clear recreated service", createService: true, serviceUID: "old", trackedUID: "old", preserveNewUID: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			if err := v1alpha2.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			key := client.ObjectKey{Namespace: "test-ns", Name: "adapter-service"}
			defer forgetAdapterLifecycleStateByKey(key)

			trackedService := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{
				Namespace: key.Namespace, Name: key.Name, UID: testCase.trackedUID,
			}}
			tracker := adapterLifecycleTrackerFor(trackedService)
			tracker.RecordOperationResult("pod-1", "adapter-a", true)
			if testCase.preserveNewUID {
				recreated := trackedService.DeepCopy()
				recreated.UID = "new"
				tracker = adapterLifecycleTrackerFor(recreated)
				tracker.RecordOperationResult("pod-2", "adapter-a", true)
			}

			var objects []client.Object
			if testCase.createService {
				deleting := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{
					Namespace:         key.Namespace,
					Name:              key.Name,
					UID:               testCase.serviceUID,
					Finalizers:        []string{"test-finalizer"},
					DeletionTimestamp: &metav1.Time{Time: time.Now()},
				}}
				objects = append(objects, deleting)
			}
			var apiReader client.Reader
			if testCase.apiReaderUID != "" {
				current := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{
					Namespace: key.Namespace, Name: key.Name, UID: testCase.apiReaderUID,
				}}
				apiReader = fake.NewClientBuilder().WithScheme(scheme).WithObjects(current).Build()
			}
			reconciler := &LLMISVCReconciler{
				Client:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(),
				APIReader: apiReader,
			}
			_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
			if err != nil {
				t.Fatalf("Reconcile returned error: %v", err)
			}

			adapterLifecycleStates.Lock()
			state := adapterLifecycleStates.byService[key]
			adapterLifecycleStates.Unlock()
			if testCase.preserveNewUID {
				if state == nil || state.serviceUID != "new" || state.tracker.WarmCopyCount("adapter-a") != 1 {
					t.Fatalf("recreated service state = %#v, want UID new with one warm copy", state)
				}
			} else if state != nil {
				t.Fatalf("adapter lifecycle state remains after %s: %#v", testCase.name, state)
			}
		})
	}
}

type adapterLifecycleCountingClient struct {
	client.Client
	getCalls  int
	listCalls int
}

func (c *adapterLifecycleCountingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.getCalls++
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *adapterLifecycleCountingClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	c.listCalls++
	return c.Client.List(ctx, list, opts...)
}

type adapterTestRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip adapterTestRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}
