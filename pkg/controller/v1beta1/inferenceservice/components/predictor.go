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

package components

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"dario.cat/mergo"

	"github.com/go-logr/logr"
	"github.com/pkg/errors"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	knservingv1 "knative.dev/serving/pkg/apis/serving/v1"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/reconcilers/knative"
	modelconfig "github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/reconcilers/modelconfig"
	"github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/reconcilers/raw"
	isvcutils "github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/utils"
	"github.com/kserve/kserve/pkg/credentials"
	"github.com/kserve/kserve/pkg/utils"
	"github.com/kserve/kserve/pkg/webhook/admission/pod"
)

var _ Component = &Predictor{}

const (
	ErrInvalidPlaceholder         = "failed to replace placeholders in serving runtime %s Container %s"
	ErrNoContainerFound           = "no container configuration found in selected serving runtime"
	ErrNoPredictorContainerFound  = "predictor has no container named %q"
	ErrRayClusterInsufficientGPUs = "the total required number of GPUs(%d) is less than the number of GPUs assigned to the head node(%d) + worker node(%d)"
)

// Predictor reconciles resources for this component.
type Predictor struct {
	client                 client.Client
	clientset              kubernetes.Interface
	scheme                 *runtime.Scheme
	inferenceServiceConfig *v1beta1.InferenceServicesConfig
	deploymentMode         constants.DeploymentModeType
	Log                    logr.Logger
}

func NewPredictor(client client.Client, clientset kubernetes.Interface, scheme *runtime.Scheme,
	inferenceServiceConfig *v1beta1.InferenceServicesConfig, deploymentMode constants.DeploymentModeType,
) Component {
	return &Predictor{
		client:                 client,
		clientset:              clientset,
		scheme:                 scheme,
		inferenceServiceConfig: inferenceServiceConfig,
		deploymentMode:         deploymentMode,
		Log:                    ctrl.Log.WithName("PredictorReconciler"),
	}
}

type predictorResources struct {
	podSpec              corev1.PodSpec
	objectMeta           metav1.ObjectMeta
	sRuntime             v1alpha1.ServingRuntimeSpec
	annotations          map[string]string
	predictorAnnotations map[string]string
}

// buildPredictorResources builds the annotations, pod spec, and object meta for the
// current isvc.Spec.Predictor. Both the stable and canary paths use this so that any
// annotation or pod spec logic added here automatically applies to canary deployments.
func (p *Predictor) buildPredictorResources(ctx context.Context, isvc *v1beta1.InferenceService, multiNodeEnabled bool) (*predictorResources, error) {
	annotations := utils.Filter(isvc.Annotations, func(key string) bool {
		return !utils.Includes(p.inferenceServiceConfig.ServiceAnnotationDisallowedList, key)
	})

	addLoggerAnnotations(isvc.Spec.Predictor.Logger, annotations)
	addBatcherAnnotations(isvc.Spec.Predictor.Batcher, annotations)
	// Add ModelStorageSpec annotations so mutator will mount storage credentials to InferenceService's predictor
	addStorageSpecAnnotations(isvc.Spec.Predictor.GetImplementation().GetStorageSpec(), annotations)
	// Add agent annotations so mutator will mount model agent to multi-model InferenceService's predictor
	addAgentAnnotations(isvc, annotations)

	predictor := isvc.Spec.Predictor.GetImplementation()

	// Knative does not support INIT containers or mounting, so we add annotations that trigger the
	// StorageInitializer injector to mutate the underlying deployment to provision model data
	// Only add annotations for single storage URI case. Multiple storage URIs are handled directly by reconcilers.
	if sourceURI := predictor.GetStorageUri(); sourceURI != nil {
		if err := p.addStorageInitializerAnnotations(ctx, predictor, annotations, isvc.Spec.Predictor.StorageContainerName); err != nil {
			return nil, err
		}
	}
	// Add confidential annotations if enabled on the predictor
	addConfidentialAnnotations(&isvc.Spec.Predictor, annotations)

	var podSpec corev1.PodSpec
	var sRuntime v1alpha1.ServingRuntimeSpec
	var runtimeAnnotations map[string]string

	// If Model is specified, prioritize using that. Otherwise, we will assume a framework object was specified.
	if isvc.Spec.Predictor.Model != nil {
		var err error
		sRuntime, runtimeAnnotations, err = p.reconcileModel(ctx, isvc, multiNodeEnabled)
		if err != nil {
			return nil, err
		}
		podSpec, err = p.buildPodSpec(isvc, sRuntime, runtimeAnnotations)
		if err != nil {
			return nil, err
		}
	} else {
		predContainer := predictor.GetContainer(isvc.ObjectMeta, isvc.Spec.Predictor.GetExtensions(), p.inferenceServiceConfig)
		if predContainer == nil {
			msg := fmt.Sprintf(ErrNoPredictorContainerFound, constants.InferenceServiceContainerName)
			isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
				Reason:  v1beta1.InvalidPredictorSpec,
				Message: msg,
			})
			return nil, errors.New(msg)
		}
		podSpec = corev1.PodSpec(isvc.Spec.Predictor.PodSpec)
		if len(podSpec.Containers) == 0 {
			podSpec.Containers = []corev1.Container{*predContainer}
		} else {
			podSpec.Containers[0] = *predContainer
		}
	}

	// Add InferenceService name as environment variable to all containers
	// In collocation mode, there may be multiple containers (predictor + transformer)
	// https://kserve.github.io/website/docs/model-serving/predictive-inference/transformers/collocation
	for i := range podSpec.Containers {
		containerName := podSpec.Containers[i].Name
		if err := isvcutils.AddEnvVarToPodSpec(&podSpec, containerName, constants.InferenceServiceNameEnvVarKey, isvc.Name); err != nil {
			return nil, errors.Wrapf(err, "failed to add INFERENCE_SERVICE_NAME environment variable to container %s", containerName)
		}
	}

	if err := injectTLSSecurityProfile(ctx, p.client, &podSpec); err != nil {
		return nil, errors.Wrap(err, "failed to inject TLS security profile into predictor")
	}

	if isvc.Spec.Tracing != nil {
		serverType := runtimeAnnotations[constants.ServerTypeAnnotationKey]
		if serverType == "" && isvc.Spec.Predictor.Model != nil && isvc.Spec.Predictor.Model.Runtime != nil {
			serverType = constants.GetServerTypeFromRuntimeName(*isvc.Spec.Predictor.Model.Runtime)
		}
		variant := isvc.Spec.Predictor.Name

		for i := range podSpec.Containers {
			isvcutils.InjectComponentTracing(isvc.Spec.Tracing, isvc.Namespace, isvc.Name, variant, serverType, "", &podSpec.Containers[i])
		}
	}

	predictorName := constants.PredictorServiceName(isvc.Name, isvc.Spec.Predictor.Name)

	// Labels and annotations from predictor component
	// Label filter will be handled in ksvc_reconciler
	predictorLabels := isvc.Spec.Predictor.Labels
	predictorAnnotations := utils.Filter(isvc.Spec.Predictor.Annotations, func(key string) bool {
		return !utils.Includes(p.inferenceServiceConfig.ServiceAnnotationDisallowedList, key)
	})
	// Label filter will be handled in ksvc_reconciler
	sRuntimeLabels := sRuntime.Labels
	sRuntimeAnnotations := utils.Filter(sRuntime.Annotations, func(key string) bool {
		return !utils.Includes(p.inferenceServiceConfig.ServiceAnnotationDisallowedList, key)
	})
	objectMeta := p.buildObjectMeta(isvc, predictorName, sRuntimeLabels, predictorLabels, sRuntimeAnnotations, annotations, predictorAnnotations)

	return &predictorResources{
		podSpec:              podSpec,
		objectMeta:           objectMeta,
		sRuntime:             sRuntime,
		annotations:          annotations,
		predictorAnnotations: predictorAnnotations,
	}, nil
}

// Reconcile observes the predictor and attempts to drive the status towards the desired state.
func (p *Predictor) Reconcile(ctx context.Context, isvc *v1beta1.InferenceService) (ctrl.Result, error) {
	var workerPodSpec *corev1.PodSpec
	var workerObjectMeta metav1.ObjectMeta
	multiNodeEnabled := isvc.Spec.Predictor.WorkerSpec != nil
	isvcGeneration := strconv.FormatInt(isvc.Generation, 10)

	p.Log.V(1).Info("Predictor custom annotations", "annotations", p.inferenceServiceConfig.ServiceAnnotationDisallowedList)
	p.Log.V(1).Info("Predictor custom labels", "labels", p.inferenceServiceConfig.ServiceLabelDisallowedList)

	// Reconcile modelConfig
	if err := p.reconcileModelConfig(ctx, isvc); err != nil {
		return ctrl.Result{}, err
	}

	res, err := p.buildPredictorResources(ctx, isvc, multiNodeEnabled)
	if err != nil {
		return ctrl.Result{}, err
	}
	podSpec := res.podSpec
	objectMeta := res.objectMeta
	sRuntime := res.sRuntime

	// Autoscaler should be ignored when multiNodeEnabled is true
	if multiNodeEnabled {
		var err error
		workerObjectMeta, workerPodSpec, err = p.reconcileWorker(sRuntime, isvc, &podSpec, res.annotations, res.predictorAnnotations, isvcGeneration)
		if err != nil {
			isvc.Status.PropagateRawStatusWithMessages(v1beta1.PredictorComponent, v1beta1.InvalidGPUAllocation, err.Error(), corev1.ConditionFalse)
			return ctrl.Result{}, err
		}
		objectMeta.Labels[constants.InferenceServiceGenerationPodLabelKey] = isvcGeneration
	}

	p.Log.Info("Resolved main predictor container", "podSpec", podSpec)
	var rawDeployment bool
	var podLabelKey string
	var podLabelValue string

	// Here we allow switch between knative and vanilla deployment
	kstatus := &knservingv1.ServiceStatus{}
	if p.deploymentMode == constants.Standard {
		rawDeployment = true
		podLabelKey = constants.RawDeploymentAppLabel
		// Reconcile canary first so CanaryStatuses is fresh when the stable
		// minReplicas reduction decision is made below. This ensures the
		// stable Deployment is not scaled down until canary pods are Ready.
		expectedNames, err := p.reconcileCanaryDeployments(ctx, isvc)
		if err != nil {
			return ctrl.Result{}, errors.Wrapf(err, "fails to reconcile canary deployments")
		}
		// This is main RawKubeReconciler to create objects (deployment, svc, scaler)
		r, err := p.reconcileRawDeployment(ctx, isvc, objectMeta, workerObjectMeta, &podSpec, workerPodSpec)
		if err != nil {
			isvc.Status.PropagateRawStatusWithMessages(v1beta1.PredictorComponent, "ReconcileFailed", err.Error(), corev1.ConditionFalse)
			return ctrl.Result{}, err
		}
		// Clean up orphaned resources (deployments, services, HPAs, OTel collectors)
		// whose names no longer match expected stable + canary deployment names.
		if expectedNames != nil {
			scope := isvcutils.OrphanScope{
				Namespace: isvc.Namespace,
				Labels: client.MatchingLabels{
					constants.InferenceServicePodLabelKey: isvc.Name,
					constants.KServiceComponentLabel:      string(v1beta1.PredictorComponent),
				},
				RetainNames: expectedNames,
			}
			if err := r.CleanupOrphans(ctx, scope); err != nil {
				return ctrl.Result{}, errors.Wrapf(err, "fails to clean up orphaned predictor resources")
			}
		}
	} else {
		var err error
		podLabelKey = constants.RevisionLabel

		if kstatus, err = p.reconcileKnativeDeployment(ctx, isvc, &objectMeta, &podSpec); err != nil {
			isvc.Status.PropagateRawStatusWithMessages(v1beta1.PredictorComponent, "ReconcileFailed", err.Error(), corev1.ConditionFalse)
			return ctrl.Result{}, err
		}
	}

	// Handle InferenceService status updates based on the force stop annotation.
	// If true, transition the service to a stopped and unready state; otherwise, ensure it's not marked as stopped.
	if utils.GetForceStopRuntime(isvc) {
		// Exit early if we have already set the predictor's status to stopped
		existingPredictorCondition := isvc.Status.GetCondition(v1beta1.PredictorReady)
		if existingPredictorCondition != nil && existingPredictorCondition.Status == corev1.ConditionFalse && existingPredictorCondition.Reason == v1beta1.StoppedISVCReason {
			return ctrl.Result{}, nil
		}

		// Preserve the deployment mode value
		deployMode := isvc.Status.DeploymentMode

		// Clear all statuses
		isvc.Status = v1beta1.InferenceServiceStatus{}
		isvc.Status.DeploymentMode = deployMode

		// Set the predictor's ready condition to false
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionFalse,
			Reason: v1beta1.StoppedISVCReason,
		})

		return ctrl.Result{}, nil
	}

	statusSpec := isvc.Status.Components[v1beta1.PredictorComponent]
	if rawDeployment {
		podLabelValue = constants.GetRawServiceLabel(objectMeta.Name)
	} else {
		podLabelValue = statusSpec.LatestCreatedRevision
	}
	predictorPods, err := isvcutils.ListPodsByLabel(ctx, p.client, isvc.Namespace, podLabelKey, podLabelValue)
	if err != nil {
		return ctrl.Result{}, errors.Wrapf(err, "fails to list inferenceservice pods by label")
	}

	if isvc.Status.PropagateModelStatus(statusSpec, predictorPods, rawDeployment, kstatus) {
		return ctrl.Result{}, nil
	} else {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
}

func (p *Predictor) reconcileModelConfig(ctx context.Context, isvc *v1beta1.InferenceService) error {
	configMapReconciler := modelconfig.NewModelConfigReconciler(p.client, p.clientset, p.scheme)
	return configMapReconciler.Reconcile(ctx, isvc)
}

func (p *Predictor) addStorageInitializerAnnotations(ctx context.Context, predictor v1beta1.ComponentImplementation, annotations map[string]string, storageContainerName *string) error {
	if sourceURI := predictor.GetStorageUri(); sourceURI != nil {
		if _, ok := annotations[constants.StorageInitializerSourceUriInternalAnnotationKey]; ok {
			return errors.New("must provide only one of storageUri and storage.path")
		}
		annotations[constants.StorageInitializerSourceUriInternalAnnotationKey] = *sourceURI
		err := isvcutils.ValidateStorageURI(ctx, sourceURI, p.client)
		if err != nil {
			return fmt.Errorf("StorageURI not supported: %w", err)
		}
	}
	if storageContainerName != nil && *storageContainerName != "" {
		annotations[constants.StorageContainerNameAnnotationKey] = *storageContainerName
	}
	return nil
}

// addConfidentialAnnotations sets confidential annotations on the service/deployment if
// the predictor's ConfidentialSpec is enabled. These annotations are read by the webhook
// mutator to inject environment variables for confidential model serving.
func addConfidentialAnnotations(predictor *v1beta1.PredictorSpec, annotations map[string]string) {
	confidential := v1beta1.GetConfidentialSpecFromPredictor(predictor)
	if confidential == nil || !confidential.Enabled {
		return
	}
	annotations[constants.ConfidentialEnabledAnnotationKey] = "true"
	if confidential.ResourceId != nil && *confidential.ResourceId != "" {
		annotations[constants.ConfidentialResourceIdAnnotationKey] = *confidential.ResourceId
	}
}

func (p *Predictor) reconcileModel(ctx context.Context, isvc *v1beta1.InferenceService, multiNodeEnabled bool) (v1alpha1.ServingRuntimeSpec, map[string]string, error) {
	var sRuntime v1alpha1.ServingRuntimeSpec
	var runtimeAnnotations map[string]string

	if isvc.Spec.Predictor.Model.Runtime != nil {
		// Get runtime and annotations
		r, annotations, err, isClusterServingRuntime := isvcutils.GetServingRuntime(ctx, p.client, *isvc.Spec.Predictor.Model.Runtime, isvc.Namespace)
		if err != nil {
			isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
				Reason:  v1beta1.RuntimeNotRecognized,
				Message: "Waiting for runtime to become available",
			})
			return sRuntime, nil, err
		}
		runtimeAnnotations = annotations

		if r.IsDisabled() {
			isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
				Reason:  v1beta1.RuntimeDisabled,
				Message: "Specified runtime is disabled",
			})
			return sRuntime, nil, fmt.Errorf("specified runtime %s is disabled", *isvc.Spec.Predictor.Model.Runtime)
		}

		if isvc.Spec.Predictor.Model.ProtocolVersion != nil &&
			!r.IsProtocolVersionSupported(*isvc.Spec.Predictor.Model.ProtocolVersion) {
			isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
				Reason:  v1beta1.NoSupportingRuntime,
				Message: "Specified runtime does not support specified protocol version",
			})
			return sRuntime, nil, fmt.Errorf("specified runtime %s does not support specified protocol version", *isvc.Spec.Predictor.Model.Runtime)
		}

		// Verify that the selected runtime supports the specified framework.
		if !isvc.Spec.Predictor.Model.RuntimeSupportsModel(r) {
			isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
				Reason:  v1beta1.NoSupportingRuntime,
				Message: "Specified runtime does not support specified framework/version",
			})
			return sRuntime, nil, fmt.Errorf("specified runtime %s does not support specified framework/version", *isvc.Spec.Predictor.Model.Runtime)
		}

		// set runtime defaults after validation
		isvc.SetRuntimeDefaults(runtimeAnnotations)

		sRuntime = *r
		if isClusterServingRuntime {
			isvc.Status.ClusterServingRuntimeName = *isvc.Spec.Predictor.Model.Runtime
			isvc.Status.ServingRuntimeName = ""
		} else {
			isvc.Status.ServingRuntimeName = *isvc.Spec.Predictor.Model.Runtime
			isvc.Status.ClusterServingRuntimeName = ""
		}
	} else {
		runtimes, err := isvc.Spec.Predictor.Model.GetSupportingRuntimes(ctx, p.client, isvc.Namespace, false, multiNodeEnabled)
		if err != nil {
			return sRuntime, nil, err
		}
		if len(runtimes) == 0 {
			isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
				Reason:  v1beta1.NoSupportingRuntime,
				Message: "No runtime found to support specified framework/version",
			})
			return sRuntime, nil, fmt.Errorf("no runtime found to support predictor with model type: %v", isvc.Spec.Predictor.Model.ModelFormat)
		}
		// Get first supporting runtime.
		sRuntime = runtimes[0].Spec
		isvc.Spec.Predictor.Model.Runtime = &runtimes[0].Name
		_, annotations, _, isClusterServingRuntime := isvcutils.GetServingRuntime(ctx, p.client, runtimes[0].Name, isvc.Namespace)
		runtimeAnnotations = annotations
		if isClusterServingRuntime {
			isvc.Status.ClusterServingRuntimeName = runtimes[0].Name
			isvc.Status.ServingRuntimeName = ""
		} else {
			isvc.Status.ServingRuntimeName = runtimes[0].Name
			isvc.Status.ClusterServingRuntimeName = ""
		}

		// set runtime defaults for auto-selected runtime
		isvc.SetRuntimeDefaults(runtimeAnnotations)
	}
	// assign protocol version to inferenceservice based on runtime selected
	if isvc.Spec.Predictor.Model.ProtocolVersion == nil {
		protocolVersion := constants.GetProtocolVersionString(
			constants.ProtocolVersion(
				v1beta1.GetProtocolVersionPriority(sRuntime.ProtocolVersions),
			),
		)
		isvc.Spec.Predictor.Model.ProtocolVersion = &protocolVersion
	}

	return sRuntime, runtimeAnnotations, nil
}

func (p *Predictor) buildPodSpec(isvc *v1beta1.InferenceService, sRuntime v1alpha1.ServingRuntimeSpec, runtimeAnnotations map[string]string) (corev1.PodSpec, error) {
	var podSpec corev1.PodSpec
	var predContainer *corev1.Container
	var err error

	if len(sRuntime.Containers) == 0 {
		isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
			Reason:  v1beta1.InvalidPredictorSpec,
			Message: ErrNoContainerFound,
		})
		return podSpec, errors.New(ErrNoContainerFound)
	}
	var mergedPodSpec *corev1.PodSpec
	_, predContainer, mergedPodSpec, err = isvcutils.MergeServingRuntimeAndInferenceServiceSpecs(sRuntime.Containers, isvc.Spec.Predictor.Model.Container, isvc, constants.InferenceServiceContainerName, sRuntime.ServingRuntimePodSpec, isvc.Spec.Predictor.PodSpec)
	if err != nil {
		return podSpec, err
	}

	// Replace placeholders in runtime container by values from inferenceservice metadata
	if err = isvcutils.ReplacePlaceholders(predContainer, isvc.ObjectMeta); err != nil {
		isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
			Reason:  v1beta1.InvalidPredictorSpec,
			Message: fmt.Sprintf(ErrInvalidPlaceholder, *isvc.Spec.Predictor.Model.Runtime, predContainer.Name),
		})
		return podSpec, errors.Wrapf(err, ErrInvalidPlaceholder, *isvc.Spec.Predictor.Model.Runtime, predContainer.Name)
	}

	// Update image tag if GPU is enabled or runtime version is provided
	isvcutils.UpdateImageTag(predContainer, isvc.Spec.Predictor.Model.RuntimeVersion, isvc.Spec.Predictor.Model.Runtime, runtimeAnnotations)

	podSpec = *mergedPodSpec
	podSpec.Containers = []corev1.Container{*predContainer}

	containerIndexInSR := isvcutils.GetContainerIndexByName(sRuntime.Containers, constants.TransformerContainerName)
	containerIndexInIS := isvcutils.GetContainerIndexByName(isvc.Spec.Predictor.Containers, constants.TransformerContainerName)

	var transformerContainer *corev1.Container
	switch {
	case containerIndexInSR != -1 && containerIndexInIS != -1:
		// Merge transformer container from ServingRuntime and InferenceService
		transformerContainer, err = isvcutils.MergeRuntimeContainers(&sRuntime.Containers[containerIndexInSR], &isvc.Spec.Predictor.Containers[containerIndexInIS])
		if err != nil {
			return podSpec, err
		}
	case containerIndexInSR != -1:
		transformerContainer = &sRuntime.Containers[containerIndexInSR]
	case containerIndexInIS != -1:
		transformerContainer = &isvc.Spec.Predictor.Containers[containerIndexInIS]
	}

	if transformerContainer != nil {
		// Replace placeholders in transformer container by values from inferenceservice metadata
		if err = isvcutils.ReplacePlaceholders(transformerContainer, isvc.ObjectMeta); err != nil {
			isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
				Reason:  v1beta1.InvalidPredictorSpec,
				Message: fmt.Sprintf(ErrInvalidPlaceholder, *isvc.Spec.Predictor.Model.Runtime, transformerContainer.Name),
			})
			return podSpec, errors.Wrapf(err, ErrInvalidPlaceholder, *isvc.Spec.Predictor.Model.Runtime, transformerContainer.Name)
		}
		podSpec.Containers = append(podSpec.Containers, *transformerContainer)
	}

	// Append all containers except the predictor and transformer containers from ServingRuntime
	for _, container := range sRuntime.Containers {
		if container.Name != constants.InferenceServiceContainerName && container.Name != constants.TransformerContainerName {
			podSpec.Containers = append(podSpec.Containers, container)
		}
	}

	// Append all containers except the transformer container from InferenceService
	for _, container := range isvc.Spec.Predictor.Containers {
		if container.Name != constants.TransformerContainerName {
			podSpec.Containers = append(podSpec.Containers, container)
		}
	}

	return podSpec, nil
}

func (p *Predictor) buildObjectMeta(isvc *v1beta1.InferenceService, predictorName string, sRuntimeLabels, predictorLabels, sRuntimeAnnotations, annotations, predictorAnnotations map[string]string) metav1.ObjectMeta {
	// Labels and annotations priority: predictor component > isvc > ServingRuntimePodSpec
	// Labels and annotations from high priority will overwrite that from low priority
	return metav1.ObjectMeta{
		Name:      predictorName,
		Namespace: isvc.Namespace,
		Labels: utils.Union(
			sRuntimeLabels,
			isvc.Labels,
			predictorLabels,
			map[string]string{
				constants.InferenceServicePodLabelKey: isvc.Name,
				constants.KServiceComponentLabel:      string(v1beta1.PredictorComponent),
			},
		),
		Annotations: utils.Union(
			sRuntimeAnnotations,
			annotations,
			predictorAnnotations,
		),
	}
}

func (p *Predictor) reconcileWorker(sRuntime v1alpha1.ServingRuntimeSpec, isvc *v1beta1.InferenceService, podSpec *corev1.PodSpec, annotations, predictorAnnotations map[string]string, isvcGeneration string) (metav1.ObjectMeta, *corev1.PodSpec, error) {
	var workerObjectMeta metav1.ObjectMeta
	var workerPodSpec *corev1.PodSpec
	var err error

	sRuntimeWorkerAnnotations := sRuntime.WorkerSpec.Annotations
	sRuntimeWorkerLabels := sRuntime.WorkerSpec.Labels

	if workerPodSpec, err = multiNodeProcess(sRuntime, isvc, podSpec, annotations, isvcGeneration); err != nil {
		return workerObjectMeta, workerPodSpec, err
	}

	workerObjectMeta = metav1.ObjectMeta{
		Name:      constants.PredictorWorkerServiceName(isvc.Name),
		Namespace: isvc.Namespace,
		Labels: utils.Union(
			sRuntimeWorkerLabels,
			isvc.Labels,
			isvc.Spec.Predictor.Labels,
			map[string]string{
				constants.InferenceServiceGenerationPodLabelKey: isvcGeneration,
				constants.InferenceServicePodLabelKey:           isvc.Name,
				constants.KServiceComponentLabel:                string(v1beta1.PredictorComponent),
			},
		),
		Annotations: utils.Union(
			sRuntimeWorkerAnnotations,
			annotations,
			predictorAnnotations,
		),
	}

	return workerObjectMeta, workerPodSpec, nil
}

func multiNodeProcess(sRuntime v1alpha1.ServingRuntimeSpec, isvc *v1beta1.InferenceService, podSpec *corev1.PodSpec, annotations map[string]string, isvcGeneration string) (*corev1.PodSpec, error) {
	var workerContainer *corev1.Container
	var mergedWorkerPodSpec *corev1.PodSpec
	var err error

	// Initialize PipelineParallelSize and TensorParallelSize if not set
	if sRuntime.WorkerSpec.PipelineParallelSize == nil {
		sRuntime.WorkerSpec.PipelineParallelSize = ptr.To(constants.DefaultPipelineParallelSize)
	}
	if sRuntime.WorkerSpec.TensorParallelSize == nil {
		sRuntime.WorkerSpec.TensorParallelSize = ptr.To(constants.DefaultTensorParallelSize)
	}

	// Set the PipelineParallelSize from InferenceService to ServingRuntime workerSpec.PipelineParallelSize
	if isvc.Spec.Predictor.WorkerSpec.PipelineParallelSize != nil {
		sRuntime.WorkerSpec.PipelineParallelSize = isvc.Spec.Predictor.WorkerSpec.PipelineParallelSize
	}
	// Set the TensorParallelSize from InferenceService to ServingRuntime workerSpec.TensorParallelSize
	if isvc.Spec.Predictor.WorkerSpec.TensorParallelSize != nil {
		sRuntime.WorkerSpec.TensorParallelSize = isvc.Spec.Predictor.WorkerSpec.TensorParallelSize
	}

	if sRuntime.WorkerSpec == nil {
		errMsg := "you cannot set WorkerSpec in the InferenceService if the ServingRuntime does not have a WorkerSpec"
		isvc.Status.PropagateRawStatusWithMessages(v1beta1.PredictorComponent, v1beta1.InvalidWorkerSpecNotSet, errMsg, corev1.ConditionFalse)
		return nil, errors.New(errMsg)
	}
	// Check if workerSpec in ServingRuntime does not have worker containers information, it should return errors
	if len(sRuntime.WorkerSpec.Containers) == 0 {
		errMsg := "No workerSpec container configuration found in selected serving runtime"
		isvc.Status.UpdateModelTransitionStatus(v1beta1.InvalidSpec, &v1beta1.FailureInfo{
			Reason:  v1beta1.InvalidPredictorSpec,
			Message: errMsg,
		})
		return nil, errors.New(errMsg)
	}

	targetisvcContainer := corev1.Container{}
	if isvc.Spec.Predictor.WorkerSpec.Containers != nil {
		targetisvcContainer = isvc.Spec.Predictor.WorkerSpec.Containers[0]
	}
	_, workerContainer, mergedWorkerPodSpec, err = isvcutils.MergeServingRuntimeAndInferenceServiceSpecs(sRuntime.WorkerSpec.Containers, targetisvcContainer, isvc, constants.WorkerContainerName, sRuntime.WorkerSpec.ServingRuntimePodSpec, isvc.Spec.Predictor.WorkerSpec.PodSpec)
	if err != nil {
		return nil, err
	}

	mergedWorkerPodSpec.Containers = []corev1.Container{
		*workerContainer,
	}

	// Calculate node count and GPU allocation based on executor backend mode.
	var nodeCount, workerNodeGPUCount, headNodeGPUCount int
	executorBackend := sRuntime.Annotations[constants.MultiNodeExecutorBackendAnnotationKey]

	if executorBackend == constants.MultiNodeExecutorBackendMp {
		// mp mode: PP determines node count, TP determines GPUs per node
		nodeCount, workerNodeGPUCount, headNodeGPUCount = computeMpNodeAndGPUs(
			*sRuntime.WorkerSpec.PipelineParallelSize, *sRuntime.WorkerSpec.TensorParallelSize)
	} else {
		// ray mode (default): compute based on total GPU count and worker GPU resources
		totalRequestGPUCount := *sRuntime.WorkerSpec.TensorParallelSize * *sRuntime.WorkerSpec.PipelineParallelSize
		var err error
		nodeCount, workerNodeGPUCount, headNodeGPUCount, err = computeRayNodeAndGPUs(mergedWorkerPodSpec, totalRequestGPUCount, podSpec)
		if err != nil {
			return nil, err
		}
	}

	// Add required environment variables: PipelineParallelSize, TensorParallelSize
	// Deployment node deployment
	if err := isvcutils.AddEnvVarToPodSpec(podSpec, constants.InferenceServiceContainerName, constants.PipelineParallelSizeEnvName, strconv.Itoa(*sRuntime.WorkerSpec.PipelineParallelSize)); err != nil {
		return nil, errors.Wrapf(err, "failed to add %s environment to the container(%s)", constants.PipelineParallelSizeEnvName, constants.InferenceServiceContainerName)
	}
	if err := isvcutils.AddEnvVarToPodSpec(podSpec, constants.InferenceServiceContainerName, constants.TensorParallelSizeEnvName, strconv.Itoa(*sRuntime.WorkerSpec.TensorParallelSize)); err != nil {
		return nil, errors.Wrapf(err, "failed to add %s environment to the container(%s)", constants.TensorParallelSizeEnvName, constants.InferenceServiceContainerName)
	}
	if err := isvcutils.AddEnvVarToPodSpec(podSpec, constants.InferenceServiceContainerName, constants.RayNodeCountEnvName, strconv.Itoa(nodeCount)); err != nil {
		return nil, errors.Wrapf(err, "failed to add %s environment to the container(%s)", constants.RayNodeCountEnvName, constants.InferenceServiceContainerName)
	}
	if err := isvcutils.AddEnvVarToPodSpec(podSpec, constants.InferenceServiceContainerName, constants.RequestGPUCountEnvName, strconv.Itoa(headNodeGPUCount)); err != nil {
		return nil, errors.Wrapf(err, "failed to add %s environment to the container(%s)", constants.RequestGPUCountEnvName, constants.InferenceServiceContainerName)
	}

	// Set the environment variable for "isvc name" to the MODEL_NAME when multiNodeEnabled is true.
	if err := isvcutils.AddEnvVarToPodSpec(podSpec, constants.InferenceServiceContainerName, "MODEL_NAME", isvc.Name); err != nil {
		return nil, errors.Wrapf(err, "failed to add MODEL_NAME environment to the container(%s)", constants.InferenceServiceContainerName)
	}

	deploymentAnnotations := annotations[constants.StorageInitializerSourceUriInternalAnnotationKey]
	storageProtocol := strings.Split(deploymentAnnotations, "://")[0]
	if storageProtocol == "pvc" || storageProtocol == "oci" || storageProtocol == "oci+csi" {
		// Set the environment variable for "/mnt/models" to the MODEL_DIR when multiNodeEnabled is true.
		if err := isvcutils.AddEnvVarToPodSpec(podSpec, constants.InferenceServiceContainerName, "MODEL_DIR", constants.DefaultModelLocalMountPath); err != nil {
			return nil, errors.Wrapf(err, "failed to add MODEL_DIR environment to the container(%s)", constants.DefaultModelLocalMountPath)
		}
	}
	// Worker node deployment
	if err := isvcutils.AddEnvVarToPodSpec(mergedWorkerPodSpec, constants.WorkerContainerName, constants.RayNodeCountEnvName, strconv.Itoa(nodeCount)); err != nil {
		return nil, errors.Wrapf(err, "failed to add %s environment to the container(%s)", constants.RayNodeCountEnvName, constants.WorkerContainerName)
	}
	if err := isvcutils.AddEnvVarToPodSpec(mergedWorkerPodSpec, constants.WorkerContainerName, constants.RequestGPUCountEnvName, strconv.Itoa(workerNodeGPUCount)); err != nil {
		return nil, errors.Wrapf(err, "failed to add %s environment to the container(%s)", constants.RequestGPUCountEnvName, constants.WorkerContainerName)
	}
	if err := isvcutils.AddEnvVarToPodSpec(mergedWorkerPodSpec, constants.WorkerContainerName, constants.PipelineParallelSizeEnvName, strconv.Itoa(*sRuntime.WorkerSpec.PipelineParallelSize)); err != nil {
		return nil, errors.Wrapf(err, "failed to add %s environment to the container(%s)", constants.PipelineParallelSizeEnvName, constants.WorkerContainerName)
	}
	if err := isvcutils.AddEnvVarToPodSpec(mergedWorkerPodSpec, constants.WorkerContainerName, constants.TensorParallelSizeEnvName, strconv.Itoa(*sRuntime.WorkerSpec.TensorParallelSize)); err != nil {
		return nil, errors.Wrapf(err, "failed to add %s environment to the container(%s)", constants.TensorParallelSizeEnvName, constants.WorkerContainerName)
	}
	// Set the environment variable for "isvc name" to the ISVC_NAME when multiNodeEnabled is true.
	if err := isvcutils.AddEnvVarToPodSpec(mergedWorkerPodSpec, constants.WorkerContainerName, "ISVC_NAME", isvc.Name); err != nil {
		return nil, errors.Wrapf(err, "failed to add ISVC_NAME environment to the container(%s)", constants.WorkerContainerName)
	}
	// Set the environment variable for "isvc name" to the HEAD_SVC when multiNodeEnabled is true.
	if err := isvcutils.AddEnvVarToPodSpec(mergedWorkerPodSpec, constants.WorkerContainerName, "HEAD_SVC", constants.GetHeadServiceName(isvc.Name, isvcGeneration)); err != nil {
		return nil, errors.Wrapf(err, "failed to add HEAD_SVC environment to the container(%s)", constants.WorkerContainerName)
	}
	// Set the environment variable for worker headless service name to the WORKER_SVC when multiNodeEnabled is true.
	if err := isvcutils.AddEnvVarToPodSpec(mergedWorkerPodSpec, constants.WorkerContainerName, "WORKER_SVC", constants.GetWorkerServiceName(constants.PredictorServiceName(isvc.Name, isvc.Spec.Predictor.Name), isvcGeneration)); err != nil {
		return nil, errors.Wrapf(err, "failed to add WORKER_SVC environment to the container(%s)", constants.WorkerContainerName)
	}
	return mergedWorkerPodSpec, nil
}

// The `rayNodeCount` is determined based on the requested GPU count.
// We use the GPU resource defined in `workerSpec` to calculate the required GPU count.
// The `rayNodeCount` is set to the ceiling value of (total requested GPU count / GPUs per worker node).
// The head node GPU count is determined by subtracting (workerSpec GPU resource * (rayNodeCount - 1)) from the total GPU count.
// If the head node has a predefined GPU count, it takes precedence.
// However, if the total required GPU count is less than the sum of (head node GPU count + workerSpec GPU resource * rayNodeCount), an error is raised.
func computeRayNodeAndGPUs(mergedWorkerPodSpec *corev1.PodSpec, totalRequestGPUCount int, podSpec *corev1.PodSpec) (int, int, int, error) {
	getGPUResourceQty := func(spec *corev1.PodSpec) int {
		if _, gpuResourceQuantity, exist := utils.GetGPUResourceQtyByType(&spec.Containers[0].Resources, "Request"); exist {
			return int(gpuResourceQuantity.Value())
		}
		return 0
	}

	computeRayNodes := func(totalGPUs, workerGPUs int) int {
		if workerGPUs == 0 {
			return 1
		}
		return int(math.Ceil(float64(totalGPUs) / float64(workerGPUs)))
	}

	validateGPUAllocation := func(rayNodeCount, headNodeGPUCount, workerNodeGPUCount int) error {
		if totalRequestGPUCount > headNodeGPUCount+(workerNodeGPUCount*(rayNodeCount-1)) {
			return fmt.Errorf(ErrRayClusterInsufficientGPUs, totalRequestGPUCount, headNodeGPUCount, workerNodeGPUCount*(rayNodeCount-1))
		}
		return nil
	}

	var rayNodeCount int
	headNodeGPUCount := getGPUResourceQty(podSpec)
	workerNodeGPUCount := getGPUResourceQty(mergedWorkerPodSpec)

	// Case 1 & 2: At least worker GPUs are set
	if workerNodeGPUCount > 0 {
		rayNodeCount = computeRayNodes(totalRequestGPUCount, workerNodeGPUCount)
		newHeadNodeGPUCount := totalRequestGPUCount - workerNodeGPUCount*(rayNodeCount-1)

		if headNodeGPUCount > 0 {
			rayNodeCountByHeadGpuCount := computeRayNodes(totalRequestGPUCount, headNodeGPUCount)
			if rayNodeCountByHeadGpuCount == 1 {
				rayNodeCount = 1
			}
		} else if headNodeGPUCount == 0 {
			headNodeGPUCount = newHeadNodeGPUCount
		}

		// Use only head node with total request gpu count if it can satisfy the GPU requirement
		if rayNodeCount == 1 {
			workerNodeGPUCount = 0
			headNodeGPUCount = totalRequestGPUCount
		}

		if err := validateGPUAllocation(rayNodeCount, headNodeGPUCount, workerNodeGPUCount); err != nil {
			return 0, 0, 0, err
		}
		return rayNodeCount, workerNodeGPUCount, headNodeGPUCount, nil
	}

	// Case 3: Only head GPU is set
	if headNodeGPUCount > 0 {
		remainingGPUs := totalRequestGPUCount - headNodeGPUCount
		rayNodeCount = 1
		workerNodeGPUCount = 1

		if remainingGPUs > 0 {
			rayNodeCount = computeRayNodes(remainingGPUs, workerNodeGPUCount) + 1 // Single GPU worker nodes
		}

		if err := validateGPUAllocation(rayNodeCount, headNodeGPUCount, workerNodeGPUCount); err != nil {
			return 0, 0, 0, err
		}
		return rayNodeCount, workerNodeGPUCount, headNodeGPUCount, nil
	}

	// Case 4: No GPUs found → Default values
	return totalRequestGPUCount, 1, 1, nil
}

// computeMpNodeAndGPUs computes node count and GPU allocation for mp (multiprocessing) executor backend.
// In mp mode, PipelineParallelSize directly determines the number of nodes,
// and TensorParallelSize determines the number of GPUs per node.
func computeMpNodeAndGPUs(pipelineParallelSize, tensorParallelSize int) (int, int, int) {
	nodeCount := pipelineParallelSize
	gpuPerNode := tensorParallelSize
	return nodeCount, gpuPerNode, gpuPerNode
}

func (p *Predictor) reconcileRawDeployment(ctx context.Context, isvc *v1beta1.InferenceService, objectMeta, workerObjectMeta metav1.ObjectMeta, podSpec, workerPodSpec *corev1.PodSpec) (*raw.RawKubeReconciler, error) {
	isvcConfigMap, err := v1beta1.GetInferenceServiceConfigMap(ctx, p.clientset)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get InferenceService ConfigMap")
	}

	storageInitializerConfig, err := v1beta1.GetStorageInitializerConfigs(isvcConfigMap)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get StorageInitializer config")
	}

	modelStorageSpec := isvc.Spec.Predictor.GetImplementation().GetStorageSpec()
	credentialBuilder := credentials.NewCredentialBuilder(p.client, p.clientset, isvcConfigMap)

	var storageContainerSpec *v1alpha1.StorageContainerSpec
	if len(isvc.Spec.Predictor.StorageUris) > 0 {
		storageContainerSpec, err = pod.GetStorageContainerSpec(ctx, isvc.Spec.Predictor.StorageUris[0].Uri, isvc.Spec.Predictor.StorageContainerName, p.client)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to get storage container spec")
		}
	}

	var storageSpec *v1beta1.StorageSpec
	if modelStorageSpec != nil {
		storageSpec = &modelStorageSpec.StorageSpec
	}

	componentExt := isvc.Spec.Predictor.ComponentExtensionSpec
	adjustStableMinReplicasForCanaries(isvc, &componentExt)

	r, err := raw.NewRawKubeReconciler(ctx, p.client, p.clientset, p.scheme, objectMeta, workerObjectMeta, &componentExt,
		podSpec, workerPodSpec, &isvc.Spec.Predictor.StorageUris, storageInitializerConfig, storageSpec, credentialBuilder, storageContainerSpec)
	if err != nil {
		return nil, errors.Wrapf(err, "fails to create NewRawKubeReconciler for predictor")
	}

	deploymentList, err := r.Reconcile(ctx, isvc)
	if err != nil {
		return nil, errors.Wrapf(err, "fails to reconcile predictor")
	}

	propagatePlatformWorkloadStatus(isvc, r.Workload)

	if !utils.GetForceStopRuntime(isvc) {
		podReason, podMessage, err := p.blockedPodReason(ctx, isvc, deploymentList)
		if err != nil {
			return nil, errors.Wrapf(err, "fails to read predictor pod status")
		}
		isvc.Status.PropagateRawStatus(v1beta1.PredictorComponent, deploymentList, r.URL, v1beta1.WithBlockedPod(podReason, podMessage))
	}

	return r, nil
}

// blockedPodReason returns the scheduling or container startup failure of the
// first pod, by name, of a predictor Deployment that is unavailable or whose rollout failed.
func (p *Predictor) blockedPodReason(ctx context.Context, isvc *v1beta1.InferenceService, deployments []*appsv1.Deployment) (string, string, error) {
	var candidates []corev1.Pod
	for _, deployment := range deployments {
		if deployment == nil || deployment.Spec.Selector == nil || !isDeploymentFailing(deployment) {
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(deployment.Spec.Selector)
		if err != nil {
			return "", "", err
		}
		pods := &corev1.PodList{}
		if err := p.client.List(ctx, pods, client.InNamespace(isvc.Namespace),
			client.MatchingLabelsSelector{Selector: selector}); err != nil {
			return "", "", err
		}
		candidates = append(candidates, pods.Items...)
	}
	// List order is not guaranteed; a stable pick avoids status churn.
	slices.SortFunc(candidates, func(a, b corev1.Pod) int { return strings.Compare(a.Name, b.Name) })
	for i := range candidates {
		if reason, message := utils.PodBlockedReason(&candidates[i]); reason != "" {
			return reason, message, nil
		}
	}
	return "", "", nil
}

// isDeploymentFailing reports whether the Deployment is unavailable or its rollout failed.
// During a rollout the old ReplicaSet keeps Available=True, so only Progressing=False reveals
// a new pod that cannot start.
func isDeploymentFailing(deployment *appsv1.Deployment) bool {
	available := false
	for _, condition := range deployment.Status.Conditions {
		switch condition.Type {
		case appsv1.DeploymentAvailable:
			available = condition.Status == corev1.ConditionTrue
		case appsv1.DeploymentProgressing:
			if condition.Status == corev1.ConditionFalse {
				return true
			}
		}
	}
	return !available
}

func (p *Predictor) reconcileKnativeDeployment(ctx context.Context, isvc *v1beta1.InferenceService, objectMeta *metav1.ObjectMeta, podSpec *corev1.PodSpec) (*knservingv1.ServiceStatus, error) {
	isvcConfigMap, err := v1beta1.GetInferenceServiceConfigMap(ctx, p.clientset)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get InferenceService ConfigMap")
	}

	storageInitializerConfig, err := v1beta1.GetStorageInitializerConfigs(isvcConfigMap)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get StorageInitializer config")
	}

	modelStorageSpec := isvc.Spec.Predictor.GetImplementation().GetStorageSpec()
	credentialBuilder := credentials.NewCredentialBuilder(p.client, p.clientset, isvcConfigMap)

	var storageContainerSpec *v1alpha1.StorageContainerSpec
	if len(isvc.Spec.Predictor.StorageUris) > 0 {
		storageContainerSpec, err = pod.GetStorageContainerSpec(ctx, isvc.Spec.Predictor.StorageUris[0].Uri, isvc.Spec.Predictor.StorageContainerName, p.client)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to get storage container spec")
		}
	}

	var storageSpec *v1beta1.StorageSpec
	if modelStorageSpec != nil {
		storageSpec = &modelStorageSpec.StorageSpec
	}

	r := knative.NewKsvcReconciler(ctx, p.client, p.scheme, *objectMeta, &isvc.Spec.Predictor.ComponentExtensionSpec,
		podSpec, isvc.Status.Components[v1beta1.PredictorComponent], p.inferenceServiceConfig.ServiceLabelDisallowedList, &isvc.Spec.Predictor.StorageUris, storageInitializerConfig, storageSpec, credentialBuilder, storageContainerSpec)

	if err := controllerutil.SetControllerReference(isvc, r.Service, p.scheme); err != nil {
		return nil, errors.Wrapf(err, "fails to set owner reference for predictor")
	}
	kstatus, err := r.Reconcile(ctx)
	if err != nil {
		return nil, errors.Wrapf(err, "fails to reconcile predictor")
	}
	if !utils.GetForceStopRuntime(isvc) {
		isvc.Status.PropagateStatus(v1beta1.PredictorComponent, kstatus)
	}
	return kstatus, nil
}

func canaryReplicaCount(isvc *v1beta1.InferenceService, canary *v1beta1.CanarySpec) int32 {
	if canary.Predictor.MinReplicas != nil {
		return *canary.Predictor.MinReplicas
	}
	stableReplicas := int32(1)
	if isvc.Spec.Predictor.MinReplicas != nil {
		stableReplicas = *isvc.Spec.Predictor.MinReplicas
	}
	return int32(math.Ceil(float64(stableReplicas) * float64(canary.TrafficPercent) / 100))
}

// adjustStableMinReplicasForCanaries reduces the stable predictor's minReplicas
// by the replica count of canaries that are actually Ready (as reported in
// isvc.Status.CanaryStatuses). Not-ready canaries are not counted, so the
// stable Deployment is not scaled down until canary pods can serve traffic.
// This prevents a transient capacity gap during canary rollout.
func adjustStableMinReplicasForCanaries(isvc *v1beta1.InferenceService, componentExt *v1beta1.ComponentExtensionSpec) {
	if len(isvc.Spec.Canary) == 0 || componentExt.MinReplicas == nil {
		return
	}

	readyMap := make(map[string]bool, len(isvc.Status.CanaryStatuses))
	for _, cs := range isvc.Status.CanaryStatuses {
		readyMap[cs.Name] = cs.Ready
	}

	var readyCanaryReplicas int32
	for i := range isvc.Spec.Canary {
		canary := &isvc.Spec.Canary[i]
		if !readyMap[canary.Predictor.Name] {
			continue
		}
		readyCanaryReplicas += canaryReplicaCount(isvc, canary)
	}

	if readyCanaryReplicas > 0 {
		adjusted := max(*componentExt.MinReplicas-readyCanaryReplicas, 1)
		componentExt.MinReplicas = &adjusted
	}
}

func buildCanaryPredictor(stable v1beta1.PredictorSpec, canary v1beta1.CanarySpec, replicas int32) (v1beta1.PredictorSpec, error) {
	canaryPredictor := *stable.DeepCopy()
	if err := mergo.Merge(&canaryPredictor, canary.Predictor, mergo.WithOverride); err != nil {
		return canaryPredictor, fmt.Errorf("building canary predictor %q: %w", canary.Predictor.Name, err)
	}

	// Zero out autoscaling fields (validator rejects these on canary)
	canaryPredictor.MaxReplicas = 0
	canaryPredictor.ScaleTarget = nil
	canaryPredictor.ScaleMetric = nil
	canaryPredictor.AutoScaling = nil
	canaryPredictor.MinReplicas = &replicas

	return canaryPredictor, nil
}

func (p *Predictor) reconcileCanaryDeployments(ctx context.Context, isvc *v1beta1.InferenceService) (sets.Set[string], error) {
	stableName := constants.PredictorServiceName(isvc.Name, isvc.Spec.Predictor.Name)
	expectedNames := sets.New(stableName)

	// Add stable worker deployment and services if multi-node is enabled
	if isvc.Spec.Predictor.WorkerSpec != nil {
		isvcGeneration := strconv.FormatInt(isvc.Generation, 10)
		// Worker deployment
		expectedNames.Insert(constants.PredictorWorkerServiceName(isvc.Name))
		// Head headless service
		expectedNames.Insert(constants.GetHeadServiceName(stableName, isvcGeneration))
		// Worker headless service
		expectedNames.Insert(constants.GetWorkerServiceName(stableName, isvcGeneration))
	}

	stablePredictor := isvc.Spec.Predictor

	for i := range isvc.Spec.Canary {
		canary := &isvc.Spec.Canary[i]
		canaryName := constants.PredictorServiceName(isvc.Name, canary.Predictor.Name)
		expectedNames.Insert(canaryName)

		replicas := canaryReplicaCount(isvc, canary)
		canaryPredictor, err := buildCanaryPredictor(stablePredictor, *canary, replicas)
		if err != nil {
			return nil, err
		}

		canaryISVC := isvc.DeepCopy()
		canaryISVC.Spec.Predictor = canaryPredictor
		res, err := p.buildPredictorResources(ctx, canaryISVC, false)
		if err != nil {
			return nil, errors.Wrapf(err, "fails to build resources for canary %s", canary.Predictor.Name)
		}

		componentExt := v1beta1.ComponentExtensionSpec{}
		componentExt.MinReplicas = &replicas

		r, err := raw.NewRawKubeReconciler(ctx, p.client, p.clientset, p.scheme, res.objectMeta, metav1.ObjectMeta{},
			&componentExt, &res.podSpec, nil, nil, nil, nil, nil, nil)
		if err != nil {
			return nil, errors.Wrapf(err, "fails to create canary reconciler for %s", canary.Predictor.Name)
		}

		if _, err := r.Reconcile(ctx, isvc); err != nil {
			return nil, errors.Wrapf(err, "fails to reconcile canary %s", canary.Predictor.Name)
		}
		p.Log.Info("Reconciled canary deployment", "canary", canary.Predictor.Name, "trafficPercent", canary.TrafficPercent)
	}

	// Update canary status
	var canaryStatuses []v1beta1.CanaryStatus
	allReady := true
	for i := range isvc.Spec.Canary {
		canary := &isvc.Spec.Canary[i]
		canaryName := constants.PredictorServiceName(isvc.Name, canary.Predictor.Name)

		deploy := &appsv1.Deployment{}
		ready := false
		if err := p.client.Get(ctx, client.ObjectKey{Name: canaryName, Namespace: isvc.Namespace}, deploy); err == nil {
			ready = deploy.Status.AvailableReplicas > 0
		}
		if !ready {
			allReady = false
		}

		canaryStatuses = append(canaryStatuses, v1beta1.CanaryStatus{
			Name:           canary.Predictor.Name,
			Ready:          ready,
			TrafficPercent: canary.TrafficPercent,
		})
	}
	isvc.Status.CanaryStatuses = canaryStatuses

	if len(isvc.Spec.Canary) > 0 {
		status := corev1.ConditionTrue
		reason := "AllCanariesReady"
		if utils.GetForceStopRuntime(isvc) {
			status = corev1.ConditionFalse
			reason = string(v1beta1.StoppedISVCReason)
		} else if !allReady {
			status = corev1.ConditionFalse
			reason = "CanariesNotReady"
		}
		isvc.Status.SetCondition(v1beta1.CanaryPredictorReady, &apis.Condition{
			Type:   v1beta1.CanaryPredictorReady,
			Status: status,
			Reason: reason,
		})
	} else {
		isvc.Status.ClearCondition(v1beta1.CanaryPredictorReady)
	}

	return expectedNames, nil
}
