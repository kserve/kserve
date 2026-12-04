/*
Copyright 2021 The KServe Authors.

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

package inferenceservice

import (
	kedav1alpha1 "github.com/kedacore/keda/v2/apis/keda/v1alpha1"
	otelv1beta1 "github.com/open-telemetry/opentelemetry-operator/apis/v1beta1"
	istioclientv1beta1 "istio.io/client-go/pkg/apis/networking/v1beta1"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/client-go/rest"
	knservingv1 "knative.dev/serving/pkg/apis/serving/v1"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

func NewCacheOptions() (cache.Options, error) {
	// Build a label selector that matches pods with the InferenceService label (any value).
	// This filters at the API server level, so only ISVC pods are cached.
	isvcPodLabelReq, err := labels.NewRequirement(constants.InferenceServicePodLabelKey, selection.Exists, nil)
	if err != nil {
		return cache.Options{}, err
	}
	isvcPodLabelSelector := labels.NewSelector().Add(*isvcPodLabelReq)
	// InferenceService and InferenceGraph share this cache. Their resources
	// carry a common label so both controllers retain their child watches.
	managedSelector := labels.SelectorFromSet(labels.Set{
		constants.KServeManagedLabelKey: constants.KServeManagedLabelValue,
	})

	return cache.Options{
		ReaderFailOnMissingInformer: true,
		ByObject: map[client.Object]cache.ByObject{
			&appsv1.Deployment{}: {Label: managedSelector},
			&corev1.Service{}:    {Label: managedSelector},
			&corev1.Pod{}: {
				Label: isvcPodLabelSelector,
			},
		},
	}, nil
}

// NewClientOptions uses direct reads for resources without guaranteed informers.
// This also keeps pre-existing, unlabeled resources visible during upgrades,
// including orphan cleanup. Watches still use the filtered cache.
// additionalCacheBypassTypes appends caller-specific resources to the default list.
func NewClientOptions(
	cfg *rest.Config,
	additionalCacheBypassTypes ...client.Object,
) (client.Options, error) {
	disableFor := []client.Object{
		// These are read during reconciliation/admission but have no watches.
		&appsv1.Deployment{}, &corev1.Service{},
		&autoscalingv2.HorizontalPodAutoscaler{},
		&v1alpha1.ClusterStorageContainer{},
		&v1alpha1.LocalModelCache{}, &v1alpha1.LocalModelNamespaceCache{},
		// Runtime discovery and cleanup also read these when their watches
		// are disabled (missing CSR API or disableIstioVirtualHost).
		&v1alpha1.ClusterServingRuntime{}, &istioclientv1beta1.VirtualService{},
		// Routing mode can change through the config map after startup;
		// only the initial mode's informer is registered by the controller.
		&gwapiv1.HTTPRoute{}, &netv1.Ingress{},
	}

	// Optional CRDs installed after startup have no informer either. Reads
	// must go direct until the process restarts, otherwise strict-cache reads
	// fail with "not cached" for services that never opted into those APIs.
	kedaFound, err := utils.IsCrdAvailable(cfg, kedav1alpha1.SchemeGroupVersion.String(), constants.KedaScaledObjectKind)
	if err != nil {
		return client.Options{}, err
	}
	if !kedaFound {
		disableFor = append(disableFor, &kedav1alpha1.ScaledObject{})
	}
	otelFound, err := utils.IsCrdAvailable(cfg, otelv1beta1.GroupVersion.String(), constants.OpenTelemetryCollector)
	if err != nil {
		return client.Options{}, err
	}
	if !otelFound {
		disableFor = append(disableFor, &otelv1beta1.OpenTelemetryCollector{})
	}
	// SetupWithManager only watches serving.knative.dev/v1/Service when the
	// CRD exists at startup, while Reconcile re-checks availability and
	// proceeds once Knative is installed. Without an informer those reads
	// must go direct, so Knative-mode services keep starting after a late
	// install instead of failing with "not cached" until a restart.
	ksvcFound, err := utils.IsCrdAvailable(cfg, knservingv1.SchemeGroupVersion.String(), constants.KnativeServiceKind)
	if err != nil {
		return client.Options{}, err
	}
	if !ksvcFound {
		disableFor = append(disableFor, &knservingv1.Service{})
	}
	disableFor = append(disableFor, additionalCacheBypassTypes...)

	return client.Options{Cache: &client.CacheOptions{DisableFor: disableFor}}, nil
}
