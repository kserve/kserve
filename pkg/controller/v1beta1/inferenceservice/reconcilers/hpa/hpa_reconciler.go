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

package hpa

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	isvcutils "github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/utils"
	"github.com/kserve/kserve/pkg/utils"
)

var log = logf.Log.WithName("HPAReconciler")

// HPAReconciler is the struct of Raw K8S Object
type HPAReconciler struct {
	client       client.Client
	scheme       *runtime.Scheme
	HPA          *autoscalingv2.HorizontalPodAutoscaler
	componentExt *v1beta1.ComponentExtensionSpec
}

func NewHPAReconciler(client client.Client,
	scheme *runtime.Scheme,
	componentMeta metav1.ObjectMeta,
	componentExt *v1beta1.ComponentExtensionSpec,
	configMap *corev1.ConfigMap,
) (*HPAReconciler, error) {
	hpa, err := createHPA(componentMeta, componentExt, configMap)
	if err != nil {
		return nil, err
	}
	return &HPAReconciler{
		client:       client,
		scheme:       scheme,
		HPA:          hpa,
		componentExt: componentExt,
	}, nil
}

// resolveHPABehavior builds the HorizontalPodAutoscaler behavior from the
// component's autoScaling.behavior spec, falling back to the autoscaler
// section of the inferenceservice-config ConfigMap for the stabilization
// windows when they are not set on the component itself.
func resolveHPABehavior(componentExt *v1beta1.ComponentExtensionSpec, configMap *corev1.ConfigMap) (*autoscalingv2.HorizontalPodAutoscalerBehavior, error) {
	var behavior *autoscalingv2.HorizontalPodAutoscalerBehavior
	if componentExt != nil && componentExt.AutoScaling != nil && componentExt.AutoScaling.Behavior != nil {
		behavior = componentExt.AutoScaling.Behavior.DeepCopy()
	}
	if behavior == nil {
		behavior = &autoscalingv2.HorizontalPodAutoscalerBehavior{}
	}

	var scaleUpStabilizationWindowSeconds, scaleDownStabilizationWindowSeconds *int32
	if behavior.ScaleUp != nil {
		scaleUpStabilizationWindowSeconds = behavior.ScaleUp.StabilizationWindowSeconds
	}
	if behavior.ScaleDown != nil {
		scaleDownStabilizationWindowSeconds = behavior.ScaleDown.StabilizationWindowSeconds
	}

	// Fallback to configmap if not set on the component.
	if (scaleUpStabilizationWindowSeconds == nil || scaleDownStabilizationWindowSeconds == nil) && configMap != nil {
		autoscalerConfig, err := v1beta1.NewAutoscalerConfig(configMap)
		if err != nil {
			return nil, err
		}
		if scaleUpStabilizationWindowSeconds == nil && autoscalerConfig.ScaleUpStabilizationWindowSeconds != "" {
			if val, err := strconv.ParseInt(autoscalerConfig.ScaleUpStabilizationWindowSeconds, 10, 32); err == nil {
				scaleUpStabilizationWindowSeconds = ptr.To(int32(val))
			}
		}
		if scaleDownStabilizationWindowSeconds == nil && autoscalerConfig.ScaleDownStabilizationWindowSeconds != "" {
			if val, err := strconv.ParseInt(autoscalerConfig.ScaleDownStabilizationWindowSeconds, 10, 32); err == nil {
				scaleDownStabilizationWindowSeconds = ptr.To(int32(val))
			}
		}
	}

	if scaleUpStabilizationWindowSeconds != nil {
		if behavior.ScaleUp == nil {
			behavior.ScaleUp = &autoscalingv2.HPAScalingRules{}
		}
		behavior.ScaleUp.StabilizationWindowSeconds = scaleUpStabilizationWindowSeconds
	}
	if scaleDownStabilizationWindowSeconds != nil {
		if behavior.ScaleDown == nil {
			behavior.ScaleDown = &autoscalingv2.HPAScalingRules{}
		}
		behavior.ScaleDown.StabilizationWindowSeconds = scaleDownStabilizationWindowSeconds
	}

	return behavior, nil
}

func getHPAMetrics(componentExt *v1beta1.ComponentExtensionSpec) ([]autoscalingv2.MetricSpec, error) {
	var metrics []autoscalingv2.MetricSpec
	if componentExt != nil && componentExt.AutoScaling != nil {
		for _, metric := range componentExt.AutoScaling.Metrics {
			if metric.Resource == nil {
				continue
			}
			switch metric.Resource.Name {
			case v1beta1.ResourceMetricCPU:
				averageUtilization := &constants.DefaultCPUUtilization
				if metric.Resource.Target.AverageUtilization != nil {
					averageUtilization = metric.Resource.Target.AverageUtilization
				}
				ms := autoscalingv2.MetricSpec{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceName(metric.Resource.Name),
						Target: autoscalingv2.MetricTarget{
							Type:               autoscalingv2.UtilizationMetricType,
							AverageUtilization: averageUtilization,
						},
					},
				}
				if metric.Resource.Target.Type == v1beta1.AverageValueMetricType {
					if metric.Resource.Target.AverageValue == nil {
						return nil, fmt.Errorf("averageValue must be set for %s metric with AverageValue target", metric.Resource.Name)
					}
					quantity := metric.Resource.Target.AverageValue.GetQuantity()
					ms.Resource.Target = autoscalingv2.MetricTarget{
						Type:         autoscalingv2.AverageValueMetricType,
						AverageValue: &quantity,
					}
				}
				metrics = append(metrics, ms)
			case v1beta1.ResourceMetricMemory:
				ms := autoscalingv2.MetricSpec{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceName(metric.Resource.Name),
					},
				}
				switch metric.Resource.Target.Type {
				case v1beta1.UtilizationMetricType:
					ms.Resource.Target.Type = autoscalingv2.UtilizationMetricType
					ms.Resource.Target.AverageUtilization = metric.Resource.Target.AverageUtilization
				case v1beta1.AverageValueMetricType:
					ms.Resource.Target.Type = autoscalingv2.AverageValueMetricType
					if metric.Resource.Target.AverageValue != nil {
						quantity := metric.Resource.Target.AverageValue.GetQuantity()
						ms.Resource.Target.AverageValue = &quantity
					}
				}
				metrics = append(metrics, ms)
			}
		}
	} else {
		resourceName := corev1.ResourceCPU
		if componentExt != nil && componentExt.ScaleMetric != nil {
			resourceName = corev1.ResourceName(*componentExt.ScaleMetric)
		}
		if resourceName == corev1.ResourceCPU {
			var utilization int32
			if componentExt != nil && componentExt.ScaleTarget != nil {
				utilization = *componentExt.ScaleTarget
			} else {
				utilization = constants.DefaultCPUUtilization
			}
			metricTarget := autoscalingv2.MetricTarget{
				Type:               autoscalingv2.UtilizationMetricType,
				AverageUtilization: &utilization,
			}
			resourceMetricSource := &autoscalingv2.ResourceMetricSource{
				Name:   resourceName,
				Target: metricTarget,
			}
			ms := autoscalingv2.MetricSpec{
				Type:     autoscalingv2.ResourceMetricSourceType,
				Resource: resourceMetricSource,
			}
			metrics = append(metrics, ms)
		} else if resourceName == corev1.ResourceMemory && componentExt != nil && componentExt.ScaleTarget != nil {
			// For memory, we do not set the default scale target.
			metricTarget := autoscalingv2.MetricTarget{
				Type:               autoscalingv2.UtilizationMetricType,
				AverageUtilization: componentExt.ScaleTarget,
			}
			resourceMetricSource := &autoscalingv2.ResourceMetricSource{
				Name:   resourceName,
				Target: metricTarget,
			}
			ms := autoscalingv2.MetricSpec{
				Type:     autoscalingv2.ResourceMetricSourceType,
				Resource: resourceMetricSource,
			}
			metrics = append(metrics, ms)
		}
	}
	return metrics, nil
}

func createHPA(componentMeta metav1.ObjectMeta,
	componentExt *v1beta1.ComponentExtensionSpec,
	configMap *corev1.ConfigMap,
) (*autoscalingv2.HorizontalPodAutoscaler, error) {
	var minReplicas int32
	if componentExt == nil || componentExt.MinReplicas == nil || (*componentExt.MinReplicas) < constants.DefaultMinReplicas {
		minReplicas = constants.DefaultMinReplicas
	} else {
		minReplicas = *componentExt.MinReplicas
	}

	var maxReplicas int32
	if componentExt != nil {
		maxReplicas = componentExt.MaxReplicas
	}
	if maxReplicas < minReplicas {
		maxReplicas = minReplicas
	}
	// kubectl apply keeps its record of the parent object in this annotation. An InferenceGraph
	// passes it on, and it would overwrite the record of a client that applies the HPA itself.
	// The map is shared with the Deployment and the Service, so change a copy.
	componentMeta.Annotations = maps.Clone(componentMeta.Annotations)
	delete(componentMeta.Annotations, corev1.LastAppliedConfigAnnotation)
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: componentMeta,
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       componentMeta.Name,
			},
			MinReplicas: &minReplicas,
			MaxReplicas: maxReplicas,
		},
	}
	if isHPAEnabled(hpa) {
		metrics, err := getHPAMetrics(componentExt)
		if err != nil {
			return nil, err
		}
		hpa.Spec.Metrics = metrics
	}

	// Resolve the scaling behavior only when a KServe-managed HPA will actually
	// be created. For the external/none autoscaler classes (and force-stopped
	// runtimes) the desired HPA object is only used by the cleanup path, which
	// is driven by annotations alone, so parsing the autoscaler section of the
	// ConfigMap here must never block reconciliation (e.g. on a malformed
	// ConfigMap) of the workloads.
	if shouldCreateHPA(hpa) {
		behavior, err := resolveHPABehavior(componentExt, configMap)
		if err != nil {
			return nil, err
		}
		hpa.Spec.Behavior = behavior
	}
	return hpa, nil
}

// checkHPAExist checks if the hpa exists?
func (r *HPAReconciler) checkHPAExist(ctx context.Context, client client.Client) (constants.CheckResultType, *autoscalingv2.HorizontalPodAutoscaler, error) {
	// get hpa
	existingHPA := &autoscalingv2.HorizontalPodAutoscaler{}
	err := client.Get(ctx, types.NamespacedName{
		Namespace: r.HPA.Namespace,
		Name:      r.HPA.Name,
	}, existingHPA)
	if err != nil {
		if apierr.IsNotFound(err) {
			if shouldCreateHPA(r.HPA) {
				return constants.CheckResultCreate, nil, nil
			} else {
				return constants.CheckResultSkipped, nil, nil
			}
		}
		return constants.CheckResultUnknown, nil, err
	}

	// existed, check equivalent
	if shouldDeleteHPA(existingHPA, r.HPA) {
		return constants.CheckResultDelete, existingHPA, nil
	}
	if !isHPAEnabled(r.HPA) {
		return constants.CheckResultSkipped, existingHPA, nil
	}
	if semanticHPAEquals(r.HPA, existingHPA) {
		return constants.CheckResultExisted, existingHPA, nil
	}
	return constants.CheckResultUpdate, existingHPA, nil
}

func semanticHPAEquals(desired, existing *autoscalingv2.HorizontalPodAutoscaler) bool {
	desiredAutoscalerClass, hasDesiredAutoscalerClass := desired.Annotations[constants.AutoscalerClass]
	existingAutoscalerClass, hasExistingAutoscalerClass := existing.Annotations[constants.AutoscalerClass]
	var autoscalerClassChanged bool
	if hasDesiredAutoscalerClass && hasExistingAutoscalerClass {
		autoscalerClassChanged = desiredAutoscalerClass != existingAutoscalerClass
	} else if hasDesiredAutoscalerClass || hasExistingAutoscalerClass {
		autoscalerClassChanged = true
	}
	// An HPA without a controller reference, or one still owned by a deleted InferenceService
	// of the same name, is adopted by updating it.
	adopt := false
	if desiredOwner := metav1.GetControllerOf(desired); desiredOwner != nil {
		existingOwner := metav1.GetControllerOf(existing)
		adopt = existingOwner == nil || existingOwner.UID != desiredOwner.UID
	}
	return equality.Semantic.DeepEqual(withHPADefaults(desired.Spec), withHPADefaults(existing.Spec)) &&
		containsAll(existing.Labels, desired.Labels) &&
		containsAll(existing.Annotations, desired.Annotations) &&
		!autoscalerClassChanged && !adopt
}

// containsAll reports whether got contains every key in want with the same value. Labels and
// annotations that other clients added are ignored.
func containsAll(got, want map[string]string) bool {
	for key, value := range want {
		if current, ok := got[key]; !ok || current != value {
			return false
		}
	}
	return true
}

// withHPADefaults returns a copy of spec with the defaults the API server applies to an
// autoscaling/v2 HorizontalPodAutoscaler, so that an HPA compares equal to its stored copy.
// A stored spec already has them. It follows SetDefaults_HorizontalPodAutoscaler in
// k8s.io/kubernetes/pkg/apis/autoscaling/v2.
func withHPADefaults(spec autoscalingv2.HorizontalPodAutoscalerSpec) autoscalingv2.HorizontalPodAutoscalerSpec {
	spec = *spec.DeepCopy()
	if spec.MinReplicas == nil {
		spec.MinReplicas = ptr.To(int32(1))
	}
	if len(spec.Metrics) == 0 {
		spec.Metrics = []autoscalingv2.MetricSpec{
			{
				Type: autoscalingv2.ResourceMetricSourceType,
				Resource: &autoscalingv2.ResourceMetricSource{
					Name: corev1.ResourceCPU,
					Target: autoscalingv2.MetricTarget{
						Type:               autoscalingv2.UtilizationMetricType,
						AverageUtilization: ptr.To(int32(80)),
					},
				},
			},
		}
	}
	if spec.Behavior != nil {
		spec.Behavior.ScaleUp = withScalingRulesDefaults(spec.Behavior.ScaleUp, autoscalingv2.HPAScalingRules{
			StabilizationWindowSeconds: ptr.To(int32(0)),
			Policies: []autoscalingv2.HPAScalingPolicy{
				{Type: autoscalingv2.PodsScalingPolicy, Value: 4, PeriodSeconds: 15},
				{Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 15},
			},
		})
		spec.Behavior.ScaleDown = withScalingRulesDefaults(spec.Behavior.ScaleDown, autoscalingv2.HPAScalingRules{
			Policies: []autoscalingv2.HPAScalingPolicy{
				{Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 15},
			},
		})
	}
	return spec
}

// withScalingRulesDefaults fills the fields rules leaves unset from defaults, whose select
// policy is always Max.
func withScalingRulesDefaults(rules *autoscalingv2.HPAScalingRules, defaults autoscalingv2.HPAScalingRules) *autoscalingv2.HPAScalingRules {
	defaults.SelectPolicy = ptr.To(autoscalingv2.MaxChangePolicySelect)
	if rules == nil {
		return &defaults
	}
	if rules.SelectPolicy != nil {
		defaults.SelectPolicy = rules.SelectPolicy
	}
	if rules.StabilizationWindowSeconds != nil {
		defaults.StabilizationWindowSeconds = rules.StabilizationWindowSeconds
	}
	// An empty list is left out of the request, so the API server defaults it as well.
	if len(rules.Policies) > 0 {
		defaults.Policies = rules.Policies
	}
	if rules.Tolerance != nil {
		defaults.Tolerance = rules.Tolerance
	}
	return &defaults
}

func shouldDeleteHPA(existing *autoscalingv2.HorizontalPodAutoscaler, desired *autoscalingv2.HorizontalPodAutoscaler) bool {
	// Check if the HPA is owned by an InferenceService
	isOwnedByKServe := false
	for _, ownerRef := range existing.OwnerReferences {
		if strings.HasPrefix(ownerRef.APIVersion, "serving.kserve.io") && ownerRef.Kind == "InferenceService" {
			isOwnedByKServe = true
			break
		}
	}

	// If not owned by an InferenceService, do not delete
	if !isOwnedByKServe {
		return false
	}

	// Forcibly stop the HPA based on the stop annotation
	forceStopRuntime := utils.GetForceStopRuntime(desired)
	if forceStopRuntime {
		return true
	}

	// Check if the autoscaler class in the desired object is "external" or "none"
	desiredAutoscalerClass, hasDesiredAutoscalerClass := desired.Annotations[constants.AutoscalerClass]
	return hasDesiredAutoscalerClass && (constants.AutoscalerClassType(desiredAutoscalerClass) == constants.AutoscalerClassExternal || constants.AutoscalerClassType(desiredAutoscalerClass) == constants.AutoscalerClassNone)
}

func shouldCreateHPA(desired *autoscalingv2.HorizontalPodAutoscaler) bool {
	// Skip creating the HPA if the stop annotation is true
	forceStopRuntime := utils.GetForceStopRuntime(desired)
	if forceStopRuntime {
		return false
	}

	return isHPAEnabled(desired)
}

func isHPAEnabled(desired *autoscalingv2.HorizontalPodAutoscaler) bool {
	autoscalerClass, exists := desired.Annotations[constants.AutoscalerClass]
	return !exists || constants.AutoscalerClassType(autoscalerClass) == constants.AutoscalerClassHPA
}

// withDesiredState returns a copy of existing with the spec, owner, labels and annotations of
// desired. Labels and annotations that only existing has are kept: another client may have added
// them. They are dropped when the HPA was left by a deleted InferenceService of the same name.
// The autoscaler class is ours, so it is dropped when desired has none.
func withDesiredState(existing, desired *autoscalingv2.HorizontalPodAutoscaler) *autoscalingv2.HorizontalPodAutoscaler {
	updated := existing.DeepCopy()
	updated.Spec = desired.Spec
	updated.OwnerReferences = desired.OwnerReferences
	existingOwner, desiredOwner := metav1.GetControllerOf(existing), metav1.GetControllerOf(desired)
	if existingOwner != nil && desiredOwner != nil && existingOwner.UID != desiredOwner.UID {
		updated.Labels = desired.Labels
		updated.Annotations = desired.Annotations
		return updated
	}
	updated.Labels = utils.Union(existing.Labels, desired.Labels)
	updated.Annotations = utils.Union(existing.Annotations, desired.Annotations)
	if _, ok := desired.Annotations[constants.AutoscalerClass]; !ok {
		delete(updated.Annotations, constants.AutoscalerClass)
	}
	return updated
}

// Reconcile Kubernetes HPA resource
func (r *HPAReconciler) Reconcile(ctx context.Context) error {
	// reconcile HorizontalPodAutoscaler
	checkResult, existing, err := r.checkHPAExist(ctx, r.client)
	log.Info("HorizontalPodAutoscaler reconcile", "checkResult", checkResult, "err", err)
	if err != nil {
		return err
	}

	var opErr error
	switch checkResult {
	case constants.CheckResultCreate:
		opErr = r.client.Create(ctx, r.HPA)
	case constants.CheckResultUpdate:
		// The HPA controller writes the status often, so an update of the whole object could conflict.
		opErr = r.client.Patch(ctx, withDesiredState(existing, r.HPA), client.MergeFrom(existing))
	case constants.CheckResultDelete:
		opErr = r.client.Delete(ctx, r.HPA)
	default:
		return nil
	}

	if opErr != nil {
		return opErr
	}

	return nil
}

func (r *HPAReconciler) SetControllerReferences(owner metav1.Object, scheme *runtime.Scheme) error {
	return controllerutil.SetControllerReference(owner, r.HPA, scheme)
}

// CleanupOrphans deletes HPAs selected by scope whose names are not retained.
func (r *HPAReconciler) CleanupOrphans(ctx context.Context, scope isvcutils.OrphanScope) error {
	return isvcutils.DeleteOrphans[*autoscalingv2.HorizontalPodAutoscalerList](ctx, r.client, scope)
}
