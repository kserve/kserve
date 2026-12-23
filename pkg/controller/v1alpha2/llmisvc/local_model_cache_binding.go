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
	"maps"
	"reflect"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/kubeutil"
	"github.com/kserve/kserve/pkg/localmodelcache"
	kservevalidation "github.com/kserve/kserve/pkg/validation"
	llmisvcwebhook "github.com/kserve/kserve/pkg/webhook/admission/llminferenceservice"
)

// ensureLocalModelCacheBinding re-runs the local model cache selection that
// the admission defaulter performs. Two kinds of workload need it:
//
//   - A CacheRequired workload that was created before its matching cache
//     existed never received a binding from defaulting: reconciliation
//     faithfully fails closed waiting for a cache (resolveBaseModelCachePVC /
//     rewriteLoRAAdaptersFromLocalModelCache), but nothing re-selects, so the
//     workload only recovers when its spec is edited again. Running the
//     selection here binds the workload as soon as a matching cache appears.
//
//   - A workload with baseRefs, fully bound or not: admission preserves cache
//     metadata its stored (unmerged) spec cannot explain, so a stale binding
//     (the model URI changed to an uncached one, an adapter removed) survives
//     UPDATE admission and would otherwise be trusted by the workload
//     reconcile. The refresh below runs on the rendered spec, which sees
//     everything, and releases or rebinds the stale metadata first.
//
// The persist step in both cases patches only metadata because llmSvc carries
// the merged (rendered) spec at this point in the reconcile, which must not
// be written back.
//
// The selection runs through SetLocalModelLabelFromRenderedSpec: llmSvc.Spec
// is the rendered spec here (base configs merged in), so the selection owns
// the whole binding. The metadata-only patch goes through UPDATE admission,
// where the defaulting webhook re-runs the same selection on the stored
// (unmerged) spec and preserves the bindings it cannot explain (see
// SetLocalModelLabel).
func (r *LLMISVCReconciler) ensureLocalModelCacheBinding(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	if _, localModelDisabled := llmSvc.Annotations[constants.DisableLocalModelKey]; localModelDisabled {
		return nil
	}
	// The admission defaulter skips cache reads (and strips cache metadata)
	// when local models are globally disabled; the re-selection must not
	// read them either, so a cluster without the optional cache CRDs
	// installed can still reconcile CacheRequired workloads, including
	// pvc:// ones that never need a cache.
	configMap, err := kubeutil.GetInferenceServiceConfigMap(ctx, r.Clientset)
	if err != nil {
		return fmt.Errorf("cannot read inference service config: %w", err)
	}
	localModelConfig, err := v1beta1.NewLocalModelConfig(configMap)
	if err != nil {
		return fmt.Errorf("cannot parse local model config: %w", err)
	}
	if !localModelConfig.Enabled {
		return nil
	}
	// A malformed annotation already fails closed in attachModelArtifacts;
	// treating it as required here keeps the selection fail-closed too.
	cacheRequired, _ := kservevalidation.LocalModelCachePolicyRequired(llmSvc.Annotations)
	// Admission on a spec with baseRefs preserves cache metadata the stored
	// (unmerged) spec cannot explain — including bindings the rendered spec
	// no longer justifies (the model URI was changed to an uncached one, or
	// an adapter was removed). For those workloads the selection below runs
	// on the rendered spec, which sees everything, so the refresh must not
	// short-circuit there: it releases or rebinds the stale metadata before
	// the workload reconcile trusts it. The selection is idempotent (the
	// persist step only fires when metadata actually changed), so running it
	// for every fully-bound or FallbackToSource baseRefs workload does not
	// churn. Without baseRefs, admission owns the whole selection and the
	// original short-circuits stand.
	needsRefresh := len(llmSvc.Spec.BaseRefs) > 0
	// A binding can outlive the cache it names (the user deleted the cache
	// while the workload kept serving from its claim): resolveBaseModelCachePVC
	// and resolveLoRACachePVC must not fail every later reconcile on the
	// missing object. Run the selection so it releases the stale binding (or
	// rebinds to a surviving cache) and persists the change — without this,
	// workloads without baseRefs would never recover under the default policy.
	stale, err := bindingTargetMissing(ctx, r.Client, llmSvc)
	if err != nil {
		return err
	}
	needsRefresh = needsRefresh || stale
	if !cacheRequired && !needsRefresh {
		return nil
	}
	if localModelCacheFullyBound(llmSvc) && !needsRefresh {
		return nil
	}

	models := &v1alpha1.LocalModelCacheList{}
	if err := r.List(ctx, models); err != nil {
		return fmt.Errorf("cannot list local model caches: %w", err)
	}
	nsModels := &v1alpha1.LocalModelNamespaceCacheList{}
	if err := r.List(ctx, nsModels, client.InNamespace(llmSvc.Namespace)); err != nil {
		return fmt.Errorf("cannot list namespace-scoped local model caches: %w", err)
	}

	labelsBefore, annotationsBefore := maps.Clone(llmSvc.Labels), maps.Clone(llmSvc.Annotations)
	llmisvcwebhook.SetLocalModelLabelFromRenderedSpec(llmSvc, models, nsModels)
	if reflect.DeepEqual(labelsBefore, llmSvc.Labels) && reflect.DeepEqual(annotationsBefore, llmSvc.Annotations) {
		// No matching cache yet: keep waiting for one (fail closed).
		return nil
	}

	// llmSvc.Spec holds the rendered configuration here; patch only the
	// metadata the selection changed, from a target whose spec matches the
	// base so the merge patch cannot touch anything else.
	base := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{
		Namespace:   llmSvc.Namespace,
		Name:        llmSvc.Name,
		Labels:      labelsBefore,
		Annotations: annotationsBefore,
	}}
	target := base.DeepCopy()
	target.Labels = llmSvc.Labels
	target.Annotations = llmSvc.Annotations
	if err := r.Patch(ctx, target, client.MergeFrom(base)); err != nil {
		return fmt.Errorf("cannot persist local model cache binding: %w", err)
	}
	return nil
}

// localModelCacheFullyBound reports whether the base model and every LoRA
// adapter already carry a cache binding. Fully bound workloads have nothing
// to select, so the cache lists are not even read for them.
func localModelCacheFullyBound(llmSvc *v1alpha2.LLMInferenceService) bool {
	if _, bound := llmSvc.Labels[constants.LocalModelLabel]; !bound {
		return false
	}
	if llmSvc.Spec.Model.LoRA == nil || len(llmSvc.Spec.Model.LoRA.Adapters) == 0 {
		return true
	}
	entries, err := localmodelcache.ParseLoRACacheAnnotation(llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey])
	if err != nil {
		// A malformed annotation is recomputed from scratch by the selection.
		return false
	}
	for _, adapter := range llmSvc.Spec.Model.LoRA.Adapters {
		if adapter.Name == nil {
			continue
		}
		if _, ok := entries[*adapter.Name]; !ok {
			return false
		}
	}
	return true
}

// bindingTargetMissing reports whether the LLMInferenceService's binding
// metadata references a base-model or LoRA-adapter cache that no longer
// exists, or carries a malformed LoRA annotation whose binding state is
// unknown. Direct Gets keep the check cheap (they go through the manager's
// informer-backed client); only missing objects (and malformed annotations)
// matter — a present-but-not-Ready cache is not stale and is handled by the
// resolve* fail-closed gates.
func bindingTargetMissing(ctx context.Context, c client.Reader, llmSvc *v1alpha2.LLMInferenceService) (bool, error) {
	if cacheName := llmSvc.Labels[constants.LocalModelLabel]; cacheName != "" {
		if err := getLocalModelCache(ctx, c, cacheName, llmSvc.Labels[constants.LocalModelNamespaceLabel]); err != nil {
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		}
	}
	raw := llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey]
	if raw == "" {
		return false, nil
	}
	entries, err := localmodelcache.ParseLoRACacheAnnotation(raw)
	if err != nil {
		// A malformed annotation means the binding state is unknown: let the
		// selection recompute it from scratch.
		return true, nil //nolint:nilerr // malformed annotation = unknown binding state, not an operational error
	}
	for _, entry := range entries {
		if entry.Cache == "" {
			continue
		}
		if err := getLocalModelCache(ctx, c, entry.Cache, entry.Namespace); err != nil {
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		}
	}
	return false, nil
}

// getLocalModelCache reads the named cache; a NotFound error propagates to
// the caller (bindingTargetMissing maps it to a stale binding), other API
// errors surface as errors.
func getLocalModelCache(ctx context.Context, c client.Reader, name, namespace string) error {
	if namespace != "" {
		nsCache := &v1alpha1.LocalModelNamespaceCache{}
		return c.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, nsCache)
	}
	cache := &v1alpha1.LocalModelCache{}
	return c.Get(ctx, types.NamespacedName{Name: name}, cache)
}
