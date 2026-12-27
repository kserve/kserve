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

package v1beta1

import (
	"context"
	"fmt"
	"reflect"
	"strconv"

	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/localmodelcache"
	"github.com/kserve/kserve/pkg/utils"
	"github.com/kserve/kserve/pkg/validation"
)

// logger for the mutating webhook.
var mutatorLogger = logf.Log.WithName("inferenceservice-v1beta1-mutating-webhook")

// +kubebuilder:object:generate=false
// +k8s:openapi-gen=false

// InferenceServiceDefaulter is responsible for setting default values on the InferenceService
// when created or updated.
//
// NOTE: The +kubebuilder:object:generate=false marker prevents controller-gen from generating DeepCopy methods,
// as it is used only for temporary operations and does not need to be deeply copied.
type InferenceServiceDefaulter struct{}

// +kubebuilder:webhook:path=/mutate-inferenceservices,mutating=true,failurePolicy=fail,groups=serving.kserve.io,resources=inferenceservices,verbs=create;update,versions=v1beta1,name=inferenceservice.kserve-webhook-server.defaulter
var _ admission.Defaulter[*InferenceService] = &InferenceServiceDefaulter{}

func setResourceRequirementDefaults(config *InferenceServicesConfig, requirements *corev1.ResourceRequirements) {
	defaultResourceRequests := corev1.ResourceList{}
	defaultResourceLimits := corev1.ResourceList{}

	if config != nil {
		if config.Resource.CPURequest != "" {
			defaultResourceRequests[corev1.ResourceCPU] = resource.MustParse(config.Resource.CPURequest)
		}
		if config.Resource.MemoryRequest != "" {
			defaultResourceRequests[corev1.ResourceMemory] = resource.MustParse(config.Resource.MemoryRequest)
		}
		if config.Resource.CPULimit != "" {
			defaultResourceLimits[corev1.ResourceCPU] = resource.MustParse(config.Resource.CPULimit)
		}
		if config.Resource.MemoryLimit != "" {
			defaultResourceLimits[corev1.ResourceMemory] = resource.MustParse(config.Resource.MemoryLimit)
		}
	}
	if requirements.Requests == nil {
		requirements.Requests = corev1.ResourceList{}
	}
	for k, v := range defaultResourceRequests {
		if _, ok := requirements.Requests[k]; !ok {
			requirements.Requests[k] = v
		}
	}

	if requirements.Limits == nil {
		requirements.Limits = corev1.ResourceList{}
	}
	for k, v := range defaultResourceLimits {
		if _, ok := requirements.Limits[k]; !ok {
			requirements.Limits[k] = v
		}
	}

	logf.Log.Info("Setting default resource requirements ", "requests", requirements.Requests, "limits", requirements.Limits)
}

func (d *InferenceServiceDefaulter) Default(ctx context.Context, isvc *InferenceService) error {
	mutatorLogger.Info("Defaulting InferenceService", "namespace", isvc.Namespace, "isvc", isvc.Spec.Predictor)
	cfg, err := config.GetConfig()
	if err != nil {
		mutatorLogger.Error(err, "unable to set up client config")
		return err
	}
	clientSet, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		mutatorLogger.Error(err, "unable to create clientSet")
		return err
	}
	configMap, err := GetInferenceServiceConfigMap(ctx, clientSet)
	if err != nil {
		mutatorLogger.Error(err, "unable to get configmap", "name", constants.InferenceServiceConfigMapName, "namespace", constants.KServeNamespace)
		return err
	}
	isvcConfig, err := NewInferenceServicesConfig(configMap)
	if err != nil {
		return err
	}
	deployConfig, err := NewDeployConfig(configMap)
	if err != nil {
		return err
	}
	localModelConfig, err := NewLocalModelConfig(configMap)
	if err != nil {
		return err
	}
	securityConfig, err := NewSecurityConfig(configMap)
	if err != nil {
		return err
	}

	_, localModelDisabledForIsvc := isvc.Annotations[constants.DisableLocalModelKey]
	var models *v1alpha1.LocalModelCacheList
	var nsModels *v1alpha1.LocalModelNamespaceCacheList
	if !localModelDisabledForIsvc && localModelConfig.Enabled {
		modelScheme := runtime.NewScheme()
		if err := v1alpha1.AddToScheme(modelScheme); err != nil {
			return err
		}
		var c client.Client
		if c, err = client.New(cfg, client.Options{Scheme: modelScheme}); err != nil {
			mutatorLogger.Error(err, "Failed to start client")
			return err
		}
		models = &v1alpha1.LocalModelCacheList{}
		if err := c.List(ctx, models); err != nil {
			mutatorLogger.Error(err, "Cannot List local models")
			return err
		}
		// List namespace-scoped LocalModelNamespaceCache in the ISVC's namespace
		nsModels = &v1alpha1.LocalModelNamespaceCacheList{}
		if err := c.List(ctx, nsModels, client.InNamespace(isvc.Namespace)); err != nil {
			mutatorLogger.Error(err, "Cannot List namespace-scoped local models", "namespace", isvc.Namespace)
			return err
		}
	}

	isvc.DefaultInferenceService(isvcConfig, deployConfig, securityConfig, models, nsModels)
	return nil
}

func (isvc *InferenceService) DefaultInferenceService(config *InferenceServicesConfig, deployConfig *DeployConfig, securityConfig *SecurityConfig, models *v1alpha1.LocalModelCacheList, nsModels *v1alpha1.LocalModelNamespaceCacheList) {
	if isvc.Spec.Tracing != nil {
		isvc.Spec.Tracing.Default()
	}

	deploymentMode, ok := isvc.Annotations[constants.DeploymentMode]

	// Normalize deprecated annotation values
	if ok {
		if deploymentMode == string(constants.LegacyRawDeployment) {
			isvc.Annotations[constants.DeploymentMode] = string(constants.Standard)
			deploymentMode = string(constants.Standard)
		}
		if deploymentMode == string(constants.LegacyServerless) {
			isvc.Annotations[constants.DeploymentMode] = string(constants.Knative)
			deploymentMode = string(constants.Knative)
		}
	}

	if !ok && deployConfig != nil {
		if deployConfig.DefaultDeploymentMode == string(constants.ModelMeshDeployment) ||
			deployConfig.DefaultDeploymentMode == string(constants.Standard) {
			if isvc.Annotations == nil {
				isvc.Annotations = map[string]string{}
			}
			isvc.Annotations[constants.DeploymentMode] = deployConfig.DefaultDeploymentMode
		}
	}
	components := []Component{isvc.Spec.Transformer, isvc.Spec.Explainer}
	if !ok || deploymentMode != string(constants.ModelMeshDeployment) {
		// Only attempt to assign runtimes and apply defaulting logic for non-modelmesh predictors
		isvc.setPredictorModelDefaults()
		components = append(components, &isvc.Spec.Predictor)
	} else {
		// If this is a modelmesh predictor, we still want to do "Exactly One" validation.
		if err := validateExactlyOneImplementation(&isvc.Spec.Predictor); err != nil {
			mutatorLogger.Error(ExactlyOneErrorFor(&isvc.Spec.Predictor), "Missing component implementation")
		}
	}

	for _, component := range components {
		if !reflect.ValueOf(component).IsNil() {
			if err := validateExactlyOneImplementation(component); err != nil {
				mutatorLogger.Error(ExactlyOneErrorFor(component), "Missing component implementation")
			} else {
				component.GetImplementation().Default(config)
				component.GetExtensions().Default(config)
			}
		}
	}

	isvc.setLocalModelLabel(models, nsModels)
	if securityConfig != nil && !securityConfig.AutoMountServiceAccountToken {
		disableAutomountServiceAccountToken(isvc)
	}
}

// disableAutomountServiceAccountToken sets AutomountServiceAccountToken to be false
// Usually serving runtimes do not need access to kubernetes apiserver, so we set it to false by default.
// This can be overridden by setting AutomountServiceAccountToken to true in the InferenceService spec
func disableAutomountServiceAccountToken(isvc *InferenceService) {
	if isvc.Spec.Predictor.AutomountServiceAccountToken == nil {
		isvc.Spec.Predictor.AutomountServiceAccountToken = proto.Bool(false)
	}
	if isvc.Spec.Transformer != nil && isvc.Spec.Transformer.AutomountServiceAccountToken == nil {
		isvc.Spec.Transformer.AutomountServiceAccountToken = proto.Bool(false)
	}
	if isvc.Spec.Explainer != nil && isvc.Spec.Explainer.AutomountServiceAccountToken == nil {
		isvc.Spec.Explainer.AutomountServiceAccountToken = proto.Bool(false)
	}
}

func (isvc *InferenceService) setPredictorModelDefaults() {
	switch {
	case isvc.Spec.Predictor.SKLearn != nil:
		isvc.assignSKLearnRuntime()

	case isvc.Spec.Predictor.Tensorflow != nil:
		isvc.assignTensorflowRuntime()

	case isvc.Spec.Predictor.XGBoost != nil:
		isvc.assignXGBoostRuntime()

	case isvc.Spec.Predictor.PyTorch != nil:
		isvc.assignPyTorchRuntime()

	case isvc.Spec.Predictor.Triton != nil:
		isvc.assignTritonRuntime()

	case isvc.Spec.Predictor.ONNX != nil:
		isvc.assignONNXRuntime()

	case isvc.Spec.Predictor.HuggingFace != nil:
		isvc.assignHuggingFaceRuntime()

	case isvc.Spec.Predictor.PMML != nil:
		isvc.assignPMMLRuntime()

	case isvc.Spec.Predictor.LightGBM != nil:
		isvc.assignLightGBMRuntime()

	case isvc.Spec.Predictor.Paddle != nil:
		isvc.assignPaddleRuntime()
	}

	if isvc.Spec.Predictor.Model != nil {
		// set 'v2' as default protocol version for triton and vllm servers
		if isvc.Spec.Predictor.Model.ProtocolVersion == nil &&
			(isvc.Spec.Predictor.Model.ModelFormat.Name == constants.SupportedModelTriton ||
				isvc.Spec.Predictor.Model.ModelFormat.Name == constants.SupportedModelVLLM) {
			protocolV2 := constants.ProtocolV2
			isvc.Spec.Predictor.Model.ProtocolVersion = &protocolV2
		}

		// Add framework annotation from modelFormat
		if isvc.Spec.Predictor.Model.ModelFormat.Name != "" {
			modelFormat := isvc.Spec.Predictor.Model.ModelFormat.Name
			if isvc.Annotations == nil {
				isvc.Annotations = make(map[string]string)
			}
			// Only set if not already present (allow user override)
			if _, exists := isvc.Annotations[constants.ModelFormatAnnotationKey]; !exists {
				isvc.Annotations[constants.ModelFormatAnnotationKey] = modelFormat
			}
		}
	}
}

func (isvc *InferenceService) assignSKLearnRuntime() {
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelSKLearn},
		PredictorExtensionSpec: isvc.Spec.Predictor.SKLearn.PredictorExtensionSpec,
	}
	// remove sklearn spec
	isvc.Spec.Predictor.SKLearn = nil
}

func (isvc *InferenceService) assignTensorflowRuntime() {
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelTensorflow},
		PredictorExtensionSpec: isvc.Spec.Predictor.Tensorflow.PredictorExtensionSpec,
	}
	// remove tensorflow spec
	isvc.Spec.Predictor.Tensorflow = nil
}

func (isvc *InferenceService) assignXGBoostRuntime() {
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelXGBoost},
		PredictorExtensionSpec: isvc.Spec.Predictor.XGBoost.PredictorExtensionSpec,
	}
	// remove xgboost spec
	isvc.Spec.Predictor.XGBoost = nil
}

func (isvc *InferenceService) assignPyTorchRuntime() {
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelPyTorch},
		PredictorExtensionSpec: isvc.Spec.Predictor.PyTorch.PredictorExtensionSpec,
	}
	// remove pytorch spec
	isvc.Spec.Predictor.PyTorch = nil
}

func (isvc *InferenceService) assignTritonRuntime() {
	// assign protocol version 'v2' if not provided for backward compatibility
	if isvc.Spec.Predictor.Triton.ProtocolVersion == nil {
		protocolV2 := constants.ProtocolV2
		isvc.Spec.Predictor.Triton.ProtocolVersion = &protocolV2
	}
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelTriton},
		PredictorExtensionSpec: isvc.Spec.Predictor.Triton.PredictorExtensionSpec,
	}
	// remove triton spec
	isvc.Spec.Predictor.Triton = nil
}

func (isvc *InferenceService) assignONNXRuntime() {
	// assign protocol version 'v2' if not provided for backward compatibility
	if isvc.Spec.Predictor.ONNX.ProtocolVersion == nil {
		protocolV2 := constants.ProtocolV2
		isvc.Spec.Predictor.ONNX.ProtocolVersion = &protocolV2
	}
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelONNX},
		PredictorExtensionSpec: isvc.Spec.Predictor.ONNX.PredictorExtensionSpec,
	}
	// remove onnx spec
	isvc.Spec.Predictor.ONNX = nil
}

func (isvc *InferenceService) assignHuggingFaceRuntime() {
	// assign protocol version 'v2' if not provided for backward compatibility
	if isvc.Spec.Predictor.HuggingFace.ProtocolVersion == nil {
		protocolV2 := constants.ProtocolV2
		isvc.Spec.Predictor.HuggingFace.ProtocolVersion = &protocolV2
	}
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelHuggingFace},
		PredictorExtensionSpec: isvc.Spec.Predictor.HuggingFace.PredictorExtensionSpec,
	}
	// remove huggingface spec
	isvc.Spec.Predictor.HuggingFace = nil
}

func (isvc *InferenceService) assignPMMLRuntime() {
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelPMML},
		PredictorExtensionSpec: isvc.Spec.Predictor.PMML.PredictorExtensionSpec,
	}
	// remove pmml spec
	isvc.Spec.Predictor.PMML = nil
}

func (isvc *InferenceService) assignLightGBMRuntime() {
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelLightGBM},
		PredictorExtensionSpec: isvc.Spec.Predictor.LightGBM.PredictorExtensionSpec,
	}
	// remove lightgbm spec
	isvc.Spec.Predictor.LightGBM = nil
}

func (isvc *InferenceService) assignPaddleRuntime() {
	isvc.Spec.Predictor.Model = &ModelSpec{
		ModelFormat:            ModelFormat{Name: constants.SupportedModelPaddle},
		PredictorExtensionSpec: isvc.Spec.Predictor.Paddle.PredictorExtensionSpec,
	}
	// remove paddle spec
	isvc.Spec.Predictor.Paddle = nil
}

func (isvc *InferenceService) SetRuntimeDefaults(runtimeAnnotations map[string]string) {
	// Try annotation-based approach first (new way)
	serverType, exists := runtimeAnnotations[constants.ServerTypeAnnotationKey]

	// Fallback to runtime name-based approach for backward compatibility (old way)
	if !exists && isvc.Spec.Predictor.Model.Runtime != nil {
		serverType = constants.GetServerTypeFromRuntimeName(*isvc.Spec.Predictor.Model.Runtime)
	}

	// Apply server-specific defaults based on server type
	switch serverType {
	case constants.ServerTypeMLServer:
		isvc.SetMlServerDefaults()
	case constants.ServerTypeTritonServer:
		isvc.SetTritonDefaults()
	case constants.ServerTypeTorchServe:
		isvc.SetTorchServeDefaults()
	}
}

func (isvc *InferenceService) SetMlServerDefaults() {
	// set 'v2' as default protocol version for mlserver
	if isvc.Spec.Predictor.Model.ProtocolVersion == nil {
		protocolV2 := constants.ProtocolV2
		isvc.Spec.Predictor.Model.ProtocolVersion = &protocolV2
	}
	// set environment variables based on storage uri
	if isvc.Spec.Predictor.Model.StorageURI == nil && isvc.Spec.Predictor.Model.Storage == nil {
		isvc.Spec.Predictor.Model.Env = utils.AppendEnvVarIfNotExists(isvc.Spec.Predictor.Model.Env,
			corev1.EnvVar{
				Name:  constants.MLServerLoadModelsStartupEnv,
				Value: strconv.FormatBool(false),
			},
		)
	} else {
		isvc.Spec.Predictor.Model.Env = utils.AppendEnvVarIfNotExists(isvc.Spec.Predictor.Model.Env,
			corev1.EnvVar{
				Name:  constants.MLServerModelNameEnv,
				Value: isvc.Name,
			},
			corev1.EnvVar{
				Name:  constants.MLServerModelURIEnv,
				Value: constants.DefaultModelLocalMountPath,
			},
		)
	}
	// set model class as label (used by runtime template for MLSERVER_MODEL_IMPLEMENTATION)
	modelClass := constants.MLServerModelClassSKLearn
	switch isvc.Spec.Predictor.Model.ModelFormat.Name {
	case constants.SupportedModelXGBoost:
		modelClass = constants.MLServerModelClassXGBoost
	case constants.SupportedModelLightGBM:
		modelClass = constants.MLServerModelClassLightGBM
	case constants.SupportedModelMLFlow:
		modelClass = constants.MLServerModelClassMLFlow
	}
	if isvc.Labels == nil {
		isvc.Labels = map[string]string{constants.ModelClassLabel: modelClass}
	} else {
		isvc.Labels[constants.ModelClassLabel] = modelClass
	}
}

func (isvc *InferenceService) SetTorchServeDefaults() {
	// set 'v1' as default protocol version for torchserve
	if isvc.Spec.Predictor.Model.ProtocolVersion == nil {
		protocolV1 := constants.ProtocolV1
		isvc.Spec.Predictor.Model.ProtocolVersion = &protocolV1
	}
	// set torchserve service envelope based on protocol version
	if isvc.Labels == nil {
		isvc.Labels = map[string]string{constants.ServiceEnvelope: constants.ServiceEnvelopeKServe}
	} else {
		isvc.Labels[constants.ServiceEnvelope] = constants.ServiceEnvelopeKServe
	}
	if (constants.ProtocolV2 == *isvc.Spec.Predictor.Model.ProtocolVersion) || (constants.ProtocolGRPCV2 == *isvc.Spec.Predictor.Model.ProtocolVersion) {
		isvc.Labels[constants.ServiceEnvelope] = constants.ServiceEnvelopeKServeV2
	}

	// set torchserve env variable "PROTOCOL_VERSION" based on ProtocolVersion
	isvc.Spec.Predictor.Model.Env = append(isvc.Spec.Predictor.Model.Env,
		corev1.EnvVar{
			Name:  constants.ProtocolVersionENV,
			Value: string(*isvc.Spec.Predictor.Model.ProtocolVersion),
		})
}

func (isvc *InferenceService) SetTritonDefaults() {
	// set 'v2' as default protocol version for triton server
	if isvc.Spec.Predictor.Model.ProtocolVersion == nil {
		protocolV2 := constants.ProtocolV2
		isvc.Spec.Predictor.Model.ProtocolVersion = &protocolV2
	}
	// set model-control-model arg to 'explicit' if storage uri is nil
	if isvc.Spec.Predictor.Model.StorageURI == nil && isvc.Spec.Predictor.Model.Storage == nil {
		isvc.Spec.Predictor.Model.Args = append(isvc.Spec.Predictor.Model.Args,
			fmt.Sprintf("%s=%s", "--model-control-mode", "explicit"))
	}
}

// Helper function to remove local model cache internal labels and annotations
func deleteLocalModelMetadata(isvc *InferenceService) {
	if isvc.Labels != nil {
		delete(isvc.Labels, constants.LocalModelLabel)
		delete(isvc.Labels, constants.LocalModelNamespaceLabel)
	}
	if isvc.Annotations != nil {
		delete(isvc.Annotations, constants.LocalModelSourceUriAnnotationKey)
		delete(isvc.Annotations, constants.LocalModelPVCNameAnnotationKey)
		delete(isvc.Annotations, constants.LocalModelCachePolicyInternalAnnotationKey)
		delete(isvc.Annotations, constants.LocalModelCacheWaitIntentInternalAnnotationKey)
	}
}

// setLocalModelLabel sets local model labels on the ISVC if a matching cache exists.
// Namespace-scoped LocalModelNamespaceCache takes precedence over cluster-scoped LocalModelCache.
//
// The per-workload policy (serving.kserve.io/local-model-cache-policy) decides
// how a not-ready shared-PVC cache is treated: with the default
// FallbackToSource the ISVC follows the #6590 semantics (never bound to a
// not-ready shared-PVC cache, released from a bound cache once its import
// record for the current claim is gone); with CacheRequired the ISVC may be
// bound to a not-ready shared-PVC cache as a fail-closed wait intent, and the
// pod mutator keeps serving gated on the cache's import record for the current
// claim instead of its Ready condition. The resolved policy is mirrored onto
// the internal policy annotation so it propagates to the serving pod.
func (isvc *InferenceService) setLocalModelLabel(models *v1alpha1.LocalModelCacheList, nsModels *v1alpha1.LocalModelNamespaceCacheList) {
	var predictor ComponentImplementation
	if predictor = isvc.Spec.Predictor.GetImplementation(); predictor == nil {
		return
	}
	if predictor.GetStorageUri() == nil {
		return
	}
	isvcStorageUri := *isvc.Spec.Predictor.GetImplementation().GetStorageUri()
	isvcNodeGroup, isvcNodeGroupExists := isvc.Annotations[constants.NodeGroupAnnotationKey]

	// A malformed non-empty value is already rejected by admission validation;
	// reading it as CacheRequired here keeps the defaulter fail-closed instead
	// of silently falling back to a source download.
	cacheRequired, _ := validation.LocalModelCachePolicyRequired(isvc.Annotations)

	// Selection is deterministic and binding-aware (see
	// localmodelcache.MatchCacheForURI): a cache the ISVC is already bound to
	// keeps winning while it still matches the storage URI, otherwise ready
	// shared-PVC caches are preferred over node-local caches, and the oldest
	// cache breaks ties (independent of API list order). For a CacheRequired
	// ISVC a not-ready shared-PVC cache may be matched for an unbound ISVC as a
	// fail-closed wait intent: the binding records the intent to serve from
	// that cache, and the pod mutator gates pods on the cache's import record
	// for the current claim, so the workload never falls back to downloading
	// from its original source URI.
	match := localmodelcache.MatchCacheForURI(v1alpha1.LocalModelCacheSelection{
		StorageURI:      isvcStorageUri,
		NodeGroup:       isvcNodeGroup,
		NodeGroupExists: isvcNodeGroupExists,
		BoundCache:      isvc.Labels[constants.LocalModelLabel],
		BoundNamespace:  isvc.Labels[constants.LocalModelNamespaceLabel],
		CacheRequired:   cacheRequired,
	}, models, nsModels)
	if match == nil {
		deleteLocalModelMetadata(isvc)
		if cacheRequired {
			// Preserve the opt-in when no cache matches: without the internal
			// policy annotation the pod mutator would let the predictor fall
			// back to downloading from the original source URI, silently
			// dropping the user's CacheRequired intent. The annotation holds
			// the pod until the local model cache reconciler re-runs this
			// selection and binds the InferenceService once a matching cache
			// appears (no edit of the service required).
			setLocalModelCachePolicyInternalAnnotation(isvc, cacheRequired)
		}
		return
	}

	if isvc.Labels == nil {
		isvc.Labels = make(map[string]string)
	}
	if isvc.Annotations == nil {
		isvc.Annotations = make(map[string]string)
	}
	isvc.Labels[constants.LocalModelLabel] = match.Cache
	if match.Namespace != "" {
		isvc.Labels[constants.LocalModelNamespaceLabel] = match.Namespace
	} else {
		// Cluster-scoped bindings must not carry the namespace label.
		delete(isvc.Labels, constants.LocalModelNamespaceLabel)
	}
	isvc.Annotations[constants.LocalModelSourceUriAnnotationKey] = match.SourceURI
	isvc.Annotations[constants.LocalModelPVCNameAnnotationKey] = match.PVCName
	setLocalModelCachePolicyInternalAnnotation(isvc, cacheRequired)
	// A binding to a not-yet-Ready shared-PVC cache is only a wait intent: the
	// service has never served from the cache's current claim. The annotation
	// is carried to the pod template, where the pod mutator holds the pods
	// until the cache reports Ready, and the cache reconciler clears it once
	// the selection resolves to a servable cache (and does not count the
	// service as a consumer blocking re-import of the claim while set).
	// The bound fast-path in SelectLocalModelNamespaceCache cannot report the
	// intent on a re-run, so a CacheRequired binding whose shared-PVC cache is
	// still importing (neither Ready, nor an import record attesting a usable
	// copy on the current claim) keeps the intent: without this, the first
	// re-run of the selection (e.g. from the cache reconciler) would release a
	// still-waiting workload before its cache ever turned Ready.
	// The intent is also sticky through a blocked re-import (not Ready with
	// the old import record still on the claim): a workload still waiting must
	// not become a consumer of that record, because it would then block the
	// replacement import it is waiting for. It is released only when the cache
	// reports Ready; once cleared it is never re-added, since a workload that
	// served from the record legitimately counts as a consumer.
	hadWaitIntent := isvc.Annotations[constants.LocalModelCacheWaitIntentInternalAnnotationKey] == constants.LocalModelCacheWaitIntentValue
	waitIntent := match.WaitIntent || sharedPVCCacheStillImporting(match, nsModels) ||
		(hadWaitIntent && sharedPVCCacheNotReady(match, nsModels))
	if waitIntent {
		isvc.Annotations[constants.LocalModelCacheWaitIntentInternalAnnotationKey] = constants.LocalModelCacheWaitIntentValue
	} else {
		delete(isvc.Annotations, constants.LocalModelCacheWaitIntentInternalAnnotationKey)
	}

	mutatorLogger.Info("LocalModelCache found", "model", match.Cache, "modelNamespace", match.Namespace, "isvcNamespace", isvc.Namespace, "isvc", isvc.Name)
}

// sharedPVCCacheStillImporting reports whether match refers to a
// namespace-scoped shared-PVC cache that a CacheRequired workload is bound to
// while it is still importing: not Ready and with no import record attesting
// a usable copy on the current claim. A binding to such a cache began as a
// wait intent; the bound fast-path in SelectLocalModelNamespaceCache returns
// early without re-classifying it, so re-runs of the selection (defaulting
// through an unrelated edit, or the cache reconciler's rebind) consult the
// cache directly to keep the intent. Once a record appears the intent is no
// longer held by this helper: pods of a bound workload are admitted by the
// record. A workload that has not served yet keeps the intent through the
// sticky clause in setLocalModelLabel until the cache is Ready, so it counts
// as a consumer only after it actually used the claim.
func sharedPVCCacheStillImporting(match *localmodelcache.CacheEntry, nsModels *v1alpha1.LocalModelNamespaceCacheList) bool {
	return sharedPVCCacheNotReady(match, nsModels) && !sharedPVCCacheHoldsImportRecord(match, nsModels)
}

// sharedPVCCacheNotReady reports whether match refers to the namespace-scoped
// shared-PVC cache in nsModels and that cache is not Ready to serve.
func sharedPVCCacheNotReady(match *localmodelcache.CacheEntry, nsModels *v1alpha1.LocalModelNamespaceCacheList) bool {
	if match == nil || match.Namespace == "" || nsModels == nil {
		return false
	}
	for i := range nsModels.Items {
		c := &nsModels.Items[i]
		if c.Name != match.Cache || c.Namespace != match.Namespace {
			continue
		}
		return c.Spec.SharedPVCMode() && !c.IsReady()
	}
	return false
}

// sharedPVCCacheHoldsImportRecord reports whether the namespace-scoped cache
// match refers to carries an import record, regardless of which claim it
// attests (the caller already holds a binding to this cache for the current
// claim; the bound fast-path re-run only observes the cache's own state).
func sharedPVCCacheHoldsImportRecord(match *localmodelcache.CacheEntry, nsModels *v1alpha1.LocalModelNamespaceCacheList) bool {
	if match == nil || match.Namespace == "" || nsModels == nil {
		return false
	}
	for i := range nsModels.Items {
		c := &nsModels.Items[i]
		if c.Name == match.Cache && c.Namespace == match.Namespace {
			return c.Status.SharedPVCImport != nil
		}
	}
	return false
}

// setLocalModelCachePolicyInternalAnnotation mirrors the resolved
// local-model-cache-policy onto the internal annotation consumed by the pod
// mutator. Setting it unconditionally (not only for CacheRequired) makes the
// propagated value authoritative for the pod even if the user later edits the
// public annotation on the object without going through defaulting again.
func setLocalModelCachePolicyInternalAnnotation(isvc *InferenceService, cacheRequired bool) {
	if isvc.Annotations == nil {
		isvc.Annotations = make(map[string]string)
	}
	if cacheRequired {
		isvc.Annotations[constants.LocalModelCachePolicyInternalAnnotationKey] = constants.LocalModelCachePolicyCacheRequired
	} else {
		isvc.Annotations[constants.LocalModelCachePolicyInternalAnnotationKey] = constants.LocalModelCachePolicyFallbackToSource
	}
}

// RefreshLocalModelCacheBinding re-runs the admission defaulter's local model
// cache selection on an InferenceService outside the webhook, for
// reconcile-time re-binding. A CacheRequired InferenceService created before
// its matching cache existed stays unbound at admission; the local model cache
// reconciler calls this once a matching cache appears (or leaves the wait
// intent) and persists the metadata change, so the service recovers without an
// edit. Callers that re-run the selection on an object fetched from the API
// must persist only the metadata this function changed.
func (isvc *InferenceService) RefreshLocalModelCacheBinding(models *v1alpha1.LocalModelCacheList, nsModels *v1alpha1.LocalModelNamespaceCacheList) {
	isvc.setLocalModelLabel(models, nsModels)
}
