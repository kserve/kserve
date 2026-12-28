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

package llmisvc

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/credentials"
	"github.com/kserve/kserve/pkg/credentials/s3"
	"github.com/kserve/kserve/pkg/localmodelcache"
	kserveTypes "github.com/kserve/kserve/pkg/types"
	"github.com/kserve/kserve/pkg/utils"
	"github.com/kserve/kserve/pkg/validation"
)

const CaBundleVolumeName = "cabundle-cert"

// storageDownloadPair is one uri→path pair for the storage-initializer (multi-arg entrypoint).
type storageDownloadPair struct {
	uri  string
	path string
}

// errLocalModelCacheNotReady marks reconciliation as waiting for a shared-PVC
// local model cache import to complete (fail closed).
var errLocalModelCacheNotReady = errors.New("local model cache not ready")

// errLocalModelCacheStaleBinding marks a binding whose referenced cache no
// longer exists. Under the default FallbackToSource policy the caller falls
// back to the model's source download instead of failing reconciliation; a
// CacheRequired workload keeps waiting (errLocalModelCacheNotReady).
var errLocalModelCacheStaleBinding = errors.New("local model cache binding is stale")

// staleLocalModelBinding is the shared handling for a cache lookup that
// returned NotFound: a binding can outlive its cache (the cache was deleted
// while the workload kept its binding metadata). Under the local-model-cache-
// policy: CacheRequired the workload fails closed waiting for a matching cache
// to be (re)bound; under the default FallbackToSource the stale binding is
// released and the workload falls back to its source download (the #6590
// selection semantics: a bound cache is released once it can no longer serve).
func staleLocalModelBinding(cacheRequired bool, missing string) error {
	if cacheRequired {
		return fmt.Errorf("%w: the workload is bound to local model cache %s, which no longer exists; waiting for a matching cache",
			errLocalModelCacheNotReady, missing)
	}
	return fmt.Errorf("%w: %s", errLocalModelCacheStaleBinding, missing)
}

// sharedPVCBinding is the outcome of resolving a workload's binding to a
// shared-PVC local model cache.
type sharedPVCBinding struct {
	// sourceURI is the cache's source model URI.
	sourceURI string
	// pvcName is the serving PVC the workload mounts.
	pvcName string
	// degradedMsg is non-empty when the binding serves a cache that is not
	// Ready: the import record still attests the current claim (an already
	// bound workload keeps serving through node-agent propagation failures).
	degradedMsg string
}

// podSpecMountsClaim reports whether the currently-deployed PodSpec for a
// workload role already mounts claimName. It is the "already bound" signal for
// degraded serving: a workload whose running pods mount the claim keeps
// serving the import record's attested copy through cache degradations, while
// a role with no running pods yet (new workload, new role, scale-from-zero
// with no retained template) waits for a completed import instead.
func podSpecMountsClaim(spec corev1.PodSpec, claimName string) bool {
	if claimName == "" {
		return false
	}
	for i := range spec.Volumes {
		if pvcSource := spec.Volumes[i].PersistentVolumeClaim; pvcSource != nil && pvcSource.ClaimName == claimName {
			return true
		}
	}
	return false
}

// resolveSharedPVCCacheBinding decides whether a workload bound to the
// shared-PVC cache nsCache may serve from its claim, honoring the workload's
// local-model-cache-policy.
//
// Without CacheRequired the workload keeps the fallback behavior: the binding
// is served from the referenced claim as long as it exists, mirroring the
// pre-gate semantics (workloads can download their own copy or the claim still
// carries the model). With CacheRequired the gate keys on the cache's import
// record for the current claim rather than the Ready condition, which also
// folds in node-agent propagation: a binding whose role does not already mount
// the claim (alreadyBound=false) waits for a completed import, while a
// workload already serving from the claim named by the import record keeps
// serving and reports degradedMsg instead of failing reconciliation. A
// workload that binds after the cache degraded therefore waits rather than
// serving from a cache it has never served from; only the transition of an
// already-running workload is graceful.
//
// The record is checked even when the cache reports Ready: a claim recreated
// under the same name has a new UID while the cached Ready condition still
// attests the old claim, so trusting Ready alone would let a CacheRequired
// workload mount an empty claim until the cache reconciler catches up.
func resolveSharedPVCCacheBinding(ctx context.Context, c client.Client, nsCache *v1alpha1.LocalModelNamespaceCache, cacheRequired bool, alreadyBound bool, waitMsg string) (sharedPVCBinding, error) {
	if !cacheRequired {
		return sharedPVCBinding{sourceURI: nsCache.Spec.SourceModelUri, pvcName: *nsCache.Spec.PVCRef}, nil
	}
	imported, err := localmodelcache.ClaimHoldsImportedModel(ctx, c, nsCache)
	if err != nil {
		return sharedPVCBinding{}, err
	}
	if nsCache.IsReady() {
		if imported {
			return sharedPVCBinding{sourceURI: nsCache.Spec.SourceModelUri, pvcName: *nsCache.Spec.PVCRef}, nil
		}
		return sharedPVCBinding{}, fmt.Errorf("%w: LocalModelNamespaceCache %s/%s reports Ready, but its import record does not attest the current claim %q; %s",
			errLocalModelCacheNotReady, nsCache.Namespace, nsCache.Name, *nsCache.Spec.PVCRef, waitMsg)
	}
	if !imported || !alreadyBound {
		return sharedPVCBinding{}, fmt.Errorf("%w: LocalModelNamespaceCache %s/%s (%s); %s",
			errLocalModelCacheNotReady, nsCache.Namespace, nsCache.Name, nsCache.NotReadySummary(), waitMsg)
	}
	// The current claim still holds the imported copy and this role's running
	// pods already mount it: keep serving through node-agent / re-import
	// failures; the caller surfaces the degradation.
	return sharedPVCBinding{
		sourceURI: nsCache.Spec.SourceModelUri,
		pvcName:   *nsCache.Spec.PVCRef,
		degradedMsg: fmt.Sprintf("LocalModelNamespaceCache %s/%s is not Ready (%s); serving the model copy that its import record attests on the current claim %q",
			nsCache.Namespace, nsCache.Name, nsCache.NotReadySummary(), *nsCache.Spec.PVCRef),
	}, nil
}

// resolveBaseModelCachePVC resolves the LLMInferenceService's local model cache
// binding to the cache's source URI and serving PVC name. The referenced cache is
// read directly so the decision reflects its current state. While a shared-PVC
// cache cannot serve the workload under the local-model-cache-policy:
// CacheRequired policy, the returned error wraps errLocalModelCacheNotReady and
// the workload waits for the import to complete instead of serving the model
// from its original source URI; workloads without that policy keep the
// FallbackToSource default and are not gated (see resolveSharedPVCCacheBinding).
// curr is the role's currently-deployed PodSpec: an already-served binding is
// what keeps degraded serving (import record still attests the claim) rather
// than waiting, while a newly-bound workload waits for the import to complete.
func resolveBaseModelCachePVC(ctx context.Context, c client.Client, llmSvc *v1alpha2.LLMInferenceService, cacheRequired bool, curr corev1.PodSpec) (binding sharedPVCBinding, err error) {
	cacheName := llmSvc.Labels[constants.LocalModelLabel]
	cacheNamespace := llmSvc.Labels[constants.LocalModelNamespaceLabel]
	nodeGroup, nodeGroupExists := llmSvc.Annotations[constants.NodeGroupAnnotationKey]

	if cacheNamespace != "" {
		nsCache := &v1alpha1.LocalModelNamespaceCache{}
		if err := c.Get(ctx, types.NamespacedName{Name: cacheName, Namespace: cacheNamespace}, nsCache); err != nil {
			if apierrors.IsNotFound(err) {
				return sharedPVCBinding{}, staleLocalModelBinding(cacheRequired, fmt.Sprintf("LocalModelNamespaceCache %s/%s", cacheNamespace, cacheName))
			}
			return sharedPVCBinding{}, fmt.Errorf("get LocalModelNamespaceCache %s/%s: %w", cacheNamespace, cacheName, err)
		}
		// Shared-PVC mode: the serving PVC is the referenced claim, gated on the
		// import record for CacheRequired workloads.
		if nsCache.Spec.SharedPVCMode() {
			alreadyBound := podSpecMountsClaim(curr, *nsCache.Spec.PVCRef)
			return resolveSharedPVCCacheBinding(ctx, c, nsCache, cacheRequired, alreadyBound,
				"waiting for the import instead of serving the model from "+llmSvc.Spec.ModelURI())
		}
		pvc, ok := localmodelcache.PVCNameForNodeGroup(nsCache.Spec.NodeGroups, nodeGroup, nodeGroupExists, nsCache.Name)
		if !ok {
			return sharedPVCBinding{}, fmt.Errorf("LocalModelNamespaceCache %s/%s has no matching node group for annotation %q=%q",
				cacheNamespace, cacheName, constants.NodeGroupAnnotationKey, nodeGroup)
		}
		return sharedPVCBinding{sourceURI: nsCache.Spec.SourceModelUri, pvcName: pvc}, nil
	}

	cache := &v1alpha1.LocalModelCache{}
	if err := c.Get(ctx, types.NamespacedName{Name: cacheName}, cache); err != nil {
		if apierrors.IsNotFound(err) {
			return sharedPVCBinding{}, staleLocalModelBinding(cacheRequired, "LocalModelCache "+cacheName)
		}
		return sharedPVCBinding{}, fmt.Errorf("get LocalModelCache %s: %w", cacheName, err)
	}
	pvc, ok := localmodelcache.PVCNameForNodeGroup(cache.Spec.NodeGroups, nodeGroup, nodeGroupExists, cache.Name)
	if !ok {
		return sharedPVCBinding{}, fmt.Errorf("LocalModelCache %s has no matching node group for annotation %q=%q",
			cacheName, constants.NodeGroupAnnotationKey, nodeGroup)
	}
	return sharedPVCBinding{sourceURI: cache.Spec.SourceModelUri, pvcName: pvc}, nil
}

// Include vocabulary files used by tokenizers that have no tokenizer.json.
var tokenizerOnlyDownload = corev1.EnvVar{
	Name:  "STORAGE_ALLOW_PATTERNS",
	Value: `["tokenizer.json", "tokenizer_config.json", "special_tokens_map.json", "added_tokens.json", "tokenizer.model", "spiece.model", "sentencepiece.bpe.model", "vocab.json", "vocab.txt", "merges.txt", "config.json", "generation_config.json"]`,
}

// extractAndStripStorageInitializer removes the storage-initializer init container from the
// podSpec and returns a deep copy of it. Returns nil if no storage-initializer was present.
func extractAndStripStorageInitializer(podSpec *corev1.PodSpec) *corev1.Container {
	if podSpec == nil {
		return nil
	}
	var extracted *corev1.Container
	keptInit := podSpec.InitContainers[:0]
	for i := range podSpec.InitContainers {
		if podSpec.InitContainers[i].Name == constants.StorageInitializerContainerName {
			c := podSpec.InitContainers[i].DeepCopy()
			extracted = c
			continue
		}
		keptInit = append(keptInit, podSpec.InitContainers[i])
	}
	podSpec.InitContainers = keptInit
	return extracted
}

// attachModelArtifacts configures a PodSpec to fetch and use a model from a provided URI in the LLMInferenceService.
// The storage backend (PVC, OCI, Hugging Face, ModelScope, or S3) is determined from the URI schema and the appropriate helper function
// is called to configure the PodSpec. This function will adjust volumes, container arguments, container volume mounts,
// add containers, and do other changes to the PodSpec to ensure the model is fetched properly from storage.
//
// Parameters:
//   - ctx: The context for API calls and logging.
//   - serviceAccount: service account associated with the LLMInferenceService.
//   - llmSvc: The LLMInferenceService resource containing the model specification.
//   - podSpec: The PodSpec to configure with the model artifact.
//   - config: The configuration information for LLMInferenceServices.
//
// Returns:
//
//	An error if the configuration fails, otherwise nil.
func (r *LLMISVCReconciler) attachModelArtifacts(ctx context.Context, serviceAccount *corev1.ServiceAccount, llmSvc *v1alpha2.LLMInferenceService, curr corev1.PodSpec, podSpec *corev1.PodSpec, config *Config, containerName string, modelPath string, attachLoRA bool) error {
	storageURIs := llmSvc.Spec.StorageURIs
	if len(storageURIs) > 0 && kserveTypes.ResolveOciModelMode(config.StorageConfig) != kserveTypes.OciModelModeModelcar {
		return errors.New("spec.storageUris requires OCI ModelCar mode")
	}
	modelUri := llmSvc.Spec.ModelURI()
	schema, _, sepFound := strings.Cut(modelUri, "://")
	_, _, ociModel := utils.ParseOciScheme(modelUri)

	if !sepFound {
		return fmt.Errorf("invalid model URI: %s", modelUri)
	}

	// Check if storage-initializer is explicitly disabled
	storageInitializerDisabled := llmSvc.Spec.StorageInitializer != nil &&
		llmSvc.Spec.StorageInitializer.Enabled != nil &&
		!*llmSvc.Spec.StorageInitializer.Enabled
	if storageInitializerDisabled {
		if len(storageURIs) > 0 {
			return errors.New("spec.storageUris requires storage initialization")
		}
		return nil
	}

	// Only the main workload's attach call runs on the merged configuration:
	// the tokenizer / scheduler paths load the config again (config_loader.go
	// loadConfig), which does not enumerate the LoRA adapters. Those calls
	// therefore resolve neither the adapter bindings nor the workload-wide
	// LocalModelCacheReady condition below: a sidecar call computing the
	// condition from an empty adapter list would overwrite a degraded
	// adapter condition (SharedPVCServingFromImportRecord) set by the main
	// workload with an all-clear. The condition has a single writer: the main
	// workload's combined base-model + adapter result, which is also the value
	// persisted by reconcile().
	isMainWorkload := containerName == mainContainerName
	nativeModelExpress := isMainWorkload && config.ModelExpress.native()

	// Rewrite model URI to use cached PVC when local model cache is active. The
	// binding is resolved from the referenced cache (not just the annotations) so
	// the decision reflects the cache's current state: while a shared-PVC cache
	// cannot serve a workload that opted into local-model-cache-policy:
	// CacheRequired, reconciliation fails closed and the workload waits for the
	// import to complete instead of serving the model from its original source
	// URI; a bound such workload whose current claim still holds the imported
	// copy keeps serving, with the degradation reported through the
	// LocalModelCacheReady condition. The default (FallbackToSource) policy is
	// not gated. A malformed policy annotation fails closed.
	cacheRequired, err := validation.LocalModelCachePolicyRequired(llmSvc.Annotations)
	if err != nil {
		return fmt.Errorf("invalid %s annotation: %w", constants.LocalModelCachePolicyAnnotationKey, err)
	}
	if cacheRequired && len(storageURIs) > 1 {
		return errors.New("spec.storageUris with multiple ModelCars does not support CacheRequired")
	}
	// Rejected at admission (validateModelExpress), but objects stored while
	// the webhook was unavailable must not silently bypass the policy: native
	// ModelExpress downloads the model from its source onto the node, so a
	// CacheRequired workload fails closed instead.
	if cacheRequired && nativeModelExpress {
		err := fmt.Errorf("%w: LLMInferenceService %s/%s requires a local model cache but annotation %s=%s hands weight loading to ModelExpress; use %s or drop the cache policy",
			errLocalModelCacheNotReady, llmSvc.Namespace, llmSvc.Name,
			constants.ModelExpressModeAnnotationKey, validation.ModelExpressModeNative, validation.ModelExpressModeLayered)
		llmSvc.MarkLocalModelCacheNotReady(v1alpha2.SharedPVCImportIncompleteReason, "%s", err)
		r.Eventf(llmSvc, corev1.EventTypeWarning, "LocalModelCacheNotReady", "%s", err)
		return err
	}
	var degradedCacheMsg string
	if _, ok := llmSvc.Labels[constants.LocalModelLabel]; ok && !nativeModelExpress {
		binding, err := resolveBaseModelCachePVC(ctx, r.Client, llmSvc, cacheRequired, curr)
		if err != nil {
			if errors.Is(err, errLocalModelCacheNotReady) {
				llmSvc.MarkLocalModelCacheNotReady(v1alpha2.SharedPVCImportIncompleteReason, "%s", err)
				r.Eventf(llmSvc, corev1.EventTypeWarning, "LocalModelCacheNotReady", "%s", err)
			}
			if !errors.Is(err, errLocalModelCacheStaleBinding) {
				return err
			}
			// A stale binding under the default FallbackToSource policy (the
			// bound cache was deleted between the binding refresh and here):
			// skip the PVC rewrite and fall back to the source download. The
			// selection refresh in ensureLocalModelCacheBinding has already
			// released (or will release) the stale metadata.
		} else {
			degradedCacheMsg = binding.degradedMsg
			modelUri = localmodelcache.BuildCachedPVCURI(binding.sourceURI, binding.pvcName, modelUri)
			schema = "pvc"
		}
	} else if cacheRequired && !nativeModelExpress && (schema == "hf" || schema == "s3" || schema == "modelscope" || ociModel) {
		// CacheRequired with no cache bound to the base model (no cache matched
		// the URI, or the binding was released): fail closed rather than
		// downloading the model from its original source URI. Only pvc:// base
		// models are exempt: they mount a claim, so there is nothing the cache
		// would save the workload from. oci:// (and its oci+native/modelcar
		// modes) is not exempt: a node without the image pulls the whole model
		// onto its root disk — exactly what CacheRequired exists to prevent
		// (#6280), and the pod mutator enforces the same rule for
		// InferenceServices.
		err := fmt.Errorf("%w: the base model of LLMInferenceService %s/%s (%s) requires a local model cache but is not bound to one; waiting for a matching cache",
			errLocalModelCacheNotReady, llmSvc.Namespace, llmSvc.Name, modelUri)
		llmSvc.MarkLocalModelCacheNotReady(v1alpha2.SharedPVCImportIncompleteReason, "%s", err)
		r.Eventf(llmSvc, corev1.EventTypeWarning, "LocalModelCacheNotReady", "%s", err)
		return err
	}

	var resolvedLoRAAdapters []resolvedLoRAAdapter
	var loraPairs []storageDownloadPair
	// The adapter bindings are resolved only for the main workload: it is the
	// single writer of the LocalModelCacheReady condition, and only main
	// containers download adapter weights (attachLoRA), so sidecar calls
	// neither need the rewrites nor may compute the condition from an
	// incomplete (adapter-less) config.
	hasLoRAAdapters := isMainWorkload && len(config.ResolvedLoRAAdapters) > 0
	if hasLoRAAdapters {
		var loraDegraded string
		var err error
		resolvedLoRAAdapters, loraDegraded, err = rewriteLoRAAdaptersFromLocalModelCache(ctx, r.Client, llmSvc, config.ResolvedLoRAAdapters, cacheRequired, curr)
		if err != nil {
			// Mirror the base model path: emit an actionable warning event while a
			// shared-PVC cache bound to a LoRA adapter cannot serve the workload
			// (fail closed).
			if errors.Is(err, errLocalModelCacheNotReady) {
				llmSvc.MarkLocalModelCacheNotReady(v1alpha2.SharedPVCImportIncompleteReason, "%s", err)
				r.Eventf(llmSvc, corev1.EventTypeWarning, "LocalModelCacheNotReady", "%s", err)
			}
			return fmt.Errorf("rewrite LoRA adapters from local model cache: %w", err)
		}
		if loraDegraded != "" {
			degradedCacheMsg = loraDegraded
		}
		if attachLoRA {
			loraPairs = collectLoRADownloadPairs(resolvedLoRAAdapters)
		}
	}

	// Report the state of the workload's cache binding. The condition is
	// independent of the Ready rollup and only set for CacheRequired workloads:
	// a workload serving from an import record that a not-Ready cache still
	// attests stays Ready, with the agent-side propagation failure surfaced as
	// the condition's reason instead of a reconcile error. The condition is
	// written only by the main workload's attach call, from the combined
	// base-model + adapter binding state: the tokenizer / scheduler calls
	// re-load the config without the merged adapter list, so they must not
	// overwrite the persisted value with an all-clear computed from an empty
	// adapter list.
	if isMainWorkload {
		if cacheRequired {
			if degradedCacheMsg != "" {
				llmSvc.MarkLocalModelCacheNotReady(v1alpha2.SharedPVCServingFromImportRecordReason, "%s", degradedCacheMsg)
			} else {
				llmSvc.MarkLocalModelCacheReady()
			}
		} else {
			llmSvc.MarkLocalModelCacheUnset()
		}
	}

	// Handle model artifact downloads based on URI scheme
	switch schema + "://" {
	case constants.PvcURIPrefix:
		if err := r.attachPVCModelArtifact(modelUri, podSpec, containerName, modelPath); err != nil {
			return err
		}
		if len(loraPairs) > 0 {
			if err := r.attachMultiStorageDownloads(ctx, serviceAccount, llmSvc, curr, podSpec, config.StorageConfig, config.CredentialConfig, containerName, loraPairs); err != nil {
				return err
			}
		} else {
			extractAndStripStorageInitializer(podSpec)
		}

	case constants.OciNativeURIPrefix:
		_, normalizedURI, _ := utils.ParseOciScheme(modelUri)
		if err := r.attachOciNativeModelArtifact(normalizedURI, podSpec, config.StorageConfig, containerName, modelPath); err != nil {
			return err
		}
		if len(loraPairs) > 0 {
			if err := r.attachMultiStorageDownloads(ctx, serviceAccount, llmSvc, curr, podSpec, config.StorageConfig, config.CredentialConfig, containerName, loraPairs); err != nil {
				return err
			}
		}

	case constants.OciURIPrefix:
		effectiveMode := kserveTypes.ResolveOciModelMode(config.StorageConfig)
		if effectiveMode == "" {
			return errors.New("OCI modelcars is not enabled")
		}
		switch effectiveMode {
		case kserveTypes.OciModelModeNative:
			if err := r.attachOciNativeModelArtifact(modelUri, podSpec, config.StorageConfig, containerName, modelPath); err != nil {
				return err
			}
		default: // "modelcar" (and "fetch" handled in a future commit)
			if err := r.attachOciModelArtifact(modelUri, podSpec, config.StorageConfig, containerName, modelPath); err != nil {
				return err
			}
		}
		if len(loraPairs) > 0 {
			if err := r.attachMultiStorageDownloads(ctx, serviceAccount, llmSvc, curr, podSpec, config.StorageConfig, config.CredentialConfig, containerName, loraPairs); err != nil {
				return err
			}
		} else {
			extractAndStripStorageInitializer(podSpec)
		}

	case constants.HfURIPrefix, constants.MsURIPrefix:
		nativeHF := nativeModelExpress && strings.HasPrefix(modelUri, constants.HfURIPrefix)
		switch {
		case nativeHF && len(loraPairs) > 0:
			if err := r.attachMultiStorageDownloads(ctx, serviceAccount, llmSvc, curr, podSpec, config.StorageConfig, config.CredentialConfig, containerName, loraPairs); err != nil {
				return err
			}
		case nativeHF:
			extractAndStripStorageInitializer(podSpec)
		case len(loraPairs) == 0:
			if err := r.attachHubModelArtifact(ctx, serviceAccount, llmSvc, modelUri, curr, podSpec, config.StorageConfig, config.CredentialConfig, containerName, modelPath); err != nil {
				return err
			}
		default:
			pairs := append([]storageDownloadPair{{uri: modelUri, path: constants.DefaultModelLocalMountPath}}, loraPairs...)
			if err := r.attachMultiStorageDownloads(ctx, serviceAccount, llmSvc, curr, podSpec, config.StorageConfig, config.CredentialConfig, containerName, pairs); err != nil {
				return err
			}
		}

	case constants.S3URIPrefix:
		if len(loraPairs) == 0 {
			if err := r.attachS3ModelArtifact(ctx, serviceAccount, llmSvc, modelUri, curr, podSpec, config.StorageConfig, config.CredentialConfig, containerName, modelPath); err != nil {
				return err
			}
			if nativeModelExpress {
				if err := attachModelExpressObjectStore(podSpec, containerName, modelUri); err != nil {
					return err
				}
			}
		} else {
			pairs := append([]storageDownloadPair{{uri: modelUri, path: constants.DefaultModelLocalMountPath}}, loraPairs...)
			if err := r.attachMultiStorageDownloads(ctx, serviceAccount, llmSvc, curr, podSpec, config.StorageConfig, config.CredentialConfig, containerName, pairs); err != nil {
				return err
			}
		}

	default:
		return fmt.Errorf("unsupported schema in model URI: %s", modelUri)
	}

	// Attach LoRA adapters (PVC mounts + vLLM flag injection) after model downloads
	if attachLoRA {
		if err := r.attachLoRAAdapters(ctx, llmSvc, podSpec, resolvedLoRAAdapters); err != nil {
			return err
		}
	}

	if containerName != mainContainerName || len(storageURIs) < 2 {
		return nil
	}

	modelcars := make([]v1alpha2.StorageURI, 0, len(storageURIs)-1)
	for _, source := range storageURIs {
		if source.MountPath != "" && source.MountPath != constants.DefaultModelLocalMountPath {
			modelcars = append(modelcars, source)
		}
	}
	return attachAdditionalModelcars(modelcars, podSpec, config.StorageConfig, containerName, modelPath)
}

func attachAdditionalModelcars(modelcars []v1alpha2.StorageURI, podSpec *corev1.PodSpec, storageConfig *kserveTypes.StorageInitializerConfig, containerName, modelPath string) error {
	mountPaths := make([]string, 1, len(modelcars)+1)
	mountPaths[0] = modelPath
	for _, modelcar := range modelcars {
		image, isOCI := strings.CutPrefix(modelcar.URI, constants.OciURIPrefix)
		if !isOCI || image == "" || strings.ContainsAny(image, " \t\r\n") {
			return fmt.Errorf("invalid additional ModelCar URI %q: expected oci:// followed by an image reference", modelcar.URI)
		}
		mount := modelcar.MountPath
		parent := filepath.Dir(mount)
		if !filepath.IsAbs(mount) || filepath.Clean(mount) != mount || parent == "/" {
			return fmt.Errorf("additional ModelCar mount path %q must be a clean absolute path below a non-root parent", mount)
		}
		if parent == "/models" || strings.HasPrefix(parent, "/models/") {
			return fmt.Errorf("additional ModelCar mount parent %q shadows the ModelCar image weights at /models", parent)
		}
		mountPaths = append(mountPaths, mount)
	}
	if err := utils.ValidateOCIMountPaths(mountPaths, kserveTypes.OciModelModeModelcar); err != nil {
		return err
	}

	target := utils.GetContainerWithName(podSpec, containerName)
	if target == nil {
		return fmt.Errorf("container %q not found", containerName)
	}
	for index, modelcar := range modelcars {
		parent := filepath.Dir(modelcar.MountPath)
		for _, weightsPath := range mountPaths {
			if parent == weightsPath || strings.HasPrefix(parent, weightsPath+"/") {
				return fmt.Errorf("additional ModelCar mount parent %q overlaps model weights at %q", parent, weightsPath)
			}
		}
		for _, mount := range target.VolumeMounts {
			if mount.MountPath == parent {
				return fmt.Errorf("additional ModelCar mount parent %q is already used by volume %q", parent, mount.Name)
			}
		}
		_, _, volumeName := utils.ModelcarNames(index + 1)
		for _, volume := range podSpec.Volumes {
			if volume.Name == volumeName {
				return fmt.Errorf("additional ModelCar volume name %q is already in use", volumeName)
			}
		}
	}
	for index, modelcar := range modelcars {
		if err := utils.ConfigureModelcarBeforeMain(modelcar.URI, podSpec, containerName, modelcar.MountPath, storageConfig, index+1); err != nil {
			return err
		}
	}
	return nil
}

// attachOciModelArtifact configures a PodSpec to use a model stored in an OCI registry.
// It updates the "main" container in the PodSpec to use the model from OCI image. The
// required supporting volumes and volume mounts are added to the PodSpec.
//
// Parameters:
//   - modelUri: The URI of the model in the OCI registry.
//   - podSpec: The PodSpec to which the OCI model should be attached.
//   - storageConfig: The storage initializer configuration.
//
// Returns:
//
//	An error if the configuration fails, otherwise nil.
func (r *LLMISVCReconciler) attachOciModelArtifact(modelUri string, podSpec *corev1.PodSpec, storageConfig *kserveTypes.StorageInitializerConfig, containerName string, modelPath string) error {
	if err := utils.ConfigureModelcarToContainer(modelUri, podSpec, containerName, modelPath, storageConfig, 0); err != nil {
		return err
	}

	return nil
}

func (r *LLMISVCReconciler) attachOciNativeModelArtifact(modelUri string, podSpec *corev1.PodSpec, storageConfig *kserveTypes.StorageInitializerConfig, containerName string, modelPath string) error {
	return utils.ConfigureOciNativeToContainer(modelUri, podSpec, containerName, modelPath, storageConfig)
}

// attachPVCModelArtifact mounts a model artifact from a PersistentVolumeClaim (PVC) to the specified PodSpec.
// It adds the PVC as a volume and mounts it to the `main` container. The mount path is added to the arguments of the
// `main` container, assuming the model server expects a positional argument indicating the location of the model (which is the case of vLLM)
//
// Parameters:
//   - modelUri: The URI of the model, expected to have a PVC prefix.
//   - podSpec: The PodSpec to which the PVC volume and mount should be attached.
//
// Returns:
//
//	An error if attaching the PVC model artifact fails, otherwise nil.
//
// TODO: For now, this supports only direct mount. Copying from PVC would come later (if it makes sense at all).
func (r *LLMISVCReconciler) attachPVCModelArtifact(modelUri string, podSpec *corev1.PodSpec, containerName string, modelPath string) error {
	pvcName, pvcPath, err := utils.ParsePvcURI(modelUri)
	if err != nil {
		return err
	}

	storageMountParams := utils.StorageMountParams{
		MountPath:  modelPath,
		VolumeName: constants.PvcSourceMountName,
		ReadOnly:   true,
		PVCName:    pvcName,
		SubPath:    pvcPath,
	}

	if err := utils.AddModelMount(storageMountParams, containerName, podSpec); err != nil {
		return err
	}

	return nil
}

// attachS3ModelArtifact configures a PodSpec to use a model stored in an S3-compatible object store.
// Model downloading is delegated to vLLM by passing the S3 URI and other required arguments.
//
// Parameters:
//   - ctx: The context for API calls and logging.
//   - serviceAccount: service account associated with the LLMInferenceService.
//   - llmSvc: The LLMInferenceService resource containing the model specification.
//   - modelUri: The URI of the model in the S3-compatible object store.
//   - podSpec: The PodSpec to which the S3 model should be attached.
//   - storageConfig: The storage initializer configuration.
//   - credentialConfig: The credential configuration used for model downloads.
//
// Returns:
//
//	An error if the configuration fails, otherwise nil.
func (r *LLMISVCReconciler) attachS3ModelArtifact(ctx context.Context, serviceAccount *corev1.ServiceAccount, llmSvc *v1alpha2.LLMInferenceService, modelUri string, curr corev1.PodSpec, podSpec *corev1.PodSpec, storageConfig *kserveTypes.StorageInitializerConfig, credentialConfig *credentials.CredentialConfig, containerName string, modelPath string) error {
	if err := r.attachStorageInitializer(llmSvc, modelUri, curr, podSpec, storageConfig, containerName, modelPath); err != nil {
		return err
	}
	if initContainer := utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName); initContainer != nil {
		// If service account is nil, fetch the default service account
		if serviceAccount == nil {
			serviceAccount = &corev1.ServiceAccount{}
			err := r.Get(ctx, types.NamespacedName{Name: constants.LLMISVCDefaultServiceAccountName, Namespace: llmSvc.Namespace}, serviceAccount)
			if err != nil {
				log.FromContext(ctx).Error(err, "Failed to find default service account", "namespace", llmSvc.Namespace)
				injectCaBundle(llmSvc.Namespace, podSpec, initContainer, storageConfig)
				return nil
			}
		}
		// Check for AWS IAM Role for Service Account or AWS IAM User Credentials
		credentialBuilder := credentials.NewCredentialBuilderFromConfig(r.Client, r.Clientset, *credentialConfig)
		if err := credentialBuilder.CreateSecretVolumeAndEnvFromServiceAccount(
			ctx,
			serviceAccount,
			llmSvc.Annotations,
			initContainer,
			&podSpec.Volumes,
		); err != nil {
			return err
		}
		injectCaBundle(llmSvc.Namespace, podSpec, initContainer, storageConfig)

		if containerName == tokenizerContainerName {
			utils.AddEnvVars(initContainer, []corev1.EnvVar{*tokenizerOnlyDownload.DeepCopy()})
		}
	}

	return nil
}

// attachHubModelArtifact downloads a Hugging Face or ModelScope model using the
// storage initializer and injects credentials from the service account.
func (r *LLMISVCReconciler) attachHubModelArtifact(ctx context.Context, serviceAccount *corev1.ServiceAccount, llmSvc *v1alpha2.LLMInferenceService, modelUri string, curr corev1.PodSpec, podSpec *corev1.PodSpec, storageConfig *kserveTypes.StorageInitializerConfig, credentialConfig *credentials.CredentialConfig, containerName string, modelPath string) error {
	if err := r.attachStorageInitializer(llmSvc, modelUri, curr, podSpec, storageConfig, containerName, modelPath); err != nil {
		return err
	}
	if initContainer := utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName); initContainer != nil {
		isModelScope := strings.HasPrefix(modelUri, constants.MsURIPrefix)
		if serviceAccount == nil {
			accountKey := types.NamespacedName{Name: constants.LLMISVCDefaultServiceAccountName, Namespace: llmSvc.Namespace}
			usePodAccount := isModelScope && podSpec.ServiceAccountName != ""
			if usePodAccount {
				accountKey.Name = podSpec.ServiceAccountName
			}
			serviceAccount = &corev1.ServiceAccount{}
			if err := r.Get(ctx, accountKey, serviceAccount); err != nil {
				if usePodAccount {
					return fmt.Errorf("failed to fetch ModelScope storage service account %s: %w", accountKey, err)
				}
				log.FromContext(ctx).Error(err, "Failed to find default service account", "namespace", llmSvc.Namespace)
				if isModelScope {
					injectCaBundle(llmSvc.Namespace, podSpec, initContainer, storageConfig)
				}
				customizePlatformStorageInitializer(llmSvc.Namespace, utils.GetInitContainerWithName(&curr, constants.StorageInitializerContainerName), podSpec, initContainer, storageConfig)
				return nil
			}
		}
		// Check for service account with secret ref
		credentialBuilder := credentials.NewCredentialBuilderFromConfig(r.Client, r.Clientset, *credentialConfig)
		if err := credentialBuilder.CreateSecretVolumeAndEnvFromServiceAccount(
			ctx,
			serviceAccount,
			llmSvc.Annotations,
			initContainer,
			&podSpec.Volumes,
		); err != nil {
			return err
		}

		currentInitContainer := utils.GetInitContainerWithName(&curr, constants.StorageInitializerContainerName)
		if strings.HasPrefix(modelUri, constants.HfURIPrefix) && addsDefaultHFEnv(currentInitContainer, initContainer) {
			utils.AddDefaultHuggingFaceEnvVars(initContainer)
		}
		if isModelScope {
			injectCaBundle(llmSvc.Namespace, podSpec, initContainer, storageConfig)
		}
		customizePlatformStorageInitializer(llmSvc.Namespace, currentInitContainer, podSpec, initContainer, storageConfig)

		if containerName == tokenizerContainerName {
			utils.AddEnvVars(initContainer, []corev1.EnvVar{*tokenizerOnlyDownload.DeepCopy()})
		}
	}

	return nil
}

// addsDefaultHFEnv reports whether the desired storage-initializer gets the default
// Hugging Face download environment variables. It returns true when there is no live
// init container, when the live container downloads a different set of arguments, or
// when the live container carries one of those variables that the desired container
// does not set itself. A live container that runs the same downloads without any of
// them keeps that environment, so a controller upgrade does not restart its pod. Other
// HF_ variables, such as an HF_TOKEN injected from a service account secret, do not
// count, and neither do default variables the user sets on the storage-initializer.
func addsDefaultHFEnv(current, desired *corev1.Container) bool {
	if current == nil || !slices.Equal(current.Args, desired.Args) {
		return true
	}
	return utils.HasDefaultHuggingFaceEnvVar(current, desired.Env)
}

// attachStorageInitializer configures a PodSpec to use KServe storage-initializer for
// downloading a model from compatible storage.
//
// Parameters:
//   - modelUri: The URI of the model in compatible object store.
//   - podSpec: The PodSpec to which the storage-initializer container should be attached.
//   - storageConfig: The storage initializer configuration.
//
// Returns:
//
//	An error if the configuration fails, otherwise nil.
func (r *LLMISVCReconciler) attachStorageInitializer(llmSvc *v1alpha2.LLMInferenceService, modelUri string, curr corev1.PodSpec, podSpec *corev1.PodSpec, storageConfig *kserveTypes.StorageInitializerConfig, containerName string, modelPath string) error {
	confidential := llmSvc.Spec.Model.Confidential
	userOverride := extractAndStripStorageInitializer(podSpec)

	containerArgs := []string{
		modelUri,
		constants.DefaultModelLocalMountPath,
	}
	storageMountParams := utils.StorageMountParams{
		MountPath:           constants.DefaultModelLocalMountPath,
		VolumeName:          constants.StorageInitializerVolumeName,
		ReadOnly:            false,
		DefaultVolumeSource: storageConfig.ModelVolumeSource,
	}

	copied := *storageConfig

	// Preserve the existing storage-initializer image from the current deployment
	// to avoid unnecessary pod restarts during operator upgrades when the model
	// hasn't changed.
	for _, initContainer := range curr.InitContainers {
		if initContainer.Name == constants.StorageInitializerContainerName {
			copied.Image = initContainer.Image
		}
	}

	initContainer := utils.CreateInitContainerWithConfig(&copied, containerArgs)

	// Inject confidential env vars before appending to the pod spec
	if confidential != nil && confidential.Enabled {
		resourceId := ""
		if confidential.ResourceId != nil {
			resourceId = *confidential.ResourceId
		}
		utils.ApplyConfidentialContainerConfig(initContainer, resourceId)
	}

	if userOverride != nil {
		if len(userOverride.Args) > 0 || len(userOverride.Command) > 0 {
			r.Eventf(llmSvc, corev1.EventTypeWarning, "StorageInitializerOverride",
				"User-specified Args/Command on storage-initializer were overridden by controller")
		}
		merged, err := utils.MergeContainerWithPatch(*initContainer, *userOverride)
		if err != nil {
			return fmt.Errorf("failed to merge user storage-initializer customizations: %w", err)
		}
		merged.Name = initContainer.Name
		merged.Args = initContainer.Args
		merged.Command = initContainer.Command
		initContainer = &merged
	}

	podSpec.InitContainers = append(podSpec.InitContainers, *initContainer)

	if err := utils.AddModelMount(storageMountParams, initContainer.Name, podSpec); err != nil {
		return err
	}

	storageMountParams.ReadOnly = true
	storageMountParams.MountPath = modelPath
	if err := utils.AddModelMount(storageMountParams, containerName, podSpec); err != nil {
		return err
	}

	return nil
}

// attachMultiStorageDownloads adds one storage-initializer init container with multiple
// src_uri dest_path pairs (see storage-initializer entrypoint) and mounts the shared
// emptyDir at the common parent of all destination paths.
func (r *LLMISVCReconciler) attachMultiStorageDownloads(
	ctx context.Context,
	serviceAccount *corev1.ServiceAccount,
	llmSvc *v1alpha2.LLMInferenceService,
	curr corev1.PodSpec,
	podSpec *corev1.PodSpec,
	storageConfig *kserveTypes.StorageInitializerConfig,
	credentialConfig *credentials.CredentialConfig,
	containerName string,
	pairs []storageDownloadPair,
) error {
	if len(pairs) == 0 {
		return nil
	}
	userOverride := extractAndStripStorageInitializer(podSpec)

	paths := make([]string, len(pairs))
	for i, p := range pairs {
		paths[i] = p.path
	}
	parent := utils.FindCommonParentPath(paths)
	if parent == "" {
		parent = "/"
	}

	args := make([]string, 0, len(pairs)*2)
	for _, p := range pairs {
		args = append(args, p.uri, p.path)
	}

	copied := *storageConfig
	for _, ic := range curr.InitContainers {
		if ic.Name == constants.StorageInitializerContainerName {
			copied.Image = ic.Image
			break
		}
	}

	initC := utils.CreateInitContainerWithConfig(&copied, args)

	if userOverride != nil {
		merged, err := utils.MergeContainerWithPatch(*initC, *userOverride)
		if err != nil {
			return fmt.Errorf("failed to merge user storage-initializer customizations: %w", err)
		}
		merged.Name = initC.Name
		merged.Args = initC.Args
		merged.Command = initC.Command
		initC = &merged
	}

	podSpec.InitContainers = append(podSpec.InitContainers, *initC)
	iname := initC.Name

	if err := utils.AddModelMount(utils.StorageMountParams{
		MountPath:           parent,
		VolumeName:          constants.StorageInitializerVolumeName,
		ReadOnly:            false,
		DefaultVolumeSource: storageConfig.ModelVolumeSource,
	}, iname, podSpec); err != nil {
		return err
	}
	if err := utils.AddModelMount(utils.StorageMountParams{
		MountPath:           parent,
		VolumeName:          constants.StorageInitializerVolumeName,
		ReadOnly:            true,
		DefaultVolumeSource: storageConfig.ModelVolumeSource,
	}, containerName, podSpec); err != nil {
		return err
	}

	initPtr := utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName)
	if initPtr == nil {
		return errors.New("storage-initializer init container not found after attachMultiStorageDownloads")
	}

	if serviceAccount == nil {
		serviceAccount = &corev1.ServiceAccount{}
		err := r.Get(ctx, types.NamespacedName{Name: constants.LLMISVCDefaultServiceAccountName, Namespace: llmSvc.Namespace}, serviceAccount)
		if err != nil {
			log.FromContext(ctx).Error(err, "Failed to find default service account", "namespace", llmSvc.Namespace)
			injectCaBundle(llmSvc.Namespace, podSpec, initPtr, storageConfig)
			customizePlatformStorageInitializer(llmSvc.Namespace, utils.GetInitContainerWithName(&curr, constants.StorageInitializerContainerName), podSpec, initPtr, storageConfig)
			return nil
		}
	}

	credentialBuilder := credentials.NewCredentialBuilderFromConfig(r.Client, r.Clientset, *credentialConfig)
	if err := credentialBuilder.CreateSecretVolumeAndEnvFromServiceAccount(
		ctx,
		serviceAccount,
		llmSvc.Annotations,
		initPtr,
		&podSpec.Volumes,
	); err != nil {
		return err
	}

	needHF := slices.ContainsFunc(pairs, func(p storageDownloadPair) bool {
		return strings.HasPrefix(p.uri, constants.HfURIPrefix)
	})
	currentInit := utils.GetInitContainerWithName(&curr, constants.StorageInitializerContainerName)
	if needHF && addsDefaultHFEnv(currentInit, initPtr) {
		utils.AddDefaultHuggingFaceEnvVars(initPtr)
	}

	if containerName == tokenizerContainerName {
		utils.AddEnvVars(initPtr, []corev1.EnvVar{*tokenizerOnlyDownload.DeepCopy()})
	}

	injectCaBundle(llmSvc.Namespace, podSpec, initPtr, storageConfig)
	customizePlatformStorageInitializer(llmSvc.Namespace, currentInit, podSpec, initPtr, storageConfig)
	return nil
}

// caBundleConfig holds the configuration for CA bundle injection
type caBundleConfig struct {
	configMapName   string
	volumeMountPath string
	envVarExists    bool
	mountPathExists bool
}

// extractCaBundleConfig extracts and processes CA bundle configuration from environment variables in a single pass
func extractCaBundleConfig(initContainer *corev1.Container, storageConfig *kserveTypes.StorageInitializerConfig, namespace string) *caBundleConfig {
	config := &caBundleConfig{
		configMapName:   storageConfig.CaBundleConfigMapName,
		volumeMountPath: storageConfig.CaBundleVolumeMountPath,
	}

	// Set defaults
	if namespace != constants.KServeNamespace {
		config.configMapName = constants.DefaultGlobalCaBundleConfigMapName
	}
	if config.volumeMountPath == "" {
		config.volumeMountPath = constants.DefaultCaBundleVolumeMountPath
	}

	// Single pass through environment variables to extract values and check existence
	for _, envVar := range initContainer.Env {
		switch envVar.Name {
		case s3.AWSCABundleConfigMap:
			config.configMapName = envVar.Value
		case s3.AWSCABundle:
			config.volumeMountPath = filepath.Dir(envVar.Value)
		case constants.CaBundleConfigMapNameEnvVarKey:
			config.envVarExists = true
		case constants.CaBundleVolumeMountPathEnvVarKey:
			config.mountPathExists = true
		}
	}
	if mountPath, _ := utils.GetEnvVarValue(initContainer.Env, constants.CaBundleVolumeMountPathEnvVarKey); mountPath != "" {
		config.volumeMountPath = mountPath
	}

	return config
}

func injectCaBundle(namespace string, podSpec *corev1.PodSpec, initContainer *corev1.Container, storageConfig *kserveTypes.StorageInitializerConfig) bool { //nolint:unparam
	// Inject CA bundle configMap if caBundleConfigMapName or constants.DefaultGlobalCaBundleConfigMapName annotation is set
	if !needCaBundleMount(storageConfig.CaBundleConfigMapName, initContainer) {
		return false
	}

	config := extractCaBundleConfig(initContainer, storageConfig, namespace)
	volumeName := CaBundleVolumeName

	// A template can already mount its CA at the desired path or mount the
	// CA volume at a custom path. Reuse the mount the initializer will read.
	mounts := initContainer.VolumeMounts
	mountIndex := slices.IndexFunc(mounts, func(m corev1.VolumeMount) bool { return m.MountPath == config.volumeMountPath })
	if mountIndex < 0 {
		mountIndex = slices.IndexFunc(mounts, func(m corev1.VolumeMount) bool { return m.Name == CaBundleVolumeName })
	}
	if mountIndex >= 0 {
		volumeName = mounts[mountIndex].Name
		config.volumeMountPath = mounts[mountIndex].MountPath
	}

	if i := slices.IndexFunc(podSpec.Volumes, func(v corev1.Volume) bool { return v.Name == volumeName }); i >= 0 {
		if cm := podSpec.Volumes[i].ConfigMap; cm != nil {
			config.configMapName = cm.Name
		}
	} else {
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
			Name: volumeName,
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: config.configMapName},
				},
			},
		})
	}
	if mountIndex < 0 {
		utils.AddVolumeMountIfNotPresent(initContainer, volumeName, config.volumeMountPath, true)
	}

	// Add CA bundle env vars only if they don't already exist (could be customized by user)
	if !config.envVarExists {
		initContainer.Env = append(initContainer.Env, corev1.EnvVar{
			Name:  constants.CaBundleConfigMapNameEnvVarKey,
			Value: config.configMapName,
		})
	}

	if !config.mountPathExists {
		initContainer.Env = append(initContainer.Env, corev1.EnvVar{
			Name:  constants.CaBundleVolumeMountPathEnvVarKey,
			Value: config.volumeMountPath,
		})
	}

	return true
}

func needCaBundleMount(caBundleConfigMapName string, initContainer *corev1.Container) bool {
	result := caBundleConfigMapName != ""

	for _, envVar := range initContainer.Env {
		if envVar.Name == s3.AWSCABundleConfigMap {
			result = true
			break
		}
	}
	return result
}
