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

package utils

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"github.com/pkg/errors"
	goerrors "github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	kserveutils "github.com/kserve/kserve/pkg/utils"
	"github.com/kserve/kserve/pkg/webhook/admission/pod"
)

// Constants
var (
	SupportedStorageURIPrefixList = []string{"gs://", "s3://", "pvc://", "file://", "https://", "http://", "hdfs://", "webhdfs://", "oci://", "oci+native://", "oci+fetch://", "oci+csi://", "hf://"}
)

const (
	AzureBlobURL      = "blob.core.windows.net"
	AzureBlobURIRegEx = "https://(.+?).blob.core.windows.net/(.+)"
)

// IsMMSPredictor Only enable MMS predictor when predictor config sets MMS to true and neither
// storage uri nor storage spec is set
func IsMMSPredictor(predictor *v1beta1.PredictorSpec) bool {
	if len(predictor.Containers) > 0 {
		container := predictor.Containers[0]
		for _, envVar := range container.Env {
			if envVar.Name == constants.CustomSpecMultiModelServerEnvVarKey && envVar.Value == "true" {
				return true
			}
		}
		return false
	} else {
		impl := predictor.GetImplementation()
		hasStorageUri := impl.GetStorageUri() != nil
		hasStorageSpec := impl.GetStorageSpec() != nil
		hasStorageUris := len(predictor.StorageUris) > 0

		// HuggingFace supports model ID without storage initializer, but it should not be a multi-model server.
		if predictor.HuggingFace != nil || (predictor.Model != nil && predictor.Model.ModelFormat.Name == "huggingface") {
			return false
		}

		// Only consider MMS if there are no storage URIs (singular or plural) and no storage spec
		return !hasStorageUri && !hasStorageSpec && !hasStorageUris
	}
}

func IsMemoryResourceAvailable(isvc *v1beta1.InferenceService, totalReqMemory resource.Quantity) bool {
	if isvc.Spec.Predictor.GetExtensions() == nil || len(isvc.Spec.Predictor.GetImplementations()) == 0 {
		return false
	}

	container := isvc.Spec.Predictor.GetImplementation().GetContainer(isvc.ObjectMeta, isvc.Spec.Predictor.GetExtensions(), nil)

	predictorMemoryLimit := container.Resources.Limits.Memory()
	return predictorMemoryLimit.Cmp(totalReqMemory) >= 0
}

func getModelNameFromArgs(args []string) string {
	modelName := ""
	for i, arg := range args {
		if strings.HasPrefix(arg, constants.ArgumentModelName) {
			// Case 1: ["--model-name=<model-name>"]
			modelNameValueArr := strings.Split(arg, "=")
			if len(modelNameValueArr) == 2 {
				modelName = modelNameValueArr[1]
			}
			// Case 2: ["--model-name", "<model-name>"]
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
				modelName = args[i+1]
			}
		}
	}
	return modelName
}

// GetModelName returns the model name for single model serving case
func GetModelName(isvc *v1beta1.InferenceService) string {
	// Return model name from args for KServe custom model server if transformer presents
	if isvc.Spec.Transformer != nil && len(isvc.Spec.Transformer.Containers) > 0 {
		modelName := getModelNameFromArgs(isvc.Spec.Transformer.Containers[0].Args)
		if modelName != "" {
			return modelName
		}
	}
	if isvc.Spec.Predictor.Model != nil {
		// Return model name from env variable for MLServer
		for _, env := range isvc.Spec.Predictor.Model.Env {
			if env.Name == constants.MLServerModelNameEnv {
				return env.Value
			}
		}
		// Return model name from args for tfserving or KServe model server
		modelName := getModelNameFromArgs(isvc.Spec.Predictor.Model.Args)
		if modelName != "" {
			return modelName
		}
	} else if len(isvc.Spec.Predictor.Containers) > 0 {
		// Return model name from args for KServe custom model server
		modelName := getModelNameFromArgs(isvc.Spec.Predictor.Containers[0].Args)
		if modelName != "" {
			return modelName
		}
	}
	// Return isvc name if model name is not found
	return isvc.Name
}

// GetPredictorEndpoint returns the predictor endpoint if status.address.url is not nil else returns empty string with error.
func GetPredictorEndpoint(ctx context.Context, client client.Client, isvc *v1beta1.InferenceService) (string, error) {
	if isvc.Status.Address != nil && isvc.Status.Address.URL != nil {
		hostName := isvc.Status.Address.URL.String()
		path := ""
		modelName := GetModelName(isvc)
		if isvc.Spec.Transformer != nil {
			protocol := isvc.Spec.Transformer.GetImplementation().GetProtocol()
			switch protocol {
			case constants.ProtocolV1:
				path = constants.PredictPath(modelName, constants.ProtocolV1)
			case constants.ProtocolV2:
				path = constants.PredictPath(modelName, constants.ProtocolV2)
			}
		} else if !IsMMSPredictor(&isvc.Spec.Predictor) {
			predictorImplementation := isvc.Spec.Predictor.GetImplementation()
			protocol := predictorImplementation.GetProtocol()

			if modelSpec, ok := predictorImplementation.(*v1beta1.ModelSpec); ok {
				if modelSpec.Runtime != nil {
					// When a Runtime is specified, and there is no protocol specified
					// in the ISVC, the protocol cannot imply to be V1. The protocol
					// needs to be extracted from the Runtime.

					runtime, _, err, _ := GetServingRuntime(ctx, client, *modelSpec.Runtime, isvc.Namespace)
					if err != nil {
						return "", err
					}

					// If the runtime has protocol versions, use the first one supported by IG.
					// Otherwise, assume Protocol V1.
					if len(runtime.ProtocolVersions) != 0 {
						found := false
						for _, pversion := range runtime.ProtocolVersions {
							if pversion == constants.ProtocolV1 || pversion == constants.ProtocolV2 {
								protocol = pversion
								found = true
								break
							}
						}

						if !found {
							return "", errors.New("the runtime does not support a protocol compatible with Inference Graphs")
						}
					}
				}

				// else {
				//   Notice that when using auto-selection (i.e. Runtime is nil), the
				//   ISVC is assumed to be protocol v1. Thus, for auto-select, a runtime
				//   will only match if it lists protocol v1 as supported. In this case,
				//   the code above (protocol := predictorImplementation.GetProtocol()) would
				//   already get the right protocol to configure in the InferenceGraph.
				// }
			}

			switch protocol {
			case constants.ProtocolV1:
				path = constants.PredictPath(modelName, constants.ProtocolV1)
			case constants.ProtocolV2:
				path = constants.PredictPath(modelName, constants.ProtocolV2)
			}
		}
		return fmt.Sprintf("%s%s", hostName, path), nil
	} else {
		return "", goerrors.Errorf("service %s is not ready", isvc.Name)
	}
}

/*
GetDeploymentMode returns the current deployment mode, supports Knative and Standard
case 1: no serving.kserve.org/deploymentMode annotation

	return config.deploy.defaultDeploymentMode

case 2: serving.kserve.org/deploymentMode is set

	        if the mode is "Standard", "Knative" or "ModelMesh", return it.
			else return config.deploy.defaultDeploymentMode
*/
func GetDeploymentMode(statusDeploymentMode string, annotations map[string]string, deployConfig *v1beta1.DeployConfig) constants.DeploymentModeType {
	// First priority is the deploymentMode recorded in the status
	if len(statusDeploymentMode) != 0 {
		return constants.ParseDeploymentMode(statusDeploymentMode)
	}

	// Second priority, if the status doesn't have the deploymentMode recorded, is explicit annotations
	deploymentMode, ok := annotations[constants.DeploymentMode]
	if deploymentMode == string(constants.LegacyRawDeployment) {
		// LegacyRawDeployment is deprecated, so we treat it as Standard
		deploymentMode = string(constants.Standard)
	}
	if deploymentMode == string(constants.LegacyServerless) {
		// LegacyServerless is deprecated, so we treat it as Knative
		deploymentMode = string(constants.Knative)
	}
	if ok && (deploymentMode == string(constants.Standard) ||
		deploymentMode == string(constants.Knative) ||
		deploymentMode == string(constants.ModelMeshDeployment)) {
		return constants.DeploymentModeType(deploymentMode)
	}

	// Finally, if an InferenceService is being created and does not explicitly specify a DeploymentMode
	return constants.DeploymentModeType(deployConfig.DefaultDeploymentMode)
}

// MergeRuntimeContainers merges the runtime Container with the InferenceService Container,
// allowing users to override runtime container settings from the predictor spec.
// Args from the ISVC take precedence: any runtime flag that the ISVC also sets is
// removed before concatenation so the final list contains no duplicate flags.
func MergeRuntimeContainers(runtimeContainer *corev1.Container, isvcContainer *corev1.Container) (*corev1.Container, error) {
	merged, err := kserveutils.MergeContainerWithPatch(*runtimeContainer, *isvcContainer)
	if err != nil {
		return nil, err
	}

	merged.Args = mergeArgs(runtimeContainer.Args, isvcContainer.Args)

	return &merged, nil
}

// mergeArgs concatenates runtime and ISVC args, removing any runtime flags
// that the ISVC also sets so the ISVC value takes precedence without duplicates.
func mergeArgs(runtimeArgs, isvcArgs []string) []string {
	overridden := flagNames(isvcArgs)

	var merged []string
	for i := 0; i < len(runtimeArgs); i++ {
		name := flagName(runtimeArgs[i])
		if name != "" && overridden[name] {
			if !strings.Contains(runtimeArgs[i], "=") && i+1 < len(runtimeArgs) && !strings.HasPrefix(runtimeArgs[i+1], "-") {
				i++
			}
			continue
		}
		merged = append(merged, runtimeArgs[i])
	}
	return append(merged, isvcArgs...)
}

// GetArgValue extracts the value for a CLI flag from an args slice.
// It handles both "--flag value" (two elements) and "--flag=value" (single element) forms.
// A flag that is last in the slice, or immediately followed by another flag, has no value.
func GetArgValue(args []string, flag string) (string, bool) {
	var lastVal string
	found := false
	for i, arg := range args {
		if arg == flag && i+1 < len(args) && !isFlag(args[i+1]) {
			lastVal = args[i+1]
			found = true
		}
		if after, ok := strings.CutPrefix(arg, flag+"="); ok {
			lastVal = after
			found = true
		}
	}
	return lastVal, found
}

// SetArgValue replaces every occurrence of a flag in an args slice, or appends
// it if absent. It handles both two-element and "=" forms. A flag with no value
// - last in the slice, or immediately followed by another flag - has the value
// inserted after it rather than overwriting the next element.
func SetArgValue(args []string, flag, value string) []string {
	found := false
	// Indexed rather than range: inserting may reallocate, and range would keep
	// iterating the original backing array.
	for i := 0; i < len(args); i++ {
		if args[i] == flag {
			if i+1 < len(args) && !isFlag(args[i+1]) {
				args[i+1] = value
			} else {
				args = slices.Insert(args, i+1, value)
			}
			i++ // skip the value we just wrote
			found = true
			continue
		}
		if strings.HasPrefix(args[i], flag+"=") {
			args[i] = flag + "=" + value
			found = true
		}
	}
	if found {
		return args
	}
	return append(args, flag, value)
}

// isFlag reports whether an arg is a flag rather than a value. A lone "-" and
// negative numbers are values, not flags.
func isFlag(arg string) bool {
	if !strings.HasPrefix(arg, "-") || arg == "-" {
		return false
	}
	_, err := strconv.ParseFloat(arg, 64)
	return err != nil
}

func flagName(arg string) string {
	if !strings.HasPrefix(arg, "-") {
		return ""
	}
	if idx := strings.Index(arg, "="); idx >= 0 {
		return arg[:idx]
	}
	return arg
}

func flagNames(args []string) map[string]bool {
	names := make(map[string]bool)
	for _, arg := range args {
		if name := flagName(arg); name != "" {
			names[name] = true
		}
	}
	return names
}

// MergePodSpec Merge the predictor PodSpec struct with the runtime PodSpec struct, allowing users
// to override runtime PodSpec settings from the predictor spec.
func MergePodSpec(runtimePodSpec *v1alpha1.ServingRuntimePodSpec, predictorPodSpec *v1beta1.PodSpec) (*corev1.PodSpec, error) {
	runtimePodSpecJson, err := json.Marshal(corev1.PodSpec{
		NodeSelector:     runtimePodSpec.NodeSelector,
		Affinity:         runtimePodSpec.Affinity,
		Tolerations:      runtimePodSpec.Tolerations,
		Volumes:          runtimePodSpec.Volumes,
		ImagePullSecrets: runtimePodSpec.ImagePullSecrets,
		SchedulerName:    runtimePodSpec.SchedulerName,
		RuntimeClassName: runtimePodSpec.RuntimeClassName,
		ResourceClaims:   runtimePodSpec.ResourceClaims,
	})
	if err != nil {
		return nil, err
	}

	// Use JSON Marshal/Unmarshal to merge PodSpec structs.
	overrides, err := json.Marshal(predictorPodSpec)
	if err != nil {
		return nil, err
	}

	corePodSpec := corev1.PodSpec{}
	jsonResult, err := strategicpatch.StrategicMergePatch(runtimePodSpecJson, overrides, corePodSpec)
	if err != nil {
		return nil, err
	}

	if err := json.Unmarshal(jsonResult, &corePodSpec); err != nil {
		return nil, err
	}

	return &corePodSpec, nil
}

// GetServingRuntime Get a ServingRuntime by name. First, ServingRuntimes in the given namespace will be checked.
// If a resource of the specified name is not found, then ClusterServingRuntimes will be checked.
// GetServingRuntime returns the ServingRuntimeSpec, annotations, error, and whether it's a ClusterServingRuntime
// Second value will be the runtime's metadata.annotations
// Fourth value will be true if the ServingRuntime is a ClusterServingRuntime
func GetServingRuntime(ctx context.Context, cl client.Client, name string, namespace string) (*v1alpha1.ServingRuntimeSpec, map[string]string, error, bool) {
	runtime := &v1alpha1.ServingRuntime{}
	err := cl.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, runtime)
	if err == nil {
		return &runtime.Spec, runtime.Annotations, nil, false
	} else if !apierrors.IsNotFound(err) {
		return nil, nil, err, false
	}

	clusterRuntime := &v1alpha1.ClusterServingRuntime{}
	err = cl.Get(ctx, client.ObjectKey{Name: name}, clusterRuntime)
	if err == nil {
		return &clusterRuntime.Spec, clusterRuntime.Annotations, nil, true
	} else if !apierrors.IsNotFound(err) && !apimeta.IsNoMatchError(err) {
		return nil, nil, err, false
	}
	return nil, nil, goerrors.New("No ServingRuntimes or ClusterServingRuntimes with the name: " + name), false
}

// ReplacePlaceholders replaces placeholders in the runtime container's string fields with
// values from the inferenceservice metadata. Values are inserted unchanged.
func ReplacePlaceholders(container *corev1.Container, meta metav1.ObjectMeta) error {
	data, err := json.Marshal(container)
	if err != nil {
		return err
	}
	var node any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&node); err != nil {
		return err
	}
	if node, err = renderPlaceholders(node, meta); err != nil {
		return err
	}
	if data, err = json.Marshal(node); err != nil {
		return err
	}
	rendered := corev1.Container{}
	if err := json.Unmarshal(data, &rendered); err != nil {
		return err
	}
	*container = rendered
	return nil
}

// renderPlaceholders renders each string on its own, so a template never sees JSON escapes.
// Map keys are rendered too, because resource names may hold placeholders.
func renderPlaceholders(node any, meta metav1.ObjectMeta) (any, error) {
	switch value := node.(type) {
	case map[string]any:
		rendered := make(map[string]any, len(value))
		for _, key := range slices.Sorted(maps.Keys(value)) {
			newKey, err := renderPlaceholder(key, meta)
			if err != nil {
				return nil, err
			}
			// A name written out, such as an override from the service, wins over a rendered one.
			if _, literal := value[newKey]; literal && newKey != key {
				continue
			}
			if rendered[newKey], err = renderPlaceholders(value[key], meta); err != nil {
				return nil, err
			}
		}
		return rendered, nil
	case []any:
		for i := range value {
			var err error
			if value[i], err = renderPlaceholders(value[i], meta); err != nil {
				return nil, err
			}
		}
	case string:
		return renderPlaceholder(value, meta)
	}
	return node, nil
}

func renderPlaceholder(text string, meta metav1.ObjectMeta) (string, error) {
	if !strings.Contains(text, "{{") {
		return text, nil
	}
	tmpl, err := template.New("container-tmpl").Option("missingkey=zero").Parse(text)
	if err != nil {
		return "", err
	}
	var rendered strings.Builder
	if err := tmpl.Execute(&rendered, meta); err != nil {
		return "", err
	}
	return rendered.String(), nil
}

// UpdateImageTag Update image tag if GPU is enabled or runtime version is provided
func UpdateImageTag(container *corev1.Container, runtimeVersion *string, servingRuntime *string, runtimeAnnotations map[string]string) {
	image := container.Image

	// If image uses a digest (e.g. image@sha256:...), do not change it.
	if strings.Contains(image, "@sha256:") {
		return
	}

	if runtimeVersion != nil {
		re := regexp.MustCompile(`(:([\w.\-_]*))$`)
		if len(re.FindString(image)) == 0 {
			container.Image = image + ":" + *runtimeVersion
		} else {
			container.Image = re.ReplaceAllString(image, ":"+*runtimeVersion)
		}
		return
	}

	// Resolve server type using the annotation-first, fallback to runtime name-based approach for backward compatibility.
	serverType := runtimeAnnotations[constants.ServerTypeAnnotationKey]
	if serverType == "" && servingRuntime != nil {
		serverType = constants.GetServerTypeFromRuntimeName(*servingRuntime)
	}
	if serverType == "" {
		return
	}

	re := regexp.MustCompile(`(:([\w.\-_]*))$`)
	tag := re.FindString(image)
	if tag == "" {
		return
	}
	imageWithoutTag := strings.TrimSuffix(image, tag)

	if kserveutils.IsGPUEnabled(container.Resources) {
		// For TFServing/TorchServe/HuggingFace the GPU build is published as the same image
		// with a "-gpu" tag suffix; append it when runtimeVersion is not specified.
		switch serverType {
		case constants.ServerTypeTensorflowServing, constants.ServerTypeTorchServe, constants.ServerTypeHuggingFaceServer:
			if !strings.HasSuffix(image, "-gpu") {
				container.Image = image + "-gpu"
			}
		}
	} else if serverType == constants.ServerTypeVLLMServer && !strings.HasSuffix(imageWithoutTag, "-cpu") {
		// For vLLM the CPU build lives in a sibling repository named "<image>-cpu"
		// (e.g. vllm/vllm-openai -> vllm/vllm-openai-cpu), so insert "-cpu" immediately
		// before the tag separator instead of appending it to the tag.
		container.Image = imageWithoutTag + "-cpu" + tag
	}
}

// ListPodsByLabel Get a PodList by label.
func ListPodsByLabel(ctx context.Context, cl client.Client, namespace string, labelKey string, labelVal string) (*corev1.PodList, error) {
	podList := &corev1.PodList{}
	opts := []client.ListOption{
		client.InNamespace(namespace),
		client.MatchingLabels{labelKey: labelVal},
	}
	err := cl.List(ctx, podList, opts...)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	sortPodsByCreatedTimestampDesc(podList)
	return podList, nil
}

func sortPodsByCreatedTimestampDesc(pods *corev1.PodList) {
	sort.Slice(pods.Items, func(i, j int) bool {
		// CreationTimestamp only has second granularity, so replicas of the same
		// ReplicaSet routinely tie. Break ties on name: the cache returns pods in
		// random map order, and callers read Items[0], so without a total order the
		// reported model status flips between pods on every reconcile.
		if pods.Items[i].CreationTimestamp.Equal(&pods.Items[j].CreationTimestamp) {
			return pods.Items[i].Name < pods.Items[j].Name
		}
		return pods.Items[j].CreationTimestamp.Before(&pods.Items[i].CreationTimestamp)
	})
}

func ValidateStorageURI(ctx context.Context, storageURI *string, client client.Client) error {
	if storageURI == nil {
		return nil
	}
	if err := kserveutils.CheckHTTPStorageURI(*storageURI); err != nil {
		return err
	}

	// Step 1: Passes the validation if we have a storage container CR that supports this storageURI.
	storageContainerSpec, err := pod.GetContainerSpecForStorageUri(ctx, *storageURI, client)
	if err != nil {
		return err
	}
	if storageContainerSpec != nil {
		return nil
	}

	// Step 2: Does the default storage initializer image support this storageURI?
	// local path (not some protocol?)
	if !regexp.MustCompile(`\w+?://`).MatchString(*storageURI) {
		return nil
	}

	// need to verify Azure Blob first, because it uses http(s):// prefix
	if strings.Contains(*storageURI, AzureBlobURL) {
		azureURIMatcher := regexp.MustCompile(AzureBlobURIRegEx)
		if parts := azureURIMatcher.FindStringSubmatch(*storageURI); parts != nil {
			return nil
		}
	} else if kserveutils.IsPrefixSupported(*storageURI, SupportedStorageURIPrefixList) {
		return nil
	}

	return fmt.Errorf(v1beta1.UnsupportedStorageURIFormatError, strings.Join(SupportedStorageURIPrefixList, ", "), *storageURI)
}

// Function to add a new environment variable to a specific container in the PodSpec
func AddEnvVarToPodSpec(podSpec *corev1.PodSpec, containerName, envName, envValue string) error {
	updatedResult := false
	// Iterate over the containers in the PodTemplateSpec to find the specified container
	for i, container := range podSpec.Containers {
		if container.Name == containerName {
			updatedResult = true
			if _, exists := kserveutils.GetEnvVarValue(container.Env, envName); exists {
				// Overwrite the environment variable
				for j, envVar := range container.Env {
					if envVar.Name == envName {
						podSpec.Containers[i].Env[j].Value = envValue
						break
					}
				}
			} else {
				// Add the new environment variable to the Env field if it ooes not exist
				container.Env = append(container.Env, corev1.EnvVar{
					Name:  envName,
					Value: envValue,
				})
				podSpec.Containers[i].Env = container.Env
			}
		}
	}

	if !updatedResult {
		return fmt.Errorf("target container(%s) does not exist", containerName)
	}
	return nil
}

func GetContainerIndexByName(containers []corev1.Container, containerName string) int {
	for i, container := range containers {
		if container.Name == containerName {
			return i
		}
	}
	return -1
}

func MergeServingRuntimeAndInferenceServiceSpecs(srContainers []corev1.Container, isvcContainer corev1.Container, isvc *v1beta1.InferenceService, targetContainerName string, srPodSpec v1alpha1.ServingRuntimePodSpec, isvcPodSpec v1beta1.PodSpec) (int, *corev1.Container, *corev1.PodSpec, error) {
	var err error
	containerIndexInSR := GetContainerIndexByName(srContainers, targetContainerName)
	if containerIndexInSR == -1 {
		errMsg := fmt.Sprintf("failed to find %s in ServingRuntime containers", targetContainerName)
		isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
			Reason:  v1beta1.InvalidPredictorSpec,
			Message: errMsg,
		})
		return 0, nil, nil, errors.New(errMsg)
	}

	mergedContainer, err := MergeRuntimeContainers(&srContainers[containerIndexInSR], &isvcContainer)
	if err != nil {
		errMsg := fmt.Sprintf("failed to merge container. Detail: %s", err)
		isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
			Reason:  v1beta1.InvalidPredictorSpec,
			Message: errMsg,
		})
		return 0, nil, nil, errors.New(errMsg)
	}

	mergedPodSpec, err := MergePodSpec(&srPodSpec, &isvcPodSpec)
	if err != nil {
		errMsg := fmt.Sprintf("failed to consolidate serving runtime PodSpecs. Detail: %s", err)
		isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
			Reason:  v1beta1.InvalidPredictorSpec,
			Message: errMsg,
		})
		return 0, nil, nil, errors.New(errMsg)
	}
	return containerIndexInSR, mergedContainer, mergedPodSpec, nil
}
