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
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
	disaggregatedsetv1 "sigs.k8s.io/lws/api/disaggregatedset/v1"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	kedav1alpha1 "github.com/kedacore/keda/v2/apis/keda/v1alpha1"

	igwapiv1alpha2 "github.com/kserve/kserve/pkg/apis/gie/v1alpha2pool"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

type metricsOwnerKind struct {
	gvk schema.GroupVersionKind
	obj client.Object
}

var metricsOwnerKinds = []metricsOwnerKind{
	{lwsapi.GroupVersion.WithKind("LeaderWorkerSet"), &lwsapi.LeaderWorkerSet{}},
	{disaggregatedsetv1.GroupVersion.WithKind("DisaggregatedSet"), &disaggregatedsetv1.DisaggregatedSet{}},
}

// NewCacheOptions uses the discovery results from NewClientOptions to configure
// filters without requiring optional CRDs to be installed.
func NewCacheOptions(clientOpts client.Options) cache.Options {
	selector, _ := metav1.LabelSelectorAsSelector(&ChildResourcesLabelSelector)
	opts := cache.Options{
		ReaderFailOnMissingInformer: true,
		ByObject: map[client.Object]cache.ByObject{
			&corev1.Secret{}: {Label: selector},
			&corev1.ConfigMap{}: {Namespaces: map[string]cache.Config{
				cache.AllNamespaces: {LabelSelector: selector},
				// Namespace-specific options do not merge with AllNamespaces.
				constants.KServeNamespace: {FieldSelector: fields.OneTermEqualSelector("metadata.name", constants.InferenceServiceConfigMapName)},
			}},
			&appsv1.Deployment{}:                     {Label: selector},
			&appsv1.ReplicaSet{}:                     {Label: selector},
			&appsv1.StatefulSet{}:                    {Label: selector},
			&corev1.Pod{}:                            {Label: selector},
			&autoscalingv2.HorizontalPodAutoscaler{}: {Label: selector},
		},
	}
	for _, obj := range cachedMetricsOwnerKinds(clientOpts) {
		opts.ByObject[obj] = cache.ByObject{Label: selector}
	}
	return opts
}

func cachedMetricsOwnerKinds(clientOpts client.Options) []client.Object {
	kinds := make([]client.Object, 0, len(metricsOwnerKinds))
	for _, kind := range metricsOwnerKinds {
		kinds = append(kinds, kind.obj)
	}
	if clientOpts.Cache == nil {
		return kinds
	}
	// controller-runtime resolves every ByObject kind at startup. Omit optional
	// APIs that discovery in NewClientOptions marked as unavailable.
	return slices.DeleteFunc(kinds, func(obj client.Object) bool {
		return slices.ContainsFunc(clientOpts.Cache.DisableFor, func(disabled client.Object) bool {
			return reflect.TypeOf(obj) == reflect.TypeOf(disabled)
		})
	})
}

func unavailableMetricsOwnerGVKs(clientOpts client.Options) map[schema.GroupVersionKind]struct{} {
	if clientOpts.Cache == nil {
		return nil
	}
	var unavailable map[schema.GroupVersionKind]struct{}
	for _, optional := range metricsOwnerKinds {
		disabled := slices.ContainsFunc(clientOpts.Cache.DisableFor, func(disabled client.Object) bool {
			return reflect.TypeOf(optional.obj) == reflect.TypeOf(disabled)
		})
		if !disabled {
			continue
		}
		if unavailable == nil {
			unavailable = make(map[schema.GroupVersionKind]struct{})
		}
		unavailable[optional.gvk] = struct{}{}
	}
	return unavailable
}

type replicaRunnable func(context.Context) error

func (r replicaRunnable) Start(ctx context.Context) error { return r(ctx) }
func (r replicaRunnable) NeedLeaderElection() bool        { return false }

type infoMetricsCache interface {
	WaitForCacheSync(context.Context) bool
}

func newInfoMetricsCacheReadinessRunnable(c infoMetricsCache, ready *atomic.Bool) replicaRunnable {
	return func(ctx context.Context) error {
		if c.WaitForCacheSync(ctx) {
			ready.Store(true)
		}
		return nil
	}
}

// NewManagerInfoMetricsCollector wires the collector to the manager cache and
// keeps inventory health at zero until that cache has completed its initial sync.
func NewManagerInfoMetricsCollector(mgr manager.Manager, clientOpts client.Options) (*InfoMetricsCollector, error) {
	ready := &atomic.Bool{}
	collector := newInfoMetricsCollector(mgr.GetCache(), unavailableMetricsOwnerGVKs(clientOpts), ready.Load, configuredObservabilityLabelLimit())
	err := mgr.Add(newInfoMetricsCacheReadinessRunnable(mgr.GetCache(), ready))
	if err != nil {
		return nil, fmt.Errorf("set up info metrics cache readiness runnable: %w", err)
	}
	return collector, nil
}

// SetupInfoMetricsCache starts the required informers on every manager replica,
// independently of the reconciler's leader election.
func SetupInfoMetricsCache(ctx context.Context, mgr manager.Manager, clientOpts client.Options) error {
	c := mgr.GetCache()
	for _, obj := range []client.Object{
		&v1alpha2.LLMInferenceService{}, &corev1.Pod{}, &appsv1.Deployment{}, &appsv1.ReplicaSet{}, &appsv1.StatefulSet{},
	} {
		if _, err := c.GetInformer(ctx, obj, cache.BlockUntilSynced(false)); err != nil {
			return fmt.Errorf("set up info metrics informer for %T: %w", obj, err)
		}
	}
	for _, obj := range cachedMetricsOwnerKinds(clientOpts) {
		if _, err := c.GetInformer(ctx, obj, cache.BlockUntilSynced(false)); err != nil && !meta.IsNoMatchError(err) {
			return fmt.Errorf("set up info metrics informer for %T: %w", obj, err)
		}
	}
	return nil
}

// NewClientOptions makes lookup-only resources explicit. Their reads must not
// start cluster-wide informers when ReaderFailOnMissingInformer is enabled.
func NewClientOptions(cfg *rest.Config) (client.Options, error) {
	disableFor := []client.Object{
		// ServiceAccounts are watched by the controller (enqueueOnServiceAccountChange),
		// so they stay cached; only true lookup-only types read direct.
		&rbacv1.Role{}, &rbacv1.RoleBinding{}, &rbacv1.ClusterRoleBinding{},
		&gwapiv1.GatewayClass{}, &v1alpha1.ClusterStorageContainer{},
		&v1alpha1.LocalModelCache{}, &v1alpha1.LocalModelNamespaceCache{},
		// Runtime fallback must reach discovery when these optional APIs have
		// no informer. Existing watches still enqueue runtime image changes.
		&v1alpha1.ServingRuntime{}, &v1alpha1.ClusterServingRuntime{},
	}

	// Optional CRDs installed after startup never get their informer in this
	// process. Reads must go direct for services that do not use those APIs;
	// ignoreMissing already handles NotFound for the ones that do until a
	// restart registers the controller watches.
	optionalKinds := []struct {
		groupVersion string
		kind         string
		obj          client.Object
	}{
		{gwapiv1.GroupVersion.String(), "HTTPRoute", &gwapiv1.HTTPRoute{}},
		{gwapiv1.GroupVersion.String(), "Gateway", &gwapiv1.Gateway{}},
		{gwapiv1.GroupVersion.String(), "ListenerSet", &gwapiv1.ListenerSet{}},
		{igwapi.GroupVersion.String(), "InferencePool", &igwapi.InferencePool{}},
		{igwapiv1alpha2.GroupVersion.String(), "InferencePool", &igwapiv1alpha2.InferencePool{}},
		{kedav1alpha1.SchemeGroupVersion.String(), "ScaledObject", &kedav1alpha1.ScaledObject{}},
		{lwsapi.GroupVersion.String(), "LeaderWorkerSet", &lwsapi.LeaderWorkerSet{}},
		{disaggregatedsetv1.GroupVersion.String(), "DisaggregatedSet", &disaggregatedsetv1.DisaggregatedSet{}},
		{disaggregatedsetv1.GroupVersion.String(), "DisaggregatedSetRoleScaler", &disaggregatedsetv1.DisaggregatedSetRoleScaler{}},
		{resourcev1.SchemeGroupVersion.String(), "ResourceClaimTemplate", &resourcev1.ResourceClaimTemplate{}},
	}
	for _, optional := range optionalKinds {
		found, err := utils.IsCrdAvailable(cfg, optional.groupVersion, optional.kind)
		if err != nil {
			return client.Options{}, err
		}
		if !found {
			disableFor = append(disableFor, optional.obj)
		}
	}

	return client.Options{Cache: &client.CacheOptions{DisableFor: disableFor}}, nil
}
