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
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/coreos/go-semver/semver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

// nonPropagatedSpecAnnotations are spec.annotations keys the controller consumes
// itself - the router's keys and the DisaggregatedSet backend request that the
// P/D presets set. They are kept off the workload Service and pod templates,
// where changing them would roll the pods. A key can only join before it ships:
// dropping one that pod templates already carry changes their hash and rolls
// every workload that has it on upgrade.
var nonPropagatedSpecAnnotations = []string{AnnotationModelBasedRoutingEnabled, AnnotationModelBasedRoutingOnly, AnnotationLoRAModelRoutingStrategy, AnnotationRouteRuleNaming, AnnotationLLMInferenceServiceTLS, constants.LLMDisaggregatedSetAnnotationKey}

// sidecarSSRFProtectionRules defines RBAC rules for the routing sidecar
// These permissions are needed to discover and monitor inference pools and pods.
var sidecarSSRFProtectionRules = []rbacv1.PolicyRule{
	{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get", "list", "watch"}},
	{APIGroups: []string{"inference.networking.x-k8s.io", "inference.networking.k8s.io"}, Resources: []string{"inferencepools"}, Verbs: []string{"get", "list", "watch"}},
}

// reconcileWorkload manages the Deployments and Services for the LLM.
// It handles standard, multi-node, and disaggregated (prefill/decode) deployment patterns.
func (r *LLMISVCReconciler) reconcileWorkload(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, config *Config) error {
	logger := log.FromContext(ctx).WithName("reconcileWorkload")
	ctx = log.IntoContext(ctx, logger)

	logger.Info("Reconciling Workload")

	// Ensure readiness is determined even if errors occur
	defer llmSvc.DetermineWorkloadReadiness()

	if utils.GetForceStopRuntime(llmSvc) {
		llmSvc.MarkMainWorkloadNotReady("Stopped", "Service is stopped")
	}

	if err := r.reconcileModelExpress(ctx, llmSvc, config); err != nil {
		llmSvc.MarkMainWorkloadNotReady("ModelExpressNotReady", err.Error())
		return fmt.Errorf("failed to reconcile ModelExpress: %w", err)
	}

	disaggregatedSetDecision := r.decideDisaggregatedSet(llmSvc, config)
	r.markDisaggregatedSetDecision(ctx, llmSvc, disaggregatedSetDecision)
	useDisaggregatedSet := useDisaggregatedSetWorkload(llmSvc, disaggregatedSetDecision)

	// A DisaggregatedSet computes its revision from its own roles.
	if !useDisaggregatedSet {
		if err := r.reconcileWorkloadRevision(ctx, llmSvc, config); err != nil {
			llmSvc.MarkMainWorkloadNotReady("ComputeWorkloadRevisionError", err.Error())
			return fmt.Errorf("failed to compute workload revision: %w", err)
		}
	}

	// Set up TLS certificates for secure communication
	if err := r.reconcileSelfSignedCertsSecret(ctx, llmSvc, config.SchedulerConfig); err != nil {
		llmSvc.MarkMainWorkloadNotReady("ReconcileCertsError", err.Error())
		return fmt.Errorf("failed to reconcile self-signed certificates secret: %w", err)
	}

	// Reconcile platform-specific workload permissions (e.g. SCC RoleBindings)
	// before creating workloads so pods can start with the correct permissions.
	if err := r.reconcileWorkloadPlatformPermissions(ctx, llmSvc); err != nil {
		llmSvc.MarkMainWorkloadNotReady("ReconcileWorkloadPermissionsError", err.Error())
		return fmt.Errorf("failed to reconcile workload platform permissions: %w", err)
	}

	// We need to always reconcile every type of workload to handle transitions from P/D to another topology (meaning
	// finalizing superfluous workloads). Switching to and from a DisaggregatedSet creates the new workloads and deletes
	// the old ones in the same reconcile without waiting for the new pods to become ready, so the service has no ready
	// endpoints until the new pods finish loading the model. markDisaggregatedSetDecision warns about it with a
	// MigratingToDisaggregatedSet or MigratingFromDisaggregatedSet event.

	// Handle disaggregated (P/D) deployments using a DisaggregatedSet
	disaggregatedSet, err := r.reconcileDisaggregatedSet(ctx, llmSvc, config, useDisaggregatedSet)
	if err != nil {
		llmSvc.MarkMainWorkloadNotReady("ReconcileDisaggregatedSetError", err.Error())
		return fmt.Errorf("failed to reconcile disaggregated set: %w", err)
	}

	// Handle multi-node deployments using LeaderWorkerSets
	if err := r.reconcileMultiNodeWorkload(ctx, llmSvc, config, useDisaggregatedSet); err != nil {
		llmSvc.MarkWorkerWorkloadNotReady("ReconcileMultiNodeWorkloadError", err.Error())
		return fmt.Errorf("failed to reconcile multi node workload: %w", err)
	}

	// Handle single-node deployments using standard Deployments
	if err := r.reconcileSingleNodeWorkload(ctx, llmSvc, config, useDisaggregatedSet); err != nil {
		llmSvc.MarkMainWorkloadNotReady("ReconcileSingleNodeWorkloadError", err.Error())
		return fmt.Errorf("failed to reconcile single node workload: %w", err)
	}

	if useDisaggregatedSet {
		// After the other workloads, which clear the conditions of the workloads they delete.
		targets, err := r.disaggregatedRoleTargets(ctx, disaggregatedSet)
		if err != nil {
			llmSvc.MarkMainWorkloadNotReady("ReconcileDisaggregatedSetError", err.Error())
			return fmt.Errorf("failed to get disaggregated set replica targets: %w", err)
		}
		propagateDisaggregatedSetStatus(llmSvc, disaggregatedSet, targets)
	}

	// Create Service to expose workload pods
	if err := r.reconcileWorkloadService(ctx, llmSvc, config); err != nil {
		llmSvc.MarkMainWorkloadNotReady("ReconcileWorkloadServiceError", err.Error())
		return fmt.Errorf("failed to reconcile workload service: %w", err)
	}

	// Reconcile the KEDA ScaledObject when scaling is configured.
	// A missing CRD is a hard error: the LLMISVC is misconfigured and deployment is blocked.
	if err := r.reconcileScaling(ctx, llmSvc, config, useDisaggregatedSet); err != nil {
		if ignoreMissing(r.Client, err) {
			r.Eventf(llmSvc, corev1.EventTypeWarning, "ScalingCRDNotFound",
				"Required scaling CRD not installed: %v", err)
			llmSvc.MarkMainWorkloadNotReady("ScalingCRDNotFound", err.Error())
		} else {
			llmSvc.MarkMainWorkloadNotReady("ReconcileScalingError", err.Error())
		}
		return fmt.Errorf("failed to reconcile scaling: %w", err)
	}

	return nil
}

// workloadServicePort is the port exposed by the workload Service (see reconcileWorkloadService).
const workloadServicePort int32 = 8000

func (r *LLMISVCReconciler) reconcileWorkloadService(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, config *Config) error {
	workloadServiceProtocol := "http"
	if modelServerTLSEnabled(llmSvc.Spec.Annotations, config) {
		workloadServiceProtocol = "https"
	}
	expected := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      workloadServiceName(llmSvc),
			Namespace: llmSvc.GetNamespace(),
			Labels: map[string]string{
				constants.KubernetesComponentLabelKey: constants.LLMComponentWorkload,
				constants.KubernetesAppNameLabelKey:   llmSvc.GetName(),
				constants.KubernetesPartOfLabelKey:    constants.LLMInferenceServicePartOfValue,
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
		},
		Spec: corev1.ServiceSpec{
			// The rationale for not supporting changing the vLLM port is because it requires a lot of changes beyond
			// this service (presets, routing sidecar flags, routing sidecar container spec , etc) or selecting the
			// exact port is not trivial, for example, when there is P/D, the request goes through the routing sidecar,
			// so here we would need to use the routing sidecar container ports.
			//
			// The presets we bundle assume 8000 for the "main receiver" (being it vllm or P/D routing sidecar) and,
			// for now, I'd discourage that use case unless we have a use case that requires not assuming
			// "main receiver" port.
			Ports: []corev1.ServicePort{
				{
					Name:        workloadServiceProtocol,
					Protocol:    corev1.ProtocolTCP,
					AppProtocol: ptr.To(workloadServiceProtocol),
					Port:        workloadServicePort,
					TargetPort: intstr.IntOrString{
						Type:   intstr.Int,
						IntVal: workloadServicePort,
					},
				},
			},
			Selector: GetWorkloadLabelSelector(llmSvc.ObjectMeta, &llmSvc.Spec),
			Type:     corev1.ServiceTypeClusterIP,
		},
	}

	utils.PropagateMap(llmSvc.Spec.Labels, &expected.Labels)
	utils.PropagateMap(llmSvc.Spec.Annotations, &expected.Annotations, nonPropagatedSpecAnnotations...)

	if utils.GetForceStopRuntime(llmSvc) {
		return Delete(ctx, r, llmSvc, expected)
	}

	return Reconcile(ctx, r, llmSvc, &corev1.Service{}, expected, semanticServiceIsEqual)
}

func GetWorkloadLabelSelector(meta metav1.ObjectMeta, _ *v1alpha2.LLMInferenceServiceSpec) map[string]string {
	s := map[string]string{
		constants.KubernetesPartOfLabelKey:  constants.LLMInferenceServicePartOfValue,
		constants.KubernetesAppNameLabelKey: meta.GetName(),
		constants.KServeComponentLabelKey:   constants.KServeComponentWorkload,
	}

	// TODO https://github.com/llm-d/llm-d-router/issues/220 and DP template

	return s
}

// deploymentSelectorLabels returns the labels for a workload Deployment's spec.selector:
// the component's identity labels, taking the values workloadLabels sets for those keys.
// workloadLabels keys that identity does not define are left out.
func deploymentSelectorLabels(identity, workloadLabels map[string]string) map[string]string {
	selector := make(map[string]string, len(identity))
	maps.Copy(selector, identity)
	for k, v := range workloadLabels {
		if _, isIdentity := selector[k]; isIdentity {
			selector[k] = v
		}
	}
	return selector
}

// prefillDecodeRoleMinVersion is the first llm-d-router version that expects
// llm-d.ai/role=prefill-decode instead of "both".
var prefillDecodeRoleMinVersion = semver.New("0.11.0")

// nonDisaggregatedRole returns the llm-d.ai/role label for the pods of a
// service without prefill. currentRole is the label on the existing workload,
// or "" if the workload is not created yet.
//
// An existing workload labelled "both" or "prefill-decode" keeps its label.
// The label is part of a Deployment's selector, which cannot be changed, and
// changing it on an LWS restarts the pods. Without this, a KServe upgrade that
// moves the preset to router v0.11.0 would break every running Deployment.
//
// Otherwise the role depends on the llm-d-router version in the scheduler's
// app.kubernetes.io/version annotation:
//   - "prefill-decode" for v0.11.0 or later,
//   - "both" for older versions, or when the annotation is missing, the same
//     way schedulerTransform treats a missing version as an old router.
//
// It returns an error if the annotation is not a valid version.
func nonDisaggregatedRole(llmSvc *v1alpha2.LLMInferenceService, currentRole string) (string, error) {
	if currentRole == constants.LLMDRoleBoth || currentRole == constants.LLMDRolePrefillDecode {
		return currentRole, nil
	}
	if llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil {
		return constants.LLMDRoleBoth, nil
	}
	version := llmSvc.Spec.Router.Scheduler.Annotations["app.kubernetes.io/version"]
	if version == "" {
		return constants.LLMDRoleBoth, nil
	}
	v, err := semver.NewVersion(version)
	if err != nil {
		return "", fmt.Errorf("failed to parse llm-d-router version %q: %w", version, err)
	}
	if v.LessThan(*prefillDecodeRoleMinVersion) {
		return constants.LLMDRoleBoth, nil
	}
	return constants.LLMDRolePrefillDecode, nil
}

// currentMainWorkloadRole returns the llm-d.ai/role label of the existing main
// workload. For a multi-node service it reads the label of the LWS leader pods,
// for a single-node service the label of the Deployment pods. It returns "" if
// the workload does not exist.
func (r *LLMISVCReconciler) currentMainWorkloadRole(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (string, error) {
	if llmSvc.Spec.Worker != nil {
		lws := &lwsapi.LeaderWorkerSet{}
		key := types.NamespacedName{Namespace: llmSvc.GetNamespace(), Name: mainLWSName(llmSvc)}
		if err := r.Get(ctx, key, lws); err != nil {
			if ignoreMissing(r.Client, err) {
				return "", nil
			}
			return "", fmt.Errorf("failed to get current leader worker set %s: %w", key, err)
		}
		if lws.Spec.LeaderWorkerTemplate.LeaderTemplate == nil {
			return "", nil
		}
		return lws.Spec.LeaderWorkerTemplate.LeaderTemplate.Labels[constants.LLMDRoleLabelKey], nil
	}

	d := &appsv1.Deployment{}
	key := types.NamespacedName{Namespace: llmSvc.GetNamespace(), Name: mainDeploymentName(llmSvc)}
	if err := r.Get(ctx, key, d); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("failed to get current deployment %s: %w", key, err)
	}
	return d.Spec.Template.Labels[constants.LLMDRoleLabelKey], nil
}

func (r *LLMISVCReconciler) propagateInferencePoolRefLabelSelector(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, labels map[string]string) error {
	if !utils.GetForceStopRuntime(llmSvc) && llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
		infPool := &igwapi.InferencePool{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: llmSvc.GetNamespace(),
				Name:      llmSvc.Spec.Router.Scheduler.Pool.Ref.Name,
			},
		}
		if err := r.Get(ctx, client.ObjectKeyFromObject(infPool), infPool); err != nil {
			return fmt.Errorf("failed to get InferencePool %s/%s: %w", infPool.GetNamespace(), infPool.GetName(), err)
		}

		for k, v := range infPool.Spec.Selector.MatchLabels {
			labels[string(k)] = string(v)
		}
	}
	return nil
}

func workloadServiceName(llmSvc *v1alpha2.LLMInferenceService) string {
	return kmeta.ChildName(llmSvc.GetName(), "-kserve-workload-svc")
}

// injectSecretsFromDefaultServiceAccount copies ImagePullSecrets and Secrets from the
// namespace's default ServiceAccount onto the target ServiceAccount. This ensures that
// controller-created ServiceAccounts inherit private registry credentials configured on
// the default SA. If the default SA cannot be retrieved, a warning is logged and the
// target SA is left unchanged.
func (r *LLMISVCReconciler) injectSecretsFromDefaultServiceAccount(ctx context.Context, target *corev1.ServiceAccount) {
	defaultSa := &corev1.ServiceAccount{}
	if err := r.Get(ctx, types.NamespacedName{Name: constants.LLMISVCDefaultServiceAccountName, Namespace: target.Namespace}, defaultSa); err != nil {
		log.FromContext(ctx).Error(err, "Warning: failed to retrieve 'default' service account, continuing ...")
		return
	}
	target.ImagePullSecrets = defaultSa.ImagePullSecrets
	target.Secrets = defaultSa.Secrets
}

func hasRoutingSidecar(pod corev1.PodSpec) bool {
	return routingSidecar(&pod) != nil
}

// routingSidecar returns the routing sidecar container within a pod if present.
// The routing sidecar is used for disaggregated serving (separate prefill and decode instances) for multi node workloads
// and is used in the single node deployment topology when prefill/decode is enabled for single node workloads.
func routingSidecar(pod *corev1.PodSpec) *corev1.Container {
	if pod != nil {
		for i := range pod.InitContainers {
			if pod.InitContainers[i].Name == constants.LLMISVCRoutingSidecarContainerName {
				return &pod.InitContainers[i]
			}
		}
	}
	return nil
}

// vllmRustFrontendEnv is the environment variable that force-selects the vLLM
// Rust frontend at startup.
const vllmRustFrontendEnv = "VLLM_USE_RUST_FRONTEND"

// rustFrontendSelected reports whether a container force-selects the vLLM Rust
// frontend, mirroring vLLM's own parsing of VLLM_USE_RUST_FRONTEND
// (vllm/envs.py): the value is whitespace-stripped and lowercased, "auto"
// leaves the choice to vLLM, and anything else is read as bool(int(value)), so
// any non-zero integer selects it. Values that vLLM's int() parse rejects make
// vLLM fail at its own startup and are reported as not selected rather than
// guessed at.
//
// The Rust frontend exits at startup on arguments it does not implement
// (rust/src/cmd/src/cli/unsupported.rs), so callers that inject container args
// must skip the ones on that list for a container that selects it.
//
// Only directly-set env entries are visible here; a value coming from envFrom
// or a secret/configmap reference is not statically resolvable, and the launch
// script in the presets re-runs the same check at runtime for the arguments it
// injects itself.
func rustFrontendSelected(container *corev1.Container) bool {
	if container == nil {
		return false
	}
	for _, env := range container.Env {
		if env.Name != vllmRustFrontendEnv || env.ValueFrom != nil {
			continue
		}
		value := strings.ToLower(strings.TrimSpace(env.Value))
		if value == "" || value == "auto" {
			return false
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			return false
		}
		return n != 0
	}
	return false
}

// PreserveDeploymentReplicas returns an UpdateOption that preserves the current
// Deployment's replica count when the owner doesn't explicitly set it.
// This allows external controllers (like HPA) to manage replicas without the
// reconciler overwriting their values.
func PreserveDeploymentReplicas() UpdateOption[*appsv1.Deployment] {
	return AfterDryRun(func(expected, expectedGiven, curr *appsv1.Deployment) {
		if expectedGiven.Spec.Replicas == nil {
			expected.Spec.Replicas = curr.Spec.Replicas
		}
	})
}

// PreserveDeploymentSelector returns an UpdateOption that carries the stored
// Deployment's spec.selector over to the object being written, since spec.selector is
// immutable and the API server accepts no other value.
//
// If the pod template does not satisfy that selector, it returns a
// reconcile.TerminalError naming the labels it is missing: the Deployment has to be
// recreated, so requeuing the update cannot change the outcome.
func PreserveDeploymentSelector() UpdateOption[*appsv1.Deployment] {
	return BeforeDryRun(func(expected, curr *appsv1.Deployment) error {
		if curr.Spec.Selector == nil {
			return nil
		}
		expected.Spec.Selector = curr.Spec.Selector.DeepCopy()

		var unsatisfied []string
		for k, v := range curr.Spec.Selector.MatchLabels {
			if expected.Spec.Template.Labels[k] != v {
				unsatisfied = append(unsatisfied, fmt.Sprintf("%s=%q", k, v))
			}
		}
		if len(unsatisfied) == 0 {
			return nil
		}
		slices.Sort(unsatisfied)

		return reconcile.TerminalError(fmt.Errorf(
			"deployment %s/%s must be recreated to reconcile: its selector is "+
				"immutable and requires %s, which the pod template no longer sets",
			curr.GetNamespace(), curr.GetName(), strings.Join(unsatisfied, ", ")))
	})
}

// PreserveLWSReplicas returns an UpdateOption that preserves the current
// LeaderWorkerSet's replica count when the owner doesn't explicitly set it.
// This allows external controllers to manage replicas without the
// reconciler overwriting their values.
func PreserveLWSReplicas() UpdateOption[*lwsapi.LeaderWorkerSet] {
	return AfterDryRun(func(expected, expectedGiven, curr *lwsapi.LeaderWorkerSet) {
		if expectedGiven.Spec.Replicas == nil {
			expected.Spec.Replicas = curr.Spec.Replicas
		}
	})
}
