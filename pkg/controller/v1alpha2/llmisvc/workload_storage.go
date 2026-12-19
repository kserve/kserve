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
	"k8s.io/apimachinery/pkg/types"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/credentials"
	"github.com/kserve/kserve/pkg/credentials/s3"
	"github.com/kserve/kserve/pkg/localmodelcache"
	kserveTypes "github.com/kserve/kserve/pkg/types"
	"github.com/kserve/kserve/pkg/utils"
)

const CaBundleVolumeName = "cabundle-cert"

// storageDownloadPair is one uri→path pair for the storage-initializer (multi-arg entrypoint).
type storageDownloadPair struct {
	uri  string
	path string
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
	modelUri := llmSvc.Spec.Model.URI.String()
	schema, _, sepFound := strings.Cut(modelUri, "://")

	if !sepFound {
		return fmt.Errorf("invalid model URI: %s", modelUri)
	}

	// Check if storage-initializer is explicitly disabled
	storageInitializerDisabled := llmSvc.Spec.StorageInitializer != nil &&
		llmSvc.Spec.StorageInitializer.Enabled != nil &&
		!*llmSvc.Spec.StorageInitializer.Enabled
	if storageInitializerDisabled {
		// Skip storage-initializer when explicitly disabled
		return nil
	}

	nativeModelExpress := containerName == mainContainerName && config.ModelExpress.native()

	// Rewrite model URI to use cached PVC when local model cache is active
	if _, ok := llmSvc.Labels[constants.LocalModelLabel]; ok && !nativeModelExpress {
		sourceUri, ok := llmSvc.Annotations[constants.LocalModelSourceUriAnnotationKey]
		if !ok {
			return fmt.Errorf("LLMInferenceService %s/%s: annotation %s not found", llmSvc.Namespace, llmSvc.Name, constants.LocalModelSourceUriAnnotationKey)
		}
		pvcName, ok := llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey]
		if !ok {
			return fmt.Errorf("LLMInferenceService %s/%s: annotation %s not found", llmSvc.Namespace, llmSvc.Name, constants.LocalModelPVCNameAnnotationKey)
		}
		if llmSvc.Spec.Model.Verification != nil {
			return fmt.Errorf("LLMInferenceService %s/%s: model digest verification is not supported when the model is served from the local model cache", llmSvc.Namespace, llmSvc.Name)
		}
		modelUri = localmodelcache.BuildCachedPVCURI(sourceUri, pvcName, modelUri)
		schema = "pvc"
	}

	// Digest verification is performed by the storage initializer. OCI sources (modelcar,
	// image volume) and native ModelExpress hf:// never run it, so fail closed rather than
	// deploying a model whose digest is silently not checked.
	if llmSvc.Spec.Model.Verification != nil {
		isOci := schema == "oci" || strings.HasPrefix(schema, "oci+")
		isNativeHF := nativeModelExpress && schema == "hf"
		if isOci || isNativeHF {
			return fmt.Errorf("LLMInferenceService %s/%s: model digest verification is not supported for this model source (OCI or native ModelExpress); remove spec.model.verification", llmSvc.Namespace, llmSvc.Name)
		}
	}

	var resolvedLoRAAdapters []resolvedLoRAAdapter
	var loraPairs []storageDownloadPair
	if attachLoRA {
		var err error
		resolvedLoRAAdapters, err = rewriteLoRAAdaptersFromLocalModelCache(ctx, r.Client, llmSvc, config.ResolvedLoRAAdapters)
		if err != nil {
			return fmt.Errorf("rewrite LoRA adapters from local model cache: %w", err)
		}
		loraPairs = collectLoRADownloadPairs(resolvedLoRAAdapters)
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
	verification := llmSvc.Spec.Model.Verification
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

	if verification != nil {
		utils.ApplyVerificationContainerConfig(
			initContainer,
			&verification.Digest,
		)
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

	if llmSvc.Spec.Model.Verification != nil {
		utils.ApplyVerificationContainerConfig(
			initC,
			&llmSvc.Spec.Model.Verification.Digest,
		)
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
