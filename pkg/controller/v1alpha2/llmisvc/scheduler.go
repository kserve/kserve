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
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"net"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/coreos/go-semver/semver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	igwapiv1alpha2 "github.com/kserve/kserve/pkg/apis/gie/v1alpha2pool"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

const (
	tokenizerContainerName = "tokenizer"
	// Go does not track all process memory, so leave 10% below the container limit.
	schedulerGOMEMLIMITHeadroomDivisor = 10

	precisePrefixCacheScorerPlugin    = "precise-prefix-cache-scorer"
	prefixCacheScorerPlugin           = "prefix-cache-scorer"
	tokenProducerPlugin               = "token-producer"
	precisePrefixCacheProducerPlugin  = "precise-prefix-cache-producer"
	kvBlockScorerConfigField          = "kvBlockScorerConfig"
	dataParallelProfileHandlerPlugin  = "data-parallel-profile-handler"
	loraAffinityScorerPlugin          = "lora-affinity-scorer"
	coreMetricsExtractorPlugin        = "model-server-protocol-metrics"
	coreMetricsExtractorPluginRenamed = "core-metrics-extractor"
	metricsDataSourcePlugin           = "metrics-data-source"
	udsTokenizerBaseModelName         = "base"
	udsTokenizerSocketFile            = "/tmp/tokenizer/tokenizer-uds.socket" //nolint:gosec // G101: not a credential, UDS socket path
	tokenizerModelName                = "/mnt/models/base"                    // matches the vLLM render --model arg in config-llm-tokenizer.yaml
)

// reconcileScheduler manages the scheduler component and its related resources
// The scheduler handles load balancing for inference pods
// reconcileScheduler returns the features of the scheduler Deployment it
// applied, nil when the controller does not manage one.
func (r *LLMISVCReconciler) reconcileScheduler(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (*v1alpha2.SchedulerFeatures, error) {
	log.FromContext(ctx).Info("Reconciling Scheduler")

	if err := r.reconcileSchedulerServiceAccount(ctx, llmSvc); err != nil {
		return nil, err
	}

	// Emit a deprecation warning when the legacy monolithic precise-prefix-cache-scorer
	// plugin is detected. It will be automatically decomposed into the 3-plugin pipeline
	// (token-producer + precise-prefix-cache-producer + prefix-cache-scorer) during
	// version-gated migration. Users should migrate their inline config to use the
	// decomposed plugins directly.
	if hasPrecisePrefixCachePlugin(llmSvc.Spec) {
		log.FromContext(ctx).V(1).Info("DEPRECATION: precise-prefix-cache-scorer plugin detected in config.inline. " +
			"This monolithic plugin will be automatically decomposed into token-producer, " +
			"precise-prefix-cache-producer, and prefix-cache-scorer. " +
			"Please update your config.inline to use the decomposed plugins directly. " +
			"This implicit migration will be removed in a future release.")
		r.Eventf(llmSvc, corev1.EventTypeWarning, "DeprecatedPlugin",
			"LLMInferenceService %q uses precise-prefix-cache-scorer in config.inline. "+
				"Update config.inline to use token-producer, precise-prefix-cache-producer, and prefix-cache-scorer directly. "+
				"This implicit migration will be removed in a future release.", llmSvc.Name)
	}

	// Reconcile the tokenizer before the scheduler so that the tokenizer
	// Service DNS is resolvable by the time EPP's token-producer plugin
	// attempts its first connection.
	if err := r.reconcileTokenizerDeployment(ctx, llmSvc); err != nil {
		return nil, err
	}
	if err := r.reconcileTokenizerService(ctx, llmSvc); err != nil {
		return nil, err
	}

	features, err := r.reconcileSchedulerDeployment(ctx, llmSvc)
	if err != nil {
		return nil, err
	}
	if err := r.reconcileSchedulerService(ctx, llmSvc); err != nil {
		return nil, err
	}
	if err := r.reconcileSchedulerInferencePool(ctx, llmSvc); err != nil {
		return nil, err
	}

	if utils.GetForceStopRuntime(llmSvc) {
		llmSvc.MarkInferencePoolNotReady("Stopped", "Service is stopped")
	}

	return features, nil
}

// reconcileSchedulerAuthDelegatorBinding manages RBAC for authentication delegation
// This allows the scheduler to authenticate requests to `/metrics`
func (r *LLMISVCReconciler) reconcileSchedulerAuthDelegatorBinding(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, sa *corev1.ServiceAccount) error {
	authDelegatorBinding := r.expectedSchedulerAuthDelegatorBinding(llmSvc, sa)
	// Clean up binding if scheduler is not configured or uses external pool
	if utils.GetForceStopRuntime(llmSvc) || !llmSvc.DeletionTimestamp.IsZero() || llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil || llmSvc.Spec.Router.Scheduler.Template == nil || llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
		return Delete(ctx, r, llmSvc, authDelegatorBinding)
	}

	if err := Reconcile(ctx, r, llmSvc, &rbacv1.ClusterRoleBinding{}, authDelegatorBinding, semanticClusterRoleBindingIsEqual); err != nil {
		return fmt.Errorf("failed to reconcile scheduler clusterrolebinding %s: %w", authDelegatorBinding.GetName(), err)
	}

	return nil
}

// reconcileSchedulerRole manages the RBAC role for scheduler permissions
// The scheduler needs permissions to manage inference pools and related resources
func (r *LLMISVCReconciler) reconcileSchedulerRole(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	role := r.expectedSchedulerRole(llmSvc)
	// Clean up role if scheduler is not configured or uses external pool
	if utils.GetForceStopRuntime(llmSvc) || llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil || llmSvc.Spec.Router.Scheduler.Template == nil || llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
		return Delete(ctx, r, llmSvc, role)
	}
	if err := Reconcile(ctx, r, llmSvc, &rbacv1.Role{}, role, semanticRoleIsEqual); err != nil {
		return fmt.Errorf("failed to reconcile scheduler role %s/%s: %w", role.GetNamespace(), role.GetName(), err)
	}

	return nil
}

// reconcileSchedulerRoleBinding binds the scheduler role to its service account
// This grants the scheduler the necessary permissions to operate
func (r *LLMISVCReconciler) reconcileSchedulerRoleBinding(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, sa *corev1.ServiceAccount) error {
	roleBinding := r.expectedSchedulerRoleBinding(llmSvc, sa)
	// Clean up binding if scheduler is not configured or uses external pool
	if utils.GetForceStopRuntime(llmSvc) || llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil || llmSvc.Spec.Router.Scheduler.Template == nil || llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
		return Delete(ctx, r, llmSvc, roleBinding)
	}

	if err := Reconcile(ctx, r, llmSvc, &rbacv1.RoleBinding{}, roleBinding, semanticRoleBindingIsEqual); err != nil {
		return fmt.Errorf("failed to reconcile scheduler rolebinding %s/%s: %w", roleBinding.GetNamespace(), roleBinding.GetName(), err)
	}

	return nil
}

func (r *LLMISVCReconciler) reconcileSchedulerServiceAccount(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	serviceAccount, useExistingServiceAccount, err := r.expectedSchedulerServiceAccount(ctx, llmSvc)
	if err != nil {
		return fmt.Errorf("failed to create expected scheduler service account: %w", err)
	}

	if !llmSvc.DeletionTimestamp.IsZero() {
		return r.reconcileSchedulerAuthDelegatorBinding(ctx, llmSvc, serviceAccount)
	}

	if !useExistingServiceAccount {
		if utils.GetForceStopRuntime(llmSvc) || llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil || llmSvc.Spec.Router.Scheduler.Template == nil || llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
			return Delete(ctx, r, llmSvc, serviceAccount)
		}

		if err := Reconcile(ctx, r, llmSvc, &corev1.ServiceAccount{}, serviceAccount, semanticServiceAccountIsEqual); err != nil {
			return fmt.Errorf("failed to reconcile scheduler service account %s/%s: %w", serviceAccount.GetNamespace(), serviceAccount.GetName(), err)
		}
	}
	if err := r.reconcileSchedulerAuthDelegatorBinding(ctx, llmSvc, serviceAccount); err != nil {
		return err
	}

	if err := r.reconcileSchedulerRole(ctx, llmSvc); err != nil {
		return err
	}

	return r.reconcileSchedulerRoleBinding(ctx, llmSvc, serviceAccount)
}

// reconcileSchedulerDeployment returns the features read from the Deployment
// it applied, not from a cache that may still hold the previous revision.
func (r *LLMISVCReconciler) reconcileSchedulerDeployment(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (*v1alpha2.SchedulerFeatures, error) {
	scheduler, err := r.expectedSchedulerDeployment(ctx, llmSvc)
	if err != nil {
		return nil, fmt.Errorf("failed to build expected scheduler deployment: %w", err)
	}
	if isStopped := utils.GetForceStopRuntime(llmSvc); isStopped || llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil || llmSvc.Spec.Router.Scheduler.Template == nil || llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
		if isStopped {
			llmSvc.MarkSchedulerWorkloadNotReady("Stopped", "Service is stopped")
		} else {
			llmSvc.MarkSchedulerWorkloadUnset()
		}
		return nil, Delete(ctx, r, llmSvc, scheduler)
	}
	if err := Reconcile(ctx, r, llmSvc, &appsv1.Deployment{}, scheduler, semanticDeploymentIsEqual, PreserveDeploymentReplicas(), PreserveDeploymentSelector()); err != nil {
		return nil, fmt.Errorf("failed to reconcile scheduler deployment %s/%s: %w", scheduler.GetNamespace(), scheduler.GetName(), err)
	}
	features := &v1alpha2.SchedulerFeatures{
		FlowControl: schedulerFlowControlState(scheduler.Spec.Template.Spec.Containers),
	}
	if err := r.propagateComponentDeploymentStatus(ctx, scheduler, llmSvc.MarkSchedulerWorkloadReady, llmSvc.MarkSchedulerWorkloadNotReady); err != nil {
		return nil, err
	}
	return features, nil
}

func (r *LLMISVCReconciler) reconcileSchedulerInferencePool(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	shouldDelete := utils.GetForceStopRuntime(llmSvc) || llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil || llmSvc.Spec.Router.Scheduler.Template == nil || llmSvc.Spec.Router.Scheduler.Pool.HasRef()

	if err := r.reconcileV1InferencePool(ctx, llmSvc, shouldDelete); err != nil {
		return err
	}

	if err := r.reconcileV1Alpha2InferencePool(ctx, llmSvc, shouldDelete); err != nil {
		return err
	}

	return nil
}

// reconcileV1InferencePool reconciles the v1 InferencePool if the CRD is available.
func (r *LLMISVCReconciler) reconcileV1InferencePool(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, shouldDelete bool) error {
	expected := r.expectedSchedulerInferencePool(ctx, llmSvc)
	if shouldDelete {
		return Delete(ctx, r, llmSvc, expected)
	}
	return Reconcile(ctx, r, llmSvc, &igwapi.InferencePool{}, expected, semanticInferencePoolIsEqual)
}

// reconcileV1Alpha2InferencePool reconciles the v1alpha2 InferencePool.
// It is a no-op when the v1alpha2 InferencePool CRD is not installed on the cluster.
func (r *LLMISVCReconciler) reconcileV1Alpha2InferencePool(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, shouldDelete bool) error {
	if !shouldDelete && inferencePoolRequiresV1(&llmSvc.Spec) {
		// Do not publish a truncated, single-port copy of a multi-port pool.
		// Preserve existing legacy pools during migration, but allow explicit
		// cleanup to reach the delete path below.
		return nil
	}
	ok, err := utils.IsCrdAvailable(r.Config, igwapiv1alpha2.GroupVersion.String(), "InferencePool")
	if err != nil {
		return fmt.Errorf("checking v1alpha2 InferencePool CRD availability: %w", err)
	}
	if !ok {
		log.FromContext(ctx).V(2).Info("v1alpha2 InferencePool CRD not installed, skipping")
		return nil
	}
	expected := r.expectedSchedulerInferencePoolV1Alpha2(ctx, llmSvc)
	if shouldDelete {
		return Delete(ctx, r, llmSvc, expected)
	}
	return Reconcile(ctx, r, llmSvc, &igwapiv1alpha2.InferencePool{}, expected, semanticInferencePoolV1Alpha2IsEqual)
}

func managedInferencePoolMissingEndpointPickerRef(llmSvc *v1alpha2.LLMInferenceService) bool {
	return llmSvc.Spec.Router != nil &&
		llmSvc.Spec.Router.Scheduler != nil &&
		llmSvc.Spec.Router.Scheduler.Pool != nil &&
		!llmSvc.Spec.Router.Scheduler.Pool.HasRef() &&
		llmSvc.Spec.Router.Scheduler.Pool.Spec != nil &&
		llmSvc.Spec.Router.Scheduler.Pool.Spec.EndpointPickerRef == nil
}

func (r *LLMISVCReconciler) reconcileSchedulerService(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	expected := r.expectedSchedulerService(ctx, llmSvc)
	if utils.GetForceStopRuntime(llmSvc) || llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil || llmSvc.Spec.Router.Scheduler.Template == nil || llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
		return Delete(ctx, r, llmSvc, expected)
	}

	if err := Reconcile(ctx, r, llmSvc, &corev1.Service{}, expected, semanticServiceIsEqual); err != nil {
		return err
	}

	return nil
}

func (r *LLMISVCReconciler) expectedSchedulerService(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) *corev1.Service {
	logger := log.FromContext(ctx)
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      llmSvc.Spec.Router.EPPServiceName(llmSvc),
			Namespace: llmSvc.GetNamespace(),
			Labels:    SchedulerLabels(llmSvc),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: SchedulerLabels(llmSvc),
		},
	}

	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Template != nil {
		podSpec := llmSvc.Spec.Router.Scheduler.Template.DeepCopy()

		desiredPorts := sets.New("grpc", "grpc-health", "metrics", "zmq")

		actualPorts := make(map[string]*corev1.ContainerPort)
		for _, container := range podSpec.Containers {
			for _, port := range container.Ports {
				if desiredPorts.Has(port.Name) {
					actualPorts[port.Name] = port.DeepCopy()
				}
			}
		}

		if len(desiredPorts) != len(actualPorts) {
			// TODO should this be raised as failing condition? + check if grpc port matches what's defined in the inferencepool
			logger.Info("some ports are not matching", "desired", desiredPorts, "actual", maps.Keys(actualPorts))
		}

		servicePorts := make([]corev1.ServicePort, 0, len(actualPorts))
		for name, port := range actualPorts {
			servicePorts = append(servicePorts, corev1.ServicePort{
				Name:       name,
				Port:       port.ContainerPort,
				TargetPort: intstr.FromString(name),
				Protocol:   port.Protocol,
			})
		}

		sort.Slice(servicePorts, func(i, j int) bool {
			return servicePorts[i].Name < servicePorts[j].Name
		})

		svc.Spec.Ports = servicePorts
		configureSchedulerMetricsProtocol(svc, podSpec)
	}

	log.FromContext(ctx).V(2).Info("Expected router EPP service", "service", svc)

	return svc
}

func configureSchedulerMetricsProtocol(service *corev1.Service, pod *corev1.PodSpec) {
	protocol := "http"
	if schedulerMetricsTLSEnabled(pod) {
		protocol = "https"
	}
	for i := range service.Spec.Ports {
		if service.Spec.Ports[i].Name == "metrics" {
			service.Spec.Ports[i].AppProtocol = ptr.To(protocol)
			break
		}
	}
}

func schedulerMetricsTLSEnabled(pod *corev1.PodSpec) bool {
	if pod == nil {
		return false
	}
	for _, container := range pod.Containers {
		if !slices.ContainsFunc(container.Ports, func(port corev1.ContainerPort) bool {
			return port.Name == "metrics"
		}) {
			continue
		}
		args := slices.Concat(container.Command, container.Args)
		directory := ""
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				break
			}
			if value, found := strings.CutPrefix(arg, "--metrics-cert-dir="); found {
				directory = value
			} else if arg == "--metrics-cert-dir" && i+1 < len(args) {
				i++
				directory = args[i]
			}
		}
		return directory != ""
	}
	return false
}

func (r *LLMISVCReconciler) expectedSchedulerInferencePool(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) *igwapi.InferencePool {
	labels := SchedulerLabels(llmSvc)

	ip := &igwapi.InferencePool{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kmeta.ChildName(llmSvc.GetName(), "-inference-pool"),
			Namespace: llmSvc.GetNamespace(),
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
		},
	}
	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Pool != nil && llmSvc.Spec.Router.Scheduler.Pool.Spec != nil {
		ip.Spec = *llmSvc.Spec.Router.Scheduler.Pool.Spec.DeepCopy()
	}

	log.FromContext(ctx).V(2).Info("Expected router InferencePool", "inferencepool", ip)

	return ip
}

func (r *LLMISVCReconciler) expectedSchedulerInferencePoolV1Alpha2(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) *igwapiv1alpha2.InferencePool {
	labels := SchedulerLabels(llmSvc)

	// Define the desired ObjectMeta first
	// Use the same name as v1 pool - they can coexist because they're different CRDs (different API groups)
	desiredMeta := metav1.ObjectMeta{
		Name:      kmeta.ChildName(llmSvc.GetName(), "-inference-pool"),
		Namespace: llmSvc.GetNamespace(),
		Labels:    labels,
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
		},
	}

	ip := &igwapiv1alpha2.InferencePool{
		ObjectMeta: desiredMeta,
	}

	// Convert v1 spec to v1alpha2 using the built-in GIE conversion
	// Note: ConvertFrom overwrites ObjectMeta, so we must restore it after conversion
	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Pool != nil && llmSvc.Spec.Router.Scheduler.Pool.Spec != nil {
		srcPool := &igwapi.InferencePool{Spec: *llmSvc.Spec.Router.Scheduler.Pool.Spec.DeepCopy()}
		if err := ip.ConvertFrom(srcPool); err != nil {
			log.FromContext(ctx).Error(err, "Failed to convert InferencePool spec to v1alpha2")
		}
		// Restore the desired ObjectMeta after conversion (ConvertFrom overwrites it)
		ip.ObjectMeta = desiredMeta
	}

	log.FromContext(ctx).V(2).Info("Expected router InferencePool v1alpha2", "inferencepool", ip)

	return ip
}

func (r *LLMISVCReconciler) expectedSchedulerDeployment(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (*appsv1.Deployment, error) {
	labels := SchedulerLabels(llmSvc)

	var schedulerLabels map[string]string
	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil {
		schedulerLabels = llmSvc.Spec.Router.Scheduler.Labels
	}

	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      schedulerDeploymentName(llmSvc),
			Namespace: llmSvc.GetNamespace(),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
			Labels: labels,
		},
		Spec: appsv1.DeploymentSpec{
			Strategy: appsv1.DeploymentStrategy{
				// The current recommended EPP deployment pattern is to have a single active replica. This ensures
				// optimal performance of the stateful operations such prefix cache aware scorer.
				// The `Recreate` strategy ensures the old replica is killed immediately, and allow the new replica(s) to
				// quickly take over. This is particularly important in the high availability set up with leader
				// election, as the rolling update strategy would prevent the old leader being killed because
				// otherwise the maxUnavailable would be 100%.
				Type: appsv1.RecreateDeploymentStrategyType,
			},
			Selector: &metav1.LabelSelector{
				MatchLabels: deploymentSelectorLabels(labels, schedulerLabels),
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: maps.Clone(labels),
				},
			},
		},
	}

	r.propagateSchedulerMetadata(llmSvc, d)

	// Stop and delete paths only need the deployment identity and owner metadata.
	// Do not run scheduler migrations there: an invalid old EndpointPickerConfig
	// must not prevent cleanup of the existing scheduler.
	if utils.GetForceStopRuntime(llmSvc) ||
		llmSvc.Spec.Router == nil ||
		llmSvc.Spec.Router.Scheduler == nil ||
		llmSvc.Spec.Router.Scheduler.Template == nil ||
		llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
		return d, nil
	}

	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Template != nil {
		d.Spec.Replicas = llmSvc.Spec.Router.Scheduler.Replicas
		d.Spec.Template.Spec = *llmSvc.Spec.Router.Scheduler.Template.DeepCopy()

		curr := &appsv1.Deployment{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(d), curr); err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("failed to get current scheduler deployment %s/%s: %w", d.GetNamespace(), d.GetName(), err)
		}

		mainIdx := slices.IndexFunc(d.Spec.Template.Spec.Containers, func(c corev1.Container) bool {
			return c.Name == "main"
		})
		if mainIdx < 0 {
			log.FromContext(ctx).Info("Scheduler template does not have a container named \"main\", skipping arg injection")
		}

		if mainIdx >= 0 {
			mainContainer := &d.Spec.Template.Spec.Containers[mainIdx]

			if d.Spec.Replicas != nil && *d.Spec.Replicas > 1 &&
				!slices.Contains(mainContainer.Args, "--ha-enable-leader-election") &&
				!slices.Contains(mainContainer.Args, "-ha-enable-leader-election") {
				mainContainer.Args = append(mainContainer.Args,
					"--ha-enable-leader-election",
				)
			}

			mainContainer.Args = append(mainContainer.Args,
				preserveSchedulerConfig(llmSvc, curr)...,
			)

			// Inject tracing instrumentation when spec.tracing is set
			injectSchedulerTracing(llmSvc.Spec.Tracing, llmSvc.GetNamespace(), llmSvc.GetName(), mainContainer)
		}

		if isUsingTokenizerSidecar(llmSvc.Spec) {
			// The tokenizer sidecar mounts the base-model cache exactly like
			// the main workload, so the scheduler pod template must carry the
			// same cache metadata to be gated by the pod mutator while the
			// cache import is still in flight.
			propagateLocalModelCacheMetadata(llmSvc, &d.Spec.Template)

			var existingServiceAccount *corev1.ServiceAccount
			if llmSvc.Spec.Router.Scheduler.Template.ServiceAccountName != "" {
				existingServiceAccount = &corev1.ServiceAccount{}
				err := r.Get(ctx, types.NamespacedName{Name: llmSvc.Spec.Router.Scheduler.Template.ServiceAccountName, Namespace: llmSvc.Namespace}, existingServiceAccount)
				if err != nil {
					if !apierrors.IsNotFound(err) {
						return d, fmt.Errorf("failed to fetch existing scheduler service account %s/%s: %w", llmSvc.Namespace, llmSvc.Spec.Router.Scheduler.Template.ServiceAccountName, err)
					}
					// The service account may not exist yet (first reconciliation, cache lag)
					// or may have already been deleted (stop flow). Let attachModelArtifacts
					// handle credential injection with the default service account fallback.
					existingServiceAccount = nil
				}
			} else {
				// Use the generated scheduler SA which has credentials propagated from the main workload SA.
				sa, _, saErr := r.expectedSchedulerServiceAccount(ctx, llmSvc)
				if saErr != nil {
					return d, fmt.Errorf("failed to get expected scheduler service account: %w", saErr)
				}
				existingServiceAccount = sa
			}

			curr := &appsv1.Deployment{}
			if err := r.Get(ctx, client.ObjectKeyFromObject(d), curr); err != nil && !apierrors.IsNotFound(err) {
				return d, fmt.Errorf("failed to get current scheduler deployment %s/%s: %w", d.GetNamespace(), d.GetName(), err)
			}

			config, err := r.loadConfig(ctx)
			if err != nil {
				return d, fmt.Errorf("failed to load config for scheduler deployment %s/%s: %w", d.GetNamespace(), d.GetName(), err)
			}

			modelPath := path.Join(constants.DefaultModelLocalMountPath, "base")

			if err := r.attachModelArtifacts(ctx, existingServiceAccount, llmSvc, curr.Spec.Template.Spec, &d.Spec.Template.Spec, config, tokenizerContainerName, modelPath, constants.LLMISVCSchedulerAttachesLoRA); err != nil {
				return d, fmt.Errorf("failed to attach model artifacts to scheduler deployment: %w", err)
			}

			// Mutate scheduler config: inject UDS tokenizer settings, migrate
			// tokenProcessorConfig from indexerConfig to top-level parameters, and
			// rename deprecated blockSize to blockSizeTokens (schema changes in v0.6.0).
			if err := mutateSchedulerConfig(ctx, d, WithUdsTokenizerConfig, WithMigrateTokenProcessorConfig, WithMigrateBlockSizeToBlockSizeTokens); err != nil {
				return d, fmt.Errorf("failed to mutate scheduler config: %w", err)
			}
		}

		// Version-gated migrations (>= v0.7.0, >= v0.9.0, etc.): each migration
		// is gated to the minimum llm-d-router version that recognizes the new
		// plugin names / config shapes. The v0.7 binary deprecates old names but
		// still accepts them; v0.9 introduces the 3-plugin precise-prefix pipeline.
		reconcilerCfg, err := r.loadConfig(ctx)
		if err != nil {
			return d, fmt.Errorf("failed to load config for scheduler transform: %w", err)
		}
		// schedulerTransform strips the flags, so they have to be read first.
		droppedPortReason := droppedMetricsPortReason(d, llmSvc)
		metricsScheme, _ := strippedMetricsFlag(d, modelServerMetricsSchemeFlag)
		if err := schedulerTransform(ctx, d, llmSvc, reconcilerCfg.EnableTLS); err != nil {
			return d, fmt.Errorf("failed to apply scheduler migrations: %w", err)
		}
		if err := r.checkRoleFiltersOnLegacyBothWorkload(ctx, d, llmSvc); err != nil {
			return d, err
		}
		if droppedPortReason != "" {
			r.Eventf(llmSvc, corev1.EventTypeWarning, "MetricsPortNotApplied",
				"--model-server-metrics-port is dropped: %s", droppedPortReason)
		}
		// The preset adds the flag on every reconcile and the controller cannot read the file,
		// so warn only when the scheduler's command line changes.
		if metricsScheme == "https" && !hasWritableConfigText(d) && !slices.Equal(schedulerCommandLine(d), schedulerCommandLine(curr)) {
			r.Eventf(llmSvc, corev1.EventTypeWarning, "MetricsSchemeNotApplied",
				"--model-server-metrics-scheme=https is dropped: the scheduler config is a file the controller cannot edit; "+
					"set scheme https on its metrics-data-source plugin")
		}
	}

	log.FromContext(ctx).V(2).Info("Expected router scheduler deployment", "deployment", d)

	return d, nil
}

func eppGOMEMLIMIT(router *v1alpha2.RouterSpec) string {
	if router == nil || router.Scheduler == nil || router.Scheduler.Template == nil {
		return ""
	}

	podSpec := router.Scheduler.Template
	container := utils.GetContainerWithName(podSpec, mainContainerName)
	if container == nil {
		return ""
	}

	memoryLimit, ok := container.Resources.Limits[corev1.ResourceMemory]
	if !ok || memoryLimit.Sign() <= 0 {
		return ""
	}

	limitBytes := memoryLimit.Value()
	return strconv.FormatInt(limitBytes-limitBytes/schedulerGOMEMLIMITHeadroomDivisor, 10)
}

func (r *LLMISVCReconciler) propagateSchedulerMetadata(llmSvc *v1alpha2.LLMInferenceService, expected *appsv1.Deployment) {
	if llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil {
		return
	}
	utils.PropagateMap(llmSvc.Spec.Router.Scheduler.Labels, &expected.Spec.Template.Labels)
	utils.PropagateMap(llmSvc.Spec.Router.Scheduler.Annotations, &expected.Spec.Template.Annotations)
}

// inlineConfigTextFlags lists the config-text flag variants that carry inline
// YAML and can be rewritten by mutateSchedulerConfig. Go's flag package
// accepts both kebab-case and camelCase, so all four forms are valid.
var inlineConfigTextFlags = map[string]struct{}{
	"--config-text": {}, "-config-text": {}, "--configText": {}, "-configText": {},
}

// schedulerConfigFlags lists both kebab-case and camelCase variants because
// Go's flag package accepts either form.
var schedulerConfigFlags = map[string]struct{}{
	"--config-text": {}, "-config-text": {}, "--configText": {}, "-configText": {},
	"--config-file": {}, "-config-file": {}, "--configFile": {}, "-configFile": {},
}

// schedulerConfigText returns a hardcoded default EndpointPickerConfig for
// llm-d-router versions older than routerPresetMinVersion. Once all deployments
// have migrated to >= 0.11.0 this function can be removed in favor of the
// preset-only path.
func schedulerConfigText(llmSvc *v1alpha2.LLMInferenceService) string {
	// lora-affinity-scorer is injected into every profile when LoRA adapters
	// exist. The preset path does this in injectLoRAAffinityScorer; on this
	// legacy path it has to be interpolated into the text.
	var loraPlugin, loraProfileEntry string
	if llmSvc.Spec.Model.LoRA != nil && len(llmSvc.Spec.Model.LoRA.Adapters) > 0 {
		loraPlugin = fmt.Sprintf("- type: %s\n", loraAffinityScorerPlugin)
		loraProfileEntry = fmt.Sprintf("  - pluginRef: %s\n    weight: 4\n", loraAffinityScorerPlugin)
	}

	switch {
	case isOmniRuntime(llmSvc.Spec.Runtime):
		// Omni TTS/TTI on routers too old for presets: load-only profile.
		// queue-scorer is used instead of active-request-scorer so the text
		// matches what routers of this era already run.
		return fmt.Sprintf(`
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: queue-scorer
- type: max-score-picker
%sschedulingProfiles:
- name: default
  plugins:
%s  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: max-score-picker
`, loraPlugin, loraProfileEntry)
	case llmSvc.Spec.Prefill != nil:
		return fmt.Sprintf(`
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: prefill-filter
- type: decode-filter
- type: queue-scorer
- type: kv-cache-utilization-scorer
- type: active-request-scorer
- type: prefix-cache-scorer
- type: max-score-picker
- type: always-disagg-pd-decider
- type: disagg-profile-handler
  parameters:
    deciders:
      prefill: always-disagg-pd-decider
%sschedulingProfiles:
- name: prefill
  plugins:
  - pluginRef: prefill-filter
%s  - pluginRef: prefix-cache-scorer
    weight: 3
  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: kv-cache-utilization-scorer
    weight: 2
  - pluginRef: max-score-picker
- name: decode
  plugins:
  - pluginRef: decode-filter
%s  - pluginRef: active-request-scorer
    weight: 2
  - pluginRef: prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`, loraPlugin, loraProfileEntry, loraProfileEntry)
	default:
		return fmt.Sprintf(`
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: queue-scorer
- type: kv-cache-utilization-scorer
- type: prefix-cache-scorer
- type: no-hit-lru-scorer
- type: max-score-picker
%sschedulingProfiles:
- name: default
  plugins:
%s  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: kv-cache-utilization-scorer
    weight: 2
  - pluginRef: prefix-cache-scorer
    weight: 3
  - pluginRef: no-hit-lru-scorer
    weight: 2
  - pluginRef: max-score-picker
`, loraPlugin, loraProfileEntry)
	}
}

// preserveSchedulerConfig returns the config args for the scheduler container.
//
// Priority:
//  1. Explicit inline config (including resolved ConfigMap refs) - always wins.
//  2. Config flag already present in the template args - kept as-is (return nil).
//  3. --config-text in the current deployment - copied, so an upgrade keeps the running config.
//  4. Otherwise a fresh default is generated via schedulerConfigText(). That includes a
//     --config-file the owner removed from the template: the current deployment still has
//     its path, but the new pod may no longer mount the file.
func preserveSchedulerConfig(llmSvc *v1alpha2.LLMInferenceService, curr *appsv1.Deployment) []string {
	if llmSvc.Spec.Router != nil &&
		llmSvc.Spec.Router.Scheduler != nil &&
		llmSvc.Spec.Router.Scheduler.Config != nil &&
		llmSvc.Spec.Router.Scheduler.Config.Inline != nil {
		return []string{"--config-text", string(llmSvc.Spec.Router.Scheduler.Config.Inline.Raw)}
	}

	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Template != nil {
		if configFlagFromContainers(llmSvc.Spec.Router.Scheduler.Template.Containers) != nil {
			return nil
		}
	}

	if c := utils.GetContainerWithName(&curr.Spec.Template.Spec, "main"); c != nil {
		for i := range len(c.Args) - 1 {
			if _, ok := inlineConfigTextFlags[c.Args[i]]; ok {
				return []string{c.Args[i], c.Args[i+1]}
			}
		}
	}

	return []string{"--config-text", schedulerConfigText(llmSvc)}
}

// configFlagFromContainers scans the "main" container for a config flag and
// returns {flag, value} if found, nil otherwise. It skips --config-text=<yaml>:
// the config migrations edit only a value passed as its own arg.
func configFlagFromContainers(containers []corev1.Container) []string {
	for i := range containers {
		c := &containers[i]
		if c.Name != "main" {
			continue
		}
		for j, arg := range c.Args {
			name, value, inline := strings.Cut(arg, "=")
			if _, ok := schedulerConfigFlags[name]; !ok {
				continue
			}
			if !inline && j+1 < len(c.Args) {
				return []string{name, c.Args[j+1]}
			}
			if _, isText := inlineConfigTextFlags[name]; !isText && value != "" {
				return []string{name, value}
			}
		}
		break // done with main
	}
	return nil
}

func (r *LLMISVCReconciler) expectedSchedulerServiceAccount(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (*corev1.ServiceAccount, bool, error) {
	useExistingServiceAccount := false
	expectedServiceAccountName := kmeta.ChildName(llmSvc.GetName(), "-epp-sa")

	var existingServiceAccountName string
	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Template != nil && llmSvc.Spec.Router.Scheduler.Template.ServiceAccountName != "" {
		existingServiceAccountName = llmSvc.Spec.Router.Scheduler.Template.ServiceAccountName
	}

	if existingServiceAccountName != "" && existingServiceAccountName != expectedServiceAccountName {
		useExistingServiceAccount = true
		log.FromContext(ctx).V(2).Info("Using existing service account for scheduler", "serviceAccountName", existingServiceAccountName)
		existingServiceAccount := &corev1.ServiceAccount{}
		err := r.Get(ctx, types.NamespacedName{Name: existingServiceAccountName, Namespace: llmSvc.Namespace}, existingServiceAccount)
		if err != nil {
			return nil, true, fmt.Errorf("failed to fetch existing scheduler service account %s/%s: %w", llmSvc.Namespace, existingServiceAccountName, err)
		}
		return existingServiceAccount, useExistingServiceAccount, nil
	}

	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      expectedServiceAccountName,
			Namespace: llmSvc.GetNamespace(),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
			Labels: SchedulerLabels(llmSvc),
		},
	}

	// Propagate credential-related fields from the main workload's service account
	// so the tokenizer sidecar can download the model using the same credentials.
	if llmSvc.Spec.Template != nil && llmSvc.Spec.Template.ServiceAccountName != "" {
		mainSA := &corev1.ServiceAccount{}
		err := r.Get(ctx, types.NamespacedName{
			Name:      llmSvc.Spec.Template.ServiceAccountName,
			Namespace: llmSvc.GetNamespace(),
		}, mainSA)
		if err != nil {
			if !apierrors.IsNotFound(err) {
				return nil, false, fmt.Errorf("failed to fetch main workload service account %s/%s: %w",
					llmSvc.GetNamespace(), llmSvc.Spec.Template.ServiceAccountName, err)
			}
			// SA may not exist yet on first reconciliation; next reconcile will pick it up.
			log.FromContext(ctx).V(2).Info("Main workload service account not found, skipping credential propagation",
				"serviceAccountName", llmSvc.Spec.Template.ServiceAccountName)
		} else {
			if mainSA.Annotations != nil {
				if sa.Annotations == nil {
					sa.Annotations = make(map[string]string)
				}
				maps.Copy(sa.Annotations, mainSA.Annotations)
			}
			sa.Secrets = mainSA.Secrets
			sa.ImagePullSecrets = mainSA.ImagePullSecrets
		}
	} else {
		// No explicit main workload SA — fall back to the default SA for registry credentials.
		r.injectSecretsFromDefaultServiceAccount(ctx, sa)
	}

	return sa, useExistingServiceAccount, nil
}

func (r *LLMISVCReconciler) expectedSchedulerAuthDelegatorBinding(llmSvc *v1alpha2.LLMInferenceService, sa *corev1.ServiceAccount) *rbacv1.ClusterRoleBinding {
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:   kmeta.ChildName(llmSvc.GetNamespace(), "-"+llmSvc.GetName()+"-epp-auth-rb"),
			Labels: SchedulerLabels(llmSvc),
		},
		Subjects: []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      sa.GetName(),
			Namespace: sa.GetNamespace(),
		}},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     "system:auth-delegator",
		},
	}
	return crb
}

func (r *LLMISVCReconciler) expectedSchedulerRole(llmSvc *v1alpha2.LLMInferenceService) *rbacv1.Role {
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kmeta.ChildName(llmSvc.GetName(), "-epp-role"),
			Namespace: llmSvc.GetNamespace(),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
			Labels: SchedulerLabels(llmSvc),
		},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{constants.InferencePoolV1APIGroupName, constants.InferencePoolV1Alpha2APIGroupName}, Resources: []string{"inferencepools", "inferenceobjectives", "inferencemodels"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{constants.InferencePoolV1Alpha2APIGroupName}, Resources: []string{"inferencemodelrewrites", "inferencepoolimports"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{constants.LLMDAIAPIGroupName}, Resources: []string{"inferenceobjectives", "inferencemodelrewrites"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{"discovery.k8s.io"}, Resources: []string{"endpointslices"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
			{APIGroups: []string{""}, Resources: []string{"events"}, Verbs: []string{"create", "patch"}},
		},
	}
	return role
}

func (r *LLMISVCReconciler) expectedSchedulerRoleBinding(llmSvc *v1alpha2.LLMInferenceService, sa *corev1.ServiceAccount) *rbacv1.RoleBinding {
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kmeta.ChildName(llmSvc.GetName(), "-epp-rb"),
			Namespace: llmSvc.GetNamespace(),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
			Labels: SchedulerLabels(llmSvc),
		},
		Subjects: []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      sa.GetName(),
			Namespace: sa.GetNamespace(),
		}},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "Role",
			Name:     kmeta.ChildName(llmSvc.GetName(), "-epp-role"),
		},
	}
	return rb
}

func (r *LLMISVCReconciler) propagateComponentDeploymentStatus(ctx context.Context, expected *appsv1.Deployment, ready func(), notReady func(reason, messageFormat string, messageA ...interface{})) error {
	curr := &appsv1.Deployment{}
	err := retry.OnError(retry.DefaultRetry, apierrors.IsNotFound, func() error {
		return r.Get(ctx, client.ObjectKeyFromObject(expected), curr)
	})
	if err != nil {
		return fmt.Errorf("failed to get current deployment %s/%s: %w", expected.GetNamespace(), expected.GetName(), err)
	}
	// HA mode is an active-passive setup, passive replicas will remain unavailable.
	if curr.Status.AvailableReplicas > 0 {
		ready()
		return nil
	}

	for _, cond := range curr.Status.Conditions {
		if cond.Type == appsv1.DeploymentProgressing {
			if cond.Status == corev1.ConditionFalse && cond.Reason == "ProgressDeadlineExceeded" {
				notReady(cond.Reason, cond.Message)
				return nil
			}
		}
	}

	for _, cond := range curr.Status.Conditions {
		if cond.Type == appsv1.DeploymentAvailable {
			if cond.Status == corev1.ConditionTrue {
				ready()
			} else {
				notReady(cond.Reason, cond.Message)
			}
			return nil
		}
	}

	notReady(string(appsv1.DeploymentProgressing), "Deployment rollout in progress")
	return nil
}

// mutateSchedulerConfigFunc operates on the parsed EndpointPickerConfig YAML.
// Each function receives the deserialized config as an Unstructured object and
// may mutate it in place.
type mutateSchedulerConfigFunc func(ctx context.Context, u *unstructured.Unstructured) error

// mutateSchedulerConfig finds an inline config-text arg (any of the four
// accepted spellings), unmarshals the YAML once, applies all opts
// sequentially, then marshals back. This ensures a single unmarshal/marshal
// round-trip regardless of how many mutations are batched.
func mutateSchedulerConfig(ctx context.Context, d *appsv1.Deployment, opts ...mutateSchedulerConfigFunc) error {
	schedulerContainer := utils.GetContainerWithName(&d.Spec.Template.Spec, "main")
	if schedulerContainer == nil {
		return nil
	}

	for i := range len(schedulerContainer.Args) - 1 {
		if _, ok := inlineConfigTextFlags[schedulerContainer.Args[i]]; ok {
			u := unstructured.Unstructured{}
			if err := yaml.Unmarshal([]byte(schedulerContainer.Args[i+1]), &u); err != nil {
				// Config text is not a valid YAML object (e.g. a plain string from a user-provided template),
				// skip mutation as there's no structured config to modify.
				return nil //nolint:nilerr // unmarshal error is intentionally discarded for non-YAML config values
			}
			for _, opt := range opts {
				if err := opt(ctx, &u); err != nil {
					return fmt.Errorf("failed to mutate config for scheduler deployment %s/%s: %w", d.GetNamespace(), d.GetName(), err)
				}
			}
			out, err := yaml.Marshal(u.Object)
			if err != nil {
				return fmt.Errorf("failed to marshal mutated config for scheduler deployment %s/%s: %w", d.GetNamespace(), d.GetName(), err)
			}
			schedulerContainer.Args[i+1] = string(out)
		}
	}
	return nil
}

func WithUdsTokenizerConfig(_ context.Context, u *unstructured.Unstructured) error {
	var (
		modelNameField     = []string{"parameters", "indexerConfig", "tokenizersPoolConfig", "modelName"}
		udsSocketFileField = []string{"parameters", "indexerConfig", "tokenizersPoolConfig", "uds", "socketFile"}
	)

	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil || !found {
		return err
	}
	plugins, ok := val.([]interface{})
	if !ok {
		return nil
	}

	for _, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok || pluginMap["type"] != precisePrefixCacheScorerPlugin {
			continue
		}

		if err := unstructured.SetNestedField(pluginMap, udsTokenizerBaseModelName, modelNameField...); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(pluginMap, udsTokenizerSocketFile, udsSocketFileField...); err != nil {
			return err
		}
	}

	return nil
}

// WithMigrateTokenProcessorConfig migrates tokenProcessorConfig from inside
// indexerConfig to the top level of the plugin parameters for the
// precise-prefix-cache-scorer plugin. This handles the schema change in
// llm-d-router v0.6.0 where tokenProcessorConfig was promoted
// from indexerConfig to a top-level plugin parameter.
func WithMigrateTokenProcessorConfig(ctx context.Context, u *unstructured.Unstructured) error {
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil || !found {
		return err
	}
	plugins, ok := val.([]interface{})
	if !ok {
		return nil
	}

	for _, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok || pluginMap["type"] != precisePrefixCacheScorerPlugin {
			continue
		}

		// Skip if tokenProcessorConfig already exists at the top level
		if _, exists, _ := unstructured.NestedFieldNoCopy(pluginMap, "parameters", "tokenProcessorConfig"); exists {
			log.FromContext(ctx).V(2).Info("tokenProcessorConfig already at top-level parameters, skipping migration")
			continue
		}

		// Check if tokenProcessorConfig exists inside indexerConfig (old location)
		tpc, found, err := unstructured.NestedFieldCopy(pluginMap, "parameters", "indexerConfig", "tokenProcessorConfig")
		if err != nil {
			log.FromContext(ctx).Error(err, "Failed to read tokenProcessorConfig from indexerConfig")
			continue
		}
		if !found {
			continue
		}

		log.FromContext(ctx).Info("Migrating tokenProcessorConfig from indexerConfig to top-level plugin parameters")
		// Move to top-level parameters
		if err := unstructured.SetNestedField(pluginMap, tpc, "parameters", "tokenProcessorConfig"); err != nil {
			return err
		}
	}

	return nil
}

// WithMigrateBlockSizeToBlockSizeTokens migrates the deprecated blockSize
// field to blockSizeTokens in the prefix-cache-scorer plugin parameters.
// In llm-d-router v0.6.0 the prefix-cache-scorer plugin renamed
// blockSize (characters) to blockSizeTokens (tokens). If only blockSize is
// set the plugin refuses to start. This migration copies blockSize to
// blockSizeTokens when blockSizeTokens is not already present.
func WithMigrateBlockSizeToBlockSizeTokens(ctx context.Context, u *unstructured.Unstructured) error {
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil || !found {
		return err
	}
	plugins, ok := val.([]interface{})
	if !ok {
		return nil
	}

	for _, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok || pluginMap["type"] != prefixCacheScorerPlugin {
			continue
		}

		// Skip if blockSizeTokens already exists
		if _, exists, _ := unstructured.NestedFieldNoCopy(pluginMap, "parameters", "blockSizeTokens"); exists {
			log.FromContext(ctx).V(2).Info("blockSizeTokens already set, skipping migration from deprecated blockSize")
			continue
		}

		// Check if deprecated blockSize exists
		bs, found, err := unstructured.NestedFieldNoCopy(pluginMap, "parameters", "blockSize")
		if err != nil {
			log.FromContext(ctx).Error(err, "Failed to read blockSize from plugin parameters")
			continue
		}
		if !found {
			continue
		}

		log.FromContext(ctx).Info("Migrating deprecated blockSize to blockSizeTokens for prefix-cache-scorer plugin", "blockSize", bs)
		// Copy blockSize value to blockSizeTokens
		if err := unstructured.SetNestedField(pluginMap, bs, "parameters", "blockSizeTokens"); err != nil {
			return err
		}
	}

	return nil
}

// WithRenamePlugin returns a mutateSchedulerConfigFunc that renames a plugin
// type in the plugins array and updates matching pluginRef entries in
// schedulingProfiles. This handles plugin renames across scheduler versions.
func WithRenamePlugin(oldType, newType string) mutateSchedulerConfigFunc {
	return func(_ context.Context, u *unstructured.Unstructured) error {
		val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
		if err != nil || !found {
			return err
		}
		plugins, ok := val.([]interface{})
		if !ok {
			return nil
		}

		for _, plugin := range plugins {
			pluginMap, ok := plugin.(map[string]interface{})
			if !ok {
				continue
			}
			if pluginMap["type"] == oldType {
				pluginMap["type"] = newType
			}
			if pluginMap["name"] == oldType {
				pluginMap["name"] = newType
			}
		}

		profiles, found, err := unstructured.NestedFieldNoCopy(u.Object, "schedulingProfiles")
		if err != nil || !found {
			return err
		}
		profileList, ok := profiles.([]interface{})
		if !ok {
			return nil
		}
		for _, profile := range profileList {
			profileMap, ok := profile.(map[string]interface{})
			if !ok {
				continue
			}
			pluginRefs, found, _ := unstructured.NestedFieldNoCopy(profileMap, "plugins")
			if !found {
				continue
			}
			refList, ok := pluginRefs.([]interface{})
			if !ok {
				continue
			}
			for _, ref := range refList {
				refMap, ok := ref.(map[string]interface{})
				if !ok {
					continue
				}
				if refMap["pluginRef"] == oldType {
					refMap["pluginRef"] = newType
				}
			}
		}

		return nil
	}
}

// WithRemovePlugin returns a mutateSchedulerConfigFunc that removes a plugin
// by type from the plugins array and removes matching pluginRef entries from
// schedulingProfiles.
func WithRemovePlugin(pluginType string) mutateSchedulerConfigFunc {
	return func(_ context.Context, u *unstructured.Unstructured) error {
		removedNames := map[string]bool{pluginType: true}

		val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
		if err != nil {
			return err
		}
		if found {
			if plugins, ok := val.([]interface{}); ok {
				filtered := make([]interface{}, 0, len(plugins))
				for _, plugin := range plugins {
					pluginMap, ok := plugin.(map[string]interface{})
					if !ok {
						filtered = append(filtered, plugin)
						continue
					}
					if pluginMap["type"] == pluginType {
						if name, ok := pluginMap["name"].(string); ok {
							removedNames[name] = true
						}
						continue
					}
					filtered = append(filtered, plugin)
				}
				u.Object["plugins"] = filtered
			}
		}

		profiles, found, err := unstructured.NestedFieldNoCopy(u.Object, "schedulingProfiles")
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		profileList, ok := profiles.([]interface{})
		if !ok {
			return nil
		}
		for _, profile := range profileList {
			profileMap, ok := profile.(map[string]interface{})
			if !ok {
				continue
			}
			pluginRefs, found, err := unstructured.NestedFieldNoCopy(profileMap, "plugins")
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			refList, ok := pluginRefs.([]interface{})
			if !ok {
				continue
			}
			filteredRefs := make([]interface{}, 0, len(refList))
			for _, ref := range refList {
				refMap, ok := ref.(map[string]interface{})
				if !ok {
					filteredRefs = append(filteredRefs, ref)
					continue
				}
				if name, _ := refMap["pluginRef"].(string); removedNames[name] {
					continue
				}
				filteredRefs = append(filteredRefs, ref)
			}
			profileMap["plugins"] = filteredRefs
		}

		return nil
	}
}

// WithMigrateDisaggProfileParams migrates the disagg-profile-handler (formerly
// pd-profile-handler) from the old flat deciderPluginName/threshold parameters
// to the new deciders map structure introduced in llm-d-router v0.7.0.
//
// Migration paths:
//
//	Path A: deciderPluginName present → use that name in the deciders map, strip threshold.
//	Path B: threshold == 0, no deciderPluginName → always-disagg-pd-decider.
//	Path C: threshold > 0, no deciderPluginName → prefix-based-pd-decider with nonCachedTokens.
//
// Path C conversion rationale (threshold → nonCachedTokens):
// In v0.6, `threshold` was the number of **non-cached characters** in the user input
// that determined whether to disaggregate:
//
//	if (1.0 - hitPercentagePrefix) * len(userInput) < threshold { /* skip prefill */ }
//
// In v0.7, the prefix-based-pd-decider uses `nonCachedTokens` (in **tokens**, not chars).
// The conversion uses ceil(threshold / 4) based on the empirical ~4:1 character-to-token
// ratio for English text. Note: the original v0.6 threshold was never properly tuned
// (per upstream feedback), so the converted value should be reviewed for each workload.
func WithMigrateDisaggProfileParams(ctx context.Context, u *unstructured.Unstructured) error {
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil || !found {
		return err
	}
	plugins, ok := val.([]interface{})
	if !ok {
		return nil
	}

	type deciderPluginEntry struct {
		pluginType string
		params     map[string]interface{}
	}
	var deciderPluginsToInject []deciderPluginEntry
	handlerIdx := -1 // index of the first handler; deciders must be declared before it

	for i, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok {
			continue
		}
		pluginType, _ := pluginMap["type"].(string)
		if pluginType != "disagg-profile-handler" && pluginType != "pd-profile-handler" {
			continue
		}
		if handlerIdx == -1 {
			handlerIdx = i
		}

		// Already migrated -- nothing to do.
		if _, exists, _ := unstructured.NestedFieldNoCopy(pluginMap, "parameters", "deciders"); exists {
			log.FromContext(ctx).V(2).Info("deciders map already present, skipping disagg-profile-handler migration")
			continue
		}

		// Path A: deciderPluginName → deciders map. Also strips threshold if co-present.
		deciderName, deciderFound, err := unstructured.NestedString(pluginMap, "parameters", "deciderPluginName")
		if err != nil {
			return err
		}
		if deciderFound {
			log.FromContext(ctx).Info("Migrating deciderPluginName to deciders map for disagg-profile-handler", "deciderPluginName", deciderName)
			deciders := map[string]interface{}{
				"prefill": deciderName,
			}
			if err := unstructured.SetNestedField(pluginMap, deciders, "parameters", "deciders"); err != nil {
				return err
			}
			unstructured.RemoveNestedField(pluginMap, "parameters", "deciderPluginName")
			unstructured.RemoveNestedField(pluginMap, "parameters", "threshold")
			continue
		}

		thresholdVal, thresholdFound, _ := unstructured.NestedFieldNoCopy(pluginMap, "parameters", "threshold")
		if !thresholdFound {
			continue
		}

		if fmt.Sprintf("%v", thresholdVal) == "0" {
			// Path B: threshold == 0 → always-disagg-pd-decider.
			log.FromContext(ctx).Info("Migrating threshold:0 to always-disagg-pd-decider for disagg-profile-handler")
			deciders := map[string]interface{}{
				"prefill": "always-disagg-pd-decider",
			}
			if err := unstructured.SetNestedField(pluginMap, deciders, "parameters", "deciders"); err != nil {
				return err
			}
			unstructured.RemoveNestedField(pluginMap, "parameters", "threshold")
			deciderPluginsToInject = append(deciderPluginsToInject, deciderPluginEntry{pluginType: "always-disagg-pd-decider"})
		} else {
			// Path C: threshold > 0 → prefix-based-pd-decider with nonCachedTokens.
			nonCachedTokens := thresholdToNonCachedTokens(thresholdVal)
			log.FromContext(ctx).Info(
				"Migrating non-zero threshold to prefix-based-pd-decider: "+
					"nonCachedTokens = ceil(threshold/4) is an approximation based on ~4:1 char-to-token ratio; "+
					"the original v0.6 threshold was never properly tuned — review nonCachedTokens for your workload",
				"threshold", thresholdVal,
				"nonCachedTokens", nonCachedTokens,
			)
			deciders := map[string]interface{}{
				"prefill": "prefix-based-pd-decider",
			}
			if err := unstructured.SetNestedField(pluginMap, deciders, "parameters", "deciders"); err != nil {
				return err
			}
			unstructured.RemoveNestedField(pluginMap, "parameters", "threshold")
			deciderPluginsToInject = append(deciderPluginsToInject, deciderPluginEntry{
				pluginType: "prefix-based-pd-decider",
				params:     map[string]interface{}{"nonCachedTokens": nonCachedTokens},
			})
		}
	}

	// Ensure each decider plugin entry exists in the top-level plugins list.
	// Deciders must appear before the handler that references them because the
	// GIE loader registers plugins in list order; the handler will fail with
	// "plugin not found" if its decider has not been registered yet.
	inserted := 0
	for _, d := range deciderPluginsToInject {
		alreadyExists := false
		for _, p := range plugins {
			if pm, ok := p.(map[string]interface{}); ok && pm["type"] == d.pluginType {
				alreadyExists = true
				break
			}
		}
		if !alreadyExists {
			entry := map[string]interface{}{"type": d.pluginType}
			if d.params != nil {
				entry["parameters"] = d.params
			}
			idx := handlerIdx + inserted
			plugins = append(plugins, nil)
			copy(plugins[idx+1:], plugins[idx:])
			plugins[idx] = entry
			inserted++
		}
	}

	if len(deciderPluginsToInject) > 0 {
		if err := unstructured.SetNestedSlice(u.Object, plugins, "plugins"); err != nil {
			return err
		}
	}

	return nil
}

// thresholdToNonCachedTokens converts a v0.6 threshold (non-cached characters)
// to the v0.7 nonCachedTokens value (tokens) using ceil(threshold / 4).
// The 4:1 ratio is the empirical average for English text. The threshold may
// be deserialized from YAML as int64 or float64, so both are handled.
func thresholdToNonCachedTokens(val interface{}) int64 {
	var f float64
	switch v := val.(type) {
	case float64:
		f = v
	case int64:
		f = float64(v)
	default:
		// Best-effort parse for unexpected types (e.g. string from JSON).
		if _, err := fmt.Sscanf(fmt.Sprintf("%v", val), "%f", &f); err != nil {
			return 1
		}
	}
	tokens := int64(math.Ceil(f / 4.0))
	if tokens < 1 {
		tokens = 1
	}
	return tokens
}

// WithRemoveHashBlockSize removes the deprecated hashBlockSize field from
// all plugin parameters. This field was removed in llm-d-router v0.7.0.
func WithRemoveHashBlockSize(_ context.Context, u *unstructured.Unstructured) error {
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil || !found {
		return err
	}
	plugins, ok := val.([]interface{})
	if !ok {
		return nil
	}

	for _, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok {
			continue
		}
		unstructured.RemoveNestedField(pluginMap, "parameters", "hashBlockSize")
	}

	return nil
}

// hasWritableConfigText reports whether the "main" container has an inline
// config-text flag (any of the four accepted spellings) whose value can be
// rewritten by mutateSchedulerConfig.
func hasWritableConfigText(d *appsv1.Deployment) bool {
	c := utils.GetContainerWithName(&d.Spec.Template.Spec, "main")
	if c == nil {
		return false
	}
	for i := range len(c.Args) - 1 {
		if _, ok := inlineConfigTextFlags[c.Args[i]]; ok {
			return true
		}
	}
	return false
}

// hasParsableConfigText reports whether mutateSchedulerConfig can edit the inline
// config-text. It cannot edit a reference such as $(EPP_CONFIG), which Kubernetes
// expands when the container starts.
func hasParsableConfigText(d *appsv1.Deployment) bool {
	c := utils.GetContainerWithName(&d.Spec.Template.Spec, "main")
	if c == nil {
		return false
	}
	for i := range len(c.Args) - 1 {
		if _, ok := inlineConfigTextFlags[c.Args[i]]; ok {
			return yaml.Unmarshal([]byte(c.Args[i+1]), &unstructured.Unstructured{}) == nil
		}
	}
	return false
}

// schedulerConfigUsedPluginTypes returns the plugin types from pluginTypes that
// the scheduler's inline config (--config-text) actually runs.
//
// Declaring a plugin is not enough for it to run. When the config has
// schedulingProfiles, only the plugins a profile references by pluginRef run.
// When it has none, the router builds a default profile with the declared
// filters, scorers, and pickers; role filters therefore run.
func schedulerConfigUsedPluginTypes(d *appsv1.Deployment, pluginTypes ...string) []string {
	c := utils.GetContainerWithName(&d.Spec.Template.Spec, "main")
	if c == nil {
		return nil
	}
	used := map[string]bool{}
	for i := range len(c.Args) - 1 {
		if _, ok := inlineConfigTextFlags[c.Args[i]]; !ok {
			continue
		}
		u := unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(c.Args[i+1]), &u); err != nil {
			continue
		}

		// Map each plugin name to its type. The router uses the type as the
		// name when no name is set.
		typeByName := map[string]string{}
		plugins, _, _ := unstructured.NestedSlice(u.Object, "plugins")
		for _, plugin := range plugins {
			pluginMap, ok := plugin.(map[string]interface{})
			if !ok {
				continue
			}
			pluginType, _ := pluginMap["type"].(string)
			name, _ := pluginMap["name"].(string)
			if name == "" {
				name = pluginType
			}
			typeByName[name] = pluginType
		}

		profiles, _, _ := unstructured.NestedSlice(u.Object, "schedulingProfiles")
		if len(profiles) == 0 {
			for _, pluginType := range typeByName {
				used[pluginType] = true
			}
			continue
		}
		for _, profile := range profiles {
			profileMap, ok := profile.(map[string]interface{})
			if !ok {
				continue
			}
			refs, _, _ := unstructured.NestedSlice(profileMap, "plugins")
			for _, ref := range refs {
				if refMap, ok := ref.(map[string]interface{}); ok {
					if name, ok := refMap["pluginRef"].(string); ok && typeByName[name] != "" {
						used[typeByName[name]] = true
					}
				}
			}
		}
	}
	var found []string
	for _, pluginType := range pluginTypes {
		if used[pluginType] {
			found = append(found, pluginType)
		}
	}
	return found
}

func schedulerConfigDeclaresPlugin(d *appsv1.Deployment, pluginType string) bool {
	c := utils.GetContainerWithName(&d.Spec.Template.Spec, "main")
	if c == nil {
		return false
	}
	for i := range len(c.Args) - 1 {
		if _, ok := inlineConfigTextFlags[c.Args[i]]; !ok {
			continue
		}
		u := unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(c.Args[i+1]), &u.Object); err == nil && hasPluginType(u.Object, pluginType) {
			return true
		}
	}
	return false
}

type unsupportedSchedulerPluginError struct{ error }

type unsafeKVEventsZMQEndpointError struct{ error }

// checkRoleFiltersOnLegacyBothWorkload emits a Warning event and returns an
// error, which stops the scheduler rollout, when EPPConfig uses
// decode-filter or prefill-filter while pods are labelled llm-d.ai/role=both
// The user must remove those filters from EPPConfig before the rollout can continue.
//
// From llm-d-router v0.11.0 on, these filters reject "both", so they would drop
// every pod and no request could be routed.
func (r *LLMISVCReconciler) checkRoleFiltersOnLegacyBothWorkload(ctx context.Context, d *appsv1.Deployment, llmSvc *v1alpha2.LLMInferenceService) error {
	// Fast exit if the scheduler is going to be deleted (service stopped or using an external pool): an error here would block the deletion.
	if llmSvc.Spec.Prefill != nil || utils.GetForceStopRuntime(llmSvc) ||
		(llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Pool.HasRef()) {
		return nil
	}
	version := d.Spec.Template.Annotations["app.kubernetes.io/version"]
	if version == "" {
		return nil
	}
	v, err := semver.NewVersion(version)
	if err != nil {
		return fmt.Errorf("failed to parse version %q: %w", version, err)
	}
	if v.Compare(*semver.New("0.11.0")) < 0 {
		return nil
	}

	// Find which role filters (they check the llm-d.ai/role label) the scheduler
	// config runs. None means nothing to check.
	filters := schedulerConfigUsedPluginTypes(d, "decode-filter", "prefill-filter")
	if len(filters) == 0 {
		return nil
	}
	role, err := r.currentMainWorkloadRole(ctx, llmSvc)
	if err != nil {
		return err
	}
	if role != constants.LLMDRoleBoth {
		return nil
	}

	names := strings.Join(filters, ", ")
	err = fmt.Errorf("EPPConfig uses %s, which does not work with %s=%s pods since llm-d-router version %s: remove %s from the EPPConfig",
		names, constants.LLMDRoleLabelKey, constants.LLMDRoleBoth, v, names)
	r.Eventf(llmSvc, corev1.EventTypeWarning, "UnsupportedSchedulerPlugin", "%s", err.Error())
	return err
}

// deprecatedMetricFlagNames is the set of CLI flag names (without leading
// dashes) that GIE v1.4.0 hard-rejects at startup.
var deprecatedMetricFlagNames = map[string]bool{
	"total-queued-requests-metric":     true,
	"total-running-requests-metric":    true,
	"kv-cache-usage-percentage-metric": true,
	"lora-info-metric":                 true,
	"cache-info-metric":                true,
}

// Deprecated EPP CLI flags (without leading dashes) removed in llm-d-router 0.10.
// --model-server-metrics-scheme, --model-server-metrics-path, --model-server-metrics-port, and
// --model-server-metrics-https-insecure-skip-verify are superseded in EndpointPickerConfig's
// metrics-data-source plugin, by scheme, path, port, and insecureSkipVerify parameters.
const (
	modelServerMetricsSchemeFlag             = "model-server-metrics-scheme"
	modelServerMetricsPathFlag               = "model-server-metrics-path"
	modelServerMetricsPortFlag               = "model-server-metrics-port"
	modelServerMetricsInsecureSkipVerifyFlag = "model-server-metrics-https-insecure-skip-verify"
)

var deprecatedModelServerMetricFlagNames = map[string]bool{
	modelServerMetricsSchemeFlag:             true,
	modelServerMetricsPathFlag:               true,
	modelServerMetricsPortFlag:               true,
	modelServerMetricsInsecureSkipVerifyFlag: true,
}

// metricsDataSourceMinVersion is the first llm-d-router version that removes
// the --model-server-metrics-* flags; from this version their surviving equivalents
// must be supplied via the metrics-data-source plugin parameters.
var metricsDataSourceMinVersion = semver.New("0.10.0")

// eppMaxRequestBodySizeMinVersion is the first llm-d-router version that
// defines --max-request-body-size; older EPPs exit on the unknown flag.
var eppMaxRequestBodySizeMinVersion = semver.New("1.1.0")

// hasDeprecatedMetricFlags reports whether any container in the pod spec
// carries one of the 5 deprecated metric CLI flags, without modifying args.
func hasDeprecatedMetricFlags(d *appsv1.Deployment) bool {
	for ci := range d.Spec.Template.Spec.Containers {
		for _, arg := range d.Spec.Template.Spec.Containers[ci].Args {
			name := strings.TrimLeft(arg, "-")
			if eqIdx := strings.Index(name, "="); eqIdx != -1 {
				name = name[:eqIdx]
			}
			if deprecatedMetricFlagNames[name] {
				return true
			}
		}
	}
	return false
}

// schedulerTransform applies all v0.7.0 scheduler migrations in a single pass.
// It reads the app.kubernetes.io/version annotation from the Deployment's pod
// template; if the version is < 0.7.0 (or absent, which defaults to 0.0.0),
// all migrations are skipped because the v0.6 binary would reject new names.
// The preset renders --max-request-body-size for every version, so it is
// dropped below v1.1.0 before that check.
//
// Deprecated metric flag extraction (extractDeprecatedMetricFlags) and
// core-metrics-extractor injection (withCoreMetricsExtractorPlugin) are only
// performed when the deployment has a writable inline config-text payload.
// If the deployment uses --config-file and still carries deprecated metric
// flags, reconciliation is aborted with an error to prevent silent data loss.
//
// Migrations applied (in order, when config is writable):
//  1. extractDeprecatedMetricFlags  – strip 5 CLI flags hard-rejected by GIE v1.4.0
//  2. withMigrateDisaggHeadersHandler – rename prefill-header-handler → disagg-headers-handler
//  3. withMigrateDisaggProfileHandler – rename pd-profile-handler → disagg-profile-handler,
//     migrate deciderPluginName/threshold to deciders map (threshold:0 → always-disagg-pd-decider,
//     threshold>0 → prefix-based-pd-decider with nonCachedTokens = ceil(threshold/4))
//  4. WithRemoveHashBlockSize – drop deprecated hashBlockSize from all plugins
//  5. withCoreMetricsExtractorPlugin – inject core-metrics-extractor with extracted flag values
//  6. withMigrateCoreMetricsExtractor – rename model-server-protocol-metrics → core-metrics-extractor
//     (v0.8.0 only, runs after injection so freshly injected plugins are also renamed)
//  7. withMetricsDataSourceParams – move --model-server-metrics-{scheme,path,port,
//     https-insecure-skip-verify} into the metrics-data-source plugin parameters
//     (v0.10.0+, flags removed in llm-d-router)
//  8. WithRemovePlugin – strip disagg-headers-handler, prefill-header-handler,
//     and pd-profile-handler (v0.11.0+, disagg-headers-handler removed from
//     llm-d-router; the other two are legacy names from prior renames)
//  9. withMigrateSaturationDetector, withMigrateParser, withMigratePeerDiscovery –
//     relocate saturationDetector and parser (removed from EndpointPickerConfig
//     in v0.11.0) and dataLayer.peerDiscovery (only deprecated in v0.11.0, not
//     removed) to the fields that replaced them
//  10. withRemoveKVBlockScorerConfig - drop indexerConfig.kvBlockScorerConfig from
//     precise-prefix-cache-producer (v1.0.0 rejects the field)
//  11. withRejectKVEventsZMQEndpointV11 - reject an unsafe global ZMQ bind that
//     would also require a matching workload publisher change (v1.1.0)
func schedulerTransform(ctx context.Context, d *appsv1.Deployment, llmSvc *v1alpha2.LLMInferenceService, enableTLS bool) error {
	version, ok := d.Spec.Template.Annotations["app.kubernetes.io/version"]
	if !ok || version == "" {
		version = "0.0.0"
	}
	v, err := semver.NewVersion(version)
	if err != nil {
		return fmt.Errorf("failed to parse version %q: %w", version, err)
	}
	if v.LessThan(*eppMaxRequestBodySizeMinVersion) {
		dropEPPMaxRequestBodySizeFlag(d)
	}
	if v.Compare(*semver.New("0.7.0")) < 0 {
		return nil
	}

	if v.Compare(*semver.New("1.0.0")) >= 0 {
		if schedulerConfigDeclaresPlugin(d, dataParallelProfileHandlerPlugin) {
			return &unsupportedSchedulerPluginError{fmt.Errorf(
				"scheduler deployment %s/%s uses removed plugin %q; update the EndpointPickerConfig before upgrading to llm-d-router v1.0.0: single-profile-handler is not behavior-equivalent, so review the data-parallel parameters and migrate manually",
				d.GetNamespace(), d.GetName(), dataParallelProfileHandlerPlugin,
			)}
		}
	}

	writable := hasWritableConfigText(d)

	if !writable && hasDeprecatedMetricFlags(d) {
		return fmt.Errorf(
			"scheduler deployment %s/%s uses deprecated metric flags but has no "+
				"inline --config-text; automatic migration to core-metrics-extractor "+
				"plugin is not possible — convert to --config-text or remove the "+
				"deprecated flags manually",
			d.GetNamespace(), d.GetName(),
		)
	}

	opts := []mutateSchedulerConfigFunc{
		withMigrateDisaggHeadersHandler,
		withMigrateDisaggProfileHandler,
		WithRemoveHashBlockSize,
	}

	if writable {
		extracted := extractDeprecatedMetricFlags(d)
		opts = append(opts, withCoreMetricsExtractorPlugin(extracted))
	}

	// Below llm-d-router v0.10.0 the flags are still read and a parameter in the
	// plugin overrides its flag. The port is not a parameter there: v0.9.0 decodes
	// plugin parameters strictly and does not start with it.
	if v.LessThan(*metricsDataSourceMinVersion) && !hasSchedulerEPPConfig(llmSvc.Spec) {
		opts = append(opts, withoutMetricsDataSourceFlagParameters)
	}

	// v0.8.0 plugin rename runs AFTER injection so freshly injected plugins
	// (using the v0.7.x name) are also renamed to the v0.8.0+ name.
	if v.Compare(*semver.New("0.8.0")) >= 0 {
		opts = append(opts, withMigrateCoreMetricsExtractor)
	}
	if v.Compare(*semver.New("0.9.0")) >= 0 {
		opts = append(opts, withRemovePrefixCacheScorerParametersV09)
		opts = append(opts, withRemoveUnnecessaryTokenizer(d))
		opts = append(opts, withMigrateLLMDAPIVersion)

		// Decompose precise-prefix-cache-scorer into the 3-plugin pipeline
		// when the standalone tokenizer is enabled. Gated to >= 0.9.0 because
		// older EPP binaries do not recognize token-producer /
		// precise-prefix-cache-producer plugin types.
		if isTokenizerEnabled(llmSvc.Spec) {
			tokURL := tokenizerServiceURL(llmSvc, enableTLS)
			opts = append(opts, withDecomposePrecisePrefixCacheScorer(tokURL))
			opts = append(opts, withInjectTokenProducerConfig(tokURL))
		}
	}

	// llm-d-router v0.10.0 removes the --model-server-metrics-* flags. Stripping
	// them from Command/Args never touches the config, so it is always safe;
	// extractModelServerMetricsFlags does that and returns their values.
	// Re-injecting scheme, path and insecureSkipVerify requires a writable inline
	// config-text; abort only in that case so their values are not silently lost.
	// On the error path d is discarded, so the early mutation is safe.
	// A port that cannot be moved, or the https scheme with TLS on, is dropped instead
	// and never fails the reconcile.
	if v.Compare(*metricsDataSourceMinVersion) >= 0 {
		params := extractModelServerMetricsFlags(d)
		if value, ok := params[modelServerMetricsPortFlag]; ok {
			port, reason := metricsPortToMigrate(value, llmSvc, hasParsableConfigText(d))
			if port == "" {
				log.FromContext(ctx).Info("Dropped --model-server-metrics-port", "value", value,
					"reason", cmp.Or(reason, "it does not change the port the scheduler scrapes"))
				delete(params, modelServerMetricsPortFlag)
			} else {
				params[modelServerMetricsPortFlag] = port
			}
		}
		// With TLS on, the preset always sets the scheme to https. The controller cannot write it
		// into a --config-file, so it drops the flag and the file has to set the scheme.
		if !writable && enableTLS && params[modelServerMetricsSchemeFlag] == "https" {
			delete(params, modelServerMetricsSchemeFlag)
		}
		// Without a scheduler config of its own, the service runs the default or the
		// config carried forward from the Deployment, where these settings follow the
		// flags. One left there by a config the service no longer declares is removed too.
		followFlags := !hasSchedulerEPPConfig(llmSvc.Spec)
		parameters := map[string]interface{}{}
		if len(params) > 0 {
			if !writable {
				flags := make([]string, 0, len(params))
				for name := range params {
					flags = append(flags, "--"+name)
				}
				sort.Strings(flags)
				return fmt.Errorf(
					"scheduler deployment %s/%s sets deprecated %s "+
						"but has no inline --config-text; automatic migration to the "+
						"metrics-data-source plugin is not possible — convert to --config-text "+
						"or remove the flags manually",
					d.GetNamespace(), d.GetName(), strings.Join(flags, ", "),
				)
			}
			parameters, err = metricsDataSourceParameters(params)
			if err != nil {
				return err
			}
		}
		if len(parameters) > 0 || followFlags {
			opts = append(opts, withMetricsDataSourceParams(parameters, followFlags))
		}
	}

	// llm-d-router v0.11.0 removes the disagg-headers-handler plugin entirely:
	// - prefill-header-handler  (pre-v0.7.0 name, renamed to disagg-headers-handler) to support upgrade from pre-v0.7 to 0.11
	// - pd-profile-handler      (pre-v0.7.0 name, renamed to disagg-headers-handler) to support upgrade from pre-v0.7 to 0.11
	// - disagg-headers-handler  (v0.7.0 name, no longer recognised by router after 0.11.0)
	//
	// It also drops two EndpointPickerConfig fields that were deprecated in
	// v0.9.0 and removed in v0.11.0. The EPP decodes its config with a strict
	// serializer, so a config carrying any of them stops the binary from
	// starting; each is relocated to the field that replaced it.
	//
	// dataLayer.peerDiscovery is different: v0.11.0 only starts its deprecation
	// in favour of dataLayer.discovery.peers, it is not a hard cut. The router
	// still accepts the old field and migrates it itself. Since the replacement
	// is already accepted from v0.11.0, relocate it here too so configs are on
	// the new field before the old one is eventually removed.
	if v.Compare(*semver.New("0.11.0")) >= 0 {
		opts = append(opts,
			WithRemovePlugin("prefill-header-handler"),
			WithRemovePlugin("disagg-headers-handler"),
			WithRemovePlugin("pd-profile-handler"),
			withMigrateSaturationDetector,
			withMigrateParser,
			withMigratePeerDiscovery,
		)
	}

	if v.Compare(*semver.New("1.0.0")) >= 0 {
		opts = append(opts, withRemoveKVBlockScorerConfig)
	}
	if v.Compare(*semver.New("1.1.0")) >= 0 {
		opts = append(opts, withRejectKVEventsZMQEndpointV11)
	}

	if err := mutateSchedulerConfig(ctx, d, opts...); err != nil {
		return fmt.Errorf("failed to mutate config: %w", err)
	}
	return nil
}

const poolGroupFlagName = "pool-group"

// legacyPoolGroupMinVersion is the minimum scheduler version at which
// migrateLegacyPoolGroup rewrites the legacy InferencePool API group.
var legacyPoolGroupMinVersion = semver.New("0.11.0")

// migrateLegacyPoolGroup rewrites --pool-group=inference.networking.x-k8s.io to
// --pool-group=inference.networking.k8s.io in the scheduler "main" container and
// in every routing sidecar container of the merged spec, when the scheduler
// app.kubernetes.io/version annotation is >= legacyPoolGroupMinVersion.
// Pod specs are replaced with modified copies, never mutated in place.
// It returns the spec paths of the rewritten pod specs.
func migrateLegacyPoolGroup(spec *v1alpha2.LLMInferenceServiceSpec) []string {
	if spec.Router == nil || spec.Router.Scheduler == nil || spec.Router.Scheduler.Template == nil {
		return nil
	}
	v, err := semver.NewVersion(spec.Router.Scheduler.Annotations["app.kubernetes.io/version"])
	if err != nil || v.LessThan(*legacyPoolGroupMinVersion) {
		return nil
	}

	isScheduler := func(name string) bool { return name == "main" }
	isRoutingSidecar := func(name string) bool { return name == constants.LLMISVCRoutingSidecarContainerName }

	var migrated []string
	if migratePodSpecPoolGroup(&spec.Router.Scheduler.Template, isScheduler) {
		migrated = append(migrated, "router.scheduler.template")
	}
	if migratePodSpecPoolGroup(&spec.Template, isRoutingSidecar) {
		migrated = append(migrated, "template")
	}
	if migratePodSpecPoolGroup(&spec.Worker, isRoutingSidecar) {
		migrated = append(migrated, "worker")
	}
	return migrated
}

// migratePodSpecPoolGroup rewrites the legacy pool group in the init and regular
// containers whose name matches. Command and Args are rewritten as one argument
// list and split back at the original boundary. When anything changes, *podSpec
// is replaced with a modified deep copy.
func migratePodSpecPoolGroup(podSpec **corev1.PodSpec, matches func(name string) bool) bool {
	if *podSpec == nil {
		return false
	}
	updated := (*podSpec).DeepCopy()
	changed := false
	for _, containers := range [][]corev1.Container{updated.InitContainers, updated.Containers} {
		for i := range containers {
			c := &containers[i]
			if !matches(c.Name) {
				continue
			}
			argv, ok := rewriteLegacyPoolGroup(slices.Concat(c.Command, c.Args))
			if !ok {
				continue
			}
			n := len(c.Command)
			if !slices.Equal(argv[:n], c.Command) {
				c.Command = argv[:n:n]
			}
			if !slices.Equal(argv[n:], c.Args) {
				c.Args = argv[n:]
			}
			changed = true
		}
	}
	if changed {
		*podSpec = updated
	}
	return changed
}

// rewriteLegacyPoolGroup returns a copy of args with the legacy InferencePool API
// group replaced by the GA group in every -pool-group / --pool-group flag, in both
// the --flag=value and --flag value forms. The returned bool reports whether any
// value was replaced; when false, args is returned unchanged.
func rewriteLegacyPoolGroup(args []string) ([]string, bool) {
	var out []string
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		if name != poolGroupFlagName {
			continue
		}
		if hasValue {
			if value == constants.InferencePoolV1Alpha2APIGroupName {
				if out == nil {
					out = slices.Clone(args)
				}
				out[i] = strings.TrimSuffix(args[i], value) + constants.InferencePoolV1APIGroupName
			}
			continue
		}
		if i+1 < len(args) && args[i+1] == constants.InferencePoolV1Alpha2APIGroupName {
			if out == nil {
				out = slices.Clone(args)
			}
			out[i+1] = constants.InferencePoolV1APIGroupName
			i++
		}
	}
	if out == nil {
		return args, false
	}
	return out, true
}

// withMigrateDisaggHeadersHandler renames the prefill-header-handler plugin to
// disagg-headers-handler (v0.7.0 rename).
func withMigrateDisaggHeadersHandler(ctx context.Context, u *unstructured.Unstructured) error {
	return WithRenamePlugin("prefill-header-handler", "disagg-headers-handler")(ctx, u)
}

// moveLegacyConfigField relocates a deprecated EndpointPickerConfig field to
// the path that replaced it. The legacy field is always removed, because the
// EPP decodes its configuration with a strict serializer and would refuse to
// start while it is present. The value is only written to the new path when
// that path is still empty, matching the router's own "if both are set, the
// new field is used" rule for the deprecation window. wrap, when non-nil,
// adapts the legacy value to the shape of the replacement field.
func moveLegacyConfigField(u *unstructured.Unstructured, from, to []string, wrap func(interface{}) interface{}) error {
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, from...)
	if err != nil || !found {
		return err
	}
	unstructured.RemoveNestedField(u.Object, from...)

	if _, exists, err := unstructured.NestedFieldNoCopy(u.Object, to...); err != nil {
		return err
	} else if exists {
		return nil
	}

	if wrap != nil {
		val = wrap(val)
	}
	return unstructured.SetNestedField(u.Object, val, to...)
}

// withMigrateSaturationDetector moves the top-level saturationDetector into
// flowControl.saturationDetector. llm-d-router deprecated the old field in
// v0.9.0 and removed it in v0.11.0.
func withMigrateSaturationDetector(_ context.Context, u *unstructured.Unstructured) error {
	return moveLegacyConfigField(u,
		[]string{"saturationDetector"},
		[]string{"flowControl", "saturationDetector"},
		nil)
}

// withMigrateParser moves the top-level parser into requestHandler.parsers.
// llm-d-router deprecated the old field in v0.9.0 and removed it in v0.11.0.
// The replacement is a list, so the single legacy entry becomes its only
// element.
func withMigrateParser(_ context.Context, u *unstructured.Unstructured) error {
	return moveLegacyConfigField(u,
		[]string{"parser"},
		[]string{"requestHandler", "parsers"},
		func(val interface{}) interface{} { return []interface{}{val} })
}

// withMigratePeerDiscovery moves dataLayer.peerDiscovery under
// dataLayer.discovery.peers. llm-d-router v0.11.0 introduced the new field and
// started deprecating the old one; the old field is still accepted there, so
// this migration is ahead of its removal rather than required by v0.11.0.
func withMigratePeerDiscovery(_ context.Context, u *unstructured.Unstructured) error {
	return moveLegacyConfigField(u,
		[]string{"dataLayer", "peerDiscovery"},
		[]string{"dataLayer", "discovery", "peers"},
		nil)
}

// withRemoveKVBlockScorerConfig removes a field that llm-d-router v1.0.0
// rejects in precise-prefix-cache-producer parameters.
func withRemoveKVBlockScorerConfig(_ context.Context, u *unstructured.Unstructured) error {
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil || !found {
		return err
	}
	plugins, ok := val.([]interface{})
	if !ok {
		return nil
	}

	for _, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok || pluginMap["type"] != precisePrefixCacheProducerPlugin {
			continue
		}

		indexerConfigVal, found, err := unstructured.NestedFieldNoCopy(pluginMap, "parameters", "indexerConfig")
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		indexerConfig, ok := indexerConfigVal.(map[string]interface{})
		if !ok {
			continue
		}
		for key := range indexerConfig {
			if strings.EqualFold(key, kvBlockScorerConfigField) {
				delete(indexerConfig, key)
			}
		}
	}

	return nil
}

// withRejectKVEventsZMQEndpointV11 rejects the deprecated global ZMQ socket.
// The workload publisher must change with the EPP, so KServe does not rewrite
// only the scheduler side and silently stop KV events.
func withRejectKVEventsZMQEndpointV11(_ context.Context, u *unstructured.Unstructured) error {
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil || !found {
		return err
	}
	plugins, ok := val.([]interface{})
	if !ok {
		return nil
	}

	for _, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok || pluginMap["type"] != precisePrefixCacheProducerPlugin {
			continue
		}
		parameters, ok := pluginMap["parameters"].(map[string]interface{})
		if !ok {
			continue
		}
		kvEventsConfig, ok := parameters["kvEventsConfig"].(map[string]interface{})
		if !ok {
			continue
		}

		endpoint, ok := kvEventsConfig["zmqEndpoint"].(string)
		if !ok || endpoint == "" || isLocalZMQEndpoint(endpoint) {
			continue
		}
		if allowUntrusted, ok := kvEventsConfig["allowUntrustedPublishers"].(bool); ok && allowUntrusted {
			continue
		}

		return &unsafeKVEventsZMQEndpointError{fmt.Errorf(
			"llm-d-router v1.1.0 rejects non-loopback kvEventsConfig.zmqEndpoint %q unless allowUntrustedPublishers is true; "+
				"that option lets any peer that can reach the socket publish KV events under another pod identity, so use it only with a network policy that restricts access. "+
				"KServe does not rewrite only the scheduler because the workload publisher must change with it. "+
				"Keep the old mode by setting allowUntrustedPublishers: true and leaving the workload publisher pointed at the EPP Service, "+
				"or update both sides: remove zmqEndpoint, set discoverPods: true, and make each workload bind its own ZMQ socket",
			endpoint,
		)}
	}
	return nil
}

func isLocalZMQEndpoint(endpoint string) bool {
	if strings.HasPrefix(endpoint, "ipc://") || strings.HasPrefix(endpoint, "inproc://") {
		return true
	}

	host, _, err := net.SplitHostPort(strings.TrimPrefix(endpoint, "tcp://"))
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// withMigrateLLMDAPIVersion rewrites the deprecated EndpointPickerConfig
// apiVersion inference.networking.x-k8s.io/v1alpha1 to llm-d.ai/v1alpha1, which
// is the apiVersion accepted by the scheduler binary from v0.9.0 onward.
func withMigrateLLMDAPIVersion(_ context.Context, u *unstructured.Unstructured) error {
	if u.GetAPIVersion() == "inference.networking.x-k8s.io/v1alpha1" {
		u.SetAPIVersion("llm-d.ai/v1alpha1")
	}
	return nil
}

// withMigrateCoreMetricsExtractor renames the model-server-protocol-metrics
// plugin to core-metrics-extractor (v0.8.0 rename in GIE v1.5.0).
func withMigrateCoreMetricsExtractor(ctx context.Context, u *unstructured.Unstructured) error {
	return WithRenamePlugin(coreMetricsExtractorPlugin, coreMetricsExtractorPluginRenamed)(ctx, u)
}

// withRemovePrefixCacheScorerParametersV09 removes all parameters from the
// prefix-cache-scorer plugin except prefixMatchInfoProducerName.
func withRemovePrefixCacheScorerParametersV09(ctx context.Context, u *unstructured.Unstructured) error {
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil || !found {
		return err
	}
	plugins, ok := val.([]interface{})
	if !ok {
		return nil
	}

	for _, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok || pluginMap["type"] != prefixCacheScorerPlugin {
			continue
		}

		params, found, _ := unstructured.NestedFieldNoCopy(pluginMap, "parameters")
		if !found {
			continue
		}
		paramsMap, ok := params.(map[string]interface{})
		if !ok {
			continue
		}

		for key := range paramsMap {
			if key != "prefixMatchInfoProducerName" {
				log.FromContext(ctx).V(2).Info("Removing deprecated prefix-cache-scorer parameter", "key", key)
				delete(paramsMap, key)
			}
		}

		if len(paramsMap) == 0 {
			delete(pluginMap, "parameters")
		}
	}

	return nil
}

func withRemoveUnnecessaryTokenizer(d *appsv1.Deployment) mutateSchedulerConfigFunc {
	return func(ctx context.Context, u *unstructured.Unstructured) error {
		val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
		if err != nil || !found {
			return err
		}
		plugins, ok := val.([]interface{})
		if !ok {
			return nil
		}

		hasPrecisePrefix := false
		for _, plugin := range plugins {
			pluginMap, ok := plugin.(map[string]interface{})
			if ok && pluginMap["type"] == precisePrefixCacheScorerPlugin {
				hasPrecisePrefix = true
				break
			}
		}
		if !hasPrecisePrefix {
			for i := range d.Spec.Template.Spec.Containers {
				if d.Spec.Template.Spec.Containers[i].Name == tokenizerContainerName {
					d.Spec.Template.Spec.Containers = append(d.Spec.Template.Spec.Containers[:i], d.Spec.Template.Spec.Containers[i+1:]...)
					break
				}
			}
		}

		return nil
	}
}

// migrateProducerParams extracts parameters from the old monolithic
// precise-prefix-cache-scorer plugin and returns them in a form suitable for
// the new precise-prefix-cache-producer. Two keys are cleaned from
// indexerConfig: tokenizersPoolConfig (tokenization is now served by the
// standalone token-producer) and tokenProcessorConfig (promoted to the
// top-level parameters where the new producer expects it; older versions
// of kvcache.Config accepted it inside indexerConfig, but the current
// version does not and silently ignores it). kvBlockScorerConfig is preserved
// here because llm-d-router versions before v1.0.0 still accept it;
// withRemoveKVBlockScorerConfig removes it only for v1.0.0 and newer.
func migrateProducerParams(oldPlugin map[string]interface{}) map[string]interface{} {
	params, ok := oldPlugin["parameters"].(map[string]interface{})
	if !ok || len(params) == 0 {
		return nil
	}

	migrated := make(map[string]interface{}, len(params))

	for k, v := range params {
		if k == "indexerConfig" {
			if ic, ok := v.(map[string]interface{}); ok {
				cleaned := make(map[string]interface{}, len(ic))
				for ik, iv := range ic {
					if ik == "tokenizersPoolConfig" {
						continue
					}
					if ik == "tokenProcessorConfig" {
						if _, exists := params["tokenProcessorConfig"]; !exists {
							migrated["tokenProcessorConfig"] = iv
						}
						continue
					}
					cleaned[ik] = iv
				}
				if len(cleaned) > 0 {
					migrated[k] = cleaned
				}
			}
			continue
		}
		migrated[k] = v
	}
	if len(migrated) == 0 {
		return nil
	}
	return migrated
}

// withInjectTokenProducerConfig ensures any existing token-producer plugin in
// the config has modelName and vllm.url set to the standalone tokenizer
// Service. This handles the clean-path case where the user declares
// token-producer in inline config without parameters — the controller fills
// in the connection details for the managed tokenizer deployment.
func withInjectTokenProducerConfig(tokenizerURL string) mutateSchedulerConfigFunc {
	return func(_ context.Context, u *unstructured.Unstructured) error {
		val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
		if err != nil || !found {
			return err
		}
		plugins, ok := val.([]interface{})
		if !ok {
			return nil
		}

		for _, plugin := range plugins {
			pluginMap, ok := plugin.(map[string]interface{})
			if !ok || pluginMap["type"] != tokenProducerPlugin {
				continue
			}

			params, _ := pluginMap["parameters"].(map[string]interface{})
			if params == nil {
				params = make(map[string]interface{})
				pluginMap["parameters"] = params
			}
			if _, ok := params["modelName"]; !ok {
				params["modelName"] = tokenizerModelName
			}
			vllmParams, _ := params["vllm"].(map[string]interface{})
			if vllmParams == nil {
				vllmParams = make(map[string]interface{})
				params["vllm"] = vllmParams
			}
			if _, ok := vllmParams["url"]; !ok {
				vllmParams["url"] = tokenizerURL
			}
		}
		return nil
	}
}

// withDecomposePrecisePrefixCacheScorer replaces the monolithic precise-prefix-cache-scorer
// plugin with the new 3-plugin pipeline: token-producer, precise-prefix-cache-producer,
// and prefix-cache-scorer. The token-producer is wired to the standalone tokenizer
// Service URL, and prefix-cache-scorer gets prefixMatchInfoProducerName set.
// User-specified parameters (tokenProcessorConfig, kvEventsConfig,
// indexerConfig.kvBlockIndexConfig) are preserved on the producer plugin;
// only tokenizersPoolConfig is dropped (handled by token-producer over HTTP).
// kvBlockScorerConfig is also preserved here for pre-v1.0.0 routers and is
// removed by the version-gated withRemoveKVBlockScorerConfig migration.
func withDecomposePrecisePrefixCacheScorer(tokenizerURL string) mutateSchedulerConfigFunc {
	return func(ctx context.Context, u *unstructured.Unstructured) error {
		val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
		if err != nil || !found {
			return err
		}
		plugins, ok := val.([]interface{})
		if !ok {
			return nil
		}

		idx := -1
		for i, plugin := range plugins {
			pluginMap, ok := plugin.(map[string]interface{})
			if ok && pluginMap["type"] == precisePrefixCacheScorerPlugin {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil
		}

		log.FromContext(ctx).Info("Decomposing precise-prefix-cache-scorer into 3-plugin pipeline",
			"tokenizerURL", tokenizerURL)

		// Extract the old plugin's parameters so they can be migrated to
		// the new precise-prefix-cache-producer. Parameters like
		// tokenProcessorConfig, kvEventsConfig, and indexerConfig belong
		// on the producer; only tokenizersPoolConfig is removed because
		// tokenization is now handled by the standalone token-producer.
		oldPlugin := plugins[idx].(map[string]interface{})
		producerParams := migrateProducerParams(oldPlugin)

		producerPlugin := map[string]interface{}{
			"type": precisePrefixCacheProducerPlugin,
		}
		if len(producerParams) > 0 {
			producerPlugin["parameters"] = producerParams
		}

		newPlugins := []interface{}{
			map[string]interface{}{
				"type": tokenProducerPlugin,
				"parameters": map[string]interface{}{
					"modelName": tokenizerModelName,
					"vllm": map[string]interface{}{
						"url": tokenizerURL,
					},
				},
			},
			producerPlugin,
			map[string]interface{}{
				"type": prefixCacheScorerPlugin,
				"parameters": map[string]interface{}{
					"prefixMatchInfoProducerName": precisePrefixCacheProducerPlugin,
				},
			},
		}

		// Remove any existing prefix-cache-scorer to avoid duplicates after
		// the decomposed pipeline injects its own prefix-cache-scorer.
		remaining := make([]interface{}, 0, len(plugins))
		for i, plugin := range plugins {
			if i == idx {
				continue
			}
			pluginMap, ok := plugin.(map[string]interface{})
			if ok && pluginMap["type"] == prefixCacheScorerPlugin {
				continue
			}
			remaining = append(remaining, plugin)
		}

		result := make([]interface{}, 0, len(remaining)+len(newPlugins))
		// Find where the old precise-prefix-cache-scorer was (before any
		// removals shifted indices) and insert the new plugins there.
		insertIdx := idx
		if insertIdx > len(remaining) {
			insertIdx = len(remaining)
		}
		result = append(result, remaining[:insertIdx]...)
		result = append(result, newPlugins...)
		result = append(result, remaining[insertIdx:]...)
		if err := unstructured.SetNestedSlice(u.Object, result, "plugins"); err != nil {
			return fmt.Errorf("failed to set decomposed plugins: %w", err)
		}

		// Update schedulingProfiles: rename precise-prefix-cache-scorer refs
		// and deduplicate any existing prefix-cache-scorer refs.
		profiles, found, err := unstructured.NestedFieldNoCopy(u.Object, "schedulingProfiles")
		if err != nil || !found {
			return err
		}
		if profileList, ok := profiles.([]interface{}); ok {
			for _, profile := range profileList {
				profileMap, ok := profile.(map[string]interface{})
				if !ok {
					continue
				}
				pluginRefs, found, _ := unstructured.NestedFieldNoCopy(profileMap, "plugins")
				if !found {
					continue
				}
				refList, ok := pluginRefs.([]interface{})
				if !ok {
					continue
				}

				// First pass: rename precise-prefix-cache-scorer → prefix-cache-scorer
				for _, ref := range refList {
					refMap, ok := ref.(map[string]interface{})
					if !ok {
						continue
					}
					if refMap["pluginRef"] == precisePrefixCacheScorerPlugin {
						refMap["pluginRef"] = prefixCacheScorerPlugin
					}
				}

				// Second pass: deduplicate prefix-cache-scorer refs
				seen := false
				deduped := make([]interface{}, 0, len(refList))
				for _, ref := range refList {
					refMap, ok := ref.(map[string]interface{})
					if ok && refMap["pluginRef"] == prefixCacheScorerPlugin {
						if seen {
							continue
						}
						seen = true
					}
					deduped = append(deduped, ref)
				}
				profileMap["plugins"] = deduped
			}
		}

		return nil
	}
}

// withMigrateDisaggProfileHandler renames the pd-profile-handler plugin to
// disagg-profile-handler and migrates its parameters from the flat
// deciderPluginName/threshold to the new deciders map (v0.7.0 rename + restructure).
//
// All threshold values are now migrated:
//   - threshold: 0 → always-disagg-pd-decider
//   - threshold > 0 → prefix-based-pd-decider with nonCachedTokens = ceil(threshold/4)
func withMigrateDisaggProfileHandler(ctx context.Context, u *unstructured.Unstructured) error {
	for _, fn := range []mutateSchedulerConfigFunc{
		WithRenamePlugin("pd-profile-handler", "disagg-profile-handler"),
		WithMigrateDisaggProfileParams,
	} {
		if err := fn(ctx, u); err != nil {
			return err
		}
	}
	return nil
}

// extractDeprecatedMetricFlags strips the 5 metric CLI flags that GIE v1.4.0
// hard-rejects at startup. Returns their values so they can be re-injected as
// core-metrics-extractor plugin parameters in the EndpointPickerConfig YAML.
//
// Callers must verify that the deployment has a writable inline config
// (hasWritableConfigText) before calling this function, otherwise the
// extracted values have nowhere to be re-injected.
func extractDeprecatedMetricFlags(d *appsv1.Deployment) map[string]string {
	var allExtracted map[string]string
	for ci := range d.Spec.Template.Spec.Containers {
		c := &d.Spec.Template.Spec.Containers[ci]
		filtered, extracted := filterArgs(c.Args, deprecatedMetricFlagNames)
		c.Args = filtered
		if len(extracted) > 0 {
			allExtracted = extracted
		}
	}
	return allExtracted
}

// extractModelServerMetricsFlags strips the deprecated --model-server-metrics-*
// flags from every container's Command and Args and returns their values keyed
// by flag name. The scheduler preset carries the flags on Command,
// but a user-supplied SchedulerSpec.Template may place them on Args instead;
// both work on the old image (kube concatenates Command+Args) but are rejected
// by llm-d-router v0.10.0, so both lists must be scrubbed.
func extractModelServerMetricsFlags(d *appsv1.Deployment) map[string]string {
	params := map[string]string{}
	for ci := range d.Spec.Template.Spec.Containers {
		c := &d.Spec.Template.Spec.Containers[ci]
		if filtered, extracted := filterArgs(c.Command, deprecatedModelServerMetricFlagNames); len(extracted) > 0 {
			c.Command = filtered
			maps.Copy(params, extracted)
		}
		if filtered, extracted := filterArgs(c.Args, deprecatedModelServerMetricFlagNames); len(extracted) > 0 {
			c.Args = filtered
			maps.Copy(params, extracted)
		}
	}
	return params
}

// metricsPortToMigrate returns the port a --model-server-metrics-port value moves
// into the metrics-data-source plugin, or "" when there is none. A reason is set
// when the value would change what the router scrapes and cannot be moved.
func metricsPortToMigrate(value string, llmSvc *v1alpha2.LLMInferenceService, writable bool) (port string, reason string) {
	var targetPorts []igwapi.Port
	if router := llmSvc.Spec.Router; router != nil && router.Scheduler != nil &&
		router.Scheduler.Pool != nil && router.Scheduler.Pool.Spec != nil {
		targetPorts = router.Scheduler.Pool.Spec.TargetPorts
	}
	// llm-d-router v0.9.0 ignored the flag on pools with several target ports.
	if value == "" || len(targetPorts) > 1 {
		return "", ""
	}
	n, err := strconv.ParseInt(value, 0, 64)
	switch {
	case err != nil:
		return "", fmt.Sprintf("%q is not a port number", value)
	case n == 0 || len(targetPorts) == 1 && n == int64(targetPorts[0].Number):
		return "", ""
	case n < 1 || n > 65535:
		return "", fmt.Sprintf("%d is not a valid port", n)
	case !writable:
		return "", "the scheduler config is not an inline --config-text the controller can edit; set port, and scheme https when TLS is on, on its metrics-data-source plugin and remove the flag"
	}
	return strconv.FormatInt(n, 10), ""
}

// droppedMetricsPortReason says why schedulerTransform will not carry the
// --model-server-metrics-port of d into the scheduler config. It is empty when
// the port is carried or the flag changes nothing. d is not modified.
func droppedMetricsPortReason(d *appsv1.Deployment, llmSvc *v1alpha2.LLMInferenceService) string {
	value, found := strippedMetricsFlag(d, modelServerMetricsPortFlag)
	if !found {
		return ""
	}
	_, reason := metricsPortToMigrate(value, llmSvc, hasParsableConfigText(d))
	return reason
}

// strippedMetricsFlag returns the value of a --model-server-metrics-* flag that
// schedulerTransform strips from d. d is not modified.
func strippedMetricsFlag(d *appsv1.Deployment, name string) (value string, found bool) {
	v, err := semver.NewVersion(d.Spec.Template.Annotations["app.kubernetes.io/version"])
	if err != nil || v.LessThan(*metricsDataSourceMinVersion) {
		return "", false
	}
	names := map[string]bool{name: true}
	for _, c := range d.Spec.Template.Spec.Containers {
		for _, args := range [][]string{c.Command, c.Args} {
			if _, extracted := filterArgs(args, names); len(extracted) > 0 {
				value, found = extracted[name], true
			}
		}
	}
	return value, found
}

// schedulerCommandLine returns command and args of the "main" container.
func schedulerCommandLine(d *appsv1.Deployment) []string {
	c := utils.GetContainerWithName(&d.Spec.Template.Spec, "main")
	if c == nil {
		return nil
	}
	return slices.Concat(c.Command, c.Args)
}

// dropEPPMaxRequestBodySizeFlag removes --max-request-body-size from the
// scheduler container's Command and Args.
func dropEPPMaxRequestBodySizeFlag(d *appsv1.Deployment) {
	c := utils.GetContainerWithName(&d.Spec.Template.Spec, mainContainerName)
	if c == nil {
		return
	}
	names := map[string]bool{"max-request-body-size": true}
	if filtered, extracted := filterArgs(c.Command, names); len(extracted) > 0 {
		c.Command = filtered
	}
	if filtered, extracted := filterArgs(c.Args, names); len(extracted) > 0 {
		c.Args = filtered
	}
}

// filterArgs removes matching flags from args and returns their values.
// It handles both --flag=value and --flag value forms.
func filterArgs(args []string, names map[string]bool) (filtered []string, extracted map[string]string) {
	extracted = make(map[string]string)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name := strings.TrimLeft(arg, "-")
		value := ""
		if eqIdx := strings.Index(name, "="); eqIdx != -1 {
			value = name[eqIdx+1:]
			name = name[:eqIdx]
		}
		if !names[name] {
			filtered = append(filtered, args[i])
			continue
		}
		if value == "" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			value = args[i+1]
			i++
		}
		extracted[name] = value
	}
	return filtered, extracted
}

// withCoreMetricsExtractorPlugin returns a mutateSchedulerConfigFunc that
// injects the core-metrics-extractor plugin with the metric spec values
// previously passed as CLI flags. No-op if the plugin already exists or no
// flags were extracted.
func withCoreMetricsExtractorPlugin(extracted map[string]string) mutateSchedulerConfigFunc {
	argToEngineConfigField := map[string]string{
		"total-queued-requests-metric":     "queuedRequestsSpec",
		"total-running-requests-metric":    "runningRequestsSpec",
		"kv-cache-usage-percentage-metric": "kvUsageSpec",
		"lora-info-metric":                 "loraSpec",
		"cache-info-metric":                "cacheInfoSpec",
	}

	return func(_ context.Context, u *unstructured.Unstructured) error {
		if len(extracted) == 0 {
			return nil
		}

		val, _, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
		if err != nil {
			return err
		}
		plugins, _ := val.([]interface{})

		for _, plugin := range plugins {
			pluginMap, ok := plugin.(map[string]interface{})
			if ok && (pluginMap["type"] == coreMetricsExtractorPlugin || pluginMap["type"] == coreMetricsExtractorPluginRenamed) {
				return nil
			}
		}

		engineConfig := map[string]interface{}{
			"name": "vllm",
		}
		for argName, fieldName := range argToEngineConfigField {
			if v, ok := extracted[argName]; ok {
				engineConfig[fieldName] = v
			}
		}

		pluginEntry := map[string]interface{}{
			"name": coreMetricsExtractorPlugin,
			"type": coreMetricsExtractorPlugin,
			"parameters": map[string]interface{}{
				// TODO: Migrate this together with the model-server Pod labels.
				// Keep the old key during the upgrade; handle the new llm-d.ai key
				// with the other label changes in a later release.
				"engineLabelKey": "inference.networking.k8s.io/engine-type",
				"defaultEngine":  "vllm",
				"engineConfigs": []interface{}{
					engineConfig,
				},
			},
		}

		plugins = append(plugins, pluginEntry)
		return unstructured.SetNestedSlice(u.Object, plugins, "plugins")
	}
}

// metricsDataSourceParameters converts the extracted --model-server-metrics-*
// flag values into metrics-data-source plugin parameters, validating them.
// A bare --model-server-metrics-https-insecure-skip-verify (empty value) means true;
// any other value must parse as a boolean, matching the router's flag parsing.
// The port must be between 1 and 65535, the range the plugin accepts.
// Empty scheme/path/port values are dropped; the returned map may be empty.
func metricsDataSourceParameters(extracted map[string]string) (map[string]interface{}, error) {
	parameters := map[string]interface{}{}
	if scheme := extracted[modelServerMetricsSchemeFlag]; scheme != "" {
		parameters["scheme"] = scheme
	}
	if p := extracted[modelServerMetricsPathFlag]; p != "" {
		parameters["path"] = p
	}
	if v := extracted[modelServerMetricsPortFlag]; v != "" {
		port, err := strconv.ParseInt(v, 0, 64)
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid value %q for --%s: must be a port between 1 and 65535", v, modelServerMetricsPortFlag)
		}
		parameters["port"] = port
	}
	if v, ok := extracted[modelServerMetricsInsecureSkipVerifyFlag]; ok {
		if v == "" {
			parameters["insecureSkipVerify"] = true
		} else {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, fmt.Errorf("invalid value %q for --%s: %w", v, modelServerMetricsInsecureSkipVerifyFlag, err)
			}
			parameters["insecureSkipVerify"] = b
		}
	}
	return parameters, nil
}

// metricsDataSourceFlagParameters are the metrics-data-source parameters the
// --model-server-metrics-* flags map to.
var metricsDataSourceFlagParameters = []string{"scheme", "path", "port", "insecureSkipVerify"}

// withMetricsDataSourceParams injects a metrics-data-source plugin with the given
// parameters. A plugin that is already declared keeps what it sets and gains what it
// leaves out, as the flags did up to llm-d-router v0.9.0, unless it sets its own port.
// With followFlags each parameter a flag maps to is replaced by the one in parameters,
// or removed when parameters has none, and a plugin whose port changes loses the rest.
func withMetricsDataSourceParams(parameters map[string]interface{}, followFlags bool) mutateSchedulerConfigFunc {
	return func(_ context.Context, u *unstructured.Unstructured) error {
		val, _, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
		if err != nil {
			return err
		}
		plugins, _ := val.([]interface{})

		declared := false
		for _, plugin := range plugins {
			pluginMap, ok := plugin.(map[string]interface{})
			if !ok || pluginMap["type"] != metricsDataSourcePlugin {
				continue
			}
			declared = true
			if pluginMap["parameters"] == nil && len(parameters) > 0 {
				pluginMap["parameters"] = map[string]interface{}{}
			}
			declaredParams, ok := pluginMap["parameters"].(map[string]interface{})
			if !ok {
				continue
			}
			if port, ok := declaredParams["port"]; ok {
				// The port parameter exists from llm-d-router v0.10.0, where the flags are gone.
				if !followFlags {
					continue
				}
				if port != parameters["port"] {
					clear(declaredParams)
				}
			}
			for name, value := range parameters {
				if _, set := declaredParams[name]; !set || followFlags {
					declaredParams[name] = value
				}
			}
			if followFlags {
				caCertPath, _ := declaredParams["caCertPath"].(string)
				for _, name := range metricsDataSourceFlagParameters {
					if _, ok := parameters[name]; ok {
						continue
					}
					// Without it llm-d-router skips verification and ignores the CA.
					if name == "insecureSkipVerify" && declaredParams[name] == false && caCertPath != "" {
						continue
					}
					delete(declaredParams, name)
				}
			}
		}
		if declared || len(parameters) == 0 {
			return nil
		}

		pluginEntry := map[string]interface{}{
			"type":       metricsDataSourcePlugin,
			"parameters": parameters,
		}

		plugins = append(plugins, pluginEntry)
		return unstructured.SetNestedSlice(u.Object, plugins, "plugins")
	}
}

// withoutMetricsDataSourceFlagParameters removes the parameters the
// --model-server-metrics-* flags map to from every metrics-data-source plugin.
// A plugin with a port loses the parameters set for it too.
func withoutMetricsDataSourceFlagParameters(_ context.Context, u *unstructured.Unstructured) error {
	val, _, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil {
		return err
	}
	plugins, _ := val.([]interface{})
	for _, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok || pluginMap["type"] != metricsDataSourcePlugin {
			continue
		}
		if declaredParams, ok := pluginMap["parameters"].(map[string]interface{}); ok {
			if _, ok := declaredParams["port"]; ok {
				clear(declaredParams)
			}
			for _, name := range metricsDataSourceFlagParameters {
				delete(declaredParams, name)
			}
		}
	}
	return nil
}

func semanticServiceIsEqual(expected *corev1.Service, current *corev1.Service) bool {
	return equality.Semantic.DeepDerivative(expected.Spec, current.Spec) &&
		equality.Semantic.DeepDerivative(expected.Labels, current.Labels) &&
		equality.Semantic.DeepDerivative(expected.Annotations, current.Annotations)
}

// The pool spec is taken wholesale from spec.router.scheduler.pool.spec, so it is
// compared exactly. DeepDerivative treats the cluster object as a superset, which
// hides a selector key or a target port dropped from the service spec - leaving
// the pool matching a wider set of pods than the spec asks for.
func semanticInferencePoolIsEqual(expected *igwapi.InferencePool, curr *igwapi.InferencePool) bool {
	return equality.Semantic.DeepEqual(expected.Spec, curr.Spec) &&
		equality.Semantic.DeepDerivative(expected.Labels, curr.Labels) &&
		equality.Semantic.DeepDerivative(expected.Annotations, curr.Annotations)
}

func semanticInferencePoolV1Alpha2IsEqual(expected *igwapiv1alpha2.InferencePool, curr *igwapiv1alpha2.InferencePool) bool {
	return equality.Semantic.DeepEqual(expected.Spec, curr.Spec) &&
		equality.Semantic.DeepDerivative(expected.Labels, curr.Labels) &&
		equality.Semantic.DeepDerivative(expected.Annotations, curr.Annotations)
}

func semanticServiceAccountIsEqual(expected *corev1.ServiceAccount, current *corev1.ServiceAccount) bool {
	return equality.Semantic.DeepDerivative(expected.Secrets, current.Secrets) &&
		equality.Semantic.DeepDerivative(expected.ImagePullSecrets, current.ImagePullSecrets) &&
		equality.Semantic.DeepDerivative(expected.Labels, current.Labels) &&
		equality.Semantic.DeepDerivative(expected.Annotations, current.Annotations)
}

// Rules are generated in full by the controller, so they are compared exactly.
// DeepDerivative treats the cluster object as a superset, which means a grant the
// controller has stopped asking for - because a release narrowed the rule set -
// would never be revoked on services that already exist.
func semanticRoleIsEqual(expected *rbacv1.Role, curr *rbacv1.Role) bool {
	return equality.Semantic.DeepEqual(expected.Rules, curr.Rules) &&
		equality.Semantic.DeepDerivative(expected.Labels, curr.Labels) &&
		equality.Semantic.DeepDerivative(expected.Annotations, curr.Annotations)
}

func semanticClusterRoleBindingIsEqual(expected *rbacv1.ClusterRoleBinding, curr *rbacv1.ClusterRoleBinding) bool {
	return equality.Semantic.DeepDerivative(expected.Subjects, curr.Subjects) &&
		equality.Semantic.DeepDerivative(expected.RoleRef, curr.RoleRef) &&
		equality.Semantic.DeepDerivative(expected.Labels, curr.Labels) &&
		equality.Semantic.DeepDerivative(expected.Annotations, curr.Annotations)
}

func semanticRoleBindingIsEqual(expected *rbacv1.RoleBinding, curr *rbacv1.RoleBinding) bool {
	return equality.Semantic.DeepDerivative(expected.Subjects, curr.Subjects) &&
		equality.Semantic.DeepDerivative(expected.RoleRef, curr.RoleRef) &&
		equality.Semantic.DeepDerivative(expected.Labels, curr.Labels) &&
		equality.Semantic.DeepDerivative(expected.Annotations, curr.Annotations)
}

func schedulerDeploymentName(llmSvc *v1alpha2.LLMInferenceService) string {
	return kmeta.ChildName(llmSvc.GetName(), "-kserve-router-scheduler")
}

func hasManagedScheduler(llmSvc *v1alpha2.LLMInferenceService) bool {
	return llmSvc.Spec.Router != nil &&
		llmSvc.Spec.Router.Scheduler != nil &&
		llmSvc.Spec.Router.Scheduler.Template != nil &&
		!llmSvc.Spec.Router.Scheduler.Pool.HasRef()
}

func SchedulerLabels(llmSvc *v1alpha2.LLMInferenceService) map[string]string {
	return map[string]string{
		constants.KubernetesComponentLabelKey: constants.LLMComponentRouterScheduler,
		constants.KubernetesAppNameLabelKey:   llmSvc.GetName(),
		constants.KubernetesPartOfLabelKey:    constants.LLMInferenceServicePartOfValue,
	}
}

// setRoutingPoolStatus writes the InferencePool and endpoint picker refs into status.router.
// Initializes router status when needed. A nil svc leaves the picker unset, nil features
// leave them unreported.
func setRoutingPoolStatus(llmSvc *v1alpha2.LLMInferenceService, pool gwapiv1.ObjectReference, svc *gwapiv1.ObjectReference, features *v1alpha2.SchedulerFeatures) {
	if llmSvc.Status.Router == nil {
		llmSvc.Status.Router = &v1alpha2.RouterStatus{}
	}
	llmSvc.Status.Router.Scheduler = &v1alpha2.ObservedSchedulerStatus{
		InferencePool: &pool,
		Service:       svc,
		Features:      features,
	}
}
