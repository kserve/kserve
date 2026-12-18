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
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"knative.dev/pkg/kmeta"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

const (
	adapterLifecyclePollInterval    = 30 * time.Second
	adapterModelsRequestTimeout     = 3 * time.Second
	adapterLifecycleSweepTimeout    = 5 * time.Second
	adapterLifecyclePollConcurrency = 4
	maxAdapterModelsResponseSize    = 1 << 20
	defaultModelServerPort          = int32(8000)

	// Requeues start after a sweep finishes. Allow two full polling cycles plus
	// the difference between an early result and a late result within a sweep.
	adapterLifecycleObservationMaxAge = 2*(adapterLifecyclePollInterval+adapterLifecycleSweepTimeout) + adapterLifecycleSweepTimeout
)

type adapterRegistrationState uint8

const (
	adapterRegistrationUnknown adapterRegistrationState = iota
	adapterRegistrationAbsent
	adapterRegistrationPresent
)

// adapterWarmSnapshot captures the tracker state before and after a polling
// sweep so transition events can be computed without reading the tracker again.
type adapterWarmSnapshot struct {
	registrations map[string]map[types.UID]adapterRegistrationState
	warmCopies    map[string]int
}

// adapterWarmCopyTracker keeps the last observed registration state per
// adapter and pod. A present registration contributes one warm copy. This is
// deliberately based on GET /v1/models registration state; it does not claim
// to observe or prevent vLLM's internal GPU-cache eviction.
type adapterWarmCopyTracker struct {
	mu            sync.RWMutex
	registrations map[string]map[types.UID]adapterRegistrationState
	warmCopies    map[string]int
	lastObserved  map[string]map[types.UID]time.Time
	lastCompleted map[types.UID]time.Time
}

func newAdapterWarmCopyTracker() *adapterWarmCopyTracker {
	return &adapterWarmCopyTracker{
		registrations: make(map[string]map[types.UID]adapterRegistrationState),
		warmCopies:    make(map[string]int),
		lastObserved:  make(map[string]map[types.UID]time.Time),
		lastCompleted: make(map[types.UID]time.Time),
	}
}

// UpdatePodSnapshot replaces the observations for one pod with a complete
// /v1/models snapshot. knownAdapters includes configured adapters and adapters
// previously reported by lifecycle operations; missing names become absent.
func (t *adapterWarmCopyTracker) UpdatePodSnapshot(podUID types.UID, knownAdapters, registeredAdapters []string) {
	if podUID == "" {
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	known := make(map[string]struct{}, len(knownAdapters)+len(registeredAdapters))
	registered := make(map[string]struct{}, len(registeredAdapters))
	for _, name := range knownAdapters {
		if name != "" {
			known[name] = struct{}{}
		}
	}
	for name := range t.registrations {
		known[name] = struct{}{}
	}
	for _, name := range registeredAdapters {
		if name != "" {
			known[name] = struct{}{}
			registered[name] = struct{}{}
		}
	}

	for name := range known {
		state := adapterRegistrationAbsent
		if _, ok := registered[name]; ok {
			state = adapterRegistrationPresent
		}
		t.setLocked(name, podUID, state)
	}
}

// RecordOperationResult applies the result of this controller's load or unload
// request immediately. Call it only after the adapter endpoint confirms success.
func (t *adapterWarmCopyTracker) RecordOperationResult(podUID types.UID, adapterName string, registered bool) {
	if podUID == "" || adapterName == "" {
		return
	}

	state := adapterRegistrationAbsent
	if registered {
		state = adapterRegistrationPresent
	}
	t.mu.Lock()
	t.setLocked(adapterName, podUID, state)
	t.mu.Unlock()
}

func (t *adapterWarmCopyTracker) MarkPodUnknown(podUID types.UID, adapterNames ...string) {
	if podUID == "" {
		return
	}
	t.mu.Lock()
	known := make(map[string]struct{}, len(adapterNames)+len(t.registrations))
	for _, name := range adapterNames {
		if name != "" {
			known[name] = struct{}{}
		}
	}
	for name := range t.registrations {
		known[name] = struct{}{}
	}
	for name := range known {
		t.setLocked(name, podUID, adapterRegistrationUnknown)
	}
	t.mu.Unlock()
}

func (t *adapterWarmCopyTracker) MarkAllUnknown() {
	t.mu.Lock()
	for name, pods := range t.registrations {
		for uid := range pods {
			t.setLocked(name, uid, adapterRegistrationUnknown)
		}
	}
	t.mu.Unlock()
}

func (t *adapterWarmCopyTracker) recordPollCompletion(podUID types.UID, completedAt time.Time) {
	t.mu.Lock()
	t.lastCompleted[podUID] = completedAt
	t.mu.Unlock()
}

func (t *adapterWarmCopyTracker) lastPollCompletion(podUID types.UID) time.Time {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.lastCompleted[podUID]
}

// expireStaleObservations removes registration claims that have not been
// confirmed within maxAge. Failed probes clear a claim immediately; this is
// only for pods deferred by a bounded sweep.
func (t *adapterWarmCopyTracker) expireStaleObservations(now time.Time, maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for adapterName, observations := range t.lastObserved {
		pods := t.registrations[adapterName]
		for podUID, observedAt := range observations {
			if now.Sub(observedAt) <= maxAge {
				continue
			}
			if _, exists := pods[podUID]; exists {
				t.setLocked(adapterName, podUID, adapterRegistrationUnknown)
			} else {
				delete(observations, podUID)
			}
		}
	}
}

func (t *adapterWarmCopyTracker) RemovePod(podUID types.UID) {
	t.mu.Lock()
	t.removePodLocked(podUID)
	t.mu.Unlock()
}

func (t *adapterWarmCopyTracker) RemovePodsNotIn(activePods map[types.UID]struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for name, pods := range t.registrations {
		observations := t.lastObserved[name]
		for uid, state := range pods {
			if _, active := activePods[uid]; active {
				continue
			}
			if state == adapterRegistrationPresent {
				t.decrementWarmCopyLocked(name)
			}
			delete(pods, uid)
			delete(observations, uid)
		}
		if len(pods) == 0 {
			delete(t.registrations, name)
			delete(t.warmCopies, name)
			delete(t.lastObserved, name)
		}
	}
	for uid := range t.lastCompleted {
		if _, active := activePods[uid]; !active {
			delete(t.lastCompleted, uid)
		}
	}
}

func (t *adapterWarmCopyTracker) WarmCopyCount(adapterName string) int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.warmCopies[adapterName]
}

func (t *adapterWarmCopyTracker) Registration(adapterName string, podUID types.UID) (adapterRegistrationState, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	pods, ok := t.registrations[adapterName]
	if !ok {
		return adapterRegistrationUnknown, false
	}
	state, ok := pods[podUID]
	return state, ok
}

func (t *adapterWarmCopyTracker) Snapshot() adapterWarmSnapshot {
	t.mu.RLock()
	defer t.mu.RUnlock()

	registrations := make(map[string]map[types.UID]adapterRegistrationState, len(t.registrations))
	for adapterName, pods := range t.registrations {
		podStates := make(map[types.UID]adapterRegistrationState, len(pods))
		for podUID, state := range pods {
			podStates[podUID] = state
		}
		registrations[adapterName] = podStates
	}
	warmCopies := make(map[string]int, len(t.warmCopies))
	for adapterName, count := range t.warmCopies {
		warmCopies[adapterName] = count
	}
	return adapterWarmSnapshot{
		registrations: registrations,
		warmCopies:    warmCopies,
	}
}

func (t *adapterWarmCopyTracker) KnownAdapters() []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	names := make([]string, 0, len(t.registrations))
	for name := range t.registrations {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// PruneAdapters removes registration state for adapters that are no longer in
// the effective service spec.
func (t *adapterWarmCopyTracker) PruneAdapters(activeAdapters []string) {
	active := make(map[string]struct{}, len(activeAdapters))
	for _, name := range activeAdapters {
		active[name] = struct{}{}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	for name, pods := range t.registrations {
		if _, keep := active[name]; keep {
			continue
		}
		for _, state := range pods {
			if state == adapterRegistrationPresent {
				t.decrementWarmCopyLocked(name)
			}
		}
		delete(t.registrations, name)
		delete(t.warmCopies, name)
		delete(t.lastObserved, name)
	}
}

func (t *adapterWarmCopyTracker) setLocked(adapterName string, podUID types.UID, state adapterRegistrationState) {
	pods, ok := t.registrations[adapterName]
	if !ok {
		pods = make(map[types.UID]adapterRegistrationState)
		t.registrations[adapterName] = pods
	}
	if state == adapterRegistrationUnknown {
		observations := t.lastObserved[adapterName]
		delete(observations, podUID)
		if len(observations) == 0 {
			delete(t.lastObserved, adapterName)
		}
	} else {
		observations, ok := t.lastObserved[adapterName]
		if !ok {
			observations = make(map[types.UID]time.Time)
			t.lastObserved[adapterName] = observations
		}
		observations[podUID] = time.Now()
	}

	previous, found := pods[podUID]
	if found && previous == adapterRegistrationPresent && state != adapterRegistrationPresent {
		t.decrementWarmCopyLocked(adapterName)
	} else if (!found || previous != adapterRegistrationPresent) && state == adapterRegistrationPresent {
		t.warmCopies[adapterName]++
	}
	pods[podUID] = state
}

func (t *adapterWarmCopyTracker) decrementWarmCopyLocked(adapterName string) {
	if t.warmCopies[adapterName] <= 1 {
		delete(t.warmCopies, adapterName)
		return
	}
	t.warmCopies[adapterName]--
}

func (t *adapterWarmCopyTracker) removePodLocked(podUID types.UID) {
	for name, pods := range t.registrations {
		if state, ok := pods[podUID]; ok {
			if state == adapterRegistrationPresent {
				t.decrementWarmCopyLocked(name)
			}
			delete(pods, podUID)
		}
		if len(pods) == 0 {
			delete(t.registrations, name)
			delete(t.warmCopies, name)
		}
	}
	for name, observations := range t.lastObserved {
		delete(observations, podUID)
		if len(observations) == 0 {
			delete(t.lastObserved, name)
		}
	}
	delete(t.lastCompleted, podUID)
}

type adapterLifecycleState struct {
	serviceUID types.UID
	tracker    *adapterWarmCopyTracker

	// eventBaseline is the last successfully observed registration state used
	// to suppress transition events after a controller restart or a failed
	// observation sweep. eventBaselineInitialized records whether a complete
	// observation has established that baseline.
	eventBaseline            adapterWarmSnapshot
	eventBaselineInitialized bool
}

var adapterLifecycleStates = struct {
	sync.Mutex
	byService map[types.NamespacedName]*adapterLifecycleState
}{byService: make(map[types.NamespacedName]*adapterLifecycleState)}

func adapterLifecycleStateFor(llmSvc *v1alpha2.LLMInferenceService) *adapterLifecycleState {
	key := client.ObjectKeyFromObject(llmSvc)
	adapterLifecycleStates.Lock()
	defer adapterLifecycleStates.Unlock()
	state := adapterLifecycleStates.byService[key]
	if state == nil || state.serviceUID != llmSvc.UID {
		state = &adapterLifecycleState{serviceUID: llmSvc.UID, tracker: newAdapterWarmCopyTracker()}
		adapterLifecycleStates.byService[key] = state
	}
	return state
}

func adapterLifecycleTrackerFor(llmSvc *v1alpha2.LLMInferenceService) *adapterWarmCopyTracker {
	return adapterLifecycleStateFor(llmSvc).tracker
}

func forgetAdapterLifecycleState(llmSvc *v1alpha2.LLMInferenceService) {
	if llmSvc == nil {
		return
	}
	key := client.ObjectKeyFromObject(llmSvc)
	adapterLifecycleStates.Lock()
	if state := adapterLifecycleStates.byService[key]; state != nil && state.serviceUID == llmSvc.UID {
		delete(adapterLifecycleStates.byService, key)
	}
	adapterLifecycleStates.Unlock()
}

func forgetAdapterLifecycleStateByKey(key client.ObjectKey) {
	adapterLifecycleStates.Lock()
	delete(adapterLifecycleStates.byService, key)
	adapterLifecycleStates.Unlock()
}

func forgetAdapterLifecycleStateIfUIDChanged(key client.ObjectKey, currentUID types.UID) {
	adapterLifecycleStates.Lock()
	if state := adapterLifecycleStates.byService[key]; state != nil && state.serviceUID != currentUID {
		delete(adapterLifecycleStates.byService, key)
	}
	adapterLifecycleStates.Unlock()
}

type adapterRegistrationTarget struct {
	name        string
	aliases     []string
	minReplicas int
}

func adapterRegistrationTargets(llmSvc *v1alpha2.LLMInferenceService) []adapterRegistrationTarget {
	if llmSvc.Spec.Model.LoRA == nil {
		return nil
	}
	targets := make([]adapterRegistrationTarget, 0, len(llmSvc.Spec.Model.LoRA.Adapters))
	for _, adapter := range llmSvc.Spec.Model.LoRA.Adapters {
		if adapter.Name == nil || *adapter.Name == "" {
			continue
		}
		name := *adapter.Name
		targets = append(targets, adapterRegistrationTarget{
			name:        name,
			aliases:     []string{name, fullyQualifiedModelName(llmSvc.Namespace, name)},
			minReplicas: int(adapter.MinReplicas),
		})
	}
	return targets
}

func loraLifecycleEnabled(llmSvc *v1alpha2.LLMInferenceService) bool {
	if llmSvc.Spec.Model.LoRA == nil || llmSvc.Spec.Model.LoRA.LifecycleEnabled == nil {
		return false
	}
	return *llmSvc.Spec.Model.LoRA.LifecycleEnabled
}

func hasWarmTargets(targets []adapterRegistrationTarget) bool {
	for _, target := range targets {
		if target.minReplicas > 0 {
			return true
		}
	}
	return false
}

func (r *LLMISVCReconciler) reconcileAdapterLifecycle(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) ctrl.Result {
	if llmSvc.DeletionTimestamp != nil {
		forgetAdapterLifecycleState(llmSvc)
		return ctrl.Result{}
	}

	targets := adapterRegistrationTargets(llmSvc)
	if len(targets) == 0 {
		llmSvc.MarkLoRAAdaptersUnset()
		forgetAdapterLifecycleState(llmSvc)
		return ctrl.Result{}
	}

	lifecycleEnabled := loraLifecycleEnabled(llmSvc)
	warmTargets := lifecycleEnabled && hasWarmTargets(targets)
	if !warmTargets {
		llmSvc.MarkLoRAAdaptersUnset()
	}

	state := adapterLifecycleStateFor(llmSvc)
	tracker := state.tracker
	knownAdapters := make([]string, 0, len(targets))
	for _, target := range targets {
		knownAdapters = append(knownAdapters, target.name)
	}
	slices.Sort(knownAdapters)
	knownAdapters = slices.Compact(knownAdapters)
	tracker.PruneAdapters(knownAdapters)

	pods := &corev1.PodList{}
	selector := GetWorkloadLabelSelector(llmSvc.ObjectMeta, &llmSvc.Spec)
	if err := r.List(ctx, pods, client.InNamespace(llmSvc.Namespace), client.MatchingLabels(selector)); err != nil {
		tracker.MarkAllUnknown()
		if warmTargets {
			llmSvc.MarkLoRAAdaptersUnknown("LoRAAdaptersObservationUnavailable", "LoRA adapter registration observations are unavailable")
		}
		log.FromContext(ctx).Error(err, "Failed to list workload pods for adapter registration polling")
		return ctrl.Result{RequeueAfter: adapterLifecyclePollInterval}
	}

	scheme, port, httpClient, clientErr := r.adapterModelAPIClient(ctx, llmSvc)
	if httpClient != nil {
		defer httpClient.CloseIdleConnections()
	}
	if clientErr != nil {
		log.FromContext(ctx).Error(clientErr, "Failed to prepare adapter model API client")
		markAdapterPodsUnknown(pods.Items, knownAdapters, tracker)
		if warmTargets {
			llmSvc.MarkLoRAAdaptersUnknown("LoRAAdaptersObservationUnavailable", "LoRA adapter registration observations are unavailable")
		}
		return ctrl.Result{RequeueAfter: adapterLifecyclePollInterval}
	}

	podNames := make(map[types.UID]string, len(pods.Items))
	for i := range pods.Items {
		if pods.Items[i].UID != "" {
			podNames[pods.Items[i].UID] = pods.Items[i].Name
		}
	}

	fetchModels := func(ctx context.Context, pod *corev1.Pod) ([]string, error) {
		endpoint := adapterModelsEndpoint(scheme, pod.Status.PodIP, port)
		return fetchAdapterModelIDs(ctx, httpClient, endpoint)
	}
	observationErrors := observeAdapterPods(ctx, pods.Items, targets, knownAdapters, tracker, fetchModels)
	for _, observationErr := range observationErrors {
		log.FromContext(ctx).V(1).Info("Could not observe adapter registrations on pod", "pod", observationErr.pod, "error", observationErr.err)
	}

	after := tracker.Snapshot()
	if warmTargets {
		if len(observationErrors) > 0 {
			llmSvc.MarkLoRAAdaptersUnknown("LoRAAdaptersObservationUnavailable", "LoRA adapter registration observations are unavailable")
		} else {
			markLoRAAdaptersStatus(llmSvc, targets, after)
		}
	}

	// A failed or incomplete observation must not change the event baseline.
	// Otherwise a recovered probe would emit a burst of false registration or
	// warm events for an unchanged workload. The first complete observation
	// after a controller restart establishes the baseline without emitting
	// events, which also prevents restart event bursts.
	if len(observationErrors) == 0 {
		if !state.eventBaselineInitialized {
			state.eventBaseline = after
			state.eventBaselineInitialized = true
		} else {
			for _, event := range adapterLifecycleEvents(state.eventBaseline, after, targets, lifecycleEnabled, podNames) {
				if r.EventRecorder == nil {
					break
				}
				r.Eventf(llmSvc, event.eventType, event.reason, "%s", event.message)
			}
			state.eventBaseline = after
		}
	}

	return ctrl.Result{RequeueAfter: adapterLifecyclePollInterval}
}

func markLoRAAdaptersStatus(llmSvc *v1alpha2.LLMInferenceService, targets []adapterRegistrationTarget, snapshot adapterWarmSnapshot) {
	below := make([]string, 0, len(targets))
	for _, target := range targets {
		if target.minReplicas <= 0 {
			continue
		}
		count := snapshot.warmCopies[target.name]
		if count < target.minReplicas {
			below = append(below, fmt.Sprintf("%s %d/%d", target.name, count, target.minReplicas))
		}
	}
	if len(below) == 0 {
		llmSvc.MarkLoRAAdaptersWarm()
		return
	}
	slices.Sort(below)
	llmSvc.MarkLoRAAdaptersNotWarm(
		"LoRAAdaptersBelowTarget",
		"LoRA adapters below their minReplicas warm-copy targets: %s",
		strings.Join(below, ", "),
	)
}

type adapterLifecycleEvent struct {
	eventType string
	reason    string
	message   string
}

func adapterLifecycleEvents(
	before, after adapterWarmSnapshot,
	targets []adapterRegistrationTarget,
	lifecycleEnabled bool,
	podNames map[types.UID]string,
) []adapterLifecycleEvent {
	events := make([]adapterLifecycleEvent, 0)

	if lifecycleEnabled {
		for _, target := range targets {
			if target.minReplicas <= 0 {
				continue
			}
			beforeWarm := before.warmCopies[target.name] >= target.minReplicas
			afterWarm := after.warmCopies[target.name] >= target.minReplicas
			switch {
			case beforeWarm && !afterWarm:
				events = append(events, adapterLifecycleEvent{
					eventType: corev1.EventTypeWarning,
					reason:    "AdapterBelowTarget",
					message: fmt.Sprintf(
						"LoRA adapter %q dropped below its minReplicas warm-copy target (%d/%d)",
						target.name, after.warmCopies[target.name], target.minReplicas,
					),
				})
			case !beforeWarm && afterWarm:
				events = append(events, adapterLifecycleEvent{
					eventType: corev1.EventTypeNormal,
					reason:    "AdapterWarm",
					message: fmt.Sprintf(
						"LoRA adapter %q reached its minReplicas warm-copy target (%d/%d)",
						target.name, after.warmCopies[target.name], target.minReplicas,
					),
				})
			}
		}
	}

	adapterNames := make([]string, 0, len(after.registrations))
	for adapterName := range after.registrations {
		adapterNames = append(adapterNames, adapterName)
	}
	slices.Sort(adapterNames)
	for _, adapterName := range adapterNames {
		pods := after.registrations[adapterName]
		podUIDs := make([]types.UID, 0, len(pods))
		for podUID := range pods {
			podUIDs = append(podUIDs, podUID)
		}
		slices.SortFunc(podUIDs, func(left, right types.UID) int {
			return strings.Compare(string(left), string(right))
		})
		for _, podUID := range podUIDs {
			if pods[podUID] != adapterRegistrationPresent {
				continue
			}
			if beforePods := before.registrations[adapterName]; beforePods != nil {
				if state, ok := beforePods[podUID]; ok && state == adapterRegistrationPresent {
					continue
				}
			}
			podName := podNames[podUID]
			if podName == "" {
				podName = string(podUID)
			}
			events = append(events, adapterLifecycleEvent{
				eventType: corev1.EventTypeNormal,
				reason:    "AdapterRegistered",
				message:   fmt.Sprintf("LoRA adapter %q registered on pod %s", adapterName, podName),
			})
		}
	}

	return events
}

func (r *LLMISVCReconciler) adapterModelAPIClient(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (string, int32, *http.Client, error) {
	serviceKey := client.ObjectKey{Namespace: llmSvc.Namespace, Name: workloadServiceName(llmSvc)}
	reader := client.Reader(r.Client)
	if r.APIReader != nil {
		reader = r.APIReader
	}
	service := &corev1.Service{}
	if err := reader.Get(ctx, serviceKey, service); err != nil {
		return "", 0, nil, fmt.Errorf("failed to get workload service %s: %w", serviceKey, err)
	}
	if len(service.Spec.Ports) == 0 {
		return "", 0, nil, fmt.Errorf("workload service %s has no ports", serviceKey)
	}

	servicePort := service.Spec.Ports[0]
	if servicePort.Name != "https" && (servicePort.AppProtocol == nil || *servicePort.AppProtocol != "https") {
		return "", 0, nil, fmt.Errorf("workload service %s does not expose an HTTPS endpoint", serviceKey)
	}
	port := defaultModelServerPort
	if servicePort.TargetPort.Type == intstr.Int && servicePort.TargetPort.IntVal > 0 {
		port = servicePort.TargetPort.IntVal
	} else if servicePort.Port > 0 {
		port = servicePort.Port
	}
	if port <= 0 {
		return "", 0, nil, fmt.Errorf("workload service %s has no usable HTTPS port", serviceKey)
	}

	secretKey := client.ObjectKey{Namespace: llmSvc.Namespace, Name: kmeta.ChildName(llmSvc.GetName(), "-kserve-self-signed-certs")}
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, secretKey, secret); err != nil {
		return "", 0, nil, fmt.Errorf("failed to get workload TLS certificate secret %s: %w", secretKey, err)
	}
	ca := secret.Data["ca.crt"]
	if len(ca) == 0 {
		ca = secret.Data["tls.crt"]
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return "", 0, nil, errors.New("workload TLS certificate secret has no usable CA certificate")
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // PodIP requests must connect directly to the selected pod.
	transport.TLSClientConfig = &tls.Config{
		RootCAs:    roots,
		ServerName: fmt.Sprintf("%s.%s.svc", serviceKey.Name, llmSvc.Namespace),
		MinVersion: tls.VersionTLS12,
	}
	return "https", port, &http.Client{
		Transport: transport,
		Timeout:   adapterModelsRequestTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

type adapterModelListResponse struct {
	Data []struct {
		ID     string `json:"id"`
		Parent string `json:"parent"`
	} `json:"data"`
}

func adapterModelsEndpoint(scheme, podIP string, port int32) string {
	return scheme + "://" + net.JoinHostPort(podIP, strconv.Itoa(int(port))) + "/v1/models"
}

func fetchAdapterModelIDs(ctx context.Context, httpClient *http.Client, endpoint string) ([]string, error) {
	requestCtx, cancel := context.WithTimeout(ctx, adapterModelsRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create GET /v1/models request: %w", err)
	}
	response, err := httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("GET /v1/models failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("GET /v1/models returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxAdapterModelsResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read GET /v1/models response: %w", err)
	}
	if len(body) > maxAdapterModelsResponseSize {
		return nil, fmt.Errorf("GET /v1/models response exceeds %d bytes", maxAdapterModelsResponseSize)
	}
	var modelList adapterModelListResponse
	if err := json.Unmarshal(body, &modelList); err != nil {
		return nil, fmt.Errorf("failed to decode GET /v1/models response: %w", err)
	}
	ids := make([]string, 0, len(modelList.Data))
	for _, model := range modelList.Data {
		// vLLM sets parent on LoRA cards and leaves it unset on base model
		// cards, including every alias the pod serves for its base model.
		if model.ID != "" && model.Parent != "" {
			ids = append(ids, model.ID)
		}
	}
	return ids, nil
}

type adapterObservationError struct {
	pod string
	err error
}

func observeAdapterPods(
	ctx context.Context,
	pods []corev1.Pod,
	targets []adapterRegistrationTarget,
	knownAdapters []string,
	tracker *adapterWarmCopyTracker,
	fetchModels func(context.Context, *corev1.Pod) ([]string, error),
) []adapterObservationError {
	return observeAdapterPodsWithLimits(
		ctx,
		pods,
		targets,
		knownAdapters,
		tracker,
		fetchModels,
		adapterLifecycleSweepTimeout,
	)
}

func observeAdapterPodsWithLimits(
	ctx context.Context,
	pods []corev1.Pod,
	targets []adapterRegistrationTarget,
	knownAdapters []string,
	tracker *adapterWarmCopyTracker,
	fetchModels func(context.Context, *corev1.Pod) ([]string, error),
	sweepTimeout time.Duration,
) []adapterObservationError {
	type result struct {
		index       int
		modelIDs    []string
		err         error
		completedAt time.Time
	}

	sweepCtx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	sweepDeadline, _ := sweepCtx.Deadline()

	activePods := make(map[types.UID]struct{}, len(pods))
	observationErrors := make([]adapterObservationError, 0)
	pending := make([]int, 0, len(pods))
	for i := range pods {
		pod := &pods[i]
		if pod.UID == "" {
			continue
		}
		activePods[pod.UID] = struct{}{}
		if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || pod.Status.PodIP == "" {
			tracker.MarkPodUnknown(pod.UID, knownAdapters...)
			observationErrors = append(observationErrors, adapterObservationError{
				pod: pod.Namespace + "/" + pod.Name,
				err: errors.New("pod is not running or has no PodIP"),
			})
			continue
		}
		pending = append(pending, i)
	}

	// Pods without a completed probe go first, even when a prior sweep
	// started their requests and then canceled them at its deadline.
	slices.SortFunc(pending, func(left, right int) int {
		leftUID, rightUID := pods[left].UID, pods[right].UID
		if order := tracker.lastPollCompletion(leftUID).Compare(tracker.lastPollCompletion(rightUID)); order != 0 {
			return order
		}
		return strings.Compare(string(leftUID), string(rightUID))
	})

	if len(pending) > 0 {
		jobs := make(chan int, len(pending))
		results := make(chan result, len(pending))
		for _, index := range pending {
			jobs <- index
		}
		close(jobs)

		for range min(adapterLifecyclePollConcurrency, len(pending)) {
			go func() {
				for index := range jobs {
					if sweepCtx.Err() != nil {
						return
					}
					modelIDs, err := fetchModels(sweepCtx, &pods[index])
					completedAt := time.Now()
					if !completedAt.Before(sweepDeadline) || sweepCtx.Err() != nil {
						return
					}
					// The buffer has room for one result from every job.
					results <- result{index: index, modelIDs: modelIDs, err: err, completedAt: completedAt}
				}
			}()
		}

		completed := make(map[int]struct{}, len(pending))
		recordResult := func(result result) {
			completed[result.index] = struct{}{}
			pod := &pods[result.index]
			tracker.recordPollCompletion(pod.UID, result.completedAt)
			if result.err != nil {
				tracker.MarkPodUnknown(pod.UID, knownAdapters...)
				observationErrors = append(observationErrors, adapterObservationError{
					pod: pod.Namespace + "/" + pod.Name,
					err: result.err,
				})
				return
			}
			registeredAdapters := registeredAdapterNames(targets, result.modelIDs)
			tracker.UpdatePodSnapshot(pod.UID, knownAdapters, registeredAdapters)
		}

		for len(completed) < len(pending) {
			select {
			case result := <-results:
				recordResult(result)
			case <-sweepCtx.Done():
				// Preserve last-known snapshots for pods without a completed
				// observation. They expire after a bounded freshness window.
				draining := true
				for draining {
					select {
					case result := <-results:
						recordResult(result)
					default:
						draining = false
					}
				}
				for _, index := range pending {
					if _, done := completed[index]; done {
						continue
					}
					pod := &pods[index]
					observationErrors = append(observationErrors, adapterObservationError{
						pod: pod.Namespace + "/" + pod.Name,
						err: fmt.Errorf("adapter registration polling sweep ended before the pod was observed: %w", sweepCtx.Err()),
					})
					completed[index] = struct{}{}
				}
			}
		}
	}

	tracker.RemovePodsNotIn(activePods)
	tracker.expireStaleObservations(time.Now(), adapterLifecycleObservationMaxAge)
	return observationErrors
}

func registeredAdapterNames(targets []adapterRegistrationTarget, modelIDs []string) []string {
	aliasToAdapter := make(map[string]string, len(targets)*2)
	ambiguousAliases := make(map[string]struct{})
	for _, target := range targets {
		for _, alias := range target.aliases {
			if alias == "" {
				continue
			}
			if _, ambiguous := ambiguousAliases[alias]; ambiguous {
				continue
			}
			if existing, ok := aliasToAdapter[alias]; ok && existing != target.name {
				delete(aliasToAdapter, alias)
				ambiguousAliases[alias] = struct{}{}
				continue
			}
			aliasToAdapter[alias] = target.name
		}
	}

	registered := make(map[string]struct{})
	for _, id := range modelIDs {
		if _, ambiguous := ambiguousAliases[id]; ambiguous {
			continue
		}
		if adapter, ok := aliasToAdapter[id]; ok {
			registered[adapter] = struct{}{}
		}
	}
	result := make([]string, 0, len(registered))
	for name := range registered {
		result = append(result, name)
	}
	slices.Sort(result)
	return result
}

func markAdapterPodsUnknown(pods []corev1.Pod, knownAdapters []string, tracker *adapterWarmCopyTracker) {
	activePods := make(map[types.UID]struct{}, len(pods))
	for i := range pods {
		if pods[i].UID == "" {
			continue
		}
		activePods[pods[i].UID] = struct{}{}
		tracker.MarkPodUnknown(pods[i].UID, knownAdapters...)
	}
	tracker.RemovePodsNotIn(activePods)
}
