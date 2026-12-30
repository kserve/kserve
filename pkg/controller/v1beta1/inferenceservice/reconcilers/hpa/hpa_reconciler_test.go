/*
Copyright 2023 The KServe Authors.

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
	"testing"

	apierr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	isvcutils "github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/utils"
)

func TestNewHPAReconcilerCPUAverageValue(t *testing.T) {
	for _, tt := range []struct {
		name         string
		averageValue *v1beta1.MetricQuantity
		wantError    bool
	}{
		{name: "missing quantity", wantError: true},
		{name: "valid quantity", averageValue: v1beta1.NewMetricQuantity("500m")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			componentExt := &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Metrics: []v1beta1.MetricsSpec{{
						Type: v1beta1.ResourceMetricSourceType,
						Resource: &v1beta1.ResourceMetricSource{
							Name: v1beta1.ResourceMetricCPU,
							Target: v1beta1.MetricTarget{
								Type:         v1beta1.AverageValueMetricType,
								AverageValue: tt.averageValue,
							},
						},
					}},
				},
			}
			reconciler, err := NewHPAReconciler(nil, nil, metav1.ObjectMeta{}, componentExt, nil)
			if tt.wantError {
				require.ErrorContains(t, err, "averageValue must be set for cpu metric with AverageValue target")
				require.Nil(t, reconciler)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, reconciler)
			require.Len(t, reconciler.HPA.Spec.Metrics, 1)
			target := reconciler.HPA.Spec.Metrics[0].Resource.Target
			require.Equal(t, autoscalingv2.AverageValueMetricType, target.Type)
			require.NotNil(t, target.AverageValue)
			require.True(t, target.AverageValue.Equal(resource.MustParse("500m")))
			require.Nil(t, target.AverageUtilization)
		})
	}
}

func TestCreateHPA(t *testing.T) {
	type args struct {
		objectMeta   metav1.ObjectMeta
		componentExt *v1beta1.ComponentExtensionSpec
	}

	cpuResource := v1beta1.MetricCPU
	memoryResource := v1beta1.MetricMemory

	defaultMinReplicas := int32(1)
	defaultUtilization := int32(80)
	igMinReplicas := int32(2)
	igUtilization := int32(30)
	predictorMinReplicas := int32(5)
	predictorUtilization := int32(50)

	tests := []struct {
		name     string
		args     args
		expected *autoscalingv2.HorizontalPodAutoscaler
		err      error
	}{
		{
			name: "inference graph default hpa",
			args: args{
				objectMeta: metav1.ObjectMeta{
					Name:      "basic-ig",
					Namespace: "basic-ig-namespace",
					Annotations: map[string]string{
						"annotation": "annotation-value",
					},
					Labels: map[string]string{
						"label":                            "label-value",
						"serving.kserve.io/inferencegraph": "basic-ig",
					},
				},
				componentExt: &v1beta1.ComponentExtensionSpec{},
			},
			expected: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "basic-ig",
					Namespace: "basic-ig-namespace",
					Annotations: map[string]string{
						"annotation": "annotation-value",
					},
					Labels: map[string]string{
						"label":                            "label-value",
						"serving.kserve.io/inferencegraph": "basic-ig",
					},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
						APIVersion: "apps/v1",
						Kind:       "Deployment",
						Name:       "basic-ig",
					},
					MinReplicas: &defaultMinReplicas,
					MaxReplicas: 1,
					Metrics: []autoscalingv2.MetricSpec{
						{
							Type: autoscalingv2.ResourceMetricSourceType,
							Resource: &autoscalingv2.ResourceMetricSource{
								Name: corev1.ResourceName("cpu"),
								Target: autoscalingv2.MetricTarget{
									Type:               autoscalingv2.UtilizationMetricType,
									AverageUtilization: &defaultUtilization,
								},
							},
						},
					},
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{},
				},
			},
			err: nil,
		},
		{
			name: "inference graph specified hpa",
			args: args{
				objectMeta: metav1.ObjectMeta{
					Name:      "basic-ig",
					Namespace: "basic-ig-namespace",
					Annotations: map[string]string{
						"annotation": "annotation-value",
					},
					Labels: map[string]string{
						"label":                            "label-value",
						"serving.kserve.io/inferencegraph": "basic-ig",
					},
				},
				componentExt: &v1beta1.ComponentExtensionSpec{
					MinReplicas: ptr.To(int32(2)),
					MaxReplicas: 5,
					ScaleTarget: ptr.To(int32(30)),
					ScaleMetric: &cpuResource,
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "basic-ig",
					Namespace: "basic-ig-namespace",
					Annotations: map[string]string{
						"annotation": "annotation-value",
					},
					Labels: map[string]string{
						"label":                            "label-value",
						"serving.kserve.io/inferencegraph": "basic-ig",
					},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
						APIVersion: "apps/v1",
						Kind:       "Deployment",
						Name:       "basic-ig",
					},
					MinReplicas: &igMinReplicas,
					MaxReplicas: 5,
					Metrics: []autoscalingv2.MetricSpec{
						{
							Type: autoscalingv2.ResourceMetricSourceType,
							Resource: &autoscalingv2.ResourceMetricSource{
								Name: corev1.ResourceName("cpu"),
								Target: autoscalingv2.MetricTarget{
									Type:               "Utilization",
									AverageUtilization: &igUtilization,
								},
							},
						},
					},
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{},
				},
			},
		},
		{
			name: "predictor hpa cpu metric",
			args: args{
				objectMeta: metav1.ObjectMeta{},
				componentExt: &v1beta1.ComponentExtensionSpec{
					MinReplicas: nil,
					MaxReplicas: 0,
					AutoScaling: &v1beta1.AutoScalingSpec{
						Metrics: []v1beta1.MetricsSpec{
							{
								Type: v1beta1.ResourceMetricSourceType,
								Resource: &v1beta1.ResourceMetricSource{
									Name: v1beta1.ResourceMetricCPU,
								},
							},
						},
					},
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
						APIVersion: "apps/v1",
						Kind:       "Deployment",
					},
					MinReplicas: &defaultMinReplicas,
					MaxReplicas: 1,
					Metrics: []autoscalingv2.MetricSpec{
						{
							Type: autoscalingv2.ResourceMetricSourceType,
							Resource: &autoscalingv2.ResourceMetricSource{
								Name: corev1.ResourceName("cpu"),
								Target: autoscalingv2.MetricTarget{
									Type:               autoscalingv2.UtilizationMetricType,
									AverageUtilization: ptr.To(int32(80)),
								},
							},
						},
					},
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{},
				},
			},
			err: nil,
		},
		{
			name: "predictor hpa memory utilization metric",
			args: args{
				objectMeta: metav1.ObjectMeta{},
				componentExt: &v1beta1.ComponentExtensionSpec{
					MinReplicas: nil,
					MaxReplicas: 0,
					AutoScaling: &v1beta1.AutoScalingSpec{
						Metrics: []v1beta1.MetricsSpec{
							{
								Type: v1beta1.ResourceMetricSourceType,
								Resource: &v1beta1.ResourceMetricSource{
									Name: v1beta1.ResourceMetricMemory,
									Target: v1beta1.MetricTarget{
										Type:               v1beta1.UtilizationMetricType,
										AverageUtilization: ptr.To(int32(80)),
									},
								},
							},
						},
					},
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
						APIVersion: "apps/v1",
						Kind:       "Deployment",
					},
					MinReplicas: &defaultMinReplicas,
					MaxReplicas: 1,
					Metrics: []autoscalingv2.MetricSpec{
						{
							Type: autoscalingv2.ResourceMetricSourceType,
							Resource: &autoscalingv2.ResourceMetricSource{
								Name: corev1.ResourceName("memory"),
								Target: autoscalingv2.MetricTarget{
									Type:               autoscalingv2.UtilizationMetricType,
									AverageUtilization: ptr.To(int32(80)),
								},
							},
						},
					},
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{},
				},
			},
			err: nil,
		},
		{
			name: "predictor hpa memory metric",
			args: args{
				objectMeta: metav1.ObjectMeta{},
				componentExt: &v1beta1.ComponentExtensionSpec{
					MinReplicas: nil,
					MaxReplicas: 0,
					AutoScaling: &v1beta1.AutoScalingSpec{
						Metrics: []v1beta1.MetricsSpec{
							{
								Type: v1beta1.ResourceMetricSourceType,
								Resource: &v1beta1.ResourceMetricSource{
									Name: v1beta1.ResourceMetricMemory,
									Target: v1beta1.MetricTarget{
										Type:         v1beta1.AverageValueMetricType,
										AverageValue: v1beta1.NewMetricQuantity("1Gi"),
									},
								},
							},
						},
					},
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
						APIVersion: "apps/v1",
						Kind:       "Deployment",
					},
					MinReplicas: &defaultMinReplicas,
					MaxReplicas: 1,
					Metrics: []autoscalingv2.MetricSpec{
						{
							Type: autoscalingv2.ResourceMetricSourceType,
							Resource: &autoscalingv2.ResourceMetricSource{
								Name: corev1.ResourceName("memory"),
								Target: autoscalingv2.MetricTarget{
									Type:         autoscalingv2.AverageValueMetricType,
									AverageValue: ptr.To(resource.MustParse("1Gi")),
								},
							},
						},
					},
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{},
				},
			},
			err: nil,
		},
		{
			name: "predictor hpa with ScaleMetric",
			args: args{
				objectMeta: metav1.ObjectMeta{},
				componentExt: &v1beta1.ComponentExtensionSpec{
					MinReplicas: ptr.To(int32(5)),
					MaxReplicas: 10,
					ScaleTarget: ptr.To(int32(50)),
					ScaleMetric: &cpuResource,
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
						APIVersion: "apps/v1",
						Kind:       "Deployment",
					},
					MinReplicas: &predictorMinReplicas,
					MaxReplicas: 10,
					Metrics: []autoscalingv2.MetricSpec{
						{
							Type: autoscalingv2.ResourceMetricSourceType,
							Resource: &autoscalingv2.ResourceMetricSource{
								Name: corev1.ResourceName("cpu"),
								Target: autoscalingv2.MetricTarget{
									Type:               autoscalingv2.UtilizationMetricType,
									AverageUtilization: &predictorUtilization,
								},
							},
						},
					},
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{},
				},
			},
			err: nil,
		},
		{
			name: "invalid memory scale target for hpa",
			args: args{
				objectMeta: metav1.ObjectMeta{},
				componentExt: &v1beta1.ComponentExtensionSpec{
					MinReplicas: ptr.To(int32(0)),
					MaxReplicas: -10,
					ScaleTarget: nil,
					ScaleMetric: &memoryResource,
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscaler{
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{Kind: "Deployment", APIVersion: "apps/v1"},
					MinReplicas:    ptr.To(int32(1)),
					MaxReplicas:    int32(1),
					Behavior:       &autoscalingv2.HorizontalPodAutoscalerBehavior{},
				},
			},
			err: nil,
		},
		{
			name: "nil componentExt for createHPA",
			args: args{
				objectMeta: metav1.ObjectMeta{
					Name:      "nil-component-ext",
					Namespace: "default",
				},
				componentExt: nil,
			},
			expected: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "nil-component-ext",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
						APIVersion: "apps/v1",
						Kind:       "Deployment",
						Name:       "nil-component-ext",
					},
					MinReplicas: &defaultMinReplicas,
					MaxReplicas: 1,
					Metrics: []autoscalingv2.MetricSpec{
						{
							Type: autoscalingv2.ResourceMetricSourceType,
							Resource: &autoscalingv2.ResourceMetricSource{
								Name: corev1.ResourceCPU,
								Target: autoscalingv2.MetricTarget{
									Type:               autoscalingv2.UtilizationMetricType,
									AverageUtilization: &defaultUtilization,
								},
							},
						},
					},
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{},
				},
			},
			err: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := createHPA(tt.args.objectMeta, tt.args.componentExt, nil)
			require.NoError(t, err)
			if diff := cmp.Diff(tt.expected, got); diff != "" {
				t.Errorf("Test %q unexpected hpa (-want +got): %v", tt.name, diff)
			}
		})
	}
}

func TestCreateHPAWithBehavior(t *testing.T) {
	scaleUpWindow := int32(60)
	scaleDownWindow := int32(300)

	tests := []struct {
		name         string
		objectMeta   metav1.ObjectMeta
		componentExt *v1beta1.ComponentExtensionSpec
		configMap    *corev1.ConfigMap
		expected     *autoscalingv2.HorizontalPodAutoscalerBehavior
		wantErr      bool
	}{
		{
			name: "behavior from component spec",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{
						ScaleUp: &autoscalingv2.HPAScalingRules{
							StabilizationWindowSeconds: &scaleUpWindow,
						},
						ScaleDown: &autoscalingv2.HPAScalingRules{
							StabilizationWindowSeconds: &scaleDownWindow,
						},
					},
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleUp: &autoscalingv2.HPAScalingRules{
					StabilizationWindowSeconds: &scaleUpWindow,
				},
				ScaleDown: &autoscalingv2.HPAScalingRules{
					StabilizationWindowSeconds: &scaleDownWindow,
				},
			},
		},
		{
			name: "full behavior with policies is propagated",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{
						ScaleUp: &autoscalingv2.HPAScalingRules{
							StabilizationWindowSeconds: &scaleUpWindow,
							Policies: []autoscalingv2.HPAScalingPolicy{
								{Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 60},
							},
						},
					},
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleUp: &autoscalingv2.HPAScalingRules{
					StabilizationWindowSeconds: &scaleUpWindow,
					Policies: []autoscalingv2.HPAScalingPolicy{
						{Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 60},
					},
				},
			},
		},
		{
			name: "fallback to configmap",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{},
			},
			configMap: &corev1.ConfigMap{
				Data: map[string]string{
					"autoscaler": `{"scaleUpStabilizationWindowSeconds":"15","scaleDownStabilizationWindowSeconds":"45"}`,
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleUp: &autoscalingv2.HPAScalingRules{
					StabilizationWindowSeconds: ptr.To(int32(15)),
				},
				ScaleDown: &autoscalingv2.HPAScalingRules{
					StabilizationWindowSeconds: ptr.To(int32(45)),
				},
			},
		},
		{
			name: "component spec takes precedence over configmap",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{
						ScaleUp: &autoscalingv2.HPAScalingRules{
							StabilizationWindowSeconds: &scaleUpWindow,
						},
					},
				},
			},
			configMap: &corev1.ConfigMap{
				Data: map[string]string{
					"autoscaler": `{"scaleUpStabilizationWindowSeconds":"15","scaleDownStabilizationWindowSeconds":"45"}`,
				},
			},
			expected: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleUp: &autoscalingv2.HPAScalingRules{
					StabilizationWindowSeconds: &scaleUpWindow,
				},
				ScaleDown: &autoscalingv2.HPAScalingRules{
					StabilizationWindowSeconds: ptr.To(int32(45)),
				},
			},
		},
		{
			name: "all defaults — no behavior and nil configMap",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{},
			},
			configMap: nil,
			expected:  &autoscalingv2.HorizontalPodAutoscalerBehavior{},
		},
		{
			name: "malformed configmap returns error",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{},
			},
			configMap: &corev1.ConfigMap{
				Data: map[string]string{
					"autoscaler": `{invalid json`,
				},
			},
			wantErr: true,
		},
		{
			name: "external autoscaler class with malformed configmap does not error",
			objectMeta: metav1.ObjectMeta{
				Name:        "test",
				Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassExternal)},
			},
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{},
			},
			configMap: &corev1.ConfigMap{
				Data: map[string]string{
					"autoscaler": `{invalid json`,
				},
			},
			expected: nil,
		},
		{
			name: "none autoscaler class with malformed configmap does not error",
			objectMeta: metav1.ObjectMeta{
				Name:        "test",
				Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassNone)},
			},
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{},
			},
			configMap: &corev1.ConfigMap{
				Data: map[string]string{
					"autoscaler": `{invalid json`,
				},
			},
			expected: nil,
		},
		{
			name: "force-stopped runtime with malformed configmap does not error",
			objectMeta: metav1.ObjectMeta{
				Name:        "test",
				Annotations: map[string]string{constants.StopAnnotationKey: "true"},
			},
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{},
			},
			configMap: &corev1.ConfigMap{
				Data: map[string]string{
					"autoscaler": `{invalid json`,
				},
			},
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.objectMeta.Name == "" {
				tt.objectMeta = metav1.ObjectMeta{Name: "test"}
			}
			hpa, err := createHPA(tt.objectMeta, tt.componentExt, tt.configMap)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if diff := cmp.Diff(tt.expected, hpa.Spec.Behavior); diff != "" {
				t.Errorf("Test %q unexpected hpa behavior (-want +got): %v", tt.name, diff)
			}
		})
	}
}

func TestSemanticHPAEquals(t *testing.T) {
	assert.True(t, semanticHPAEquals(
		&autoscalingv2.HorizontalPodAutoscaler{
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{},
		},
		&autoscalingv2.HorizontalPodAutoscaler{
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{},
		}))

	assert.False(t, semanticHPAEquals(
		&autoscalingv2.HorizontalPodAutoscaler{
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		},
		&autoscalingv2.HorizontalPodAutoscaler{
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(4))},
		}))

	assert.False(t, semanticHPAEquals(
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{constants.AutoscalerClass: "hpa"}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		},
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{constants.AutoscalerClass: "external"}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		}))

	assert.False(t, semanticHPAEquals(
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		},
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{constants.AutoscalerClass: "external"}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		}))

	assert.False(t, semanticHPAEquals(
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{constants.AutoscalerClass: "hpa"}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		},
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{constants.AutoscalerClass: "none"}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		}))

	assert.True(t, semanticHPAEquals(
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{constants.AutoscalerClass: "hpa"}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		},
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{constants.AutoscalerClass: "hpa"}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		}))

	assert.True(t, semanticHPAEquals(
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		},
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		}))

	assert.False(t, semanticHPAEquals(
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"unrelated": "true"}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		},
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"unrelated": "false"}},
			Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: ptr.To(int32(3))},
		}))
}

func TestSemanticHPAEqualsStoredHPA(t *testing.T) {
	tests := []struct {
		name    string
		desired func(*autoscalingv2.HorizontalPodAutoscaler)
		stored  func(*autoscalingv2.HorizontalPodAutoscaler)
		equal   bool
	}{
		{
			name:  "stored HPA only has the API server defaults added",
			equal: true,
		},
		{
			name:    "no metric sent, stored with the API server's CPU default",
			desired: func(h *autoscalingv2.HorizontalPodAutoscaler) { h.Spec.Metrics = nil },
			equal:   true,
		},
		{
			name: "scale down window set, stored with the other defaults around it",
			desired: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Spec.Behavior.ScaleDown = &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptr.To(int32(120))}
			},
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Spec.Behavior.ScaleDown.StabilizationWindowSeconds = ptr.To(int32(120))
			},
			equal: true,
		},
		{
			name: "empty policy list sent, stored with the default policies",
			desired: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Spec.Behavior.ScaleUp = &autoscalingv2.HPAScalingRules{Policies: []autoscalingv2.HPAScalingPolicy{}}
			},
			equal: true,
		},
		{
			name: "select policy no longer set, stored as Disabled",
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Spec.Behavior.ScaleDown.SelectPolicy = ptr.To(autoscalingv2.DisabledPolicySelect)
			},
		},
		{
			name: "scaling policy no longer wanted",
			desired: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Spec.Behavior.ScaleUp = &autoscalingv2.HPAScalingRules{
					Policies: []autoscalingv2.HPAScalingPolicy{
						{Type: autoscalingv2.PodsScalingPolicy, Value: 4, PeriodSeconds: 15},
					},
				}
			},
		},
		{
			name: "label and annotation added to the HPA by another client",
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Labels["example.com/team"] = "a"
				h.Annotations = map[string]string{"example.com/owner": "a"}
			},
			equal: true,
		},
		{
			name:   "max replicas edited on the HPA",
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) { h.Spec.MaxReplicas = 9 },
		},
		{
			name:   "scale target reference edited on the HPA",
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) { h.Spec.ScaleTargetRef.Name = "other" },
		},
		{
			name: "behavior edited on the HPA",
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Spec.Behavior.ScaleDown.StabilizationWindowSeconds = ptr.To(int32(60))
			},
		},
		{
			name: "target changed",
			desired: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Spec.Metrics[0].Resource.Target.AverageUtilization = ptr.To(int32(60))
			},
		},
		{
			name: "metric no longer wanted",
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Spec.Metrics = append(h.Spec.Metrics, autoscalingv2.MetricSpec{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceMemory,
						Target: autoscalingv2.MetricTarget{
							Type:               autoscalingv2.UtilizationMetricType,
							AverageUtilization: ptr.To(int32(70)),
						},
					},
				})
			},
		},
		{
			name: "memory target without a type",
			desired: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Spec.Metrics[0].Resource = &autoscalingv2.ResourceMetricSource{
					Name: corev1.ResourceMemory,
				}
			},
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				quantity := resource.MustParse("2Gi")
				h.Spec.Metrics[0].Resource = &autoscalingv2.ResourceMetricSource{
					Name:   corev1.ResourceMemory,
					Target: autoscalingv2.MetricTarget{Type: autoscalingv2.AverageValueMetricType, AverageValue: &quantity},
				}
			},
		},
		{
			name:    "label added to the inference service",
			desired: func(h *autoscalingv2.HorizontalPodAutoscaler) { h.Labels["example.com/team"] = "a" },
		},
		{
			name: "label value cleared on the inference service",
			desired: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Labels["example.com/team"] = ""
			},
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Labels["example.com/team"] = "a"
			},
		},
		{
			name: "annotation added to the inference service",
			desired: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.Annotations = map[string]string{"example.com/team": "a"}
			},
		},
		{
			name:   "stored HPA has no controller reference",
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) { h.OwnerReferences = nil },
		},
		{
			name: "stored HPA still owned by a deleted inference service of the same name",
			stored: func(h *autoscalingv2.HorizontalPodAutoscaler) {
				h.OwnerReferences[0].UID = "67890"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desired := hpaAsSent()
			stored := asStored(hpaAsSent())
			if tt.desired != nil {
				tt.desired(desired)
			}
			if tt.stored != nil {
				tt.stored(stored)
			}
			assert.Equal(t, tt.equal, semanticHPAEquals(desired, stored))
		})
	}
}

// hpaAsSent returns an HPA as the reconciler sends it: owned by an InferenceService, with an
// empty spec.behavior.
func hpaAsSent() *autoscalingv2.HorizontalPodAutoscaler {
	return &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-hpa",
			Namespace: "default",
			Labels:    map[string]string{constants.InferenceServicePodLabelKey: "test"},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "serving.kserve.io/v1beta1",
					Kind:       "InferenceService",
					Name:       "test",
					UID:        "12345",
					Controller: ptr.To(true),
				},
			},
		},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "test-hpa",
			},
			MinReplicas: ptr.To(int32(1)),
			MaxReplicas: 3,
			Metrics: []autoscalingv2.MetricSpec{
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
			},
			Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{},
		},
	}
}

// asStored returns a copy of hpa as the API server stores it when spec.behavior was sent
// empty: with the default scale up and scale down rules filled in.
func asStored(hpa *autoscalingv2.HorizontalPodAutoscaler) *autoscalingv2.HorizontalPodAutoscaler {
	stored := hpa.DeepCopy()
	stored.Spec.Behavior = &autoscalingv2.HorizontalPodAutoscalerBehavior{
		ScaleUp: &autoscalingv2.HPAScalingRules{
			StabilizationWindowSeconds: ptr.To(int32(0)),
			SelectPolicy:               ptr.To(autoscalingv2.MaxChangePolicySelect),
			Policies: []autoscalingv2.HPAScalingPolicy{
				{Type: autoscalingv2.PodsScalingPolicy, Value: 4, PeriodSeconds: 15},
				{Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 15},
			},
		},
		ScaleDown: &autoscalingv2.HPAScalingRules{
			SelectPolicy: ptr.To(autoscalingv2.MaxChangePolicySelect),
			Policies: []autoscalingv2.HPAScalingPolicy{
				{Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 15},
			},
		},
	}
	return stored
}

func TestCheckHPAExist(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = autoscalingv2.AddToScheme(scheme)

	type testCase struct {
		name           string
		existingHPA    *autoscalingv2.HorizontalPodAutoscaler
		desiredHPA     *autoscalingv2.HorizontalPodAutoscaler
		expectedResult constants.CheckResultType
	}

	tests := []testCase{
		{
			name:        "hpa does not exist and should be created",
			existingHPA: nil,
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
			},
			expectedResult: constants.CheckResultCreate,
		},
		{
			name:        "hpa does not exist and should be skipped due to external autoscaler",
			existingHPA: nil,
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-hpa",
					Namespace:   "default",
					Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassExternal)},
				},
			},
			expectedResult: constants.CheckResultSkipped,
		},
		{
			name: "hpa exists and is equivalent",
			existingHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			expectedResult: constants.CheckResultExisted,
		},
		{
			name: "hpa exists but should be updated",
			existingHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(2)),
					MaxReplicas: 5,
				},
			},
			expectedResult: constants.CheckResultUpdate,
		},
		{
			name: "hpa exists but should be deleted due to external autoscaler, owner is kserve",
			existingHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: "serving.kserve.io/v1beta1",
							Kind:       "InferenceService",
							Name:       "my-inferenceservice",
							UID:        "12345",
							Controller: ptr.To(true),
						},
					},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-hpa",
					Namespace:   "default",
					Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassExternal)},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			expectedResult: constants.CheckResultDelete,
		},
		{
			name: "hpa with different autoscaler class",
			existingHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-hpa",
					Namespace:   "default",
					Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassHPA)},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-hpa",
					Namespace:   "default",
					Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassKeda)},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			expectedResult: constants.CheckResultSkipped,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewClientBuilder().WithScheme(scheme).Build()
			// Create the existing HPA if it's provided
			if tc.existingHPA != nil {
				err := client.Create(t.Context(), tc.existingHPA)
				require.NoError(t, err)
			}

			reconciler := &HPAReconciler{
				client: client,
				scheme: scheme,
				HPA:    tc.desiredHPA,
			}

			result, hpa, err := reconciler.checkHPAExist(t.Context(), client)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedResult, result)

			if tc.existingHPA != nil {
				assert.NotNil(t, hpa)
			} else if result == constants.CheckResultCreate || result == constants.CheckResultSkipped {
				assert.Nil(t, hpa)
			}
		})
	}
}

func TestGetHPAMetrics(t *testing.T) {
	cpuResource := v1beta1.MetricCPU
	memoryResource := v1beta1.MetricMemory

	tests := []struct {
		name          string
		componentExt  *v1beta1.ComponentExtensionSpec
		expectedSpecs []autoscalingv2.MetricSpec
	}{
		{
			name: "default cpu metric with scaleMetric",
			componentExt: &v1beta1.ComponentExtensionSpec{
				ScaleMetric: &cpuResource,
				ScaleTarget: ptr.To(int32(70)),
			},
			expectedSpecs: []autoscalingv2.MetricSpec{
				{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceCPU,
						Target: autoscalingv2.MetricTarget{
							Type:               autoscalingv2.UtilizationMetricType,
							AverageUtilization: ptr.To(int32(70)),
						},
					},
				},
			},
		},
		{
			name: "default cpu metric without scaleTarget",
			componentExt: &v1beta1.ComponentExtensionSpec{
				ScaleMetric: &cpuResource,
			},
			expectedSpecs: []autoscalingv2.MetricSpec{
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
			},
		},
		{
			name: "memory metric with scaleTarget",
			componentExt: &v1beta1.ComponentExtensionSpec{
				ScaleMetric: &memoryResource,
				ScaleTarget: ptr.To(int32(60)),
			},
			expectedSpecs: []autoscalingv2.MetricSpec{
				{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceMemory,
						Target: autoscalingv2.MetricTarget{
							Type:               autoscalingv2.UtilizationMetricType,
							AverageUtilization: ptr.To(int32(60)),
						},
					},
				},
			},
		},
		{
			name: "memory metric without scaleTarget",
			componentExt: &v1beta1.ComponentExtensionSpec{
				ScaleMetric: &memoryResource,
			},
			expectedSpecs: nil,
		},
		{
			name: "autoscaling with CPU utilization metric",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Metrics: []v1beta1.MetricsSpec{
						{
							Type: v1beta1.ResourceMetricSourceType,
							Resource: &v1beta1.ResourceMetricSource{
								Name: v1beta1.ResourceMetricCPU,
								Target: v1beta1.MetricTarget{
									Type:               v1beta1.UtilizationMetricType,
									AverageUtilization: ptr.To(int32(75)),
								},
							},
						},
					},
				},
			},
			expectedSpecs: []autoscalingv2.MetricSpec{
				{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceCPU,
						Target: autoscalingv2.MetricTarget{
							Type:               autoscalingv2.UtilizationMetricType,
							AverageUtilization: ptr.To(int32(75)),
						},
					},
				},
			},
		},
		{
			name: "autoscaling with CPU average value metric",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Metrics: []v1beta1.MetricsSpec{{
						Type: v1beta1.ResourceMetricSourceType,
						Resource: &v1beta1.ResourceMetricSource{
							Name: v1beta1.ResourceMetricCPU,
							Target: v1beta1.MetricTarget{
								Type:         v1beta1.AverageValueMetricType,
								AverageValue: v1beta1.NewMetricQuantity("500m"),
							},
						},
					}},
				},
			},
			expectedSpecs: []autoscalingv2.MetricSpec{{
				Type: autoscalingv2.ResourceMetricSourceType,
				Resource: &autoscalingv2.ResourceMetricSource{
					Name: corev1.ResourceCPU,
					Target: autoscalingv2.MetricTarget{
						Type:         autoscalingv2.AverageValueMetricType,
						AverageValue: ptr.To(resource.MustParse("500m")),
					},
				},
			}},
		},
		{
			name: "autoscaling with CPU metric without utilization",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Metrics: []v1beta1.MetricsSpec{
						{
							Type: v1beta1.ResourceMetricSourceType,
							Resource: &v1beta1.ResourceMetricSource{
								Name: v1beta1.ResourceMetricCPU,
							},
						},
					},
				},
			},
			expectedSpecs: []autoscalingv2.MetricSpec{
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
			},
		},
		{
			name: "autoscaling with memory utilization metric",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Metrics: []v1beta1.MetricsSpec{
						{
							Type: v1beta1.ResourceMetricSourceType,
							Resource: &v1beta1.ResourceMetricSource{
								Name: v1beta1.ResourceMetricMemory,
								Target: v1beta1.MetricTarget{
									Type:               v1beta1.UtilizationMetricType,
									AverageUtilization: ptr.To(int32(65)),
								},
							},
						},
					},
				},
			},
			expectedSpecs: []autoscalingv2.MetricSpec{
				{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceMemory,
						Target: autoscalingv2.MetricTarget{
							Type:               autoscalingv2.UtilizationMetricType,
							AverageUtilization: ptr.To(int32(65)),
						},
					},
				},
			},
		},
		{
			name: "autoscaling with memory average value metric",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Metrics: []v1beta1.MetricsSpec{
						{
							Type: v1beta1.ResourceMetricSourceType,
							Resource: &v1beta1.ResourceMetricSource{
								Name: v1beta1.ResourceMetricMemory,
								Target: v1beta1.MetricTarget{
									Type:         v1beta1.AverageValueMetricType,
									AverageValue: v1beta1.NewMetricQuantity("500Mi"),
								},
							},
						},
					},
				},
			},
			expectedSpecs: []autoscalingv2.MetricSpec{
				{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceMemory,
						Target: autoscalingv2.MetricTarget{
							Type:         autoscalingv2.AverageValueMetricType,
							AverageValue: ptr.To(resource.MustParse("500Mi")),
						},
					},
				},
			},
		},
		{
			name: "multiple metrics in autoscaling",
			componentExt: &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Metrics: []v1beta1.MetricsSpec{
						{
							Type: v1beta1.ResourceMetricSourceType,
							Resource: &v1beta1.ResourceMetricSource{
								Name: v1beta1.ResourceMetricCPU,
								Target: v1beta1.MetricTarget{
									Type:               v1beta1.UtilizationMetricType,
									AverageUtilization: ptr.To(int32(75)),
								},
							},
						},
						{
							Type: v1beta1.ResourceMetricSourceType,
							Resource: &v1beta1.ResourceMetricSource{
								Name: v1beta1.ResourceMetricMemory,
								Target: v1beta1.MetricTarget{
									Type:         v1beta1.AverageValueMetricType,
									AverageValue: v1beta1.NewMetricQuantity("1Gi"),
								},
							},
						},
					},
				},
			},
			expectedSpecs: []autoscalingv2.MetricSpec{
				{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceCPU,
						Target: autoscalingv2.MetricTarget{
							Type:               autoscalingv2.UtilizationMetricType,
							AverageUtilization: ptr.To(int32(75)),
						},
					},
				},
				{
					Type: autoscalingv2.ResourceMetricSourceType,
					Resource: &autoscalingv2.ResourceMetricSource{
						Name: corev1.ResourceMemory,
						Target: autoscalingv2.MetricTarget{
							Type:         autoscalingv2.AverageValueMetricType,
							AverageValue: ptr.To(resource.MustParse("1Gi")),
						},
					},
				},
			},
		},
		{
			name:         "nil componentExt should return default CPU metric",
			componentExt: nil,
			expectedSpecs: []autoscalingv2.MetricSpec{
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
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metrics, err := getHPAMetrics(tt.componentExt)
			require.NoError(t, err)
			if diff := cmp.Diff(tt.expectedSpecs, metrics); diff != "" {
				t.Errorf("Test %q unexpected metrics (-want +got): %v", tt.name, diff)
			}
		})
	}
}

// trackingClient is a wrapper around client.Client that tracks actions performed
type trackingClient struct {
	client.Client
	actualAction *string
}

// Create tracks create actions
func (c *trackingClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	*c.actualAction = "create"
	return c.Client.Create(ctx, obj, opts...)
}

// Update tracks update actions
func (c *trackingClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	*c.actualAction = "update"
	return c.Client.Update(ctx, obj, opts...)
}

// Patch tracks patches as update actions
func (c *trackingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	*c.actualAction = "update"
	return c.Client.Patch(ctx, obj, patch, opts...)
}

// Delete tracks delete actions
func (c *trackingClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	*c.actualAction = "delete"
	return c.Client.Delete(ctx, obj, opts...)
}

func TestReconcile(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = autoscalingv2.AddToScheme(scheme)

	type testCase struct {
		name           string
		existingHPA    *autoscalingv2.HorizontalPodAutoscaler
		desiredHPA     *autoscalingv2.HorizontalPodAutoscaler
		componentExt   *v1beta1.ComponentExtensionSpec
		expectedResult error
		expectedAction string
	}

	tests := []testCase{
		{
			name:        "create new hpa",
			existingHPA: nil,
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 3,
			},
			expectedResult: nil,
			expectedAction: "create",
		},
		{
			name: "update existing hpa",
			existingHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(2)),
					MaxReplicas: 5,
				},
			},
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(2)),
				MaxReplicas: 5,
			},
			expectedResult: nil,
			expectedAction: "update",
		},
		{
			name: "delete hpa with external autoscaler and kserve owner",
			existingHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: "serving.kserve.io/v1beta1",
							Kind:       "InferenceService",
							Name:       "my-inferenceservice",
							UID:        "12345",
							Controller: ptr.To(true),
						},
					},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-hpa",
					Namespace:   "default",
					Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassExternal)},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 3,
			},
			expectedResult: nil,
			expectedAction: "delete",
		},
		{
			name: "leave externally owned hpa unchanged with external autoscaler",
			existingHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: "apps/v1",
							Kind:       "Deployment",
							Name:       "some-deployment",
							UID:        "54321",
							Controller: ptr.To(true),
						},
					},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-hpa",
					Namespace:   "default",
					Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassExternal)},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 3,
			},
			expectedResult: nil,
			expectedAction: "skip",
		},
		{
			name: "skip when hpa exists and is equivalent",
			existingHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hpa",
					Namespace: "default",
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 3,
			},
			expectedResult: nil,
			expectedAction: "skip",
		},
		{
			name:        "skip when existing hpa only differs by API server defaults",
			existingHPA: asStored(hpaAsSent()),
			desiredHPA:  hpaAsSent(),
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 3,
			},
			expectedResult: nil,
			expectedAction: "skip",
		},
		{
			name:        "delete hpa when the inference service is stopped",
			existingHPA: asStored(hpaAsSent()),
			desiredHPA: func() *autoscalingv2.HorizontalPodAutoscaler {
				hpa := hpaAsSent()
				hpa.Annotations = map[string]string{constants.StopAnnotationKey: "true"}
				return hpa
			}(),
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 3,
			},
			expectedResult: nil,
			expectedAction: "delete",
		},
		{
			name: "keep hpa when the inference service is resumed",
			existingHPA: func() *autoscalingv2.HorizontalPodAutoscaler {
				hpa := asStored(hpaAsSent())
				hpa.Annotations = map[string]string{constants.StopAnnotationKey: "true"}
				return hpa
			}(),
			desiredHPA: func() *autoscalingv2.HorizontalPodAutoscaler {
				hpa := hpaAsSent()
				hpa.Annotations = map[string]string{constants.StopAnnotationKey: "false"}
				return hpa
			}(),
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 3,
			},
			expectedResult: nil,
			expectedAction: "update",
		},
		{
			name: "adopt existing hpa without a controller reference",
			existingHPA: func() *autoscalingv2.HorizontalPodAutoscaler {
				hpa := asStored(hpaAsSent())
				hpa.OwnerReferences = nil
				return hpa
			}(),
			desiredHPA: hpaAsSent(),
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 3,
			},
			expectedResult: nil,
			expectedAction: "update",
		},
		{
			name:        "skip creating hpa with external autoscaler",
			existingHPA: nil,
			desiredHPA: &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-hpa",
					Namespace:   "default",
					Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassExternal)},
				},
				Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
					MinReplicas: ptr.To(int32(1)),
					MaxReplicas: 3,
				},
			},
			componentExt: &v1beta1.ComponentExtensionSpec{
				MinReplicas: ptr.To(int32(1)),
				MaxReplicas: 3,
			},
			expectedResult: nil,
			expectedAction: "skip",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clientBuilder := fake.NewClientBuilder().WithScheme(scheme)

			// Create the existing HPA if it's provided
			if tc.existingHPA != nil {
				clientBuilder = clientBuilder.WithObjects(tc.existingHPA)
			}

			client := clientBuilder.Build()

			// Create a tracking client wrapper
			var actualAction string
			trackingClient := &trackingClient{
				Client:       client,
				actualAction: &actualAction,
			}

			reconciler := &HPAReconciler{
				client:       trackingClient,
				scheme:       scheme,
				HPA:          tc.desiredHPA,
				componentExt: tc.componentExt,
			}

			result := reconciler.Reconcile(t.Context())

			assert.Equal(t, tc.expectedResult, result)
			if tc.expectedAction == "skip" {
				assert.Equal(t, "", actualAction, "Expected no action but got %s", actualAction)
			} else if tc.expectedAction != "" {
				assert.Equal(t, tc.expectedAction, actualAction, "Expected action %s but got %s", tc.expectedAction, actualAction)
			}
			// Verify the HPA state after reconciliation
			resultHPA := &autoscalingv2.HorizontalPodAutoscaler{}
			err := client.Get(t.Context(), types.NamespacedName{
				Namespace: tc.desiredHPA.Namespace,
				Name:      tc.desiredHPA.Name,
			}, resultHPA)

			switch tc.expectedAction {
			case "create", "update":
				require.NoError(t, err, "Expected HPA to exist after %s action", tc.expectedAction)
				assert.Equal(t, tc.desiredHPA.Spec.MinReplicas, resultHPA.Spec.MinReplicas)
				assert.Equal(t, tc.desiredHPA.Spec.MaxReplicas, resultHPA.Spec.MaxReplicas)
				assert.Equal(t, metav1.GetControllerOf(tc.desiredHPA), metav1.GetControllerOf(resultHPA))
			case "delete":
				assert.True(t, apierr.IsNotFound(err), "Expected HPA to be deleted")
			}
		})
	}
}

func TestSetControllerReferences(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = autoscalingv2.AddToScheme(scheme)
	_ = v1beta1.AddToScheme(scheme)

	owner := &v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "owner-service",
			Namespace: "default",
			UID:       "owner-uid",
		},
	}

	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-hpa",
			Namespace: "default",
		},
	}

	reconciler := &HPAReconciler{
		HPA: hpa,
	}

	err := reconciler.SetControllerReferences(owner, scheme)
	require.NoError(t, err)

	// Verify owner reference is set
	assert.Len(t, hpa.OwnerReferences, 1)
	assert.Equal(t, "owner-service", hpa.OwnerReferences[0].Name)
	assert.Equal(t, "owner-uid", string(hpa.OwnerReferences[0].UID))
	assert.True(t, *hpa.OwnerReferences[0].Controller)
}

func TestCleanupOrphans(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = autoscalingv2.AddToScheme(scheme)

	labels := map[string]string{
		constants.InferenceServicePodLabelKey: "my-isvc",
		constants.KServiceComponentLabel:      "predictor",
	}

	expected := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Name: "my-isvc-predictor", Namespace: "default", Labels: labels},
		Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MaxReplicas: 3},
	}
	orphan := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Name: "my-isvc-old-predictor", Namespace: "default", Labels: labels},
		Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MaxReplicas: 3},
	}
	unrelated := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Name: "other-isvc-predictor", Namespace: "default", Labels: map[string]string{
			constants.InferenceServicePodLabelKey: "other-isvc",
			constants.KServiceComponentLabel:      "predictor",
		}},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{MaxReplicas: 3},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(expected, orphan, unrelated).Build()
	reconciler := &HPAReconciler{client: fakeClient, scheme: scheme}

	expectedNames := sets.New("my-isvc-predictor")
	err := reconciler.CleanupOrphans(t.Context(), isvcutils.OrphanScope{
		Namespace: "default", Labels: client.MatchingLabels(labels), RetainNames: expectedNames,
	})
	require.NoError(t, err)

	// Orphan should be deleted
	err = fakeClient.Get(t.Context(), types.NamespacedName{Name: "my-isvc-old-predictor", Namespace: "default"}, &autoscalingv2.HorizontalPodAutoscaler{})
	assert.True(t, apierr.IsNotFound(err))

	// Expected should be kept
	err = fakeClient.Get(t.Context(), types.NamespacedName{Name: "my-isvc-predictor", Namespace: "default"}, &autoscalingv2.HorizontalPodAutoscaler{})
	assert.NoError(t, err)

	// Unrelated (different labels) should be untouched
	err = fakeClient.Get(t.Context(), types.NamespacedName{Name: "other-isvc-predictor", Namespace: "default"}, &autoscalingv2.HorizontalPodAutoscaler{})
	assert.NoError(t, err)
}

func TestReconcileUpdatesMetadata(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, autoscalingv2.AddToScheme(scheme))

	for _, tt := range []struct {
		name            string
		storedOwnerUID  types.UID
		wantLabels      map[string]string
		wantAnnotations map[string]string
	}{
		{
			name:            "labels and annotations of other clients are kept",
			storedOwnerUID:  "12345",
			wantLabels:      map[string]string{constants.InferenceServicePodLabelKey: "test", "changed": "new", "added": "new", "other-client": "a"},
			wantAnnotations: map[string]string{"changed": "new", "added": "new", "other-client": "a"},
		},
		{
			name:            "metadata left by a deleted inference service of the same name is dropped",
			storedOwnerUID:  "67890",
			wantLabels:      map[string]string{constants.InferenceServicePodLabelKey: "test", "changed": "new", "added": "new"},
			wantAnnotations: map[string]string{"changed": "new", "added": "new"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stored := asStored(hpaAsSent())
			stored.OwnerReferences[0].UID = tt.storedOwnerUID
			stored.Labels["changed"], stored.Labels["other-client"] = "old", "a"
			stored.Annotations = map[string]string{"changed": "old", "other-client": "a", constants.AutoscalerClass: "hpa"}
			desired := hpaAsSent()
			desired.Labels["changed"], desired.Labels["added"] = "new", "new"
			desired.Annotations = map[string]string{"changed": "new", "added": "new"}

			action := ""
			c := &trackingClient{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(stored).Build(), actualAction: &action}
			require.NoError(t, (&HPAReconciler{client: c, scheme: scheme, HPA: desired}).Reconcile(t.Context()))
			require.Equal(t, "update", action)

			got := &autoscalingv2.HorizontalPodAutoscaler{}
			require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(stored), got))
			assert.Equal(t, tt.wantLabels, got.Labels)
			assert.Equal(t, tt.wantAnnotations, got.Annotations)
			assert.Equal(t, types.UID("12345"), got.OwnerReferences[0].UID)

			action = "skip"
			require.NoError(t, (&HPAReconciler{client: c, scheme: scheme, HPA: desired}).Reconcile(t.Context()))
			assert.Equal(t, "skip", action, "the second reconcile has nothing to change")
		})
	}
}

func TestReconcileUpdatesHPAChangedSinceTheRead(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, autoscalingv2.AddToScheme(scheme))
	stored := asStored(hpaAsSent())
	desired := hpaAsSent()
	desired.Spec.MaxReplicas = stored.Spec.MaxReplicas + 1

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(stored).Build()
	c := interceptor.NewClient(fakeClient, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := c.Get(ctx, key, obj, opts...); err != nil {
				return err
			}
			newer := obj.DeepCopyObject().(client.Object)
			newer.SetAnnotations(map[string]string{"other-client": "a"})
			return c.Update(ctx, newer)
		},
	})
	require.NoError(t, (&HPAReconciler{client: c, scheme: scheme, HPA: desired}).Reconcile(t.Context()))

	got := &autoscalingv2.HorizontalPodAutoscaler{}
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(stored), got))
	assert.Equal(t, desired.Spec.MaxReplicas, got.Spec.MaxReplicas)
	assert.Equal(t, "a", got.Annotations["other-client"])
}

func TestCreateHPALeavesOutLastAppliedConfig(t *testing.T) {
	annotations := map[string]string{corev1.LastAppliedConfigAnnotation: "{}", "example.com/team": "a"}
	hpa, err := createHPA(metav1.ObjectMeta{Annotations: annotations}, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"example.com/team": "a"}, hpa.Annotations)
	assert.Contains(t, annotations, corev1.LastAppliedConfigAnnotation, "the map is shared with the Deployment and the Service")
}
