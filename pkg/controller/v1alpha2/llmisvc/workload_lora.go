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
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/localmodelcache"
	"github.com/kserve/kserve/pkg/utils"
	kservevalidation "github.com/kserve/kserve/pkg/validation"
)

const (
	// loraAdaptersMountRoot must not be under constants.DefaultModelLocalMountPath: the base model
	// is mounted there read-only, and nested volume mounts require mkdir on the parent (fails on RO).
	loraAdaptersMountRoot = "/mnt/lora"
	// loraAdapterDocsURL is linked in user-facing error messages for better UX.
	loraAdapterDocsURL = "https://github.com/kserve/kserve/blob/master/docs/samples/llmisvc/lora-adapters/README.md"
)

// loRAMountPathCollisionError is returned by loraMountSegments when two adapters cannot be
// given distinct directories under the LoRA mount root. Adapter names come from the service
// spec and from any merged config, so it is the user's to resolve from either side.
type loRAMountPathCollisionError struct {
	// Adapters names the colliding adapters: empty when two or more are unnamed, one entry
	// when two share that exact name, two when distinct names reduce to the same segment.
	Adapters []string
	// MountPath is the directory they contend for, set only when the names differ.
	MountPath string
}

func (e *loRAMountPathCollisionError) Error() string {
	switch len(e.Adapters) {
	case 0:
		return fmt.Sprintf("two or more LoRA adapters have no name (see %s)", loraAdapterDocsURL)
	case 1:
		return fmt.Sprintf("duplicate LoRA adapter name %q (see %s)", e.Adapters[0], loraAdapterDocsURL)
	default:
		return fmt.Sprintf("LoRA adapters %q and %q both resolve to mount path %q; rename one of them (see %s)",
			e.Adapters[0], e.Adapters[1], e.MountPath, loraAdapterDocsURL)
	}
}

// loraPathInvalidCharsRe matches characters that are invalid in filesystem paths.
// Replaces anything that is not alphanumeric, dash, underscore, or dot.
var loraPathInvalidCharsRe = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

// resolvedLoRAAdapter is one adapter after URI validation. HF/S3 downloads are
// handled in attachModelArtifacts; OCI adapters are mounted as ImageVolumes.
type resolvedLoRAAdapter struct {
	name      string
	mountPath string
	uri       string
	scheme    string
}

// loraModuleJSON is the JSON format for vLLM's --lora-modules flag.
type loraModuleJSON struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// enumerateLoRAAdapters validates spec.model.lora.adapters and returns mount paths and schemes.
// Returns adapters sorted by name for stable pod spec generation.
func enumerateLoRAAdapters(spec v1alpha2.LLMInferenceServiceSpec) ([]resolvedLoRAAdapter, error) {
	if spec.Model.LoRA == nil || len(spec.Model.LoRA.Adapters) == 0 {
		return nil, nil
	}

	storageInitializerDisabled := spec.StorageInitializer != nil &&
		spec.StorageInitializer.Enabled != nil &&
		!*spec.StorageInitializer.Enabled

	// Sort by name for stable ordering: ensures the same spec always produces the same
	// pod spec regardless of the order adapters appear in spec.model.lora.adapters.
	adapters := slices.SortedFunc(slices.Values(spec.Model.LoRA.Adapters), func(a, b v1alpha2.LLMModelSpec) int {
		return strings.Compare(ptr.Deref(a.Name, ""), ptr.Deref(b.Name, ""))
	})
	out := make([]resolvedLoRAAdapter, 0, len(adapters))

	for _, adapter := range adapters {
		adapterName := ptr.Deref(adapter.Name, "")

		uri := adapter.URI.String()
		schema, _, sepFound := strings.Cut(uri, "://")
		if !sepFound {
			return nil, fmt.Errorf("LoRA adapter %q: invalid URI %q", adapterName, uri)
		}
		scheme := schema + "://"

		switch scheme {
		case constants.HfURIPrefix, constants.S3URIPrefix:
			if storageInitializerDisabled {
				return nil, fmt.Errorf("LoRA adapter %q: hf:// and s3:// require the storage initializer - set storageInitializer.enabled to true (see %s)", adapterName, loraAdapterDocsURL)
			}
		case constants.PvcURIPrefix:
			if storageInitializerDisabled {
				return nil, fmt.Errorf("LoRA adapter %q: pvc:// requires a mounted volume - do not set storageInitializer.enabled to false (see %s)", adapterName, loraAdapterDocsURL)
			}
		case constants.OciURIPrefix, constants.OciNativeURIPrefix:
			if err := kservevalidation.ValidateOCIAdapterURI(uri); err != nil {
				return nil, fmt.Errorf("LoRA adapter %q: %w (see %s)", adapterName, err, loraAdapterDocsURL)
			}
			_, uri, _ = utils.ParseOciScheme(uri)
			scheme = constants.OciURIPrefix
		default:
			return nil, fmt.Errorf("LoRA adapter %q: unsupported URI scheme %q; supported schemes are hf://, s3://, pvc://, oci://, oci+native:// (see %s)", adapterName, scheme, loraAdapterDocsURL)
		}

		out = append(out, resolvedLoRAAdapter{
			name:   adapterName,
			uri:    uri,
			scheme: scheme,
		})
	}

	// After the per-adapter checks: a spec carrying both an unsupported scheme and a
	// collision should report the scheme, which is the more specific problem.
	segments, err := loraMountSegments(adapters)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].mountPath = filepath.Join(loraAdaptersMountRoot, segments[i])
	}
	return out, nil
}

// rewriteLoRAAdaptersFromLocalModelCache rewrites cached adapter URIs to pvc:// paths
// using the slim localmodel-lora annotation (cache + optional namespace). Source URI and PVC
// name are resolved at reconcile time via Get on the referenced cache. The second
// return value is non-empty when an adapter is served from a not-Ready shared-PVC
// cache whose import record attests the current claim (degraded serving). curr is
// the role's currently-deployed PodSpec; only a role whose pods already mount an
// adapter's claim keeps serving it through a degraded cache (see
// resolveLoRACachePVC), a newly-bound role waits for the import to complete.
// With the CacheRequired policy, an hf:// or s3:// adapter that has no matching
// cache entry fails closed with errLocalModelCacheNotReady naming the adapter:
// the workload waits for the adapter's cache (created and bound later) instead
// of the storage initializer downloading it from its original source URI.
func rewriteLoRAAdaptersFromLocalModelCache(
	ctx context.Context,
	c client.Client,
	llmSvc *v1alpha2.LLMInferenceService,
	adapters []resolvedLoRAAdapter,
	cacheRequired bool,
	curr corev1.PodSpec,
) ([]resolvedLoRAAdapter, string, error) {
	if len(adapters) == 0 {
		return adapters, "", nil
	}
	raw := llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey]
	entries, err := localmodelcache.ParseLoRACacheAnnotation(raw)
	if err != nil {
		return nil, "", err
	}
	if len(entries) == 0 && !cacheRequired {
		return adapters, "", nil
	}

	nodeGroup, nodeGroupExists := llmSvc.Annotations[constants.NodeGroupAnnotationKey]

	degradedMsg := ""
	out := make([]resolvedLoRAAdapter, len(adapters))
	copy(out, adapters)
	for i := range out {
		// A stale binding can survive a change of adapter source or preset.
		if out[i].scheme == constants.OciURIPrefix {
			continue
		}
		entry, ok := entries[out[i].name]
		if !ok || entry.Cache == "" {
			// With the CacheRequired policy an hf:// or s3:// adapter without a
			// matching cache holds the workload instead of falling back to
			// downloading the adapter from its original source URI (the
			// base-model path above mirrors this in workload_storage.go).
			// pvc:// adapters mount their own claim and never need a cache.
			if cacheRequired && (out[i].scheme == constants.HfURIPrefix || out[i].scheme == constants.S3URIPrefix) {
				return nil, "", fmt.Errorf("%w: LoRA adapter %q (%s) of LLMInferenceService %s/%s requires a local model cache but is not bound to one; waiting for a matching cache",
					errLocalModelCacheNotReady, out[i].name, out[i].uri, llmSvc.Namespace, llmSvc.Name)
			}
			continue
		}
		var sourceURI, pvcName, adapterDegraded string
		var err error
		sourceURI, pvcName, adapterDegraded, err = resolveLoRACachePVC(ctx, c, entry, nodeGroup, nodeGroupExists, cacheRequired, curr)
		if err != nil {
			if errors.Is(err, errLocalModelCacheStaleBinding) {
				// The adapter's cache no longer exists: under the default
				// FallbackToSource policy keep the adapter's source URI (the
				// storage initializer downloads it) instead of failing the
				// reconcile; a CacheRequired workload keeps waiting above
				// through errLocalModelCacheNotReady.
				continue
			}
			return nil, "", fmt.Errorf("LoRA adapter %q: %w", out[i].name, err)
		}
		if adapterDegraded != "" {
			degradedMsg = fmt.Sprintf("LoRA adapter %q: %s", out[i].name, adapterDegraded)
		}
		out[i].uri = localmodelcache.BuildCachedPVCURI(sourceURI, pvcName, out[i].uri)
		out[i].scheme = constants.PvcURIPrefix
	}
	return out, degradedMsg, nil
}

// resolveLoRACachePVC Gets the referenced LocalModelCache / LocalModelNamespaceCache and
// derives source URI + serving PVC name for the LLMInferenceService node group.
// Like resolveBaseModelCachePVC, it only gates under the local-model-cache-policy:
// CacheRequired policy, keyed on the cache's import record for the current claim:
// a role whose currently-deployed PodSpec already mounts the claim the record
// attests keeps mounting the adapter (non-empty degradedMsg), while a binding
// whose claim carries no attested copy - or a role that has never mounted it -
// waits for the import to complete. Defaulting binds adapters to not-Ready
// caches as a wait intent, and an import still in progress may not have written
// a complete copy of the adapter onto the claim yet.
func resolveLoRACachePVC(
	ctx context.Context,
	c client.Client,
	entry localmodelcache.CacheEntry,
	nodeGroup string,
	nodeGroupExists bool,
	cacheRequired bool,
	curr corev1.PodSpec,
) (sourceURI, pvcName, degradedMsg string, err error) {
	if entry.Namespace != "" {
		nsCache := &v1alpha1.LocalModelNamespaceCache{}
		if err := c.Get(ctx, types.NamespacedName{Name: entry.Cache, Namespace: entry.Namespace}, nsCache); err != nil {
			if apierrors.IsNotFound(err) {
				return "", "", "", staleLocalModelBinding(cacheRequired, fmt.Sprintf("LocalModelNamespaceCache %s/%s", entry.Namespace, entry.Cache))
			}
			return "", "", "", fmt.Errorf("get LocalModelNamespaceCache %s/%s: %w", entry.Namespace, entry.Cache, err)
		}
		// Shared-PVC mode: the serving PVC is the referenced claim, gated on the
		// import record for CacheRequired workloads.
		if nsCache.Spec.SharedPVCMode() {
			alreadyBound := podSpecMountsClaim(curr, *nsCache.Spec.PVCRef)
			binding, err := resolveSharedPVCCacheBinding(ctx, c, nsCache, cacheRequired, alreadyBound,
				"waiting for the cache instead of mounting an incomplete LoRA adapter")
			if err != nil {
				return "", "", "", err
			}
			return binding.sourceURI, binding.pvcName, binding.degradedMsg, nil
		}
		pvc, ok := localmodelcache.PVCNameForNodeGroup(nsCache.Spec.NodeGroups, nodeGroup, nodeGroupExists, nsCache.Name)
		if !ok {
			return "", "", "", fmt.Errorf("LocalModelNamespaceCache %s/%s has no matching node group for annotation %q=%q",
				entry.Namespace, entry.Cache, constants.NodeGroupAnnotationKey, nodeGroup)
		}
		return nsCache.Spec.SourceModelUri, pvc, "", nil
	}

	cache := &v1alpha1.LocalModelCache{}
	if err := c.Get(ctx, types.NamespacedName{Name: entry.Cache}, cache); err != nil {
		if apierrors.IsNotFound(err) {
			return "", "", "", staleLocalModelBinding(cacheRequired, "LocalModelCache "+entry.Cache)
		}
		return "", "", "", fmt.Errorf("get LocalModelCache %s: %w", entry.Cache, err)
	}
	pvc, ok := localmodelcache.PVCNameForNodeGroup(cache.Spec.NodeGroups, nodeGroup, nodeGroupExists, cache.Name)
	if !ok {
		return "", "", "", fmt.Errorf("LocalModelCache %s has no matching node group for annotation %q=%q",
			entry.Cache, constants.NodeGroupAnnotationKey, nodeGroup)
	}
	return cache.Spec.SourceModelUri, pvc, "", nil
}

// loraMountSegments returns the mount path segment for each adapter, positionally.
// sanitizeLoRAPathSegment can map distinct names to the same segment ("sql/v2" and
// "sql-v2" both become "sql-v2"), which would mount two adapters on one path. Every
// name in such a collision group takes a short hash of the raw name as a suffix;
// a name without a collision keeps its segment byte-for-byte, so adapters that
// mount cleanly today stay on the paths their running pods already use.
//
// The whole group is suffixed, rather than letting the first adapter keep the bare
// segment, so that the result does not depend on list order: reordering
// spec.model.lora.adapters is a semantic no-op and must not move mounts. Returns an
// error when suffixing still cannot separate two adapters (duplicate or missing names).
func loraMountSegments(adapters []v1alpha2.LLMModelSpec) ([]string, error) {
	names := make([]string, len(adapters))
	segments := make([]string, len(adapters))
	occurrences := make(map[string]int, len(adapters))
	for i := range adapters {
		names[i] = ptr.Deref(adapters[i].Name, "")
		segments[i] = sanitizeLoRAPathSegment(names[i])
		occurrences[segments[i]]++
	}

	claimedBy := make(map[string]string, len(adapters))
	for i := range adapters {
		if occurrences[segments[i]] > 1 {
			segments[i] += "-" + utils.ShortHash(names[i])
		}
		// A literal adapter name can equal another adapter's suffixed form, which the
		// occurrence count cannot see. Refuse rather than mount both on one path.
		prev, taken := claimedBy[segments[i]]
		if !taken {
			claimedBy[segments[i]] = names[i]
			continue
		}
		// Reached with input that admission did not screen. ValidateLoRAAdapters runs on the
		// unmerged LLMInferenceService spec, so adapters contributed by an
		// LLMInferenceServiceConfig depend on the config validator catching them, and a
		// validating webhook covers neither objects already stored nor writes admitted
		// while it was unavailable. Name the problem rather than mounting two adapters
		// on one path.
		// No index is reported: adapters are sorted by now, so i does not locate anything
		// in spec.model.lora.adapters.
		switch {
		case names[i] == "":
			return nil, &loRAMountPathCollisionError{}
		case prev == names[i]:
			return nil, &loRAMountPathCollisionError{Adapters: []string{names[i]}}
		default:
			return nil, &loRAMountPathCollisionError{
				Adapters:  []string{prev, names[i]},
				MountPath: filepath.Join(loraAdaptersMountRoot, segments[i]),
			}
		}
	}
	return segments, nil
}

// loraPVCVolumeNames returns the pod Volume name for each adapter, positionally; entries for
// adapters that are not pvc:// are empty.
//
// One volume per claim, not per adapter. kubelet's actual-state-of-world keys a non-attachable
// PVC volume by PV name while desired-state holds every pod volume name, so several volumes on
// one claim leave WaitForAttachAndMount comparing one mounted entry against N desired ones: on
// Kubernetes 1.34 and earlier the pod never leaves Init, with no FailedMount event and no
// self-recovery. The name comes from the first rule that applies:
//
//  1. the pod spec already has a Volume for that claim - in practice the base model's
//     constants.PvcSourceMountName, since attachLoRAAdapters runs after
//     attachPVCModelArtifact - so mount into it rather than declaring a second one.
//  2. two or more adapters share the claim: name it after the claim.
//  3. otherwise name it after the adapter, which is what the controller has always done.
//     Volume names are part of the pod template, so renaming this case would restart every
//     running pod whose claim backs a single adapter.
//
// No rule reads adapter order, so reordering spec.model.lora.adapters never renames anything. The
// shared name is derived from the claim alone, so it is stable for as long as the claim stays
// shared; a claim moving between one mounted adapter and several does switch naming rule, which
// is a pod template change, but such an edit already rewrites --lora-modules and rolls the
// workload regardless. Names are resolved against the pod spec as it is on entry, not as the
// attach loop grows it, so the result does not depend on how far the loop has got.
func loraPVCVolumeNames(podSpec *corev1.PodSpec, containerName string, adapters []resolvedLoRAAdapter) ([]string, error) {
	// Claim per adapter, positionally, empty for adapters that are not pvc://, and a count of
	// the adapters the controller will actually mount on each claim.
	claims := make([]string, len(adapters))
	perClaim := make(map[string]int, len(adapters))
	for i, adapter := range adapters {
		if adapter.scheme != constants.PvcURIPrefix {
			continue
		}
		claim, _, err := utils.ParsePvcURI(adapter.uri)
		if err != nil {
			return nil, fmt.Errorf("LoRA adapter %q: %w", adapter.name, err)
		}
		// ParsePvcURI accepts "pvc:///path", which yields no claim at all. An empty claim is
		// also how claims marks an adapter that is not pvc://, so letting it through would
		// leave the adapter with no volume name and the Deployment with an unnamed volume -
		// rejected by the API server, with nothing in the message pointing back to the adapter.
		if claim == "" {
			return nil, fmt.Errorf("LoRA adapter %q: invalid URI %q: missing PVC claim name, want pvc://<claim>[/path]",
				adapter.name, adapter.uri)
		}
		claims[i] = claim
		// An adapter the workload already mounts itself never gets a controller volume, so it
		// does not make its claim shared. Counting it could rename the volume of the adapter
		// that is mounted, and a rename is a pod template change that rolls a running workload.
		if loRAMountOverride(podSpec, containerName, adapter.mountPath) != nil {
			continue
		}
		perClaim[claim]++
	}

	// Volume already carrying each claim, if any. First one wins: a pod spec may hold several
	// volumes on one claim, and picking a later one would make the name depend on volume order.
	attached := make(map[string]string, len(podSpec.Volumes))
	for _, v := range podSpec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		if _, taken := attached[v.PersistentVolumeClaim.ClaimName]; !taken {
			attached[v.PersistentVolumeClaim.ClaimName] = v.Name
		}
	}

	names := make([]string, len(adapters))
	for i, adapter := range adapters {
		switch claim := claims[i]; {
		case claim == "":
			continue
		case attached[claim] != "":
			names[i] = attached[claim]
		case perClaim[claim] > 1:
			names[i] = utils.SafeObjectName(kmeta.ChildName("lora-claim-", claim))
		default:
			names[i] = utils.SafeObjectName(kmeta.ChildName("lora-pvc-", adapter.name))
		}
	}
	return names, nil
}

// loRAMountOverride returns the workload's own mount at an adapter's mount path, if there is one.
//
// The adapter's mount path is the override boundary. A workload that mounts its own storage there
// owns that adapter's content and the controller leaves it alone. A mount carrying the adapter's
// volume name at some other path is not an override: the controller still names the adapter's own
// path in --lora-modules, so leaving that path unmounted would point vLLM at content that is not
// there.
//
// Only the merged service template can be the source of such a mount. The desired pod spec is
// rebuilt from spec.template on every reconcile and the live workload is never read back into it,
// so the controller cannot mistake its own output for an override, and the result does not drift
// between reconciles.
func loRAMountOverride(podSpec *corev1.PodSpec, containerName, mountPath string) *corev1.VolumeMount {
	for i := range podSpec.Containers {
		if podSpec.Containers[i].Name != containerName {
			continue
		}
		for j := range podSpec.Containers[i].VolumeMounts {
			if podSpec.Containers[i].VolumeMounts[j].MountPath == mountPath {
				return &podSpec.Containers[i].VolumeMounts[j]
			}
		}
	}
	return nil
}

func hasOCIAdapter(adapters []resolvedLoRAAdapter) bool {
	return slices.ContainsFunc(adapters, func(a resolvedLoRAAdapter) bool {
		return a.scheme == constants.OciURIPrefix
	})
}

// A preset must not replace a digest-pinned adapter by claiming its volume name or path.
func attachLoRAOCIAdapter(pod *corev1.PodSpec, containerName string, a resolvedLoRAAdapter) error {
	container := utils.GetContainerWithName(pod, containerName)
	if container == nil {
		return fmt.Errorf("no container found with name %s", containerName)
	}
	name := utils.GetVolumeNameFromPath(a.mountPath)
	source := corev1.VolumeSource{Image: &corev1.ImageVolumeSource{
		Reference:  strings.TrimPrefix(a.uri, constants.OciURIPrefix),
		PullPolicy: corev1.PullIfNotPresent,
	}}
	mount := corev1.VolumeMount{Name: name, MountPath: a.mountPath, SubPath: "models", ReadOnly: true}
	for _, v := range pod.Volumes {
		if v.Name == name && !equality.Semantic.DeepEqual(v.VolumeSource, source) {
			return fmt.Errorf("volume %q conflicts with the requested OCI image", name)
		}
	}
	for _, m := range container.VolumeMounts {
		if (m.Name == name || m.MountPath == a.mountPath) && !equality.Semantic.DeepEqual(m, mount) {
			return fmt.Errorf("volume mount %q at %q conflicts with OCI mount %q at %q", m.Name, m.MountPath, name, a.mountPath)
		}
	}
	return utils.ConfigureOciNativeToContainer(a.uri, pod, containerName, a.mountPath, nil)
}

// collectLoRADownloadPairs filters pre-resolved adapters to hf:// and s3:// uri/path pairs
// for a single storage-initializer run.
func collectLoRADownloadPairs(adapters []resolvedLoRAAdapter) []storageDownloadPair {
	var pairs []storageDownloadPair
	for _, a := range adapters {
		if a.scheme == constants.HfURIPrefix || a.scheme == constants.S3URIPrefix {
			pairs = append(pairs, storageDownloadPair{uri: a.uri, path: a.mountPath})
		}
	}
	return pairs
}

// attachLoRAAdapters reconciles spec.model.lora.adapters into vLLM CLI flags appended to the main
// container's Args. hf:// and s3:// adapters are downloaded in attachModelArtifacts via one
// storage-initializer; pvc:// and OCI adapters are mounted here.
func (r *LLMISVCReconciler) attachLoRAAdapters(
	ctx context.Context,
	llmSvc *v1alpha2.LLMInferenceService,
	podSpec *corev1.PodSpec,
	adapters []resolvedLoRAAdapter,
) error {
	const containerName = "main"

	if len(adapters) == 0 {
		return nil
	}

	volNames, err := loraPVCVolumeNames(podSpec, containerName, adapters)
	if err != nil {
		return err
	}

	var loraModules []string
	for i, a := range adapters {
		switch a.scheme {
		case constants.OciURIPrefix:
			if err := attachLoRAOCIAdapter(podSpec, containerName, a); err != nil {
				return fmt.Errorf("LoRA adapter %q: %w", a.name, err)
			}
		case constants.PvcURIPrefix:
			// A workload-provided mount is trusted rather than rejected: the point of the
			// boundary is to let a workload supply the adapter itself, and refusing here would
			// break the configurations that already do. What it serves is no longer described
			// by the adapter URI, so record that rather than leaving it to be inferred from the
			// pod spec. Kubernetes rejects a mount naming a volume the pod does not declare, so
			// the workload cannot leave the path dangling.
			if override := loRAMountOverride(podSpec, containerName, a.mountPath); override != nil {
				log.FromContext(ctx).Info("Retaining workload-provided mount for LoRA adapter path; the adapter URI does not describe what is served there",
					"llmService", llmSvc.Name, "namespace", llmSvc.Namespace,
					"adapter", a.name, "mountPath", a.mountPath, "volume", override.Name, "uri", a.uri)
			} else if err := attachLoraPVCAdapter(a.uri, podSpec, containerName, a.mountPath, volNames[i]); err != nil {
				return fmt.Errorf("LoRA adapter %q: %w", a.name, err)
			}
		case constants.HfURIPrefix, constants.S3URIPrefix:
			// Downloaded alongside the base model in attachModelArtifacts.
		default:
			return fmt.Errorf("LoRA adapter %q: internal error, unhandled scheme %q", a.name, a.scheme)
		}
		for _, mod := range []loraModuleJSON{
			{Name: a.name, Path: a.mountPath},
			{Name: fullyQualifiedModelName(llmSvc.Namespace, a.name), Path: a.mountPath},
		} {
			m, err := json.Marshal(mod)
			if err != nil {
				return fmt.Errorf("LoRA adapter %q: failed to marshal module JSON: %w", a.name, err)
			}
			loraModules = append(loraModules, string(m))
		}
	}

	mainIdx := -1
	for i := range podSpec.Containers {
		if podSpec.Containers[i].Name == containerName {
			mainIdx = i
			break
		}
	}
	if mainIdx < 0 {
		return fmt.Errorf("no container %q in pod spec for LoRA injection", containerName)
	}
	main := &podSpec.Containers[mainIdx]

	if hasValueFromLoRAConfig(main) {
		log.FromContext(ctx).Info("VLLM_ADDITIONAL_ARGS is set via valueFrom; cannot inspect value at reconcile time - "+
			"injecting --lora-modules as usual; if the referenced value already contains --lora-modules, duplicate flags may result",
			"llmService", llmSvc.Name, "namespace", llmSvc.Namespace)
	}

	if userSuppliedLoRAConfig(main) {
		log.FromContext(ctx).Info("Skipping controller LoRA injection: workload already sets --lora-modules",
			"llmService", llmSvc.Name, "namespace", llmSvc.Namespace)
		return nil
	}

	// vLLM sets its own defaults for these LoRA tuning parameters (rank=16, loras=1,
	// cpu-loras=max_loras). We only inject them when the user explicitly sets the
	// corresponding fields in the spec, letting vLLM apply its own defaults otherwise.
	// See: https://github.com/vllm-project/vllm/blob/main/vllm/config/lora.py
	loraSpec := llmSvc.Spec.Model.LoRA

	var maxRank, maxAdapters, maxCpuAdapters *int32
	if loraSpec != nil {
		maxRank = loraSpec.MaxRank
		maxAdapters = loraSpec.MaxAdapters
		maxCpuAdapters = loraSpec.MaxCpuAdapters
	}

	addLoRAVLLMArgs(main, loraModules, maxRank, maxAdapters, maxCpuAdapters)

	return nil
}

func userSuppliedLoRAConfig(c *corev1.Container) bool {
	for _, e := range c.Env {
		if e.Name == "VLLM_ADDITIONAL_ARGS" && strings.Contains(e.Value, "--lora-modules") {
			return true
		}
	}
	joined := strings.Join(c.Command, " ") + " " + strings.Join(c.Args, " ")
	return strings.Contains(joined, "--lora-modules")
}

// hasValueFromLoRAConfig reports whether VLLM_ADDITIONAL_ARGS is set via valueFrom
// (ConfigMap/Secret reference), meaning the controller cannot inspect the value at reconcile time.
func hasValueFromLoRAConfig(c *corev1.Container) bool {
	for _, e := range c.Env {
		if e.Name == "VLLM_ADDITIONAL_ARGS" && e.ValueFrom != nil {
			return true
		}
	}
	return false
}

// argsConfigVersionEnvVar is set to "1" by a preset that passes container args to the
// engine as written. A preset without it re-splits args in its shell entrypoint, and a
// pinned preset keeps doing so after a controller upgrade.
const argsConfigVersionEnvVar = "KSERVE_ARGS_CONFIG_VERSION"

// passesArgsAsWritten reports whether the container's preset hands container args to
// the engine without re-splitting them in the shell.
func passesArgsAsWritten(container *corev1.Container) bool {
	version, _ := utils.GetEnvVarValue(container.Env, argsConfigVersionEnvVar)
	return version == "1"
}

// addLoRAVLLMArgs appends vLLM LoRA flags to main.Args so the LLMInferenceServiceConfig
// entrypoint can pass them to `vllm serve` after the trailing `--` argv separator.
// Each loraModules entry is a JSON object (e.g. {"name":"...","path":"..."}). A preset
// that re-splits args in the shell (eval "... $@") needs each entry single-quoted, or bash
// strips its quotes and expands its braces; one that passes args as written gets it bare.
// loraMaxRank, loraMaxAdapters, and loraMaxCpuAdapters are only injected when non-nil (explicitly set in the spec);
// vLLM applies its own defaults otherwise.
// See: https://github.com/vllm-project/vllm/blob/main/vllm/config/lora.py
func addLoRAVLLMArgs(main *corev1.Container, loraModules []string, loraMaxRank, loraMaxAdapters, loraMaxCpuAdapters *int32) {
	argv := make([]string, 0, 5+len(loraModules))
	argv = append(argv, "--enable-lora")
	if loraMaxRank != nil {
		argv = append(argv, fmt.Sprintf("--max-lora-rank=%d", *loraMaxRank))
	}
	if loraMaxAdapters != nil {
		argv = append(argv, fmt.Sprintf("--max-loras=%d", *loraMaxAdapters))
	}
	if loraMaxCpuAdapters != nil {
		argv = append(argv, fmt.Sprintf("--max-cpu-loras=%d", *loraMaxCpuAdapters))
	}
	argv = append(argv, "--lora-modules")
	// Quoting an entry for a preset that passes args as written would hand the quotes
	// to vLLM, which then rejects the value as JSON.
	asWritten := passesArgsAsWritten(main)
	for _, m := range loraModules {
		if !asWritten {
			m = "'" + m + "'"
		}
		argv = append(argv, m)
	}

	// Place injected args before so that user-provided arguments could override the injected arguments
	main.Args = append(argv, main.Args...)
}

func sanitizeLoRAPathSegment(s string) string {
	out := loraPathInvalidCharsRe.ReplaceAllString(s, "-")
	// "." and ".." are valid after sanitization but dangerous as path components:
	// filepath.Join("/mnt/lora", "..") resolves to "/mnt" (path traversal).
	if out == "" || out == "." || out == ".." {
		return "adapter"
	}
	return out
}

func attachLoraPVCAdapter(modelURI string, podSpec *corev1.PodSpec, workloadContainerName, mountPath, volumeName string) error {
	pvcName, pvcPath, err := utils.ParsePvcURI(modelURI)
	if err != nil {
		return err
	}
	storageMountParams := utils.StorageMountParams{
		MountPath:  mountPath,
		VolumeName: volumeName,
		ReadOnly:   true,
		PVCName:    pvcName,
		SubPath:    pvcPath,
		// Adapters sharing a claim share one volume, so each needs its own mount under it.
		MountsPerPath: true,
	}
	return utils.AddModelMount(storageMountParams, workloadContainerName, podSpec)
}
