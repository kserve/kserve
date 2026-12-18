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
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kedav1alpha1 "github.com/kedacore/keda/v2/apis/keda/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"knative.dev/serving/pkg/apis/autoscaling"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
	"github.com/kserve/kserve/pkg/validation"
)

// regular expressions for validation of isvc name
const (
	IsvcNameFmt                         string = "[a-z]([-a-z0-9]*[a-z0-9])?"
	StorageUriPresentInTransformerError string = "storage uri should not be specified in transformer container"
	InvalidStorageUriConfigError        string = "Setting both StorageURI and StorageURIs is not supported."
)

var (
	// logger for the validation webhook.
	validatorLogger = logf.Log.WithName("inferenceservice-v1beta1-validation-webhook")
	// IsvcRegexp regular expressions for validation of isvc name
	IsvcRegexp = regexp.MustCompile("^" + IsvcNameFmt + "$")
)

// +kubebuilder:object:generate=false
// +k8s:openapi-gen=false

// InferenceServiceValidator is responsible for validating the InferenceService resource
// when it is created, updated, or deleted.
//
// NOTE: The +kubebuilder:object:generate=false marker prevents controller-gen from generating DeepCopy methods,
// as this struct is used only for temporary operations and does not need to be deeply copied.
type InferenceServiceValidator struct{}

// +kubebuilder:webhook:verbs=create;update,path=/validate-inferenceservices,mutating=false,failurePolicy=fail,groups=serving.kserve.io,resources=inferenceservices,versions=v1beta1,name=inferenceservice.kserve-webhook-server.validator
var _ admission.Validator[*InferenceService] = &InferenceServiceValidator{}

// ValidateCreate implements webhook.Validator so a webhook will be registered for the type
func (v *InferenceServiceValidator) ValidateCreate(ctx context.Context, isvc *InferenceService) (admission.Warnings, error) {
	validatorLogger.Info("validate create", "name", isvc.Name)
	return validateInferenceService(isvc)
}

// ValidateUpdate implements webhook.Validator so a webhook will be registered for the type
func (v *InferenceServiceValidator) ValidateUpdate(ctx context.Context, oldIsvc, isvc *InferenceService) (admission.Warnings, error) {
	if isvc.GetDeletionTimestamp() != nil {
		return nil, nil
	}
	validatorLogger.Info("validate update", "name", isvc.Name)
	if err := validateDeploymentMode(isvc, oldIsvc); err != nil {
		return nil, err
	}
	if err := validatePredictorNameChange(isvc, oldIsvc); err != nil {
		return nil, err
	}
	return validateInferenceService(isvc)
}

// ValidateDelete implements webhook.Validator so a webhook will be registered for the type
func (v *InferenceServiceValidator) ValidateDelete(ctx context.Context, isvc *InferenceService) (admission.Warnings, error) {
	validatorLogger.Info("validate delete", "name", isvc.Name)
	return nil, nil
}

func validateInferenceService(isvc *InferenceService) (admission.Warnings, error) {
	annotations := isvc.Annotations

	if err := validateInferenceServiceName(isvc); err != nil {
		return nil, err
	}

	if err := validateTracing(isvc.Spec.Tracing); err != nil {
		return nil, err
	}

	if err := validateInferenceServiceAutoscaler(isvc); err != nil {
		return nil, err
	}

	if err := validateBlockedEnvVars(isvc); err != nil {
		return nil, err
	}

	if err := validateMultiNodeVariables(isvc); err != nil {
		return nil, err
	}

	if err := validateCollocationStorageURI(isvc.Spec.Predictor); err != nil {
		return nil, err
	}

	if err := validatePredictor(isvc); err != nil {
		return nil, err
	}

	if err := validateMultipleStorageURIs(isvc); err != nil {
		return nil, err
	}

	confidentialWarnings, err := validateConfidential(isvc)
	allWarnings := make(admission.Warnings, 0, len(confidentialWarnings))
	allWarnings = append(allWarnings, confidentialWarnings...)
	if err != nil {
		return allWarnings, err
	}

	for _, component := range []Component{
		&isvc.Spec.Predictor,
		isvc.Spec.Transformer,
		isvc.Spec.Explainer,
	} {
		if !reflect.ValueOf(component).IsNil() {
			if err := validateExactlyOneImplementation(component); err != nil {
				return allWarnings, err
			}
			if err := utils.FirstNonNilError([]error{
				component.GetImplementation().Validate(),
				component.GetExtensions().Validate(),
				validateAutoScalingCompExtension(annotations, component.GetExtensions()),
			}); err != nil {
				return allWarnings, err
			}
		}
	}

	if err := validateCanarySpecs(isvc); err != nil {
		return allWarnings, err
	}

	return allWarnings, nil
}

func validateTracing(tracing *TracingSpec) error {
	if tracing == nil {
		return nil
	}

	tracingPath := field.NewPath("spec", "tracing")
	if tracing.Sampler != nil {
		supportedSamplers := []string{
			"always_on",
			"always_off",
			"traceidratio",
			"parentbased_always_on",
			"parentbased_always_off",
			"parentbased_traceidratio",
		}
		if !slices.Contains(supportedSamplers, *tracing.Sampler) {
			return field.NotSupported(tracingPath.Child("sampler"), *tracing.Sampler, supportedSamplers)
		}
	}

	if tracing.ExporterEndpoint != nil {
		endpoint, err := url.Parse(*tracing.ExporterEndpoint)
		if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
			return field.Invalid(
				tracingPath.Child("exporterEndpoint"),
				*tracing.ExporterEndpoint,
				"must be an absolute HTTP or HTTPS URL with a host",
			)
		}
	}

	return nil
}

func validateCanarySpecs(isvc *InferenceService) error {
	if len(isvc.Spec.Canary) == 0 {
		return nil
	}

	deploymentMode := isvc.Annotations[constants.DeploymentMode]
	if deploymentMode != string(constants.Standard) {
		return fmt.Errorf("canary is only supported in %s deployment mode", constants.Standard)
	}

	if isvc.Spec.Predictor.GetImplementation().GetStorageUri() == nil && isvc.Spec.Predictor.Model == nil {
		return errors.New("canary requires a stable predictor with a model (multi-model serving is not supported with canary)")
	}

	names := make(map[string]bool, len(isvc.Spec.Canary))
	var totalTraffic int32

	for i := range isvc.Spec.Canary {
		canary := &isvc.Spec.Canary[i]

		if canary.Predictor.Name == "" {
			return fmt.Errorf("canary[%d] predictor.name is required", i)
		}

		if names[canary.Predictor.Name] {
			return fmt.Errorf("canary predictor.name %q is duplicated", canary.Predictor.Name)
		}
		names[canary.Predictor.Name] = true

		if canary.Predictor.Name == isvc.Spec.Predictor.Name {
			return fmt.Errorf("canary predictor.name %q conflicts with stable predictor name", canary.Predictor.Name)
		}

		if canary.TrafficPercent < 0 || canary.TrafficPercent > 100 {
			return fmt.Errorf("canary %q trafficPercent must be between 0 and 100, got %d", canary.Predictor.Name, canary.TrafficPercent)
		}
		totalTraffic += canary.TrafficPercent

		if err := validateExactlyOneImplementation(&canary.Predictor); err != nil {
			return fmt.Errorf("canary %q predictor: %w", canary.Predictor.Name, err)
		}
		if err := utils.FirstNonNilError([]error{
			canary.Predictor.GetImplementation().Validate(),
			canary.Predictor.GetExtensions().Validate(),
		}); err != nil {
			return fmt.Errorf("canary %q predictor: %w", canary.Predictor.Name, err)
		}

		if canary.Predictor.WorkerSpec != nil {
			return fmt.Errorf("canary %q must not set workerSpec (multi-node is not yet supported for canary)", canary.Predictor.Name)
		}

		ext := canary.Predictor.GetExtensions()
		if ext.MaxReplicas > 0 {
			return fmt.Errorf("canary %q must not set maxReplicas (canary uses fixed replicas)", canary.Predictor.Name)
		}
		if ext.ScaleTarget != nil {
			return fmt.Errorf("canary %q must not set scaleTarget (canary uses fixed replicas)", canary.Predictor.Name)
		}
		if ext.ScaleMetric != nil {
			return fmt.Errorf("canary %q must not set scaleMetric (canary uses fixed replicas)", canary.Predictor.Name)
		}
		if ext.AutoScaling != nil {
			return fmt.Errorf("canary %q must not set autoScaling (canary uses fixed replicas)", canary.Predictor.Name)
		}

		if canary.Predictor.MinReplicas != nil {
			stableMinReplicas := int32(1)
			if isvc.Spec.Predictor.MinReplicas != nil {
				stableMinReplicas = *isvc.Spec.Predictor.MinReplicas
			}
			if *canary.Predictor.MinReplicas > stableMinReplicas {
				return fmt.Errorf("canary %q minReplicas (%d) must not exceed stable predictor minReplicas (%d)",
					canary.Predictor.Name, *canary.Predictor.MinReplicas, stableMinReplicas)
			}
		}
	}

	if totalTraffic > 100 {
		return fmt.Errorf("sum of canary trafficPercent values (%d) must be <= 100", totalTraffic)
	}

	return nil
}

func validatePredictor(isvc *InferenceService) error {
	predictor := isvc.Spec.Predictor

	// log predictor
	validatorLogger.Info("Incoming predictor struct", "predictor", predictor)

	// in most of the case, standard predictors will all be packed into `predictor.model`, and decide the backend process through `modelFormat.name``
	switch {
	case predictor.SKLearn != nil && predictor.SKLearn.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.XGBoost != nil && predictor.XGBoost.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.Tensorflow != nil && predictor.Tensorflow.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.PyTorch != nil && predictor.PyTorch.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.Triton != nil && predictor.Triton.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.ONNX != nil && predictor.ONNX.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.HuggingFace != nil && predictor.HuggingFace.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.PMML != nil && predictor.PMML.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.LightGBM != nil && predictor.LightGBM.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.Paddle != nil && predictor.Paddle.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	case predictor.Model != nil && predictor.Model.Name != "":
		return errors.New("the 'name' field is not allowed in standard predictor")
	}
	return nil
}

func validateBlockedEnvVars(isvc *InferenceService) error {
	if err := validation.ValidateBlockedEnvVars(isvc.Spec.Predictor.Containers, validation.DefaultBlockedEnvVars); err != nil {
		return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
	}

	if err := validation.ValidateBlockedEnvVars(isvc.Spec.Predictor.InitContainers, validation.DefaultBlockedEnvVars); err != nil {
		return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
	}

	if c := predictorFrameworkContainer(&isvc.Spec.Predictor); c != nil {
		if err := validation.ValidateBlockedEnvVars([]corev1.Container{*c}, validation.DefaultBlockedEnvVars); err != nil {
			return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
		}
	}

	if isvc.Spec.Predictor.WorkerSpec != nil {
		if err := validation.ValidateBlockedEnvVars(isvc.Spec.Predictor.WorkerSpec.Containers, validation.DefaultBlockedEnvVars); err != nil {
			return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
		}

		if err := validation.ValidateBlockedEnvVars(isvc.Spec.Predictor.WorkerSpec.InitContainers, validation.DefaultBlockedEnvVars); err != nil {
			return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
		}
	}

	if isvc.Spec.Transformer != nil {
		if err := validation.ValidateBlockedEnvVars(isvc.Spec.Transformer.Containers, validation.DefaultBlockedEnvVars); err != nil {
			return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
		}

		if err := validation.ValidateBlockedEnvVars(isvc.Spec.Transformer.InitContainers, validation.DefaultBlockedEnvVars); err != nil {
			return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
		}
	}

	if isvc.Spec.Explainer != nil {
		if err := validation.ValidateBlockedEnvVars(isvc.Spec.Explainer.Containers, validation.DefaultBlockedEnvVars); err != nil {
			return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
		}

		if err := validation.ValidateBlockedEnvVars(isvc.Spec.Explainer.InitContainers, validation.DefaultBlockedEnvVars); err != nil {
			return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
		}

		if isvc.Spec.Explainer.ART != nil {
			if err := validation.ValidateBlockedEnvVars([]corev1.Container{isvc.Spec.Explainer.ART.Container}, validation.DefaultBlockedEnvVars); err != nil {
				return fmt.Errorf("the InferenceService %q is invalid: %w", isvc.Name, err)
			}
		}
	}

	return nil
}

func predictorFrameworkContainer(p *PredictorSpec) *corev1.Container {
	switch {
	case p.Model != nil:
		return &p.Model.Container
	case p.SKLearn != nil:
		return &p.SKLearn.Container
	case p.XGBoost != nil:
		return &p.XGBoost.Container
	case p.Tensorflow != nil:
		return &p.Tensorflow.Container
	case p.PyTorch != nil:
		return &p.PyTorch.Container
	case p.Triton != nil:
		return &p.Triton.Container
	case p.ONNX != nil:
		return &p.ONNX.Container
	case p.HuggingFace != nil:
		return &p.HuggingFace.Container
	case p.PMML != nil:
		return &p.PMML.Container
	case p.LightGBM != nil:
		return &p.LightGBM.Container
	case p.Paddle != nil:
		return &p.Paddle.Container
	default:
		return nil
	}
}

// validateMultiNodeVariables validates when there is workerSpec set in isvc
func validateMultiNodeVariables(isvc *InferenceService) error {
	if isvc.Spec.Predictor.WorkerSpec != nil {
		if len(isvc.Spec.Predictor.WorkerSpec.Containers) > 1 {
			return fmt.Errorf(DisallowedMultipleContainersInWorkerSpecError, isvc.Name)
		}
		if isvc.Spec.Predictor.Model != nil {
			if _, exists := utils.GetEnvVarValue(isvc.Spec.Predictor.Model.Env, constants.PipelineParallelSizeEnvName); exists {
				return fmt.Errorf(DisallowedWorkerSpecPipelineParallelSizeEnvError, isvc.Name)
			}
			if _, exists := utils.GetEnvVarValue(isvc.Spec.Predictor.Model.Env, constants.TensorParallelSizeEnvName); exists {
				return fmt.Errorf(DisallowedWorkerSpecTensorParallelSizeEnvError, isvc.Name)
			}

			hadUnknownGpuType, err := utils.HasUnknownGpuResourceType(isvc.Spec.Predictor.Model.Resources, isvc.Annotations)
			if err != nil {
				return err
			}
			if hadUnknownGpuType {
				return fmt.Errorf(InvalidUnknownGPUTypeError, isvc.Name)
			}

			if isvc.Spec.Predictor.Model.StorageURI == nil {
				return fmt.Errorf(MissingStorageURI, isvc.Name)
			} else {
				storageProtocol := strings.Split(*isvc.Spec.Predictor.Model.StorageURI, "://")[0]
				if storageProtocol != "pvc" && storageProtocol != "oci" {
					return fmt.Errorf(InvalidNotSupportedStorageURIProtocolError, isvc.Name, storageProtocol)
				}
			}
			if isvc.GetAnnotations()[constants.AutoscalerClass] != string(constants.AutoscalerClassNone) {
				return fmt.Errorf(InvalidAutoScalerError, isvc.Name, isvc.GetAnnotations()[constants.AutoscalerClass])
			}
		}

		// WorkerSpec.PipelineParallelSize should not be less than 1
		if pps := isvc.Spec.Predictor.WorkerSpec.PipelineParallelSize; pps != nil && *pps < constants.DefaultPipelineParallelSize {
			return fmt.Errorf(InvalidWorkerSpecPipelineParallelSizeValueError, isvc.Name, strconv.Itoa(*pps))
		}

		// WorkerSpec.TensorParallelSize should not be less than 1.
		if tps := isvc.Spec.Predictor.WorkerSpec.TensorParallelSize; tps != nil && *tps < constants.DefaultTensorParallelSize {
			return fmt.Errorf(InvalidWorkerSpecTensorParallelSizeValueError, isvc.Name, strconv.Itoa(*tps))
		}

		if isvc.Spec.Predictor.WorkerSpec.Containers != nil {
			for _, container := range isvc.Spec.Predictor.WorkerSpec.Containers {
				hadUnknownGpuType, err := utils.HasUnknownGpuResourceType(container.Resources, isvc.Annotations)
				if err != nil {
					return err
				}
				if hadUnknownGpuType {
					return fmt.Errorf(InvalidUnknownGPUTypeError, isvc.Name)
				}
			}
		}
	}
	return nil
}

// Validate scaling options component extensions
func validateAutoScalingCompExtension(annotations map[string]string, compExtSpec *ComponentExtensionSpec) error {
	deploymentMode := annotations["serving.kserve.io/deploymentMode"]
	annotationClass := annotations[autoscaling.ClassAnnotationKey]
	autoscalerClass := annotations[constants.AutoscalerClass]

	switch deploymentMode {
	case string(constants.Standard):
		switch autoscalerClass {
		case string(constants.AutoscalerClassHPA):
			return validateScalingHPACompExtension(compExtSpec)
		case string(constants.AutoscalerClassKeda):
			return validateScalingKedaCompExtension(compExtSpec)
		}
	default:
		if annotationClass == autoscaling.HPA {
			return validateScalingHPACompExtension(compExtSpec)
		}
		return validateScalingKPACompExtension(compExtSpec)
	}
	return nil
}

// Validation of isvc name
func validateInferenceServiceName(isvc *InferenceService) error {
	if !IsvcRegexp.MatchString(isvc.Name) {
		return fmt.Errorf(InvalidISVCNameFormatError, isvc.Name, IsvcNameFmt)
	}
	return nil
}

// Validation of isvc autoscaler class
func validateInferenceServiceAutoscaler(isvc *InferenceService) error {
	annotations := isvc.Annotations
	value, ok := annotations[constants.AutoscalerClass]
	class := constants.AutoscalerClassType(value)
	if ok {
		if !slices.Contains(constants.AutoscalerAllowedClassList, class) {
			return fmt.Errorf("[%s] is not a supported autoscaler class type", value)
		}
		// KEDA requires at least one component to declare an autoScaling spec;
		// without one no ScaledObject can be created and the ISVC would silently
		// deploy with no autoscaling.
		if class == constants.AutoscalerClassKeda {
			hasAutoScaling := false
			for _, component := range []Component{
				&isvc.Spec.Predictor,
				isvc.Spec.Transformer,
				isvc.Spec.Explainer,
			} {
				if !reflect.ValueOf(component).IsNil() {
					ext := component.GetExtensions()
					if ext != nil && ext.AutoScaling != nil {
						hasAutoScaling = true
						break
					}
				}
			}
			if !hasAutoScaling {
				return fmt.Errorf("autoscalerClass %q requires at least one component "+
					"(predictor, transformer, or explainer) to have an autoScaling spec", value)
			}
		}
	}

	return nil
}

// Validation for allowed HPA metrics
func validateHPAMetrics(metric ScaleMetric) error {
	if slices.Contains(constants.AutoscalerAllowedHPAMetricsList, constants.AutoscalerHPAMetricsType(metric)) {
		return nil
	}
	return fmt.Errorf("[%s] is not a supported metric", metric)
}

func validateTargetUtilization(targetValue int32) error {
	if targetValue < 1 || targetValue > 100 {
		return errors.New("the target utilization percentage should be a [1-100] integer")
	}
	return nil
}

func validateScaleTarget(target MetricTarget) error {
	switch target.Type {
	case UtilizationMetricType:
		if target.AverageUtilization == nil {
			return errors.New("the AverageUtilization type should be set")
		}
		return validateTargetUtilization(*target.AverageUtilization)
	case AverageValueMetricType:
		if target.AverageValue == nil {
			return errors.New("the AverageValue type should be set")
		}
	case ValueMetricType:
		if target.Value == nil {
			return errors.New("the Value type should be set")
		}
	}
	return nil
}

func validateKedaScaleTarget(target MetricTarget) error {
	if target.Type == UtilizationMetricType {
		return errors.New("the target type Utilization is not supported for KEDA external or pod metrics")
	}
	if target.Type == "" && target.Value == nil {
		return errors.New("the target threshold value should not be empty")
	}
	return validateScaleTarget(target)
}

func validateScalingHPACompExtension(compExtSpec *ComponentExtensionSpec) error {
	metric := MetricCPU
	if compExtSpec.ScaleMetric != nil {
		metric = *compExtSpec.ScaleMetric
	}

	err := validateHPAMetrics(metric)
	if err != nil {
		return err
	}

	if compExtSpec.ScaleTarget != nil {
		if err := validateTargetUtilization(*compExtSpec.ScaleTarget); err != nil {
			return err
		}
	}

	if compExtSpec.AutoScaling != nil {
		for _, metricSpec := range compExtSpec.AutoScaling.Metrics {
			metricType := metricSpec.Type
			switch metricType {
			case ResourceMetricSourceType:
				if metricSpec.Resource == nil {
					return errors.New("metricSpec.Resource is not set for resource metric source type")
				}
				// CPU utilization can use a default, but an explicit AverageValue needs a quantity.
				if metricSpec.Resource.Name == ResourceMetricCPU && metricSpec.Resource.Target.Type == AverageValueMetricType {
					if err := validateScaleTarget(metricSpec.Resource.Target); err != nil {
						return err
					}
				}
			default:
				return fmt.Errorf("invalid HPA metric source type with value [%s],"+
					"valid metric source types are Resource", metricType)
			}
		}
	}

	return nil
}

func validateScalingKedaCompExtension(compExtSpec *ComponentExtensionSpec) error {
	if compExtSpec.ScaleMetric != nil {
		return errors.New("ScaleMetric is not supported for KEDA")
	}

	if compExtSpec.AutoScaling != nil {
		// Validate KEDA-specific configuration
		if compExtSpec.AutoScaling.KEDA != nil {
			if err := validateKEDAConfig(compExtSpec.AutoScaling.KEDA, compExtSpec.MinReplicas); err != nil {
				return err
			}
			if err := validateKEDAFallbackMetrics(compExtSpec.AutoScaling.KEDA, compExtSpec.AutoScaling.Metrics); err != nil {
				return err
			}
		}

		// Validate trigger names are unique
		triggerNames := make(map[string]bool)
		for _, metric := range compExtSpec.AutoScaling.Metrics {
			if metric.Name != "" {
				if triggerNames[metric.Name] {
					return fmt.Errorf("duplicate trigger name: %s. Trigger names must be unique", metric.Name)
				}
				triggerNames[metric.Name] = true
			}

			metricType := metric.Type
			switch metricType {
			case ResourceMetricSourceType:
				if metric.Resource == nil {
					return errors.New("metricSpec.Resource is not set for resource metric source type")
				}
				// KEDA's ValidateTriggers rejects useCachedMetrics on cpu, memory and cron
				// scalers, so reject it here rather than letting ScaledObject creation fail.
				if metric.UseCachedMetrics {
					return fmt.Errorf("useCachedMetrics is not supported for the %s scaler", metric.Resource.Name)
				}
				switch metric.Resource.Name {
				case ResourceMetricCPU:
					if metric.Resource.Target.Type != UtilizationMetricType {
						return errors.New("the cpu target value type should be Utilization")
					}
				case ResourceMetricMemory:
					if metric.Resource.Target.Type != AverageValueMetricType && metric.Resource.Target.Type != UtilizationMetricType {
						return errors.New("the memory target value type should be AverageValue or Utilization")
					}
					if metric.Resource.Target.Type == AverageValueMetricType {
						quantity := metric.Resource.Target.AverageValue.GetQuantity()
						if quantity.Cmp(resource.MustParse("1Mi")) < 0 {
							return errors.New("the memory target value should be greater than 1 MiB")
						}
					}
				default:
					return fmt.Errorf("resource type %s is not supported", metric.Resource.Name)
				}
				if err := validateScaleTarget(metric.Resource.Target); err != nil {
					return err
				}
			case ExternalMetricSourceType:
				if metric.External == nil {
					return errors.New("metricSpec.External is not set for external metric source type")
				}
				if metric.External.Metric.Query == "" {
					return errors.New("the query should not be empty")
				}
				if err := validateKedaScaleTarget(metric.External.Target); err != nil {
					return err
				}
			case PodMetricSourceType:
				if metric.PodMetric == nil {
					return errors.New("metricSpec.PodMetric is not set for pod metric source type")
				}
				if metric.PodMetric.Metric.Query == "" {
					return errors.New("the query should not be empty")
				}
				if err := validateKedaScaleTarget(metric.PodMetric.Target); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unknown KEDA metric type with value [%s]."+
					"Valid types are Resource,External,PodMetric", metricType)
			}
		}
	}
	return nil
}

// validateKEDAFallbackMetrics mirrors KEDA's CheckFallbackValid: a fallback is only
// honoured when at least one trigger is neither cpu nor memory, because those scalers
// cannot report the averaged metric the fallback relies on. Scaling modifiers compose
// their own metric, so KEDA exempts them from the rule. Without this check the
// InferenceService is admitted and KEDA then rejects the ScaledObject at reconcile.
func validateKEDAFallbackMetrics(keda *KEDAScalingConfig, metrics []MetricsSpec) error {
	if keda == nil || keda.Fallback == nil {
		return nil
	}

	if keda.Advanced != nil {
		sm := keda.Advanced.ScalingModifiers
		if sm.Formula != "" || sm.Target != "" || sm.ActivationTarget != "" || sm.MetricType != "" {
			return nil
		}
	}

	for _, metric := range metrics {
		if metric.Type != ResourceMetricSourceType {
			return nil
		}
	}

	return errors.New("fallback requires at least one metric that is not a cpu or memory resource metric")
}

// validateKEDAConfig validates KEDA-specific configuration
func validateKEDAConfig(keda *KEDAScalingConfig, minReplicas *int32) error {
	if keda == nil {
		return nil
	}

	// Validate IdleReplicaCount vs MinReplicas.
	// MinReplicas is not defaulted at admission time, only when the ScaledObject is built,
	// so an unset MinReplicas has to be rejected here rather than silently compared against
	// the reconciler default.
	if keda.IdleReplicaCount != nil {
		if minReplicas == nil {
			return fmt.Errorf("minReplicas is required when idleReplicaCount is set; "+
				"idleReplicaCount (%d) must be less than minReplicas", *keda.IdleReplicaCount)
		}
		if *keda.IdleReplicaCount >= *minReplicas {
			return fmt.Errorf("idleReplicaCount (%d) must be less than minReplicas (%d)",
				*keda.IdleReplicaCount, *minReplicas)
		}
	}

	// Validate fallback configuration
	if keda.Fallback != nil {
		if keda.Fallback.FailureThreshold < 0 {
			return errors.New("fallback.failureThreshold must be >= 0")
		}
		if keda.Fallback.Replicas < 0 {
			return errors.New("fallback.replicas must be >= 0")
		}
		// The enum is enforced by the CRD schema, but KEDA additionally requires a
		// scaling modifiers formula for the scalingModifiers behavior, which an enum
		// cannot express.
		if keda.Fallback.Behavior == kedav1alpha1.FallbackBehaviorScalingModifiers &&
			(keda.Advanced == nil || keda.Advanced.ScalingModifiers.Formula == "") {
			return errors.New("fallback.behavior scalingModifiers requires advanced.scalingModifiers.formula to be set")
		}
	}

	// Validate advanced configuration
	if keda.Advanced != nil {
		// Validate HPA config name should not be set (we manage the HPA name)
		if keda.Advanced.HorizontalPodAutoscalerConfig != nil &&
			keda.Advanced.HorizontalPodAutoscalerConfig.Name != "" {
			return errors.New("advanced.horizontalPodAutoscalerConfig.name should not be set; the controller manages the HPA name")
		}

		// Validate scaling modifiers
		sm := keda.Advanced.ScalingModifiers
		if (sm.Target != "" || sm.ActivationTarget != "" || sm.MetricType != "") && sm.Formula == "" {
			return errors.New("advanced.scalingModifiers.formula must be set when using scaling modifiers")
		}
		// KEDA always turns a formula into a composite scaler, which needs a target.
		if sm.Formula != "" && sm.Target == "" {
			return errors.New("advanced.scalingModifiers.target must be set when a formula is given")
		}
	}

	return nil
}

func validateKPAMetrics(metric ScaleMetric) error {
	for _, item := range constants.AutoscalerAllowedKPAMetricsList {
		if item == constants.AutoScalerKPAMetricsType(metric) {
			return nil
		}
	}
	return fmt.Errorf("[%s] is not a supported metric", metric)
}

func validateScalingKPACompExtension(compExtSpec *ComponentExtensionSpec) error {
	if compExtSpec.DeploymentStrategy != nil {
		return errors.New("customizing deploymentStrategy is only supported for raw deployment mode")
	}
	metric := MetricConcurrency
	if compExtSpec.ScaleMetric != nil {
		metric = *compExtSpec.ScaleMetric
	}

	err := validateKPAMetrics(metric)
	if err != nil {
		return err
	}

	if compExtSpec.ScaleTarget != nil {
		target := *compExtSpec.ScaleTarget

		if metric == MetricRPS && target < 1 {
			return errors.New("the target for rps should be greater than 1")
		}
	}

	return nil
}

// validates if transformer container has storage uri or not in collocation of predictor and transformer scenario
func validateCollocationStorageURI(predictorSpec PredictorSpec) error {
	for _, container := range predictorSpec.Containers {
		if container.Name == constants.TransformerContainerName {
			for _, env := range container.Env {
				if env.Name == constants.CustomSpecStorageUriEnvVarKey {
					return errors.New(StorageUriPresentInTransformerError)
				}
			}
			break
		}
	}
	return nil
}

// validates if the deploymentMode specified in the annotation is not different from the one recorded in the status.
//
// An empty oldIsvc.Status.DeploymentMode means the controller has not yet run its first updateStatus
// (e.g. the finalizer patch on first reconcile). In that case there is no prior state to protect, so
// the update is allowed. Passing "" through ParseDeploymentMode would fold to DefaultDeployment
// ("Standard") and reject any non-Standard annotation, breaking first-reconcile on Knative installs.
func validateDeploymentMode(newIsvc *InferenceService, oldIsvc *InferenceService) error {
	if oldIsvc.Status.DeploymentMode == "" {
		return nil
	}
	statusDeploymentMode := string(constants.ParseDeploymentMode(oldIsvc.Status.DeploymentMode))
	rawAnnotationDeploymentMode, ok := newIsvc.Annotations[constants.DeploymentMode]
	// Normalize the annotation the same way the status side is normalized, so a legacy
	// alias annotation ("Serverless"/"RawDeployment") that hasn't actually changed doesn't
	// get compared against its own normalized form and rejected. See issue #5885.
	annotationDeploymentMode := string(constants.ParseDeploymentMode(rawAnnotationDeploymentMode))
	if ok && annotationDeploymentMode != statusDeploymentMode {
		return fmt.Errorf("update rejected: deploymentMode cannot be changed from '%s' to '%s'", statusDeploymentMode, rawAnnotationDeploymentMode)
	}
	return nil
}

func validatePredictorNameChange(newIsvc *InferenceService, oldIsvc *InferenceService) error {
	if oldIsvc.Spec.Predictor.Name == newIsvc.Spec.Predictor.Name {
		return nil
	}
	oldURI := getPredictorStorageURI(oldIsvc.Spec.Predictor)
	newURI := getPredictorStorageURI(newIsvc.Spec.Predictor)
	if oldURI == newURI {
		return errors.New("predictor.name change requires a model change (e.g. storageUri)")
	}
	return nil
}

func getPredictorStorageURI(p PredictorSpec) string {
	if p.Model != nil && p.Model.StorageURI != nil {
		return *p.Model.StorageURI
	}
	if impl := p.GetImplementation(); impl != nil {
		if uri := impl.GetStorageUri(); uri != nil {
			return *uri
		}
	}
	return ""
}

// ValidateStorageURISpec validates that paths are absolute
func validateStorageURISpec(storageUri *StorageUri) error {
	// Validate individual storage URI specification
	if storageUri.Uri == "" {
		return errors.New("storage URI cannot be empty")
	}
	if err := utils.CheckHTTPStorageURI(storageUri.Uri); err != nil {
		return err
	}

	if storageUri.MountPath == "/" {
		return errors.New("storage path cannot be empty")
	}

	if !strings.HasPrefix(storageUri.MountPath, "/") {
		return fmt.Errorf("storage path must be absolute: %s", storageUri.MountPath)
	}

	// Security validation: prevent directory traversal attacks
	if strings.Contains(storageUri.MountPath, "..") {
		return fmt.Errorf("storage path cannot contain '..' for security reasons: %s", storageUri.MountPath)
	}

	return nil
}

// ValidateMultipleStorageURISpecs validates a list of storage URI specifications.
// It ensures that:
// - Each individual URI specification is valid (non-empty URI, absolute path)
// - All non-PVC paths share a common parent directory (not root)
// - PVC paths are unique across the list
//
// Parameters:
//   - storageURIs: List of storage URI specifications to validate
//
// Returns:
//   - error: First validation error encountered, or nil if all validations pass
func validateMultipleStorageURIsSpec(storageUris []StorageUri) error {
	paths := make([]string, 0, len(storageUris))
	pvcPaths := make([]string, 0, len(storageUris))

	if len(storageUris) == 0 {
		return nil
	}

	// Validate each individual StorageUrisSpec
	for _, storageUri := range storageUris {
		if err := validateStorageURISpec(&storageUri); err != nil {
			return err
		}
		if strings.HasPrefix(storageUri.Uri, "pvc://") {
			pvcPaths = append(pvcPaths, storageUri.MountPath)
		} else {
			paths = append(paths, storageUri.MountPath)
		}
	}

	// If only one storage URI, no need to check common parent
	if len(paths) <= 1 {
		return nil
	}

	// Check that PVC paths are unique
	if len(pvcPaths) > 1 {
		pvcPathSet := make(map[string]bool)
		for _, path := range pvcPaths {
			if pvcPathSet[path] {
				return errors.New("PVC storage paths must be unique")
			}
			pvcPathSet[path] = true
		}
	}

	// Validate that paths have a common parent path
	commonParent := utils.FindCommonParentPath(paths)
	if commonParent == "/" {
		return fmt.Errorf("storage paths must have a common parent directory. Current paths: %v have no common parent beyond root", paths)
	}

	return nil
}

func validateMultipleStorageURIs(isvc *InferenceService) error {
	if isvc.Spec.Transformer != nil {
		storageURIs := isvc.Spec.Transformer.StorageUris
		var storageURI *string
		if len(isvc.Spec.Transformer.GetImplementations()) > 0 {
			storageURI = isvc.Spec.Transformer.GetImplementation().GetStorageUri()
		}
		if storageURI != nil && storageURIs != nil {
			return errors.New(InvalidStorageUriConfigError)
		}
		if storageURI != nil {
			if err := utils.CheckHTTPStorageURI(*storageURI); err != nil {
				return err
			}
		}

		if err := validateMultipleStorageURIsSpec(storageURIs); err != nil {
			return err
		}
	}

	if isvc.Spec.Explainer != nil {
		storageURIs := isvc.Spec.Explainer.StorageUris
		var storageURI *string
		if len(isvc.Spec.Explainer.GetImplementations()) > 0 {
			storageURI = isvc.Spec.Explainer.GetImplementation().GetStorageUri()
		}
		if storageURI != nil && storageURIs != nil {
			return errors.New(InvalidStorageUriConfigError)
		}
		if storageURI != nil {
			if err := utils.CheckHTTPStorageURI(*storageURI); err != nil {
				return err
			}
		}

		if err := validateMultipleStorageURIsSpec(storageURIs); err != nil {
			return err
		}
	}

	storageURIs := isvc.Spec.Predictor.StorageUris
	var storageURI *string
	if len(isvc.Spec.Predictor.GetImplementations()) > 0 {
		storageURI = isvc.Spec.Predictor.GetImplementation().GetStorageUri()
	}

	if storageURI != nil && storageURIs != nil {
		return errors.New(InvalidStorageUriConfigError)
	}
	if storageURI != nil {
		if err := utils.CheckHTTPStorageURI(*storageURI); err != nil {
			return err
		}
	}

	if err := validateMultipleStorageURIsSpec(storageURIs); err != nil {
		return err
	}

	return nil
}

// validateConfidential validates the confidential spec on the predictor's implementation.
func validateConfidential(isvc *InferenceService) (admission.Warnings, error) {
	// Find the confidential spec from whichever predictor implementation is set
	confidential := GetConfidentialSpecFromPredictor(&isvc.Spec.Predictor)
	if confidential == nil || !confidential.Enabled {
		return nil, nil
	}

	// Confidential requires a storageUri to be set
	implementations := isvc.Spec.Predictor.GetImplementations()
	if len(implementations) == 0 {
		return nil, errors.New("confidential model serving requires storageUri to be set")
	}
	storageUri := implementations[0].GetStorageUri()
	if storageUri == nil || *storageUri == "" {
		return nil, errors.New("confidential model serving requires storageUri to be set")
	}

	// Delegate OCI warning and resourceId validation to the shared helper
	w, errs := validation.ValidateConfidentialSpec(
		confidential.Enabled,
		confidential.ResourceId,
		*storageUri,
		field.NewPath("spec", "predictor"),
	)
	warnings := make(admission.Warnings, 0, len(w))
	warnings = append(warnings, w...)
	if len(errs) > 0 {
		return warnings, errs.ToAggregate()
	}

	return warnings, nil
}

// GetConfidentialSpecFromPredictor extracts the ConfidentialSpec from any predictor implementation
// that embeds PredictorExtensionSpec.
func GetConfidentialSpecFromPredictor(predictor *PredictorSpec) *ConfidentialSpec {
	switch {
	case predictor.SKLearn != nil:
		return predictor.SKLearn.Confidential
	case predictor.XGBoost != nil:
		return predictor.XGBoost.Confidential
	case predictor.Tensorflow != nil:
		return predictor.Tensorflow.Confidential
	case predictor.PyTorch != nil:
		return predictor.PyTorch.Confidential
	case predictor.Triton != nil:
		return predictor.Triton.Confidential
	case predictor.ONNX != nil:
		return predictor.ONNX.Confidential
	case predictor.HuggingFace != nil:
		return predictor.HuggingFace.Confidential
	case predictor.PMML != nil:
		return predictor.PMML.Confidential
	case predictor.LightGBM != nil:
		return predictor.LightGBM.Confidential
	case predictor.Paddle != nil:
		return predictor.Paddle.Confidential
	case predictor.Model != nil:
		return predictor.Model.Confidential
	default:
		return nil
	}
}
