/*
Copyright 2027 The KServe Authors.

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

package autoscaler

import (
	"testing"

	"github.com/stretchr/testify/require"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/reconcilers/hpa"
)

func TestHPAReconcilerBehavior(t *testing.T) {
	configMap := &corev1.ConfigMap{Data: map[string]string{
		v1beta1.AutoscalerConfigName: `{"scaleUpStabilizationWindowSeconds":"60","scaleDownStabilizationWindowSeconds":"300"}`,
	}}
	explicitUp := &autoscalingv2.HPAScalingRules{
		StabilizationWindowSeconds: ptr.To(int32(0)),
		SelectPolicy:               ptr.To(autoscalingv2.MinChangePolicySelect),
		Policies: []autoscalingv2.HPAScalingPolicy{
			{Type: autoscalingv2.PodsScalingPolicy, Value: 2, PeriodSeconds: 30},
		},
		Tolerance: ptr.To(resource.MustParse("0.1")),
	}
	explicitDown := &autoscalingv2.HPAScalingRules{
		StabilizationWindowSeconds: ptr.To(int32(120)),
		SelectPolicy:               ptr.To(autoscalingv2.DisabledPolicySelect),
	}

	tests := []struct {
		name      string
		behavior  *autoscalingv2.HorizontalPodAutoscalerBehavior
		configMap *corev1.ConfigMap
		want      *autoscalingv2.HorizontalPodAutoscalerBehavior
	}{
		{
			name:      "global fallback",
			configMap: configMap,
			want: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleUp:   &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptr.To(int32(60))},
				ScaleDown: &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptr.To(int32(300))},
			},
		},
		{
			name:      "spec preserves zero and full policies; missing down falls back",
			behavior:  &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleUp: explicitUp},
			configMap: configMap,
			want: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleUp:   explicitUp,
				ScaleDown: &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptr.To(int32(300))},
			},
		},
		{
			name: "spec down and policy-only up preserve policy while filling window",
			behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleUp:   &autoscalingv2.HPAScalingRules{SelectPolicy: ptr.To(autoscalingv2.MinChangePolicySelect)},
				ScaleDown: explicitDown,
			},
			configMap: configMap,
			want: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleUp:   &autoscalingv2.HPAScalingRules{SelectPolicy: ptr.To(autoscalingv2.MinChangePolicySelect), StabilizationWindowSeconds: ptr.To(int32(60))},
				ScaleDown: explicitDown,
			},
		},
		{
			name:      "complete spec ignores malformed unused global config",
			behavior:  &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleUp: explicitUp, ScaleDown: explicitDown},
			configMap: &corev1.ConfigMap{Data: map[string]string{v1beta1.AutoscalerConfigName: "{"}},
			want:      &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleUp: explicitUp, ScaleDown: explicitDown},
		},
		{
			name:     "nil config retains spec",
			behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleDown: explicitDown},
			want:     &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleDown: explicitDown},
		},
		{
			name: "nil config retains old defaults",
			want: &autoscalingv2.HorizontalPodAutoscalerBehavior{},
		},
		{
			name: "negative up window leaves valid down window untouched",
			configMap: &corev1.ConfigMap{Data: map[string]string{
				v1beta1.AutoscalerConfigName: `{"scaleUpStabilizationWindowSeconds":"-1","scaleDownStabilizationWindowSeconds":"3600"}`,
			}},
			want: &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleDown: &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptr.To(int32(3600))}},
		},
		{
			name:     "excessive down window leaves explicit up rules untouched",
			behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleUp: explicitUp},
			configMap: &corev1.ConfigMap{Data: map[string]string{
				v1beta1.AutoscalerConfigName: `{"scaleDownStabilizationWindowSeconds":"3601"}`,
			}},
			want: &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleUp: explicitUp},
		},
		{
			name: "noninteger global direction does not suppress valid direction",
			configMap: &corev1.ConfigMap{Data: map[string]string{
				v1beta1.AutoscalerConfigName: `{"scaleUpStabilizationWindowSeconds":"bad","scaleDownStabilizationWindowSeconds":"45"}`,
			}},
			want: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleDown: &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptr.To(int32(45))},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, autoscalingv2.AddToScheme(scheme))
			kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
			meta := metav1.ObjectMeta{Name: "predictor", Namespace: "default"}
			componentExt := &v1beta1.ComponentExtensionSpec{}
			if tt.behavior != nil {
				componentExt.AutoScaling = &v1beta1.AutoScalingSpec{Behavior: tt.behavior.DeepCopy()}
			}
			before := componentExt.DeepCopy()
			reconciler, err := NewAutoscalerReconciler(kubeClient, scheme, meta, componentExt, tt.configMap)
			require.NoError(t, err)
			require.NoError(t, reconciler.Reconcile(t.Context()))

			actual := &autoscalingv2.HorizontalPodAutoscaler{}
			key := client.ObjectKey{Namespace: meta.Namespace, Name: meta.Name}
			require.NoError(t, kubeClient.Get(t.Context(), key, actual))
			require.True(t, apiequality.Semantic.DeepEqual(tt.want, actual.Spec.Behavior), "unexpected HPA behavior: want %#v, got %#v", tt.want, actual.Spec.Behavior)
			require.Equal(t, before, componentExt, "resolving defaults must not mutate the user spec")

			// Exercise a spec update as well as initial creation, then confirm no redundant write.
			componentExt.AutoScaling = &v1beta1.AutoScalingSpec{Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{
				ScaleUp:   &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptr.To(int32(90))},
				ScaleDown: &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptr.To(int32(15))},
			}}
			updated, err := NewAutoscalerReconciler(kubeClient, scheme, meta, componentExt, tt.configMap)
			require.NoError(t, err)
			require.NoError(t, updated.Reconcile(t.Context()))
			require.NoError(t, kubeClient.Get(t.Context(), key, actual))
			require.True(t, apiequality.Semantic.DeepEqual(componentExt.AutoScaling.Behavior, actual.Spec.Behavior), "unexpected updated HPA behavior: want %#v, got %#v", componentExt.AutoScaling.Behavior, actual.Spec.Behavior)
			rv := actual.ResourceVersion
			require.NoError(t, updated.Reconcile(t.Context()))
			require.NoError(t, kubeClient.Get(t.Context(), key, actual))
			require.Equal(t, rv, actual.ResourceVersion)

			// The desired HPA owns its copy even before Kubernetes receives it.
			desired := updated.Autoscaler.(*hpa.HPAReconciler).HPA
			*desired.Spec.Behavior.ScaleUp.StabilizationWindowSeconds = 120
			require.Equal(t, int32(90), *componentExt.AutoScaling.Behavior.ScaleUp.StabilizationWindowSeconds)
		})
	}
}

func TestHPAReconcilerMalformedBehaviorConfig(t *testing.T) {
	configMap := &corev1.ConfigMap{Data: map[string]string{v1beta1.AutoscalerConfigName: "{"}}
	scheme := runtime.NewScheme()
	require.NoError(t, autoscalingv2.AddToScheme(scheme))

	t.Run("managed HPA needs fallback", func(t *testing.T) {
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		_, err := NewAutoscalerReconciler(kubeClient, scheme, metav1.ObjectMeta{Name: "predictor", Namespace: "default"}, nil, configMap)
		require.ErrorContains(t, err, "unable to parse autoscaler config json")
	})

	for name, annotations := range map[string]map[string]string{
		"external": {constants.AutoscalerClass: "external"},
		"none":     {constants.AutoscalerClass: "none"},
		"stopped":  {constants.StopAnnotationKey: "true"},
	} {
		t.Run(name, func(t *testing.T) {
			meta := metav1.ObjectMeta{Name: "predictor", Namespace: "default", Annotations: annotations}
			owned := &autoscalingv2.HorizontalPodAutoscaler{
				ObjectMeta: metav1.ObjectMeta{
					Name:      meta.Name,
					Namespace: meta.Namespace,
					OwnerReferences: []metav1.OwnerReference{
						{APIVersion: "serving.kserve.io/v1beta1", Kind: "InferenceService", Name: "owner", UID: "owner-uid"},
					},
				},
			}
			kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owned).Build()
			reconciler, err := NewAutoscalerReconciler(kubeClient, scheme, meta, nil, configMap)
			require.NoError(t, err)
			for range 2 {
				require.NoError(t, reconciler.Reconcile(t.Context()))
				err := kubeClient.Get(t.Context(), client.ObjectKeyFromObject(owned), &autoscalingv2.HorizontalPodAutoscaler{})
				require.True(t, apierrors.IsNotFound(err), "existing managed HPA must be removed, got %v", err)
			}
		})
	}
}
