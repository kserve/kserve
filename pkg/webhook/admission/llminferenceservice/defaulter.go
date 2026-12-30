/*
Copyright 2025 The KServe Authors.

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

package llminferenceservice

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/localmodelcache"
	kservevalidation "github.com/kserve/kserve/pkg/validation"
)

var defaulterLogger = logf.Log.WithName("llminferenceservice-defaulter")

// +kubebuilder:object:generate=false
// +k8s:openapi-gen=false

// +kubebuilder:webhook:path=/mutate-serving-kserve-io-v1alpha1-llminferenceservice,mutating=true,failurePolicy=fail,sideEffects=None,groups=serving.kserve.io,resources=llminferenceservices,verbs=create;update,versions=v1alpha1,name=llminferenceservice.kserve-webhook-server.v1alpha1.defaulter,admissionReviewVersions=v1

// LLMInferenceServiceDefaulterV1Alpha1 sets local model cache labels on v1alpha1 LLMInferenceService resources.
type LLMInferenceServiceDefaulterV1Alpha1 struct {
	Client    client.Client
	Clientset kubernetes.Interface
	// APIReader reads the stored service past every cache.
	APIReader client.Reader
}

// SetupWithManager registers the webhook. The builder isn't used because its defaulters can't return warnings.
func (d *LLMInferenceServiceDefaulterV1Alpha1) SetupWithManager(mgr ctrl.Manager) error {
	if d.APIReader == nil {
		return errors.New("the v1alpha1 LLMInferenceService defaulter needs an APIReader")
	}
	gvk := v1alpha1.LLMInferenceServiceGVK
	mgr.GetWebhookServer().Register("/mutate-serving-kserve-io-v1alpha1-llminferenceservice", &admission.Webhook{
		Handler: admission.MultiMutatingHandler(
			admission.WithDefaulter(mgr.GetScheme(), d).Handler,
			&ignoredPoolSpecHandler{reader: d.APIReader, decoder: admission.NewDecoder(mgr.GetScheme())},
		),
		LogConstructor: func(base logr.Logger, req *admission.Request) logr.Logger {
			return admission.DefaultLogConstructor(base.WithValues("webhookGroup", gvk.Group, "webhookKind", gvk.Kind), req)
		},
	})
	return nil
}

var _ admission.Defaulter[*v1alpha1.LLMInferenceService] = &LLMInferenceServiceDefaulterV1Alpha1{}

func (d *LLMInferenceServiceDefaulterV1Alpha1) Default(ctx context.Context, typedObj *v1alpha1.LLMInferenceService) error {
	llmSvcV2 := &v1alpha2.LLMInferenceService{}
	if err := typedObj.ConvertTo(llmSvcV2); err != nil {
		defaulterLogger.Error(err, "Unable to convert v1alpha1 object to LLMInferenceService v1alpha2")
		return err
	}
	if err := d.applyDefaults(ctx, llmSvcV2); err != nil {
		return err
	}
	selectorMissing := poolLacksSelector(typedObj.Spec.Router)
	if err := typedObj.ConvertFrom(llmSvcV2); err != nil {
		defaulterLogger.Error(err, "Unable to convert LLMInferenceService v1alpha2 object back to v1alpha1")
		return err
	}
	if selectorMissing {
		// The conversion adds an empty selector, which would hide a missing required field from the schema check.
		typedObj.Spec.Router.Scheduler.Pool.Spec.Selector = nil
	}
	return nil
}

func poolLacksSelector(router *v1alpha1.RouterSpec) bool {
	return router != nil && router.Scheduler != nil && router.Scheduler.Pool != nil && router.Scheduler.Pool.Spec != nil &&
		router.Scheduler.Pool.Spec.Selector == nil
}

// +kubebuilder:webhook:path=/mutate-serving-kserve-io-v1alpha2-llminferenceservice,mutating=true,failurePolicy=fail,sideEffects=None,groups=serving.kserve.io,resources=llminferenceservices,verbs=create;update,versions=v1alpha2,name=llminferenceservice.kserve-webhook-server.v1alpha2.defaulter,admissionReviewVersions=v1

// LLMInferenceServiceDefaulterV1Alpha2 sets local model cache labels on v1alpha2 LLMInferenceService resources.
type LLMInferenceServiceDefaulterV1Alpha2 struct {
	Client    client.Client
	Clientset kubernetes.Interface
}

var _ admission.Defaulter[*v1alpha2.LLMInferenceService] = &LLMInferenceServiceDefaulterV1Alpha2{}

func (d *LLMInferenceServiceDefaulterV1Alpha2) Default(ctx context.Context, typedObj *v1alpha2.LLMInferenceService) error {
	return d.applyDefaults(ctx, typedObj)
}

// LLMInferenceServiceDefaulter is kept for shared tests and local usage.
// Production registration uses version-specific defaulters.
type LLMInferenceServiceDefaulter struct {
	Client    client.Client
	Clientset kubernetes.Interface
}

var _ admission.Defaulter[runtime.Object] = &LLMInferenceServiceDefaulter{}

func (d *LLMInferenceServiceDefaulter) Default(ctx context.Context, obj runtime.Object) error {
	switch typedObj := obj.(type) {
	case *v1alpha2.LLMInferenceService:
		return applyDefaults(ctx, d.Client, d.Clientset, typedObj)
	case *v1alpha1.LLMInferenceService:
		return (&LLMInferenceServiceDefaulterV1Alpha1{Client: d.Client, Clientset: d.Clientset}).Default(ctx, typedObj)
	default:
		err := fmt.Errorf("unsupported object type %T for LLMInferenceService defaulter", obj)
		defaulterLogger.Error(err, "Unable to convert object to LLMInferenceService")
		return err
	}
}

func (d *LLMInferenceServiceDefaulterV1Alpha1) applyDefaults(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	return applyDefaults(ctx, d.Client, d.Clientset, llmSvc)
}

func (d *LLMInferenceServiceDefaulterV1Alpha2) applyDefaults(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	return applyDefaults(ctx, d.Client, d.Clientset, llmSvc)
}

func applyDefaults(
	ctx context.Context,
	k8sClient client.Client,
	clientset kubernetes.Interface,
	llmSvc *v1alpha2.LLMInferenceService,
) error {
	llmSvc.SetDefaults(ctx)

	configMap, err := v1beta1.GetInferenceServiceConfigMap(ctx, clientset)
	if err != nil {
		defaulterLogger.Error(err, "unable to get configmap", "name", constants.InferenceServiceConfigMapName, "namespace", constants.KServeNamespace)
		return err
	}
	localModelConfig, err := v1beta1.NewLocalModelConfig(configMap)
	if err != nil {
		return err
	}

	_, localModelDisabled := llmSvc.Annotations[constants.DisableLocalModelKey]
	if !localModelDisabled && localModelConfig.Enabled {
		models := &v1alpha1.LocalModelCacheList{}
		if err := k8sClient.List(ctx, models); err != nil {
			defaulterLogger.Error(err, "Cannot list local models")
			return err
		}
		nsModels := &v1alpha1.LocalModelNamespaceCacheList{}
		if err := k8sClient.List(ctx, nsModels, client.InNamespace(llmSvc.Namespace)); err != nil {
			defaulterLogger.Error(err, "Cannot list namespace-scoped local models", "namespace", llmSvc.Namespace)
			return err
		}
		SetLocalModelLabel(llmSvc, models, nsModels)
	} else {
		DeleteLocalModelMetadata(llmSvc)
	}

	return nil
}

// SetLocalModelLabel sets local model labels on the LLMInferenceService if a matching cache exists.
// Namespace-scoped LocalModelNamespaceCache takes precedence over cluster-scoped LocalModelCache.
// LoRA adapter URIs are matched independently and recorded in the LoRA JSON annotation.
//
// Selection is deterministic and binding-aware: a cache the LLMInferenceService is
// already bound to keeps winning while it still matches, so a transient cache
// readiness change never reverts the workload to its original source URI.
//
// The per-workload policy (serving.kserve.io/local-model-cache-policy) decides
// how a not-ready shared-PVC cache is treated. With the default
// FallbackToSource the workload keeps the #6590 semantics: it is never bound
// to a not-ready shared-PVC cache and is released from a bound cache once its
// import record for the current claim is gone. With CacheRequired (a
// per-workload opt-in, since only the workload owner knows whether it can
// afford downloading its own copy) a not-ready shared-PVC cache may be
// selected for an unbound workload: the binding records the intent to serve
// from that cache, and workload reconciliation fails closed, gating on the
// cache's import record for the current claim instead of downloading from the
// original source URI. The resolved policy is mirrored onto the internal
// policy annotation so it propagates to the serving pod template.
//
// This entry point runs on the stored spec as the admission webhook sees it.
// A spec with baseRefs defers part of itself to LLMInferenceServiceConfig
// objects that only the controller renders: the model URI and LoRA adapters
// inherited from base configs are invisible here, so bindings the visible
// spec cannot explain are preserved instead of cleared (see
// SetLocalModelLabelFromRenderedSpec for the counterpart that owns them).
func SetLocalModelLabel(llmSvc *v1alpha2.LLMInferenceService, models *v1alpha1.LocalModelCacheList, nsModels *v1alpha1.LocalModelNamespaceCacheList) {
	setLocalModelLabel(llmSvc, models, nsModels, false)
}

// SetLocalModelLabelFromRenderedSpec runs the same selection for callers that
// hold the fully rendered spec (base configs merged in): every adapter and the
// model URI are visible, so the selection owns the whole binding and releases
// metadata nothing explains anymore. The llmisvc reconciler uses it to
// re-bind CacheRequired workloads: the metadata-only patch it persists goes
// through UPDATE admission, where the defaulting webhook re-runs the selection
// on the stored (unmerged) spec and must not undo the reconciler's binding.
func SetLocalModelLabelFromRenderedSpec(llmSvc *v1alpha2.LLMInferenceService, models *v1alpha1.LocalModelCacheList, nsModels *v1alpha1.LocalModelNamespaceCacheList) {
	setLocalModelLabel(llmSvc, models, nsModels, true)
}

func setLocalModelLabel(
	llmSvc *v1alpha2.LLMInferenceService,
	models *v1alpha1.LocalModelCacheList,
	nsModels *v1alpha1.LocalModelNamespaceCacheList,
	specRendered bool,
) {
	isvcNodeGroup, isvcNodeGroupExists := llmSvc.Annotations[constants.NodeGroupAnnotationKey]

	// A malformed non-empty value is already rejected by admission validation;
	// reading it as CacheRequired here keeps the defaulter fail-closed instead
	// of silently falling back to a source download.
	cacheRequired, _ := kservevalidation.LocalModelCachePolicyRequired(llmSvc.Annotations)

	modelUri := llmSvc.Spec.Model.URI.String()
	mode, _ := llmSvc.ModelExpressMode()
	baseSelection := v1alpha1.LocalModelCacheSelection{
		StorageURI:      modelUri,
		NodeGroup:       isvcNodeGroup,
		NodeGroupExists: isvcNodeGroupExists,
		BoundCache:      llmSvc.Labels[constants.LocalModelLabel],
		BoundNamespace:  llmSvc.Labels[constants.LocalModelNamespaceLabel],
		CacheRequired:   cacheRequired,
	}
	// A spec with baseRefs defers part of itself to
	// LLMInferenceServiceConfig objects that only the controller renders: the
	// UPDATE admission pass on the controller's metadata-only binding patch
	// sees the stored (unmerged) spec, so the model URI and LoRA adapters
	// inherited from base configs are invisible here. Recomputing bindings
	// from that partial spec would clear metadata the reconciler just
	// persisted, once per patch round. Instead, metadata the visible spec
	// cannot explain is preserved: the reconciler's selection, running on the
	// rendered spec, owns releasing or rebinding it.
	preserveUnexplained := !specRendered && len(llmSvc.Spec.BaseRefs) > 0

	setLocalModelCachePolicyInternalAnnotation(llmSvc, cacheRequired)
	if mode == kservevalidation.ModelExpressModeNative {
		clearBaseLocalModelMetadata(llmSvc)
	} else if match := localmodelcache.MatchCacheForURI(baseSelection, models, nsModels); match != nil {
		applyBaseLocalModelCache(llmSvc, match)
	} else if !preserveUnexplained {
		clearBaseLocalModelMetadata(llmSvc)
	}
	// preserveUnexplained && no match: keep the existing base binding; the
	// model URI may be inherited from a base config defaulting cannot render.

	setLoRALocalModelMetadata(llmSvc, models, nsModels, isvcNodeGroup, isvcNodeGroupExists, cacheRequired, preserveUnexplained)
}

func applyBaseLocalModelCache(llmSvc *v1alpha2.LLMInferenceService, match *localmodelcache.CacheEntry) {
	if llmSvc.Labels == nil {
		llmSvc.Labels = make(map[string]string)
	}
	if llmSvc.Annotations == nil {
		llmSvc.Annotations = make(map[string]string)
	}
	llmSvc.Labels[constants.LocalModelLabel] = match.Cache
	if match.Namespace != "" {
		llmSvc.Labels[constants.LocalModelNamespaceLabel] = match.Namespace
		defaulterLogger.Info("LocalModelNamespaceCache found", "model", match.Cache,
			"modelNamespace", match.Namespace, "llmSvcNamespace", llmSvc.Namespace, "llmSvc", llmSvc.Name)
	} else {
		delete(llmSvc.Labels, constants.LocalModelNamespaceLabel)
		defaulterLogger.Info("LocalModelCache found", "model", match.Cache, "namespace", llmSvc.Namespace, "llmSvc", llmSvc.Name)
	}
	llmSvc.Annotations[constants.LocalModelSourceUriAnnotationKey] = match.SourceURI
	llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey] = match.PVCName
}

func setLoRALocalModelMetadata(
	llmSvc *v1alpha2.LLMInferenceService,
	models *v1alpha1.LocalModelCacheList,
	nsModels *v1alpha1.LocalModelNamespaceCacheList,
	nodeGroup string,
	nodeGroupExists bool,
	cacheRequired bool,
	preserveUnexplained bool,
) {
	if llmSvc.Spec.Model.LoRA == nil || len(llmSvc.Spec.Model.LoRA.Adapters) == 0 {
		if preserveUnexplained {
			// Adapters may be inherited through base configs the defaulting
			// webhook cannot render: preserve the annotation for the
			// reconciler's selection on the rendered spec to refresh or clear.
			return
		}
		clearLoRALocalModelMetadata(llmSvc)
		return
	}

	// The current LoRA annotation carries each adapter's binding, so adapters stay
	// bound to their cache across transient readiness changes. A malformed
	// annotation is recomputed from scratch.
	boundEntries, err := localmodelcache.ParseLoRACacheAnnotation(llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey])
	if err != nil {
		boundEntries = nil
	}

	entries := make(map[string]localmodelcache.CacheEntry)
	if preserveUnexplained {
		// Entries for adapters the visible spec does not name may be
		// inherited through base configs: carry them over untouched instead
		// of dropping them from the rewritten annotation. The reconciler
		// recomputes from the rendered spec and drops entries for adapters
		// that were truly removed.
		visible := make(map[string]struct{}, len(llmSvc.Spec.Model.LoRA.Adapters))
		for _, adapter := range llmSvc.Spec.Model.LoRA.Adapters {
			if adapter.Name != nil {
				visible[*adapter.Name] = struct{}{}
			}
		}
		for name, bound := range boundEntries {
			if _, ok := visible[name]; !ok {
				entries[name] = bound
			}
		}
	}
	for _, adapter := range llmSvc.Spec.Model.LoRA.Adapters {
		if adapter.Name == nil {
			continue
		}
		adapterURI := adapter.URI.String()
		adapterSelection := v1alpha1.LocalModelCacheSelection{
			StorageURI:      adapterURI,
			NodeGroup:       nodeGroup,
			NodeGroupExists: nodeGroupExists,
			CacheRequired:   cacheRequired,
		}
		if bound, ok := boundEntries[*adapter.Name]; ok {
			adapterSelection.BoundCache = bound.Cache
			adapterSelection.BoundNamespace = bound.Namespace
		}
		if match := localmodelcache.MatchCacheForURI(adapterSelection, models, nsModels); match != nil {
			// json:"-" omits sourceUri/PVC from the annotation; reconcile-time Get derives them.
			entries[*adapter.Name] = *match
			defaulterLogger.Info("LocalModelCache found for LoRA adapter", "adapter", *adapter.Name,
				"cache", match.Cache, "llmSvc", llmSvc.Name)
		}
	}

	if len(entries) == 0 {
		clearLoRALocalModelMetadata(llmSvc)
		return
	}

	raw, err := localmodelcache.MarshalLoRACacheAnnotation(entries)
	if err != nil {
		defaulterLogger.Error(err, "Failed to marshal LoRA local model cache annotation", "llmSvc", llmSvc.Name)
		clearLoRALocalModelMetadata(llmSvc)
		return
	}
	if llmSvc.Annotations == nil {
		llmSvc.Annotations = make(map[string]string)
	}
	llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey] = raw
}

func clearBaseLocalModelMetadata(llmSvc *v1alpha2.LLMInferenceService) {
	if llmSvc.Labels != nil {
		delete(llmSvc.Labels, constants.LocalModelLabel)
		delete(llmSvc.Labels, constants.LocalModelNamespaceLabel)
	}
	if llmSvc.Annotations != nil {
		delete(llmSvc.Annotations, constants.LocalModelSourceUriAnnotationKey)
		delete(llmSvc.Annotations, constants.LocalModelPVCNameAnnotationKey)
	}
}

// setLocalModelCachePolicyInternalAnnotation mirrors the resolved
// local-model-cache-policy onto the internal annotation that the deployment
// reconcilers propagate to the serving pod template (and the pod mutator gates
// on). Setting it unconditionally makes the propagated value authoritative for
// the pod even if the public annotation is later edited without defaulting.
func setLocalModelCachePolicyInternalAnnotation(llmSvc *v1alpha2.LLMInferenceService, cacheRequired bool) {
	if llmSvc.Annotations == nil {
		llmSvc.Annotations = make(map[string]string)
	}
	if cacheRequired {
		llmSvc.Annotations[constants.LocalModelCachePolicyInternalAnnotationKey] = constants.LocalModelCachePolicyCacheRequired
	} else {
		llmSvc.Annotations[constants.LocalModelCachePolicyInternalAnnotationKey] = constants.LocalModelCachePolicyFallbackToSource
	}
}

func clearLoRALocalModelMetadata(llmSvc *v1alpha2.LLMInferenceService) {
	if llmSvc.Annotations != nil {
		delete(llmSvc.Annotations, constants.LocalModelLoRAAnnotationKey)
	}
}

// DeleteLocalModelMetadata removes local model cache internal labels and annotations.
func DeleteLocalModelMetadata(llmSvc *v1alpha2.LLMInferenceService) {
	clearBaseLocalModelMetadata(llmSvc)
	clearLoRALocalModelMetadata(llmSvc)
	if llmSvc.Annotations != nil {
		delete(llmSvc.Annotations, constants.LocalModelCachePolicyInternalAnnotationKey)
	}
}
