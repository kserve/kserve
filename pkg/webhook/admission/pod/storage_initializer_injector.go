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

package pod

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/credentials"
	"github.com/kserve/kserve/pkg/credentials/hf"
	"github.com/kserve/kserve/pkg/credentials/s3"
	"github.com/kserve/kserve/pkg/localmodelcache"
	"github.com/kserve/kserve/pkg/types"
	"github.com/kserve/kserve/pkg/utils"
	"github.com/kserve/kserve/pkg/validation"
)

const (
	PvcSourceMountPath = "/mnt/pvc"
	CaBundleVolumeName = "cabundle-cert"
)

type StorageInitializerInjector struct {
	credentialBuilder *credentials.CredentialBuilder
	config            *types.StorageInitializerConfig
	client            client.Client
	// reader, when set, is used instead of client for reads of objects the
	// manager controllers do not watch and that are outside the webhook's
	// RBAC-scope, so the cached client would fail (no informers, no PVC verbs
	// in the manager role). It must only be used for direct reads.
	reader client.Reader
}

// StorageInitializerParams contains all the parameters needed for storage initialization
// across both single and multiple storage URI scenarios. This struct encapsulates
// the configuration, context, and resources required to set up model downloading.
type StorageInitializerParams struct {
	// Namespace is the Kubernetes namespace where the InferenceService is deployed
	Namespace string

	// StorageURIs is a slice of storage URIs with their corresponding mount paths.
	// Supports multiple URIs for complex scenarios like base models with adapters.
	// Each StorageUri contains both the source URI and the target mount path.
	StorageURIs []v1beta1.StorageUri

	// IsReadOnly indicates whether the mounted storage should be read-only.
	// When true, volumes are mounted with read-only permissions.
	IsReadOnly bool

	// PodSpec is the pod specification that will be modified to include
	// init containers and volume mounts for model downloading.
	PodSpec *corev1.PodSpec

	// CredentialBuilder provides access to storage credentials for authentication
	// with cloud storage providers (S3, GCS, Azure, etc.).
	CredentialBuilder *credentials.CredentialBuilder

	// Client is the Kubernetes client used for reading ClusterStorageContainer
	// specifications and other cluster resources.
	Client client.Client

	// Config contains the storage initializer configuration including
	// container image, resource limits, and feature flags.
	Config *types.StorageInitializerConfig

	// IsvcAnnotations contains InferenceService annotations that may affect
	// storage initialization behavior (e.g., agent injection flags).
	IsvcAnnotations map[string]string

	// StorageSpec contains legacy storage configuration for backward compatibility.
	// May be nil when using the newer StorageURIs field.
	StorageSpec *v1beta1.StorageSpec

	// StorageContainerSpec specifies a custom storage container for downloading
	// models. When nil, the default storage initializer is used.
	StorageContainerSpec *v1alpha1.StorageContainerSpec

	// Indicates whether to use the legacy logic for storage initialization.
	IsLegacyURI bool
}

// GetStorageContainerSpec finds and returns a ClusterStorageContainer specification
// that supports the given storage URI.
//
// When storageContainerName is provided (non-nil and non-empty), the function
// performs a direct lookup by name via GetStorageContainerSpecByName, which
// applies full eligibility checks (not disabled, correct workload type, URI
// support). No fallback to URI-based matching occurs in this case.
//
// When storageContainerName is nil or empty, the function searches through all
// available ClusterStorageContainer resources and returns the first one that
// can handle the specified URI format.
//
// Parameters:
//   - ctx: Context for the Kubernetes API call
//   - storageUri: The storage URI to find a compatible container for (e.g., "s3://bucket/path")
//   - storageContainerName: Optional name of a specific ClusterStorageContainer to use
//   - client: Kubernetes client for accessing ClusterStorageContainer resources
//
// Returns:
//   - *v1alpha1.StorageContainerSpec: The container specification that supports the URI, or nil if none found
//   - error: Error if the lookup or eligibility checks fail
func GetStorageContainerSpec(ctx context.Context, storageUri string, storageContainerName *string, client client.Client) (*v1alpha1.StorageContainerSpec, error) {
	// If a specific ClusterStorageContainer is requested by name, fetch it directly
	if storageContainerName != nil && *storageContainerName != "" {
		return GetStorageContainerSpecByName(ctx, *storageContainerName, storageUri, client)
	}

	// Otherwise, auto-match by URI scheme
	storageContainers := &v1alpha1.ClusterStorageContainerList{}
	if err := client.List(ctx, storageContainers); err != nil {
		return nil, err
	}

	for _, sc := range storageContainers.Items {
		if sc.IsDisabled() {
			continue
		}
		if sc.Spec.WorkloadType != v1alpha1.InitContainer {
			continue
		}
		supported, err := sc.Spec.IsStorageUriSupported(storageUri)
		if err != nil {
			return nil, fmt.Errorf("error checking storage container %s: %w", sc.Name, err)
		}
		if supported {
			return &sc.Spec, nil
		}
	}

	return nil, nil
}

// GetStorageContainerSpecByName looks up a ClusterStorageContainer by name and
// verifies it is eligible: not disabled, workloadType == initContainer, and
// supports the given storageUri. Returns an error on any eligibility failure
// rather than falling back to scheme-based auto-match.
func GetStorageContainerSpecByName(ctx context.Context, name, storageUri string, client client.Client) (*v1alpha1.StorageContainerSpec, error) {
	sc := &v1alpha1.ClusterStorageContainer{}
	if err := client.Get(ctx, k8stypes.NamespacedName{Name: name}, sc); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("ClusterStorageContainer %q not found", name)
		}
		return nil, fmt.Errorf("failed to fetch ClusterStorageContainer %q: %w", name, err)
	}
	if sc.IsDisabled() {
		return nil, fmt.Errorf("ClusterStorageContainer %q is disabled", name)
	}
	if sc.Spec.WorkloadType != v1alpha1.InitContainer {
		return nil, fmt.Errorf(
			"ClusterStorageContainer %q has workloadType %q; explicit selection requires %q",
			name, sc.Spec.WorkloadType, v1alpha1.InitContainer,
		)
	}
	supported, err := sc.Spec.IsStorageUriSupported(storageUri)
	if err != nil {
		return nil, fmt.Errorf("ClusterStorageContainer %q URI check failed for %q: %w", name, storageUri, err)
	}
	if !supported {
		return nil, fmt.Errorf("ClusterStorageContainer %q does not support storageUri %q", name, storageUri)
	}
	return &sc.Spec, nil
}

func GetContainerSpecForStorageUri(ctx context.Context, storageUri string, client client.Client) (*corev1.Container, error) {
	supported, err := GetStorageContainerSpec(ctx, storageUri, nil, client)
	if err != nil {
		return nil, fmt.Errorf("error resolving storage container for %q: %w", storageUri, err)
	}
	if supported != nil {
		return &supported.Container, nil
	}
	return nil, nil
}

// InjectModelcar injects a sidecar with the full model included to the Pod.
// This so called "modelcar" is then directly accessed from the user container
// via the proc filesystem (possible when `shareProcessNamespace` is enabled in the Pod spec).
// This method is idempotent so can be called multiple times like it happens when the
// webhook is configured with `reinvocationPolicy: IfNeeded`
func (mi *StorageInitializerInjector) InjectModelcar(pod *corev1.Pod) error {
	srcURI, ok := pod.Annotations[constants.StorageInitializerSourceUriInternalAnnotationKey]
	if !ok {
		return nil
	}

	parsedMode, normalizedURI, isOci := utils.ParseOciScheme(srcURI)
	if !isOci {
		return nil
	}

	// Determine effective mode: explicit suffix wins; bare oci:// falls back to config.
	// ResolveOciModelMode is guaranteed non-empty here: InjectModelcar is only registered
	// when ResolveOciModelMode(config) != "" at the mutator setup site (mutator.go), so
	// the else branch (defaulting to OciModelModeModelcar) is unreachable.
	effectiveMode := parsedMode
	if effectiveMode == "" {
		effectiveMode = types.ResolveOciModelMode(mi.config)
	}

	// configureForContainer dispatches to the right materializer for a single container.
	configureForContainer := func(containerName string) error {
		switch effectiveMode {
		case types.OciModelModeNative:
			return utils.ConfigureOciNativeToContainer(normalizedURI, &pod.Spec, containerName, constants.DefaultModelLocalMountPath, mi.config)
		case types.OciModelModeCsi:
			return utils.ConfigureOciCsiToContainer(normalizedURI, &pod.Spec, containerName, constants.DefaultModelLocalMountPath, mi.config)
		case types.OciModelModeFetch:
			return ConfigureOciFetchToContainer(normalizedURI, &pod.Spec, containerName, constants.DefaultModelLocalMountPath, mi.config, pod.Namespace)
		default:
			return utils.ConfigureModelcarToContainer(normalizedURI, &pod.Spec, containerName, constants.DefaultModelLocalMountPath, mi.config, 0)
		}
	}

	// Find the kserve-container (this is the model inference server) and worker-container
	userContainer := utils.GetContainerWithName(&pod.Spec, constants.InferenceServiceContainerName)
	workerContainer := utils.GetContainerWithName(&pod.Spec, constants.WorkerContainerName)

	if userContainer == nil {
		if workerContainer == nil {
			return fmt.Errorf("Invalid configuration: cannot find container: %s", constants.InferenceServiceContainerName)
		}
		if err := configureForContainer(constants.WorkerContainerName); err != nil {
			return err
		}
	} else {
		if err := configureForContainer(constants.InferenceServiceContainerName); err != nil {
			return err
		}
	}

	// Configure for transformer container if it exists
	if utils.GetContainerWithName(&pod.Spec, constants.TransformerContainerName) != nil {
		return configureForContainer(constants.TransformerContainerName)
	}

	return nil
}

func GetStorageInitializerReadOnlyFlag(annotations map[string]string) bool {
	isvcReadonlyStringFlag := true
	isvcReadonlyString, ok := annotations[constants.StorageReadonlyAnnotationKey]
	if ok {
		if isvcReadonlyString == "false" {
			isvcReadonlyStringFlag = false
		}
	}
	return isvcReadonlyStringFlag
}

// CommonStorageInitialization handles the injection of storage initialization logic for both single and multiple storage URIs.
// This function consolidates the shared logic for setting up init containers and volume mounts to download model artifacts
// from various storage backends (S3, GCS, Azure Blob, PVC, etc.) before the main inference container starts.
//
// The function supports:
//   - Multiple storage URIs with custom mount paths for complex use cases (e.g., base model + LoRA adapters)
//   - Backward compatibility with single storage URI scenarios
//   - Mixed PVC and cloud storage URI handling
//   - Automatic volume mounting and path management
//   - Storage container specification for custom downloaders
//
// Parameters:
//   - params: A StorageInitializerParams struct containing all necessary configuration including
//     storage URIs, pod spec, credentials, and storage container specifications;
//     podSpec is modified in place to include init containers and volume mounts
//
// Returns:
//   - error: nil on success, or an error if injection fails due to invalid configuration,
//     unsupported storage containers, or volume mounting issues
//
// The function will skip injection in the following cases:
//   - Model agent is already injected (annotation present)
//   - Modelcar (OCI container) is being used instead of init containers
//   - Storage initializer container is already present in the pod
func CommonStorageInitialization(ctx context.Context, params *StorageInitializerParams) error {
	// Don't inject if model agent is injected
	if _, ok := params.IsvcAnnotations[constants.AgentShouldInjectAnnotationKey]; ok {
		return nil
	}

	// Handle OCI URIs via OCI-mode injection instead of init-containers.
	// Covers both oci+native:// / oci+csi:// (explicit mode) and oci:// (mode from config).
	if len(params.StorageURIs) > 0 {
		hasOciUri := false
		for _, storageUri := range params.StorageURIs {
			parsedMode, _, isOci := utils.ParseOciScheme(storageUri.Uri)
			if !isOci {
				continue
			}
			effectiveMode := parsedMode
			if effectiveMode == "" {
				effectiveMode = types.ResolveOciModelMode(params.Config)
			}
			if effectiveMode != "" {
				hasOciUri = true
				break
			}
		}
		if hasOciUri {
			// For the storageUris path (IsLegacyURI == false), inject directly.
			// For the legacy path (IsLegacyURI == true), the webhook's InjectModelcar() handles it via annotations.
			if params.IsLegacyURI {
				return nil
			}

			userContainer := utils.GetContainerWithName(params.PodSpec, constants.InferenceServiceContainerName)
			workerContainer := utils.GetContainerWithName(params.PodSpec, constants.WorkerContainerName)
			if userContainer == nil && workerContainer == nil {
				return errors.New("Invalid configuration: cannot find container")
			}

			ociIndex := 0
			// Collect OCI sources with their effective modes for collision check and count validation
			var ociSources []utils.OCIMountSource
			for _, storageUri := range params.StorageURIs {
				// Match any OCI variant (bare oci://, oci+native://, oci+fetch://, oci+csi://) so the
				// collision/count checks below cover fetch sources too, not just bare oci://.
				if mode, _, isOci := utils.ParseOciScheme(storageUri.Uri); isOci {
					if mode == "" {
						mode = types.ResolveOciModelMode(params.Config)
					}
					ociSources = append(ociSources, utils.OCIMountSource{Mode: mode, MountPath: storageUri.MountPath})
				}
			}
			if len(ociSources) > utils.MaxOCISourcesPerPod {
				return fmt.Errorf("too many OCI sources (%d); maximum is %d per pod", len(ociSources), utils.MaxOCISourcesPerPod)
			}
			if err := utils.ValidateOCIMountPaths(ociSources); err != nil {
				return err
			}

			for _, storageUri := range params.StorageURIs {
				parsedMode, normalizedURI, isOci := utils.ParseOciScheme(storageUri.Uri)
				if !isOci {
					continue
				}
				effectiveMode := parsedMode
				if effectiveMode == "" {
					effectiveMode = types.ResolveOciModelMode(params.Config)
				}
				if effectiveMode == "" {
					continue
				}

				targetContainerName := constants.InferenceServiceContainerName
				if userContainer == nil {
					targetContainerName = constants.WorkerContainerName
				}

				switch effectiveMode {
				case types.OciModelModeNative:
					if err := utils.ConfigureOciNativeToContainer(normalizedURI, params.PodSpec, targetContainerName, storageUri.MountPath, params.Config); err != nil {
						return err
					}
					if utils.GetContainerWithName(params.PodSpec, constants.TransformerContainerName) != nil {
						if err := utils.ConfigureOciNativeToContainer(normalizedURI, params.PodSpec, constants.TransformerContainerName, storageUri.MountPath, params.Config); err != nil {
							return err
						}
					}
				case types.OciModelModeCsi:
					// The node's CSI driver pulls and mounts the model, so no storage initializer
					// or modelcar sidecar is added; the OCI skip further down keeps it that way.
					if err := utils.ConfigureOciCsiToContainer(normalizedURI, params.PodSpec, targetContainerName, storageUri.MountPath, params.Config); err != nil {
						return err
					}
					if utils.GetContainerWithName(params.PodSpec, constants.TransformerContainerName) != nil {
						if err := utils.ConfigureOciCsiToContainer(normalizedURI, params.PodSpec, constants.TransformerContainerName, storageUri.MountPath, params.Config); err != nil {
							return err
						}
					}
				case types.OciModelModeFetch:
					if err := ConfigureOciFetchToContainer(normalizedURI, params.PodSpec, targetContainerName, storageUri.MountPath, params.Config, params.Namespace); err != nil {
						return err
					}
					if utils.GetContainerWithName(params.PodSpec, constants.TransformerContainerName) != nil {
						if err := ConfigureOciFetchToContainer(normalizedURI, params.PodSpec, constants.TransformerContainerName, storageUri.MountPath, params.Config, params.Namespace); err != nil {
							return err
						}
					}
				default: // "modelcar"
					if err := utils.ConfigureModelcarToContainer(normalizedURI, params.PodSpec, targetContainerName, storageUri.MountPath, params.Config, ociIndex); err != nil {
						return err
					}
					if utils.GetContainerWithName(params.PodSpec, constants.TransformerContainerName) != nil {
						if err := utils.ConfigureModelcarToContainer(normalizedURI, params.PodSpec, constants.TransformerContainerName, storageUri.MountPath, params.Config, ociIndex); err != nil {
							return err
						}
					}
				}
				ociIndex++
			}
			// Fall through to handle any remaining non-OCI URIs in the list
		}
	}

	// Don't inject if InitContainer already injected
	for _, container := range params.PodSpec.InitContainers {
		if strings.Compare(container.Name, constants.StorageInitializerContainerName) == 0 {
			return nil
		}
	}

	if len(params.StorageURIs) == 0 {
		// No storage URIs provided - noop
		return nil
	}

	var initContainer *corev1.Container
	numStorageURIs := len(params.StorageURIs)
	initContainerArgs := make([]string, 0, numStorageURIs*2) // Each URI needs 2 args: URI and path
	mountContainerNames := make([]string, 0, 3)              // Containers that need volume mounts (userContainer, transformerContainer, initContainer)

	// Identify target containers for volume mounting
	// Priority: kserve-container > worker-container (fallback for some deployment modes)
	userContainer := utils.GetContainerWithName(params.PodSpec, constants.InferenceServiceContainerName)
	transformerContainer := utils.GetContainerWithName(params.PodSpec, constants.TransformerContainerName)
	workerContainer := utils.GetContainerWithName(params.PodSpec, constants.WorkerContainerName)

	if userContainer == nil {
		if workerContainer == nil {
			return errors.New("Invalid configuration: cannot find container")
		}
		// Use worker container as fallback for certain deployment scenarios
		userContainer = workerContainer
	}

	// Handle multiple storage URIs (new functionality)
	// This has to be enabled via the feature flag for Knative deployments
	if len(params.StorageURIs) > 0 && !params.IsLegacyURI {
		// Validate that the storage container supports multiple downloads
		if params.StorageContainerSpec != nil && !*params.StorageContainerSpec.SupportsMultiModelDownload {
			return fmt.Errorf("storage container %q does not support multi-model download; use the default kserve storage initializer or a compatible storage container",
				params.StorageContainerSpec.Container.Name)
		}

		nonPVCMountPaths := make([]string, 0, numStorageURIs)              // Paths for URIs that require init container download
		pvcStorageURIs := make([]v1beta1.StorageUri, 0, numStorageURIs)    // URIs that point to existing PVCs
		nonPVCStorageURIs := make([]v1beta1.StorageUri, 0, numStorageURIs) // URIs that require downloading (S3, GCS, etc.)

		// Separate PVC URIs from other storage URIs since they have different handling:
		// - PVC URIs are mounted directly as volumes (no download needed)
		// - Other URIs require init container to download artifacts first
		for _, storageUri := range params.StorageURIs {
			if _, _, isOci := utils.ParseOciScheme(storageUri.Uri); isOci {
				// All OCI-scheme URIs (oci://, oci+native://, oci+fetch://, oci+csi://, …) are
				// already handled by the dispatch block above; skip here.
				continue
			}
			if strings.HasPrefix(storageUri.Uri, constants.PvcURIPrefix) {
				pvcStorageURIs = append(pvcStorageURIs, storageUri)
			} else {
				nonPVCStorageURIs = append(nonPVCStorageURIs, storageUri)
				nonPVCMountPaths = append(nonPVCMountPaths, storageUri.MountPath)
			}
		}

		mountContainerNames = append(mountContainerNames, userContainer.Name)
		if transformerContainer != nil {
			mountContainerNames = append(mountContainerNames, transformerContainer.Name)
		}

		// Mount PVC storage URIs directly as volumes (no init container needed)
		for _, storageURI := range pvcStorageURIs {
			for _, containerName := range mountContainerNames {
				pvcName, _, err := utils.ParsePvcURI(storageURI.Uri)
				if err != nil {
					return fmt.Errorf("failed to parse PVC URI %q: %w", storageURI.Uri, err)
				}

				storageMountParams := utils.StorageMountParams{
					MountPath:  storageURI.MountPath,
					SubPath:    "",
					VolumeName: utils.GetVolumeNameFromPath(storageURI.MountPath),
					PVCName:    pvcName,
					ReadOnly:   params.IsReadOnly,
				}

				if mountErr := utils.AddModelMount(storageMountParams, containerName, params.PodSpec); mountErr != nil {
					return fmt.Errorf("failed to add PVC mount for container %q: %w", containerName, mountErr)
				}
			}
		}

		if len(nonPVCStorageURIs) > 0 {
			// Find common parent path for non-PVC storage URIs
			nonPVCMountPath := utils.FindCommonParentPath(nonPVCMountPaths)
			if readOnlyCSIMountAt(params.PodSpec, userContainer.Name, nonPVCMountPath) {
				return fmt.Errorf("storage URIs cannot be downloaded into the read-only CSI volume mounted at %q; use a mount path outside it", nonPVCMountPath)
			}

			// Build init container arguments: alternating pairs of source URI and target path
			for _, storageUri := range nonPVCStorageURIs {
				initContainerArgs = append(initContainerArgs, storageUri.Uri, storageUri.MountPath)
			}

			initContainer = utils.CreateInitContainerWithConfig(params.Config, initContainerArgs)

			// Append the init container to the pod spec
			params.PodSpec.InitContainers = append(params.PodSpec.InitContainers, *initContainer)
			// Get a pointer to the actual container in the slice for subsequent modifications
			initContainer = &params.PodSpec.InitContainers[len(params.PodSpec.InitContainers)-1]
			mountContainerNames = append(mountContainerNames, initContainer.Name)

			// Create shared volume mount for non-PVC storage URIs
			storageMountParams := utils.StorageMountParams{
				MountPath:           nonPVCMountPath,
				SubPath:             "",
				VolumeName:          utils.GetVolumeNameFromPath(nonPVCMountPath),
				PVCName:             "",
				ReadOnly:            params.IsReadOnly,
				DefaultVolumeSource: params.Config.ModelVolumeSource,
			}

			// Apply volume mount to all relevant containers
			for _, containerName := range mountContainerNames {
				if mountErr := utils.AddModelMount(storageMountParams, containerName, params.PodSpec); mountErr != nil {
					return fmt.Errorf("failed to add volume mount for container %q: %w", containerName, mountErr)
				}
			}
		}
	} else if len(params.StorageURIs) == 1 {
		// Handle single storage URI (backward compatibility)
		storageURI := params.StorageURIs[0]

		storageMountParams := utils.StorageMountParams{
			MountPath:           constants.DefaultModelLocalMountPath,
			SubPath:             "",
			VolumeName:          constants.StorageInitializerVolumeName,
			PVCName:             "",
			ReadOnly:            params.IsReadOnly,
			DefaultVolumeSource: params.Config.ModelVolumeSource,
		}

		mountContainerNames = append(mountContainerNames, userContainer.Name)
		if transformerContainer != nil {
			mountContainerNames = append(mountContainerNames, transformerContainer.Name)
		}

		// For PVC source URIs we need to mount the source to be able to access it
		// See design and discussion here: https://github.com/kserve/kserve/issues/148
		if strings.HasPrefix(storageURI.Uri, constants.PvcURIPrefix) {
			// Add a corresponding pvc volume mount to the userContainer and transformerContainer.
			// Pvc will be mount to /mnt/models rather than /mnt/pvc.
			// PvcPath will be injected via SubPath, pvcPath must be a root or Dir.
			// It is user responsibility to ensure it is a root or Dir
			pvcName, pvcPath, err := utils.ParsePvcURI(storageURI.Uri)
			if err != nil {
				return err
			}

			storageMountParams.SubPath = pvcPath
			storageMountParams.PVCName = pvcName
			storageMountParams.VolumeName = constants.PvcSourceMountName
		} else {
			initContainerArgs = append(initContainerArgs, storageURI.Uri, storageURI.MountPath)
			initContainer = utils.CreateInitContainerWithConfig(params.Config, initContainerArgs)

			// Append the init container to the pod spec
			params.PodSpec.InitContainers = append(params.PodSpec.InitContainers, *initContainer)
			// Get a pointer to the actual container in the slice for subsequent modifications
			initContainer = &params.PodSpec.InitContainers[len(params.PodSpec.InitContainers)-1]

			mountContainerNames = append(mountContainerNames, initContainer.Name)
		}

		for _, containerName := range mountContainerNames {
			mountErr := utils.AddModelMount(storageMountParams, containerName, params.PodSpec)
			if mountErr != nil {
				return mountErr
			}
		}

		// Set or update the CustomSpecStorageUri env variable value
		// Use the provided storageURIEnvVar value instead of always defaulting to DefaultModelLocalMountPath
		for index, envVar := range userContainer.Env {
			if envVar.Name == constants.CustomSpecStorageUriEnvVarKey && envVar.Value != "" {
				userContainer.Env[index].Value = constants.DefaultModelLocalMountPath
			}
		}
	}

	// Inject credentials only if we have an init container (not for PVC only sources)
	if initContainer != nil {
		if params.StorageSpec != nil && params.StorageSpec.StorageKey != nil && params.StorageSpec.Parameters != nil {
			// initContainer.Args (storageURI.URI) is modified up in CreateStorageSpecSecretEnvs
			if err := params.CredentialBuilder.CreateStorageSpecSecretEnvs(
				ctx,
				params.Namespace,
				params.IsvcAnnotations,
				*params.StorageSpec.StorageKey,
				*params.StorageSpec.Parameters,
				initContainer,
			); err != nil {
				return err
			}
		} else {
			// Inject service account credentials if storage spec doesn't exist
			err := params.CredentialBuilder.CreateSecretVolumeAndEnv(
				ctx,
				params.Namespace,
				params.IsvcAnnotations,
				params.PodSpec.ServiceAccountName,
				initContainer,
				&params.PodSpec.Volumes,
			)
			if err != nil {
				return err
			}
		}

		// Inject CA bundle configMap if caBundleConfigMapName or constants.DefaultGlobalCaBundleConfigMapName annotation is set
		// Store the CA bundle configuration to be applied after merge to avoid conflicts
		var caBundleConfigMapName string
		var caBundleVolumeMountPath string
		var needsCABundle bool
		if ok := needCaBundleMount(params.Config.CaBundleConfigMapName, initContainer); ok {
			needsCABundle = true
			caBundleConfigMapName = params.Config.CaBundleConfigMapName
			if params.Namespace != constants.KServeNamespace {
				caBundleConfigMapName = constants.DefaultGlobalCaBundleConfigMapName
			}

			caBundleVolumeMountPath = params.Config.CaBundleVolumeMountPath
			if caBundleVolumeMountPath == "" {
				caBundleVolumeMountPath = constants.DefaultCaBundleVolumeMountPath
			}

			for _, envVar := range initContainer.Env {
				if envVar.Name == s3.AWSCABundleConfigMap {
					caBundleConfigMapName = envVar.Value
				}
				if envVar.Name == s3.AWSCABundle {
					caBundleVolumeMountPath = filepath.Dir(envVar.Value)
				}
			}
		}

		// Merge any customizations from the storage container spec into the init container
		if params.StorageContainerSpec != nil {
			merged, err := utils.MergeContainerWithPatch(*initContainer, params.StorageContainerSpec.Container)
			if err != nil {
				return err
			}
			*initContainer = merged
		}

		// Add CA bundle env vars and volume mount after merge to avoid conflicts with user-defined env vars
		// This applies the same defensive pattern as HF env vars (issue #4761)
		if needsCABundle {
			// Only add CA bundle env vars if they don't already exist (could be customized by user)
			caBundleEnvVarExists := false
			caBundleMountPathEnvVarExists := false
			for _, envVar := range initContainer.Env {
				if envVar.Name == constants.CaBundleConfigMapNameEnvVarKey {
					caBundleEnvVarExists = true
				}
				if envVar.Name == constants.CaBundleVolumeMountPathEnvVarKey {
					caBundleMountPathEnvVarExists = true
				}
			}

			if !caBundleEnvVarExists {
				initContainer.Env = append(initContainer.Env, corev1.EnvVar{
					Name:  constants.CaBundleConfigMapNameEnvVarKey,
					Value: caBundleConfigMapName,
				})
			}

			if !caBundleMountPathEnvVarExists {
				initContainer.Env = append(initContainer.Env, corev1.EnvVar{
					Name:  constants.CaBundleVolumeMountPathEnvVarKey,
					Value: caBundleVolumeMountPath,
				})
			}

			caBundleVolume := corev1.Volume{
				Name: CaBundleVolumeName,
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: caBundleConfigMapName,
						},
					},
				},
			}

			caBundleVolumeMount := corev1.VolumeMount{
				Name:      CaBundleVolumeName,
				MountPath: caBundleVolumeMountPath,
				ReadOnly:  true,
			}

			params.PodSpec.Volumes = append(params.PodSpec.Volumes, caBundleVolume)
			initContainer.VolumeMounts = append(initContainer.VolumeMounts, caBundleVolumeMount)
		}

		// Add default HuggingFace optimization environment variables if they don't already exist.
		// This is done after merging to avoid conflicts with user-defined environment variables.
		// See https://github.com/kserve/kserve/issues/4761
		utils.AddDefaultHuggingFaceEnvVars(initContainer)

		// Apply confidential model serving configuration if enabled via annotations
		applyConfidentialConfig(initContainer, params.IsvcAnnotations)

		// InferenceService env is applied to the serving container. hf:// downloads
		// run here, so copy auth variables the initializer does not already have.
		propagateStorageAuthEnvVars(params.StorageURIs, params.PodSpec, initContainer)

		// The AWS pod identity webhook can run before this webhook and is not
		// reinvoked after KServe adds the storage initializer. Copy the IRSA
		// configuration from an already-mutated serving container so the init
		// container can also obtain credentials for model download.
		propagateIRSAConfig(params.PodSpec, initContainer, params.IsvcAnnotations)
	}

	return nil
}

// storageAuthEnvNames are equivalent Hugging Face authentication variables read
// by the storage-initializer, in the same priority order used by huggingface_hub.
// ClusterStorageContainer and service-account credential injection take precedence
// when either name is already present on the init container.
var storageAuthEnvNames = []string{
	hf.HFTokenKey,
	"HUGGING_FACE_HUB_TOKEN",
}

// storageAuthEnvSources is the order serving containers are searched.
// The predictor container is where InferenceService env is set.
var storageAuthEnvSources = []string{
	constants.InferenceServiceContainerName,
	constants.WorkerContainerName,
	constants.TransformerContainerName,
}

// propagateStorageAuthEnvVars copies one Hugging Face credential from serving
// containers onto the storage-initializer when an hf:// source needs it.
// ValueFrom (including secretKeyRef) is preserved. An existing credential on
// the init container is left unchanged, including one using the legacy alias.
// readOnlyCSIMountAt reports whether a read-only CSI volume is mounted at path on the named
// container. The storage initializer cannot write there; a child path gets its own volume.
func readOnlyCSIMountAt(podSpec *corev1.PodSpec, containerName, path string) bool {
	container := utils.GetContainerWithName(podSpec, containerName)
	if container == nil {
		return false
	}
	for _, m := range container.VolumeMounts {
		if strings.TrimSuffix(path, "/") != strings.TrimSuffix(m.MountPath, "/") {
			continue
		}
		for _, v := range podSpec.Volumes {
			if v.Name == m.Name && v.CSI != nil && (m.ReadOnly || (v.CSI.ReadOnly != nil && *v.CSI.ReadOnly)) {
				return true
			}
		}
	}
	return false
}

func propagateStorageAuthEnvVars(storageURIs []v1beta1.StorageUri, podSpec *corev1.PodSpec, initContainer *corev1.Container) {
	if podSpec == nil || initContainer == nil {
		return
	}

	hasHuggingFaceURI := false
	for _, storageURI := range storageURIs {
		if strings.HasPrefix(storageURI.Uri, constants.HfURIPrefix) {
			hasHuggingFaceURI = true
			break
		}
	}
	if !hasHuggingFaceURI || hasStorageAuthEnvVar(initContainer.Env) {
		return
	}

	for _, containerName := range storageAuthEnvSources {
		source := utils.GetContainerWithName(podSpec, containerName)
		if source == nil {
			continue
		}
		for _, authEnvName := range storageAuthEnvNames {
			for i := range source.Env {
				if source.Env[i].Name == authEnvName {
					initContainer.Env = append(initContainer.Env, *source.Env[i].DeepCopy())
					return
				}
			}
		}
	}
}

func hasStorageAuthEnvVar(envVars []corev1.EnvVar) bool {
	for _, envVar := range envVars {
		for _, authEnvName := range storageAuthEnvNames {
			if envVar.Name == authEnvName {
				return true
			}
		}
	}
	return false
}

// Each AWS identity webhook sets its credential pair on every container
// present when it runs. The KServe pod mutator adds the storage-initializer
// after them, so its credentials come from copying a serving container's
// pair together with the mount of its token file (see propagateIRSAConfig).
const (
	// The IRSA webhook sets the web identity pair (the role and its token
	// file) together with the region and STS regional endpoint variables.
	irsaRoleArnEnv = "AWS_ROLE_ARN"
	// #nosec G101 -- the env var name is not a credential value.
	irsaWebIdentityTokenFileEnv = "AWS_WEB_IDENTITY_TOKEN_FILE"
	irsaRegionEnv               = "AWS_REGION"
	irsaDefaultRegionEnv        = "AWS_DEFAULT_REGION"
	irsaSTSRegionalEndpointsEnv = "AWS_STS_REGIONAL_ENDPOINTS"

	// The container credentials pair, set by the EKS Pod Identity webhook.
	// The AWS SDK credential chain resolves the web identity pair before
	// this one, so when a container carries both pairs, the web identity
	// pair decides which token mount to copy.
	// #nosec G101 -- the env var name is not a credential value.
	podIdentityCredentialsFullURIEnv = "AWS_CONTAINER_CREDENTIALS_FULL_URI"
	// #nosec G101 -- the env var name is not a credential value.
	podIdentityAuthorizationTokenFileEnv = "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"

	// The AWS_ENDPOINT_URL* variables are user-set endpoint overrides, not
	// identity webhook output. The storage-initializer's AWS SDK clients
	// resolve them natively to route S3 and STS traffic, for example to VPC
	// endpoints, and the static-secret storage configuration already emits
	// AWS_ENDPOINT_URL for the same purpose. Copying them from the serving
	// container closes the same gap for workloads whose credentials come from
	// IRSA or EKS Pod Identity.
	awsEndpointURLEnv    = "AWS_ENDPOINT_URL"
	awsEndpointURLSTSEnv = "AWS_ENDPOINT_URL_STS"
	awsEndpointURLS3Env  = "AWS_ENDPOINT_URL_S3"

	// AWS_USE_FIPS_ENDPOINT is a user-set compliance flag, not identity
	// webhook output: it makes AWS SDK clients use FIPS endpoints. Copying
	// it keeps the model download on the same compliance posture as the
	// serving container. AWS provides FIPS endpoints only in some regions,
	// and the SDK fails to connect rather than falls back where they are
	// missing, so the flag surfaces the gap loudly instead of silently
	// downgrading the download to standard endpoints. The AWS_ENDPOINT_URL*
	// overrides take precedence over it, giving workloads a per-service
	// opt-out.
	awsUseFIPSEndpointEnv = "AWS_USE_FIPS_ENDPOINT"

	// awsSkipContainersAnnotation is the pod annotation that lists containers
	// the AWS pod identity webhook must not configure.
	awsSkipContainersAnnotation = credentials.AwsIrsaAnnotationPrefix + "skip-containers"
)

// irsaEnvNames are the AWS credential and client environment variables that
// the AWS identity webhooks inject into containers present at admission time
// (the web identity pair from the IRSA webhook and the container credentials
// pair from the EKS Pod Identity webhook), plus the user-set AWS_ENDPOINT_URL*
// endpoint overrides and AWS_USE_FIPS_ENDPOINT compliance flag. They are
// copied onto the storage-initializer so its AWS clients resolve credentials
// and endpoints like the serving container's.
var irsaEnvNames = []string{
	irsaRoleArnEnv,
	irsaWebIdentityTokenFileEnv,
	irsaRegionEnv,
	irsaDefaultRegionEnv,
	irsaSTSRegionalEndpointsEnv,
	podIdentityCredentialsFullURIEnv,
	podIdentityAuthorizationTokenFileEnv,
	awsEndpointURLEnv,
	awsEndpointURLSTSEnv,
	awsEndpointURLS3Env,
	awsUseFIPSEndpointEnv,
}

// propagateIRSAConfig copies the AWS credential environment variables and the
// projected token mount from a serving container onto the storage-initializer.
// On clusters where an AWS identity webhook (IRSA or EKS Pod Identity) runs
// before the KServe pod mutator, the init container is added after the
// identity webhook has completed and would otherwise have no AWS credentials.
//
// The eks.amazonaws.com/skip-containers pod annotation is honored. A token
// mount the init container already carries is reused rather than duplicated.
// The helper is a no-op when no serving container carries a complete AWS
// credential environment or when the token mount cannot be provided, so KServe
// never manufactures an incomplete credential configuration.
func propagateIRSAConfig(podSpec *corev1.PodSpec, initContainer *corev1.Container, podAnnotations map[string]string) {
	if podSpec == nil || initContainer == nil {
		return
	}
	if awsSkipContainersContains(podAnnotations[awsSkipContainersAnnotation], initContainer.Name) {
		log.V(1).Info("Skipping IRSA propagation: container is listed in the skip-containers annotation",
			"container", initContainer.Name)
		return
	}

	var source *corev1.Container
	var tokenFile string
	for _, containerName := range storageAuthEnvSources {
		container := utils.GetContainerWithName(podSpec, containerName)
		if container == nil {
			continue
		}
		roleArn := ""
		tokenFilePath := ""
		credentialsFullURI := ""
		authorizationTokenFile := ""
		for i := range container.Env {
			switch container.Env[i].Name {
			case irsaRoleArnEnv:
				roleArn = container.Env[i].Value
			case irsaWebIdentityTokenFileEnv:
				tokenFilePath = container.Env[i].Value
			case podIdentityCredentialsFullURIEnv:
				credentialsFullURI = container.Env[i].Value
			case podIdentityAuthorizationTokenFileEnv:
				authorizationTokenFile = container.Env[i].Value
			}
		}
		// The AWS SDK credential chain resolves the web identity pair before
		// the container credentials pair (boto3 checks assume-role-with-
		// web-identity before container credentials), so when a container
		// carries both pairs, the web identity pair decides which token mount
		// to copy: copying the EKS Pod Identity mount instead would leave the
		// mechanism the SDK actually uses without its token file.
		if roleArn != "" && tokenFilePath != "" {
			source = container
			tokenFile = tokenFilePath
			break
		}
		if credentialsFullURI != "" && authorizationTokenFile != "" {
			source = container
			tokenFile = authorizationTokenFile
			break
		}
	}
	if source == nil {
		log.V(1).Info("Skipping IRSA propagation: no serving container carries a complete AWS credential environment",
			"container", initContainer.Name)
		return
	}

	// The token file lives on a projected volume that the identity webhook
	// added at pod level. Copy the source container's most specific mount
	// that exposes the token file, so the init container can read the token
	// at the path the environment names. The environment is copied only when
	// the mount can be provided: an environment that names a token file the
	// init container cannot read is an incomplete credential configuration.
	mount := mostSpecificTokenMount(source.VolumeMounts, tokenFile)
	if mount == nil {
		log.V(1).Info("Skipping IRSA propagation: serving container has no readable mount for the token file",
			"container", initContainer.Name, "tokenFile", tokenFile)
		return
	}

	// The init container can already carry the token mount, for example when
	// a custom storage-initializer patch pre-mounts the token volume without
	// the IRSA environment. A mount with the same volume, mount path and sub
	// path exposes the token file exactly as on the source container, so it
	// is reused and only the environment is copied; appending the mount
	// again would duplicate it. Any other volume at the same path cannot be
	// replaced, and the environment is not copied because that volume does
	// not provide the source container's token file.
	if !hasSameVolumeMount(initContainer.VolumeMounts, mount) {
		if hasVolumeMountAt(initContainer.VolumeMounts, mount.MountPath) {
			log.V(1).Info("Skipping IRSA propagation: a different volume is already mounted at the token file path",
				"container", initContainer.Name, "mountPath", mount.MountPath)
			return
		}
		initContainer.VolumeMounts = append(initContainer.VolumeMounts, *mount.DeepCopy())
	} else {
		log.V(1).Info("Reusing the token mount the container already carries",
			"container", initContainer.Name, "mountPath", mount.MountPath)
	}

	// The AWS pod identity webhook sets AWS_REGION and AWS_DEFAULT_REGION as a
	// pair and leaves both alone when either is already set. The storage
	// configuration can set AWS_DEFAULT_REGION from the storage region
	// annotation, so copying only the missing variable of the pair would set
	// the region from two sources. The AWS SDKs give AWS_REGION precedence,
	// so copy the pair only when the init container has neither.
	skipRegionEnvs := hasRegionEnv(initContainer.Env)
	envs := make([]corev1.EnvVar, 0, len(irsaEnvNames))
	for _, envName := range irsaEnvNames {
		if skipRegionEnvs && (envName == irsaRegionEnv || envName == irsaDefaultRegionEnv) {
			continue
		}
		for i := range source.Env {
			if source.Env[i].Name == envName {
				envs = append(envs, *source.Env[i].DeepCopy())
				break
			}
		}
	}
	utils.AddEnvVars(initContainer, envs)
}

// hasRegionEnv reports whether the container already defines AWS_REGION or
// AWS_DEFAULT_REGION.
func hasRegionEnv(envs []corev1.EnvVar) bool {
	for i := range envs {
		if envs[i].Name == irsaRegionEnv || envs[i].Name == irsaDefaultRegionEnv {
			return true
		}
	}
	return false
}

// mostSpecificTokenMount returns the most specific volume mount whose mount
// path exposes the token file, or nil when no mount covers it. The identity
// webhook mounts its projected volume at the token file's directory; a mount
// at an ancestor path is accepted only when no more specific mount exists,
// which covers token files supplied through a user-managed volume.
func mostSpecificTokenMount(volumeMounts []corev1.VolumeMount, tokenFile string) *corev1.VolumeMount {
	var best *corev1.VolumeMount
	bestLength := -1
	for i := range volumeMounts {
		mountPath := strings.TrimSuffix(volumeMounts[i].MountPath, "/")
		if mountPath == "" {
			continue
		}
		if mountPath != tokenFile && !strings.HasPrefix(tokenFile, mountPath+"/") {
			continue
		}
		if len(mountPath) > bestLength {
			best = &volumeMounts[i]
			bestLength = len(mountPath)
		}
	}
	return best
}

// hasVolumeMountAt reports whether any volume is already mounted at the given
// path. The check is by path, not by volume name: one volume may be mounted
// twice at different paths, but two volumes cannot share one path.
func hasVolumeMountAt(volumeMounts []corev1.VolumeMount, mountPath string) bool {
	for i := range volumeMounts {
		if volumeMounts[i].MountPath == mountPath {
			return true
		}
	}
	return false
}

// hasSameVolumeMount reports whether the container already mounts the given
// volume at the same mount path with the same sub path. Such a mount exposes
// the same files as on the container the mount was taken from, so it can be
// reused instead of being appended a second time.
func hasSameVolumeMount(volumeMounts []corev1.VolumeMount, mount *corev1.VolumeMount) bool {
	for i := range volumeMounts {
		if volumeMounts[i].Name == mount.Name &&
			volumeMounts[i].MountPath == mount.MountPath &&
			volumeMounts[i].SubPath == mount.SubPath {
			return true
		}
	}
	return false
}

// awsSkipContainersContains reports whether the eks.amazonaws.com/skip-containers
// pod annotation lists the container. The value is parsed as a single CSV
// record, mirroring the AWS pod identity webhook: names must match exactly
// (the webhook does not trim whitespace), and a value that cannot be parsed
// skips no containers.
func awsSkipContainersContains(annotationValue, containerName string) bool {
	if annotationValue == "" || containerName == "" {
		return false
	}
	names, err := csv.NewReader(strings.NewReader(annotationValue)).Read()
	if err != nil {
		return false
	}
	for _, name := range names {
		if name == containerName {
			return true
		}
	}
	return false
}

// applyConfidentialConfig injects environment variables for confidential model
// serving when enabled via pod annotations.
func applyConfidentialConfig(initContainer *corev1.Container, annotations map[string]string) {
	if annotations[constants.ConfidentialEnabledAnnotationKey] != "true" {
		return
	}

	utils.ApplyConfidentialContainerConfig(
		initContainer,
		annotations[constants.ConfidentialResourceIdAnnotationKey],
	)
}

// InjectStorageInitializer injects an init container to provision model data
// for the serving container in a unified way across storage tech by injecting
// a provisioning INIT container. This is a workaround because Knative does not
// support INIT containers: https://github.com/knative/serving/issues/4307
// This method handles old single storage URI scenario for backward compatibility;
// Knative supports init containers so storage initializer is added as init container directly
// in the controller for new multiple storage URI scenarios.
func (mi *StorageInitializerInjector) InjectStorageInitializer(ctx context.Context, pod *corev1.Pod) error {
	// Only inject if the required annotations are set
	srcURI, ok := pod.Annotations[constants.StorageInitializerSourceUriInternalAnnotationKey]
	if !ok {
		return nil
	}

	// Mount pvc directly if local model label exists
	// Not supported with multiple storage URIs
	if _, ok := pod.Labels[constants.LocalModelLabel]; ok {
		sourceUri := pod.Annotations[constants.LocalModelSourceUriAnnotationKey]
		if pvcName, ok := pod.Annotations[constants.LocalModelPVCNameAnnotationKey]; ok {
			srcURI = localmodelcache.BuildCachedPVCURI(sourceUri, pvcName, srcURI)
		} else {
			return fmt.Errorf("Annotation %s not found", constants.LocalModelPVCNameAnnotationKey)
		}
	}

	hasStorageSpec := pod.Annotations[constants.StorageSpecAnnotationKey]
	storageSpec := v1beta1.StorageSpec{}

	if hasStorageSpec == "true" {
		var overrideParams map[string]string
		if storageSpecParam, ok := pod.Annotations[constants.StorageSpecParamAnnotationKey]; ok {
			if err := json.Unmarshal([]byte(storageSpecParam), &overrideParams); err != nil {
				return err
			}
		}
		storageKey := pod.Annotations[constants.StorageSpecKeyAnnotationKey]

		storageSpec.StorageKey = &storageKey
		storageSpec.Parameters = &overrideParams
	}

	isvcReadonlyStringFlag := GetStorageInitializerReadOnlyFlag(pod.Annotations)

	storageURIs := []v1beta1.StorageUri{{Uri: srcURI, MountPath: constants.DefaultModelLocalMountPath}}

	// Get storage container spec for the URI
	var storageContainerName *string
	if name, ok := pod.Annotations[constants.StorageContainerNameAnnotationKey]; ok {
		storageContainerName = &name
	}
	storageContainerSpec, err := GetStorageContainerSpec(ctx, srcURI, storageContainerName, mi.client)
	if err != nil {
		return err
	}

	storageInitializerParams := &StorageInitializerParams{
		Namespace:            pod.Namespace,
		StorageURIs:          storageURIs,
		IsReadOnly:           isvcReadonlyStringFlag,
		PodSpec:              &pod.Spec,
		CredentialBuilder:    mi.credentialBuilder,
		Client:               mi.client,
		Config:               mi.config,
		IsvcAnnotations:      pod.Annotations,
		StorageSpec:          &storageSpec,
		StorageContainerSpec: storageContainerSpec,
		IsLegacyURI:          true,
	}

	return CommonStorageInitialization(ctx, storageInitializerParams)
}

// gateLocalModelCacheWaiting fails closed for CacheRequired pods while a
// shared-PVC LocalModelNamespaceCache they are bound to has no usable data on
// its current claim. Returning an error rejects the pod; workload controllers
// retry creation, so the pod starts once the cache import completes instead of
// downloading the model from its original source URI.
//
// The gate keys on the cache's import record for the current claim, not on the
// cache's Ready condition (which also folds in node-agent propagation): a pod
// whose workload is already bound keeps being admitted while the record names
// the live claim even though the cache is not Ready (ReimportBlocked,
// node-agent failures, spec-generation bumps); Ready remains what admits
// not-yet-bound workloads to the cache in the workloads' defaulters.
//
// The gate covers both the base-model cache the pod carries (label
// serving.kserve.io/local-model) and each namespace-scoped LoRA adapter cache
// recorded in the pod's LoRA annotation: a pod mounting an adapter's recreated
// empty claim races the replacement import exactly like a base-model pod does.
//
// The gate runs in Mutator.Handle before needMutate, so it also covers
// LLMInferenceService workload pods, which do not carry the InferenceService
// pod label and are otherwise skipped by the injection pipeline. Rejecting the
// pod at creation is what closes the window where a workload's ReplicaSet
// keeps creating pods onto a claim that was recreated empty after a delete:
// reconciliation may have failed closed server-side, but only the webhook sees
// every pod the ReplicaSet attempts.
//
// Pods without the internal policy annotation (the FallbackToSource default)
// are not gated: they keep the #6280 behavior of mounting whatever claim their
// workload was bound to. Node-local caches (and cluster-scoped
// LocalModelCache) have no import gate and are admitted as before.
func (mi *StorageInitializerInjector) gateLocalModelCacheWaiting(ctx context.Context, pod *corev1.Pod) error {
	cacheRequired, err := validation.LocalModelCachePolicyInternalRequired(pod.Annotations)
	if err != nil {
		return fmt.Errorf("pod %s/%s: %w", pod.Namespace, pod.Name, err)
	}
	if !cacheRequired {
		return nil
	}

	// A pod whose workload is bound to a not-yet-Ready shared-PVC cache only
	// as a wait intent (first bound while the cache could not serve it) has
	// never run on the cache's current claim: hold it until the cache reports
	// Ready (the cache reconciler clears the wait intent once the selection
	// resolves to a servable cache). This keeps an InferenceService created
	// during a degraded window (e.g. ReimportBlocked) from serving a copy of
	// unknown freshness that the import record still attests for older
	// consumers.
	if pod.Annotations[constants.LocalModelCacheWaitIntentInternalAnnotationKey] == constants.LocalModelCacheWaitIntentValue {
		return fmt.Errorf("pod %s/%s is bound to a local model cache that is not Ready yet (wait intent); it is admitted once the cache import completes and the cache reports Ready",
			pod.Namespace, pod.Name)
	}

	// LoRA adapters bind to caches independently of the base model. Errors and
	// a malformed annotation fail closed: the annotation is written by
	// defaulting and parsed again at reconcile time, so a malformed value
	// means the binding state is unknown. It is parsed before the unbound
	// check below so the parse error is reported first.
	entries, err := localmodelcache.ParseLoRACacheAnnotation(pod.Annotations[constants.LocalModelLoRAAnnotationKey])
	if err != nil {
		return fmt.Errorf("pod %s/%s: parse %s annotation: %w",
			pod.Namespace, pod.Name, constants.LocalModelLoRAAnnotationKey, err)
	}

	// CacheRequired with no cache bound to the workload (no cache matched the
	// storage URI at defaulting, or the binding was released): hold the pod
	// until a matching cache appears and the local model cache reconciler binds
	// the workload, instead of downloading the model from its original source
	// URI. Only pvc:// models are exempt: they mount a claim, so there is
	// nothing the cache would save the workload from. oci:// (and its
	// oci+native/modelcar modes) is not exempt: a node without the image pulls
	// the whole model onto its root disk — exactly what CacheRequired exists
	// to prevent (#6280).
	if _, ok := pod.Labels[constants.LocalModelLabel]; !ok {
		if srcURI, ok := pod.Annotations[constants.StorageInitializerSourceUriInternalAnnotationKey]; ok {
			schema, _, found := strings.Cut(srcURI, "://")
			if found && schema != "pvc" {
				return fmt.Errorf("pod %s/%s requires a local model cache (local-model-cache-policy: %s) but its workload is not bound to one; holding the pod until a matching cache for %s appears",
					pod.Namespace, pod.Name, constants.LocalModelCachePolicyCacheRequired, srcURI)
			}
		}
	}

	for _, adapterName := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[adapterName]
		// Entries without a namespace reference a cluster-scoped
		// LocalModelCache: node-local only, no import gate.
		if entry.Namespace == "" {
			continue
		}
		if err := mi.gateSharedPVCImportRecord(ctx, pod, entry.Cache, entry.Namespace); err != nil {
			return fmt.Errorf("LoRA adapter %q: %w", adapterName, err)
		}
	}
	if cacheName, ok := pod.Labels[constants.LocalModelLabel]; ok {
		if err := mi.gateSharedPVCImportRecord(ctx, pod, cacheName, pod.Labels[constants.LocalModelNamespaceLabel]); err != nil {
			return err
		}
	}
	return nil
}

// gateSharedPVCImportRecord is the cache-binding half of
// gateLocalModelCacheWaiting for one referenced cache: a namespace-scoped
// shared-PVC cache is only mountable (for the base model or a LoRA adapter)
// while its import record attests a completed import onto the current claim.
//
// The import record is checked even when the cache reports Ready: a claim
// recreated under the same name has a new UID while the cached Ready
// condition still attests the old claim, so trusting Ready alone would let
// a CacheRequired pod mount an empty claim until the cache reconciler
// catches up. Failing closed here only holds the pod at (re)creation;
// already-running pods keep serving until the reconciler re-enqueues them.
func (mi *StorageInitializerInjector) gateSharedPVCImportRecord(ctx context.Context, pod *corev1.Pod, cacheName, cacheNamespace string) error {
	if cacheNamespace == "" {
		// Cluster-scoped LocalModelCache: node-local only, no import gate.
		return nil
	}
	// Local model cache bindings are always same-namespace: the defaulters only
	// match caches in the workload's own namespace. Refuse to look up caches in
	// other namespaces so crafted pod labels cannot turn this webhook into a
	// cross-namespace cache status oracle.
	if cacheNamespace != pod.Namespace {
		return fmt.Errorf("pod %s/%s references LocalModelNamespaceCache %s/%s, but local model caches are only served from the pod's own namespace",
			pod.Namespace, pod.Name, cacheNamespace, cacheName)
	}
	nsCache := &v1alpha1.LocalModelNamespaceCache{}
	if err := mi.client.Get(ctx, k8stypes.NamespacedName{Name: cacheName, Namespace: cacheNamespace}, nsCache); err != nil {
		return fmt.Errorf("get LocalModelNamespaceCache %s/%s referenced by pod %s/%s: %w",
			cacheNamespace, cacheName, pod.Namespace, pod.Name, err)
	}
	if !nsCache.Spec.SharedPVCMode() {
		// Node-local namespace cache: no import gate.
		return nil
	}
	// The claim is read directly (APIReader) rather than through the manager's
	// cached client: the manager binary hosting this webhook has no PVC
	// informer and no PVC RBAC, so a cached read cannot be served.
	holdsImport, err := localmodelcache.ClaimHoldsImportedModel(ctx, mi.authoritativeReader(), nsCache)
	if err != nil {
		return fmt.Errorf("check import record of LocalModelNamespaceCache %s/%s referenced by pod %s/%s: %w",
			cacheNamespace, cacheName, pod.Namespace, pod.Name, err)
	}
	if holdsImport {
		// The record attests a completed import onto the live claim: the pod is
		// admitted even though the cache is not Ready (ReimportBlocked, node
		// agent propagation lag, spec-generation bump).
		return nil
	}
	return fmt.Errorf("LocalModelNamespaceCache %s/%s does not attest the model as imported onto its current claim (%s); pod %s/%s is admitted once the model import completes",
		cacheNamespace, cacheName, nsCache.NotReadySummary(), pod.Namespace, pod.Name)
}

// authoritativeReader returns a reader that bypasses the informer cache for
// the PVC import-record read, falling back to the cached client when no
// APIReader was supplied (direct injector use, unit tests).
func (mi *StorageInitializerInjector) authoritativeReader() client.Reader {
	if mi.reader != nil {
		return mi.reader
	}
	return mi.client
}

// SetIstioCniSecurityContext determines if Istio is installed in using the CNI plugin. If so,
// the UserID of the storage initializer is changed to match the UserID of the Istio sidecar.
// This is to ensure that the storage initializer can access the network.
func (mi *StorageInitializerInjector) SetIstioCniSecurityContext(pod *corev1.Pod) error {
	// Find storage initializer container
	var storageInitializerContainer *corev1.Container
	for idx, c := range pod.Spec.InitContainers {
		if c.Name == constants.StorageInitializerContainerName {
			storageInitializerContainer = &pod.Spec.InitContainers[idx]
		}
	}

	// If the storage initializer is not injected, there is no action to do
	if storageInitializerContainer == nil {
		return nil
	}

	// Allow to override the uid for the case where ISTIO CNI with DNS proxy is enabled
	// See for more: https://istio.io/latest/docs/setup/additional-setup/cni/#compatibility-with-application-init-containers.
	if value, ok := pod.GetAnnotations()[constants.IstioSidecarUIDAnnotationKey]; ok {
		if uid, err := strconv.ParseInt(value, 10, 64); err == nil {
			if storageInitializerContainer.SecurityContext == nil {
				storageInitializerContainer.SecurityContext = &corev1.SecurityContext{}
			}
			storageInitializerContainer.SecurityContext.RunAsUser = ptr.Int64(uid)
		}
	} else {
		// When Istio CNI is disabled, the istio-init container would be present.
		// If it is there, there is no need to touch the security context of the pod.
		// Reference: https://github.com/istio/istio/blob/d533e52acc54b4721d23b1332aea1f234ecbe3e6/pkg/config/analysis/analyzers/maturity/maturity.go#L134
		for _, container := range pod.Spec.InitContainers {
			if container.Name == constants.IstioInitContainerName {
				return nil
			}
		}

		// When Istio CNI is enabled, a sidecar.istio.io/interceptionMode annotation is injected to the pod.
		// There are three interception modes: REDIRECT, TPROXY and NONE.
		// It only makes sense to adjust the security context of the storage initializer if REDIRECT mode is
		// observed, because the Istio sidecar would be injected and traffic would be sent to it, but the
		// sidecar won't be running at PodInitialization phase.
		// The TPROXY mode can indicate that Istio Ambient is enabled. The Waypoint proxy would already be running and
		// captured traffic can go through.
		// The TPROXY mode can also be set by the user. If this is the case, it is not possible to infer the setup.
		// Lastly, if interception mode is NONE the traffic is not being captured. This is an advanced mode, and
		// it is not possible to infer the setup.
		istioInterceptionMode := pod.Annotations[constants.IstioInterceptionModeAnnotation]
		if istioInterceptionMode != constants.IstioInterceptModeRedirect {
			return nil
		}

		// The storage initializer can only run smoothly when running with the same UID as the Istio sidecar.
		// First, find the name of the Istio sidecar container. This is found in a status annotation injected
		// by Istio. If there is no Istio sidecar status annotation, assume that the pod does
		// not have a sidecar and leave untouched the security context.
		istioStatus, istioStatusOk := pod.Annotations[constants.IstioSidecarStatusAnnotation]
		if !istioStatusOk {
			return nil
		}

		// Decode the Istio status JSON document
		var istioStatusDecoded any
		if err := json.Unmarshal([]byte(istioStatus), &istioStatusDecoded); err != nil {
			return err
		}

		// Get the Istio sidecar container name.
		istioSidecarContainerName := ""
		istioStatusMap := istioStatusMapValue(istioStatusDecoded)
		if istioContainers, istioContainersOk := istioStatusMap["containers"].([]any); istioContainersOk {
			if len(istioContainers) > 0 {
				istioSidecarContainerName, _ = istioContainers[0].(string)
			}
		}

		// If there is no Istio sidecar, it is not possible to set any UID.
		if len(istioSidecarContainerName) == 0 {
			return nil
		}

		// Find the Istio sidecar container in the pod.
		var istioSidecarContainer *corev1.Container
		for idx, container := range pod.Spec.Containers {
			if container.Name == istioSidecarContainerName {
				istioSidecarContainer = &pod.Spec.Containers[idx]
				break
			}
		}

		// Set the UserID of the storage initializer to the same as the Istio sidecar
		if istioSidecarContainer != nil {
			if storageInitializerContainer.SecurityContext == nil {
				storageInitializerContainer.SecurityContext = &corev1.SecurityContext{}
			}
			if istioSidecarContainer.SecurityContext == nil || istioSidecarContainer.SecurityContext.RunAsUser == nil {
				// If the Istio sidecar does not explicitly have a UID set, use 1337 which is the
				// UID hardcoded in Istio. This would require privileges to run with AnyUID, which should
				// be OK because, otherwise, the Istio sidecar also would not work correctly.
				storageInitializerContainer.SecurityContext.RunAsUser = ptr.Int64(constants.DefaultIstioSidecarUID)
			} else {
				// If the Istio sidecar has a UID copy it to the storage initializer because this
				// would be the UID that allows access the network.
				sidecarUID := *istioSidecarContainer.SecurityContext.RunAsUser
				storageInitializerContainer.SecurityContext.RunAsUser = ptr.Int64(sidecarUID)

				// Notice that despite in standard Istio the 1337 UID is hardcoded, there exist
				// other flavors, like Maistra, that allow using arbitrary UIDs on the sidecar.
				// The need is the same: the storage-initializer needs to run with the UID of
				// the sidecar to be able to access the network. This is why copying the UID is
				// preferred over using the default UID of 1337.
			}

			log.V(1).Info("Storage initializer UID is set", "pod", pod.Name, "uid", storageInitializerContainer.SecurityContext.RunAsUser)
		}
	}

	return nil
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

func istioStatusMapValue(parsedStatus any) map[string]any {
	statusMap, ok := parsedStatus.(map[string]any)
	if !ok {
		return nil
	}
	return statusMap
}


