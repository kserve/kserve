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
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	goruntime "runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

// A pod that has no IP yet and a headless Service report values that can never be
// certificate SANs. They must not force a new certificate on every reconcile, while
// an IP assigned later still must.
func TestReconcileSelfSignedCertsSecretIgnoresUnassignedIPs(t *testing.T) {
	ctx := t.Context()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add corev1 to scheme: %v", err)
	}
	if err := v1alpha2.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add v1alpha2 to scheme: %v", err)
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)

	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "llm", Namespace: "test-ns", UID: "llm-uid"},
	}
	labels := map[string]string{
		constants.KubernetesAppNameLabelKey: llmSvc.Name,
		constants.KubernetesPartOfLabelKey:  constants.LLMInferenceServicePartOfValue,
	}
	// Dual-stack pod. The IPv6 address is deliberately non-canonical: the
	// certificate must carry it as fd00::7, the form read back from the SAN.
	runningPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "llm-running", Namespace: llmSvc.Namespace, Labels: labels},
		Status: corev1.PodStatus{
			PodIP:  "10.244.0.5",
			PodIPs: []corev1.PodIP{{IP: "10.244.0.5"}, {IP: "fd00:0000:0000:0000:0000:0000:0000:0007"}},
		},
	}
	pendingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "llm-pending", Namespace: llmSvc.Namespace, Labels: labels},
		Status:     corev1.PodStatus{Phase: corev1.PodPending},
	}
	workloadSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "llm-kserve-workload-svc", Namespace: llmSvc.Namespace, Labels: labels},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.10", ClusterIPs: []string{"10.96.0.10"}},
	}
	headlessSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "llm-headless", Namespace: llmSvc.Namespace, Labels: labels},
		Spec:       corev1.ServiceSpec{ClusterIP: corev1.ClusterIPNone, ClusterIPs: []string{corev1.ClusterIPNone}},
	}

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithRESTMapper(mapper).
		WithObjects(llmSvc, runningPod, pendingPod, workloadSvc, headlessSvc).
		Build()
	// One key for the whole test, like the envtest fixture does. Reissues stay
	// detectable: each certificate gets a fresh random serial number.
	key, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		t.Fatalf("failed to generate test key: %v", err)
	}
	r := &LLMISVCReconciler{
		Client:                 c,
		EventRecorder:          record.NewFakeRecorder(10),
		GenerateCertificateKey: func() (*rsa.PrivateKey, error) { return key, nil },
	}
	schedulerConfig := &SchedulerConfig{ExpirationAnnotations: DefaultExpirationAnnotations}

	reconcileCert := func() (certPEM []byte, resourceVersion string) {
		t.Helper()
		// A new or changed certificate is generated in the background, so a
		// reconcile may report generation in progress; drive the reconcile
		// until the fast path finds the written secret. The shared test key
		// makes the generation settle in milliseconds.
		deadline := time.Now().Add(10 * time.Second)
		for {
			err := r.reconcileSelfSignedCertsSecret(ctx, llmSvc, schedulerConfig)
			if err == nil {
				break
			}
			if !errors.Is(err, errCertGenerationInProgress) {
				t.Fatalf("reconcileSelfSignedCertsSecret() error = %v", err)
			}
			if time.Now().After(deadline) {
				t.Fatal("certificate generation did not settle in time")
			}
			time.Sleep(time.Millisecond)
		}
		secret := &corev1.Secret{}
		key := client.ObjectKey{Namespace: llmSvc.Namespace, Name: kmeta.ChildName(llmSvc.Name, "-kserve-self-signed-certs")}
		if err := c.Get(ctx, key, secret); err != nil {
			t.Fatalf("failed to get certificate secret: %v", err)
		}
		return secret.Data["tls.crt"], secret.ResourceVersion
	}

	issued, issuedRV := reconcileCert()
	if got := certificateIPs(t, issued); !slices.Contains(got, "fd00::7") {
		t.Fatalf("certificate IPs = %v, want them to include the canonical form fd00::7", got)
	}
	if reissued, rv := reconcileCert(); !bytes.Equal(issued, reissued) {
		t.Fatal("certificate was reissued although no pod or service IP changed")
	} else if rv != issuedRV {
		t.Fatalf("certificate secret was rewritten although no pod or service IP changed: resourceVersion %s -> %s", issuedRV, rv)
	}

	pod := &corev1.Pod{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(pendingPod), pod); err != nil {
		t.Fatalf("failed to get pending pod: %v", err)
	}
	pod.Status.PodIP = "10.244.0.6"
	pod.Status.PodIPs = []corev1.PodIP{{IP: "10.244.0.6"}}
	if err := c.Status().Update(ctx, pod); err != nil {
		t.Fatalf("failed to assign pod IP: %v", err)
	}

	reissued, reissuedRV := reconcileCert()
	if bytes.Equal(issued, reissued) {
		t.Fatal("certificate was not reissued after a pod received an IP")
	}
	if got := certificateIPs(t, reissued); !slices.Contains(got, "10.244.0.6") {
		t.Fatalf("reissued certificate IPs = %v, want them to include 10.244.0.6", got)
	}
	if again, rv := reconcileCert(); !bytes.Equal(reissued, again) {
		t.Fatal("certificate was reissued although no pod or service IP changed")
	} else if rv != reissuedRV {
		t.Fatalf("certificate secret was rewritten although no pod or service IP changed: resourceVersion %s -> %s", reissuedRV, rv)
	}
}

func certificateIPs(t *testing.T, certPEM []byte) []string {
	t.Helper()
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("failed to decode certificate PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("failed to parse certificate: %v", err)
	}
	ips := make([]string, 0, len(cert.IPAddresses))
	for _, ip := range cert.IPAddresses {
		ips = append(ips, ip.String())
	}
	return ips
}

// blockingKeyGenerator simulates a slow RSA key generation: every call blocks
// until release is closed (or fails immediately once released).
type blockingKeyGenerator struct {
	release   chan struct{}
	started   chan struct{}
	completed atomic.Int32
}

func (b *blockingKeyGenerator) generate() (*rsa.PrivateKey, error) {
	b.started <- struct{}{}
	<-b.release
	b.completed.Add(1)
	// A small key is insecure but instant; the crypto parameters are not under test.
	return rsa.GenerateKey(rand.Reader, 2048)
}

// TestReconcileSelfSignedCertsSecretDoesNotBlockOnKeyGeneration verifies that
// dispatching a new certificate does not wait for the (potentially minutes-long)
// RSA key generation: the reconcile returns errCertGenerationInProgress right
// away, the secret appears once the generation completes, and subsequent
// reconciliations reuse the certificate on the fast path.
func TestReconcileSelfSignedCertsSecretDoesNotBlockOnKeyGeneration(t *testing.T) {
	blocking := &blockingKeyGenerator{
		release: make(chan struct{}),
		started: make(chan struct{}, 1),
	}

	sch := runtime.NewScheme()
	if err := v1alpha2.AddToScheme(sch); err != nil {
		t.Fatalf("failed to register scheme: %v", err)
	}
	if err := clientgoscheme.AddToScheme(sch); err != nil {
		t.Fatalf("failed to register client-go scheme: %v", err)
	}
	// The Update path of the generic Reconcile helper resolves object scope
	// through the RESTMapper; the fake client does not provide one.
	restMapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion})
	restMapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "slow-cert", Namespace: "default"},
	}
	c := fake.NewClientBuilder().WithScheme(sch).WithRESTMapper(restMapper).WithObjects(llmSvc).Build()
	r := &LLMISVCReconciler{
		Client:                 c,
		EventRecorder:          record.NewFakeRecorder(128),
		GenerateCertificateKey: blocking.generate,
	}
	schedulerConfig := &SchedulerConfig{ExpirationAnnotations: DefaultExpirationAnnotations}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- r.reconcileSelfSignedCertsSecret(ctx, llmSvc, schedulerConfig)
	}()

	// The reconcile must return while key generation is still blocked.
	select {
	case err := <-done:
		if !errors.Is(err, errCertGenerationInProgress) {
			t.Fatalf("expected errCertGenerationInProgress, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconcileSelfSignedCertsSecret blocked on certificate generation")
	}

	select {
	case <-blocking.started:
	case <-time.After(5 * time.Second):
		t.Fatal("background certificate generation was never started")
	}

	secretKey := types.NamespacedName{Namespace: "default", Name: "slow-cert-kserve-self-signed-certs"}
	secret := &corev1.Secret{}
	if err := c.Get(ctx, secretKey, secret); err == nil {
		t.Fatal("secret must not exist while generation is in flight")
	}

	// A second reconcile while generation is in flight also returns immediately.
	go func() {
		done <- r.reconcileSelfSignedCertsSecret(ctx, llmSvc, schedulerConfig)
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errCertGenerationInProgress) {
			t.Fatalf("expected errCertGenerationInProgress while generation is in flight, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconcileSelfSignedCertsSecret blocked on in-flight generation")
	}

	// Let the generation finish; the secret must appear.
	close(blocking.release)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := c.Get(ctx, secretKey, secret); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("certificate secret was not created after generation completed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(secret.Data["tls.key"]) == 0 || len(secret.Data["tls.crt"]) == 0 {
		t.Fatal("certificate secret is missing key or certificate material")
	}

	// With a valid certificate in place, the fast path succeeds without any
	// further key generation.
	if err := r.reconcileSelfSignedCertsSecret(ctx, llmSvc, schedulerConfig); err != nil {
		t.Fatalf("fast-path reconcile failed: %v", err)
	}
	if got := blocking.completed.Load(); got != 1 {
		t.Fatalf("expected exactly one key generation, got %d", got)
	}
}

// TestStartCertGenerationBoundedAcrossServices proves the cross-service bound
// on background generations: dispatching generations for more services than
// the bound starts only that many, and completing one lets exactly one queued
// generation start. Reconciles themselves must never wait for a slot.
func TestStartCertGenerationBoundedAcrossServices(t *testing.T) {
	bound := goruntime.GOMAXPROCS(0)
	if bound < 1 {
		bound = 1
	}
	const queued = 3
	services := bound + queued

	// One key shared by every generation: the semaphore, not the key
	// generation, is under test. Each call reports its start and then blocks
	// until the test releases it.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate test key: %v", err)
	}
	started := make(chan struct{}, services)
	release := make(chan struct{})
	generate := func() (*rsa.PrivateKey, error) {
		started <- struct{}{}
		<-release
		return key, nil
	}

	sch := runtime.NewScheme()
	if err := v1alpha2.AddToScheme(sch); err != nil {
		t.Fatalf("failed to register scheme: %v", err)
	}
	if err := clientgoscheme.AddToScheme(sch); err != nil {
		t.Fatalf("failed to register client-go scheme: %v", err)
	}
	restMapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion})
	restMapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	c := fake.NewClientBuilder().WithScheme(sch).WithRESTMapper(restMapper).Build()
	r := &LLMISVCReconciler{
		Client: c,
		// Wide machines run more concurrent generations and thus emit more
		// events; FakeRecorder's channel send blocks when full and would wedge
		// the generators while they hold their slots.
		EventRecorder:          record.NewFakeRecorder(2 * services),
		GenerateCertificateKey: generate,
	}
	schedulerConfig := &SchedulerConfig{ExpirationAnnotations: DefaultExpirationAnnotations}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	waitForStarted := func(want int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for len(started) < want {
			if time.Now().After(deadline) {
				t.Fatalf("only %d of %d expected generations started", len(started), want)
			}
			time.Sleep(time.Millisecond)
		}
		if len(started) > want {
			t.Fatalf("%d generations started, want exactly %d", len(started), want)
		}
	}

	names := make([]types.NamespacedName, 0, services)
	for i := range services {
		llmSvc := &v1alpha2.LLMInferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("bounded-%d", i), Namespace: "default"},
		}
		if err := r.reconcileSelfSignedCertsSecret(ctx, llmSvc, schedulerConfig); !errors.Is(err, errCertGenerationInProgress) {
			t.Fatalf("reconcile %d: expected errCertGenerationInProgress, got %v", i, err)
		}
		names = append(names, types.NamespacedName{Namespace: "default", Name: kmeta.ChildName(llmSvc.Name, "-kserve-self-signed-certs")})
	}

	// Every reconcile returned without waiting; exactly `bound` generations
	// run, the rest queue behind the semaphore.
	waitForStarted(bound)

	// Completing one generation releases a slot to exactly one queued one.
	release <- struct{}{}
	waitForStarted(bound + 1)

	// Draining the rest must let every service finish and write its Secret.
	for range services - 1 {
		release <- struct{}{}
	}
	deadline := time.Now().Add(10 * time.Second)
	for _, name := range names {
		for {
			if err := c.Get(ctx, name, &corev1.Secret{}); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("certificate secret %s was not created after its generation was released", name)
			}
			time.Sleep(time.Millisecond)
		}
	}

	// Successful generations leave no failure history: a later reissue of any
	// of these services must start from the base requeue delay.
	if got := r.certGenerationRetryAfter(types.NamespacedName{Namespace: "default", Name: "bounded-0"}); got != DefaultCertGenerationRequeueAfter {
		t.Fatalf("retry delay after successful generation = %v, want %v", got, DefaultCertGenerationRequeueAfter)
	}
}

// TestBackgroundCertGenerationFailureEmitsWarningEvent proves that a
// generation whose Secret write persistently fails (here: a quota error)
// surfaces as a Warning event: the dispatching reconcile already returned
// errCertGenerationInProgress, so nothing else would tell the user why the
// workload never appears.
func TestBackgroundCertGenerationFailureEmitsWarningEvent(t *testing.T) {
	quotaErr := errors.New("simulated secret quota exceeded")

	sch := runtime.NewScheme()
	if err := v1alpha2.AddToScheme(sch); err != nil {
		t.Fatalf("failed to register scheme: %v", err)
	}
	if err := clientgoscheme.AddToScheme(sch); err != nil {
		t.Fatalf("failed to register client-go scheme: %v", err)
	}
	restMapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion})
	restMapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "quota", Namespace: "default"},
	}
	c := fake.NewClientBuilder().
		WithScheme(sch).
		WithRESTMapper(restMapper).
		WithObjects(llmSvc).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return quotaErr
				}
				return cl.Create(ctx, obj, opts...)
			},
		}).
		Build()
	recorder := record.NewFakeRecorder(128)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate test key: %v", err)
	}
	r := &LLMISVCReconciler{
		Client:                 c,
		EventRecorder:          recorder,
		GenerateCertificateKey: func() (*rsa.PrivateKey, error) { return key, nil },
	}
	schedulerConfig := &SchedulerConfig{ExpirationAnnotations: DefaultExpirationAnnotations}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	if err := r.reconcileSelfSignedCertsSecret(ctx, llmSvc, schedulerConfig); !errors.Is(err, errCertGenerationInProgress) {
		t.Fatalf("expected errCertGenerationInProgress, got %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		found := false
		select {
		case event := <-recorder.Events:
			if strings.HasPrefix(event, "Warning") && strings.Contains(event, "SelfSignedCertReconcileFailed") && strings.Contains(event, quotaErr.Error()) {
				found = true
			}
		default:
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no Warning event for the failed certificate generation")
		}
		time.Sleep(time.Millisecond)
	}

	// The failure must also grow the requeue delay: the next retry of a
	// persistent failure backs off instead of immediately burning another
	// RSA-4096 key generation.
	if got := r.certGenerationRetryAfter(types.NamespacedName{Namespace: "default", Name: "quota"}); got <= DefaultCertGenerationRequeueAfter {
		t.Fatalf("retry delay after a failed generation = %v, want more than %v", got, DefaultCertGenerationRequeueAfter)
	}
}

// TestCertGenerationRetryBackoff proves the arithmetic of the failure backoff:
// the delay starts at the base requeue, doubles per consecutive failure, caps
// at DefaultCertGenerationRetryCap, and resets on success.
func TestCertGenerationRetryBackoff(t *testing.T) {
	r := &LLMISVCReconciler{}
	key := types.NamespacedName{Namespace: "default", Name: "backoff"}

	if got := r.certGenerationRetryAfter(key); got != DefaultCertGenerationRequeueAfter {
		t.Fatalf("retry delay before any failure = %v, want %v", got, DefaultCertGenerationRequeueAfter)
	}

	r.recordCertGenerationFailure(key)
	if got := r.certGenerationRetryAfter(key); got != 2*DefaultCertGenerationRequeueAfter {
		t.Fatalf("retry delay after one failure = %v, want %v", got, 2*DefaultCertGenerationRequeueAfter)
	}

	r.recordCertGenerationFailure(key)
	r.recordCertGenerationFailure(key)
	if got := r.certGenerationRetryAfter(key); got != 8*DefaultCertGenerationRequeueAfter {
		t.Fatalf("retry delay after three failures = %v, want %v", got, 8*DefaultCertGenerationRequeueAfter)
	}

	// A long outage must cap out rather than overflow.
	for range 100 {
		r.recordCertGenerationFailure(key)
	}
	if got := r.certGenerationRetryAfter(key); got != DefaultCertGenerationRetryCap {
		t.Fatalf("retry delay after many failures = %v, want the cap %v", got, DefaultCertGenerationRetryCap)
	}

	r.clearCertGenerationFailure(key)
	if got := r.certGenerationRetryAfter(key); got != DefaultCertGenerationRequeueAfter {
		t.Fatalf("retry delay after a success = %v, want %v", got, DefaultCertGenerationRequeueAfter)
	}
}
