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
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	disaggregatedsetv1 "sigs.k8s.io/lws/api/disaggregatedset/v1"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

const (
	acceleratorCPU     = "cpu"
	acceleratorGPU     = "gpu"
	acceleratorUnknown = "unknown"

	observabilityLabelPrefix       = "observability.serving.kserve.io/"
	labelLLMIsvcUID                = "llmisvc_uid"
	defaultObservabilityLabelLimit = 8
	observabilityLabelLimitEnvVar  = "LLMISVC_OBSERVABILITY_LABEL_LIMIT"
)

var (
	infoLabels            = []string{labelNamespace, "name", labelLLMIsvcUID, "accelerator", "model_name", "model_uri"}
	podInfoLabels         = []string{labelNamespace, labelLLMIsvcName, labelLLMIsvcUID, "component", "role", "pod", "pod_uid"}
	prometheusTargetNames = []string{"job", "instance", "service", "endpoint"}
	labelSanitizer        = strings.NewReplacer("-", "_", ".", "_")

	podInventoryUpDesc = prometheus.NewDesc(
		"kserve_llminferenceservice_pod_inventory_up",
		"Whether LLMInferenceService Pod inventory collection completed without cache read errors (1 for success, 0 for failure).",
		nil,
		nil,
	)
	podInventoryOwnerAvailableDesc = prometheus.NewDesc(
		"kserve_llminferenceservice_pod_inventory_owner_available",
		"Whether the optional owner API used for Pod attribution is available (1 for available, 0 for unavailable).",
		[]string{"owner_kind", "reason"},
		nil,
	)
)

// InfoMetricsCollector implements prometheus.Collector to expose
// deployment-inventory metrics for LLMInferenceServices.
// Metrics are pulled on-demand during Prometheus scrape rather than pushed during reconciliation.
type InfoMetricsCollector struct {
	reader                  client.Reader
	cacheSynced             func() bool
	unavailableOwners       map[schema.GroupVersionKind]struct{}
	observabilityLabelLimit int
	mu                      sync.Mutex
	last                    []prometheus.Metric
}

// NewInfoMetricsCollector creates a new collector for LLMInferenceService info metrics.
func NewInfoMetricsCollector(reader client.Reader) *InfoMetricsCollector {
	return newInfoMetricsCollector(reader, nil, nil, configuredObservabilityLabelLimit())
}

func configuredObservabilityLabelLimit() int {
	limit, err := strconv.Atoi(constants.GetEnvOrDefault(
		observabilityLabelLimitEnvVar,
		strconv.Itoa(defaultObservabilityLabelLimit),
	))
	if err != nil || limit < 0 {
		return defaultObservabilityLabelLimit
	}
	return limit
}

func newInfoMetricsCollector(reader client.Reader, unavailableOwners map[schema.GroupVersionKind]struct{}, cacheSynced func() bool, observabilityLabelLimit int) *InfoMetricsCollector {
	if observabilityLabelLimit < 0 {
		observabilityLabelLimit = defaultObservabilityLabelLimit
	}
	return &InfoMetricsCollector{
		reader:                  reader,
		unavailableOwners:       unavailableOwners,
		cacheSynced:             cacheSynced,
		observabilityLabelLimit: observabilityLabelLimit,
	}
}

// Describe leaves the collector unchecked because each service can export a
// different set of observability labels, which can also change between scrapes.
func (c *InfoMetricsCollector) Describe(chan<- *prometheus.Desc) {}

// Collect implements prometheus.Collector.
// A failed service list re-emits the last successful service inventory.
// Pod ownership is only emitted when it can be verified on the current scrape.
func (c *InfoMetricsCollector) Collect(ch chan<- prometheus.Metric) {
	c.emitOwnerAvailable(ch)
	if c.cacheSynced != nil && !c.cacheSynced() {
		ch <- mustGauge(podInventoryUpDesc, 0)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	logger := log.FromContext(ctx).WithName("metrics")

	llmisvcs := &v1alpha2.LLMInferenceServiceList{}
	if err := c.reader.List(ctx, llmisvcs, client.UnsafeDisableDeepCopy); err != nil {
		logger.Error(err, "failed to list LLMInferenceServices for info metrics collection")
		c.emitLast(ch)
		ch <- mustGauge(podInventoryUpDesc, 0)
		return
	}

	next := collectInfoMetrics(llmisvcs.Items, c.observabilityLabelLimit)
	c.mu.Lock()
	c.last = next
	c.mu.Unlock()

	for _, m := range next {
		ch <- m
	}
	up := 0.0
	if c.collectPodInfo(ctx, llmisvcs.Items, ch) {
		up = 1
	}
	ch <- mustGauge(podInventoryUpDesc, up)
}

func (c *InfoMetricsCollector) emitOwnerAvailable(ch chan<- prometheus.Metric) {
	for _, owner := range metricsOwnerKinds {
		gvk := owner.gvk
		value := 1.0
		reason := "available"
		if _, unavailable := c.unavailableOwners[gvk]; unavailable {
			value = 0
			reason = "api_unavailable"
		}
		ch <- mustGauge(podInventoryOwnerAvailableDesc, value, gvk.Kind, reason)
	}
}

func (c *InfoMetricsCollector) emitLast(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	last := c.last
	c.mu.Unlock()
	for _, m := range last {
		ch <- m
	}
}

func collectInfoMetrics(items []v1alpha2.LLMInferenceService, observabilityLabelLimit int) []prometheus.Metric {
	out := make([]prometheus.Metric, 0, len(items))
	for i := range items {
		isvc := &items[i]
		if isvc.DeletionTimestamp != nil || utils.GetForceStopRuntime(isvc) {
			continue
		}
		accelerator := isvc.Status.Annotations[constants.LLMAcceleratorAnnotationKey]
		if accelerator == "" {
			accelerator = resolveAccelerator(isvc)
		}
		infoDesc := prometheus.NewDesc(
			"kserve_llminferenceservice_info",
			"Info metric (value=1) for each active LLMInferenceService, labeled by identity, accelerator type and model.",
			infoLabels, observabilityLabels(isvc, observabilityLabelLimit),
		)
		out = append(out, mustGauge(infoDesc, 1,
			isvc.Namespace,
			isvc.Name,
			string(isvc.UID),
			accelerator,
			resolveModelName(isvc),
			isvc.Spec.Model.URI.String(),
		))
	}
	return out
}

func observabilityLabels(svc *v1alpha2.LLMInferenceService, limit int) prometheus.Labels {
	candidates := make(map[string]string)
	var conflicts map[string]struct{}
	for key, value := range svc.Labels {
		suffix, ok := strings.CutPrefix(key, observabilityLabelPrefix)
		if !ok || suffix == "" {
			continue
		}
		name := labelSanitizer.Replace(suffix)
		if name[0] >= '0' && name[0] <= '9' {
			name = "_" + name
		}
		if strings.HasPrefix(name, "__") || slices.Contains(infoLabels, name) || slices.Contains(podInfoLabels, name) || slices.Contains(prometheusTargetNames, name) {
			log.Log.WithName("metrics").V(1).Info("skipping reserved observability label", "service", client.ObjectKeyFromObject(svc), "label", key)
			continue
		}
		if _, conflict := conflicts[name]; conflict {
			continue
		}
		if _, duplicate := candidates[name]; duplicate {
			delete(candidates, name)
			if conflicts == nil {
				conflicts = make(map[string]struct{})
			}
			conflicts[name] = struct{}{}
			log.Log.WithName("metrics").V(1).Info("skipping colliding observability labels", "service", client.ObjectKeyFromObject(svc), "metricLabel", name)
			continue
		}
		candidates[name] = value
	}

	names := make([]string, 0, len(candidates))
	for name := range candidates {
		names = append(names, name)
	}
	slices.Sort(names)
	if limit > len(names) {
		limit = len(names)
	}
	if limit == 0 {
		return nil
	}
	exported := make(prometheus.Labels, limit)
	for _, name := range names[:limit] {
		exported[name] = candidates[name]
	}
	return exported
}

func (c *InfoMetricsCollector) collectPodInfo(ctx context.Context, services []v1alpha2.LLMInferenceService, ch chan<- prometheus.Metric) bool {
	if len(services) == 0 {
		return true
	}
	logger := log.FromContext(ctx).WithName("metrics")
	pods := &corev1.PodList{}
	if err := c.reader.List(ctx, pods, client.UnsafeDisableDeepCopy, client.MatchingLabels(ChildResourcesLabelSelector.MatchLabels)); err != nil {
		logger.Error(err, "failed to list Pods for info metrics collection")
		return false
	}

	resolver := podOwnerResolver{
		reader:            c.reader,
		services:          make(map[client.ObjectKey]*v1alpha2.LLMInferenceService, len(services)),
		resolved:          make(map[podOwnerKey]*v1alpha2.LLMInferenceService),
		unavailableOwners: c.unavailableOwners,
	}
	for i := range services {
		svc := &services[i]
		resolver.services[client.ObjectKeyFromObject(svc)] = svc
	}

	descs := make(map[*v1alpha2.LLMInferenceService]*prometheus.Desc)
	for i := range pods.Items {
		pod := &pods.Items[i]
		svc := resolver.serviceFor(ctx, pod)
		if svc == nil {
			continue
		}
		desc := descs[svc]
		if desc == nil {
			desc = prometheus.NewDesc(
				"kserve_llminferenceservice_pod_info",
				"Info metric (value=1) for each Pod owned by an LLMInferenceService.",
				podInfoLabels, observabilityLabels(svc, c.observabilityLabelLimit),
			)
			descs[svc] = desc
		}
		ch <- mustGauge(desc, 1, pod.Namespace, svc.Name, string(svc.UID),
			pod.Labels[constants.KubernetesComponentLabelKey], pod.Labels[constants.LLMDRoleLabelKey], pod.Name, string(pod.UID))
	}
	return !resolver.readFailed
}

type podOwnerKey struct {
	client.ObjectKey
	schema.GroupVersionKind
	UID types.UID
}

type podOwnerResolver struct {
	reader            client.Reader
	services          map[client.ObjectKey]*v1alpha2.LLMInferenceService
	resolved          map[podOwnerKey]*v1alpha2.LLMInferenceService
	unavailableOwners map[schema.GroupVersionKind]struct{}
	readFailed        bool
}

func (r *podOwnerResolver) serviceFor(ctx context.Context, child client.Object) *v1alpha2.LLMInferenceService {
	ref := metav1.GetControllerOfNoCopy(child)
	if ref == nil || ref.UID == "" {
		return nil
	}
	gvk := schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind)
	key := client.ObjectKey{Namespace: child.GetNamespace(), Name: ref.Name}
	if gvk == v1alpha2.LLMInferenceServiceGVK || gvk == v1alpha1.LLMInferenceServiceGVK {
		if svc := r.services[key]; svc != nil && svc.UID == ref.UID {
			return svc
		}
		return nil
	}

	ownerKey := podOwnerKey{ObjectKey: key, GroupVersionKind: gvk, UID: ref.UID}
	if svc, found := r.resolved[ownerKey]; found {
		return svc
	}
	// Memoize shared parents for this scrape and mark in-progress lookups to break cycles.
	r.resolved[ownerKey] = nil
	var owner client.Object
	switch gvk {
	case appsv1.SchemeGroupVersion.WithKind("ReplicaSet"):
		owner = &appsv1.ReplicaSet{}
	case appsv1.SchemeGroupVersion.WithKind("Deployment"):
		owner = &appsv1.Deployment{}
	case appsv1.SchemeGroupVersion.WithKind("StatefulSet"):
		owner = &appsv1.StatefulSet{}
	case corev1.SchemeGroupVersion.WithKind("Pod"):
		// In LWS, the leader Pod owns the worker StatefulSet.
		owner = &corev1.Pod{}
	case lwsapi.GroupVersion.WithKind("LeaderWorkerSet"):
		owner = &lwsapi.LeaderWorkerSet{}
	case disaggregatedsetv1.GroupVersion.WithKind("DisaggregatedSet"):
		owner = &disaggregatedsetv1.DisaggregatedSet{}
	default:
		return nil
	}
	if err := r.reader.Get(ctx, key, owner, client.UnsafeDisableDeepCopy); err != nil {
		if r.optionalOwnerUnavailable(err) {
			return nil
		}
		if !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
			r.readFailed = true
			log.FromContext(ctx).WithName("metrics").Error(err, "failed to resolve Pod owner for info metrics", "owner", key, "kind", ref.Kind)
		}
		return nil
	}
	if owner.GetUID() != ref.UID {
		return nil
	}
	svc := r.serviceFor(ctx, owner)
	r.resolved[ownerKey] = svc
	return svc
}

func (r *podOwnerResolver) optionalOwnerUnavailable(err error) bool {
	if meta.IsNoMatchError(err) {
		return true
	}
	var notCached *cache.ErrResourceNotCached
	if !errors.As(err, &notCached) {
		return false
	}
	_, unavailable := r.unavailableOwners[notCached.GVK]
	return unavailable
}

// RecordAcceleratorAnnotation resolves the accelerator type from the effective
// (merged) spec and writes it to Status.Annotations so the pull-based Collector
// can read it at scrape time.
func RecordAcceleratorAnnotation(llmSvc *v1alpha2.LLMInferenceService) {
	accel := resolveAccelerator(llmSvc)
	if llmSvc.Status.Annotations == nil {
		llmSvc.Status.Annotations = map[string]string{}
	}
	llmSvc.Status.Annotations[constants.LLMAcceleratorAnnotationKey] = accel
}

func resolveAccelerator(isvc *v1alpha2.LLMInferenceService) string {
	podSpecs := []*corev1.PodSpec{
		isvc.Spec.Template,
		isvc.Spec.Worker,
	}
	if isvc.Spec.Prefill != nil {
		podSpecs = append(podSpecs, isvc.Spec.Prefill.Template, isvc.Spec.Prefill.Worker)
	}

	for _, ps := range podSpecs {
		if ps == nil {
			continue
		}
		for i := range ps.Containers {
			if hasGPUResources(&ps.Containers[i]) {
				return acceleratorGPU
			}
		}
	}

	for _, ps := range podSpecs {
		if ps == nil {
			continue
		}
		for i := range ps.Containers {
			if hasExtendedResources(&ps.Containers[i]) {
				return acceleratorUnknown
			}
		}
	}

	if hasDRAResources(isvc, podSpecs) {
		return acceleratorUnknown
	}

	return acceleratorCPU
}

// hasDRAResources returns true if any pod spec references DRA resource claims
// or the service uses managed DRA. Without device-class mapping we cannot
// determine whether DRA provisions a GPU or other accelerator.
func hasDRAResources(isvc *v1alpha2.LLMInferenceService, podSpecs []*corev1.PodSpec) bool {
	if isvc.HasManagedDRA() {
		return true
	}
	for _, ps := range podSpecs {
		if ps != nil && len(ps.ResourceClaims) > 0 {
			return true
		}
	}
	return false
}

func hasExtendedResources(container *corev1.Container) bool {
	for name := range container.Resources.Requests {
		if strings.Contains(string(name), "/") {
			return true
		}
	}
	for name := range container.Resources.Limits {
		if strings.Contains(string(name), "/") {
			return true
		}
	}
	return false
}

func hasGPUResources(container *corev1.Container) bool {
	for name := range container.Resources.Requests {
		if isGPUResource(string(name)) {
			return true
		}
	}
	for name := range container.Resources.Limits {
		if isGPUResource(string(name)) {
			return true
		}
	}
	return false
}

func isGPUResource(name string) bool {
	for _, t := range constants.DefaultGPUResourceTypeList {
		if name == t {
			return true
		}
	}
	if strings.HasPrefix(name, constants.NvidiaMigGPUResourceTypePrefix) {
		return true
	}
	if strings.HasPrefix(name, "gpu.intel.com/") {
		return true
	}
	return false
}

func resolveModelName(llmSvc *v1alpha2.LLMInferenceService) string {
	if llmSvc.Spec.Model.Name != nil && *llmSvc.Spec.Model.Name != "" {
		return *llmSvc.Spec.Model.Name
	}
	return llmSvc.Name
}
