// Copyright 2026 The KServe Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package raw

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubernetesfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/reconcilers/autoscaler"
	isvcutils "github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/utils"
)

func TestDisabledScalingReconcilesDeploymentWithUnusedCPUMetric(t *testing.T) {
	for _, autoscalerClass := range []string{"none", "external"} {
		t.Run(autoscalerClass, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, corev1.AddToScheme(scheme))
			require.NoError(t, appsv1.AddToScheme(scheme))
			require.NoError(t, autoscalingv2.AddToScheme(scheme))
			require.NoError(t, v1beta1.AddToScheme(scheme))
			kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
			clientset := kubernetesfake.NewClientset(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace},
			})
			componentMeta := metav1.ObjectMeta{
				Name: "predictor", Namespace: "default",
				Labels: map[string]string{constants.InferenceServiceLabel: "model"},
				Annotations: map[string]string{
					constants.AutoscalerClass: autoscalerClass,
					constants.DeploymentMode:  string(constants.Standard),
				},
			}
			componentExt := &v1beta1.ComponentExtensionSpec{
				AutoScaling: &v1beta1.AutoScalingSpec{
					Metrics: []v1beta1.MetricsSpec{{
						Type: v1beta1.ResourceMetricSourceType,
						Resource: &v1beta1.ResourceMetricSource{
							Name:   v1beta1.ResourceMetricCPU,
							Target: v1beta1.MetricTarget{Type: v1beta1.AverageValueMetricType},
						},
					}},
				},
			}
			podSpec := &corev1.PodSpec{Containers: []corev1.Container{{Name: constants.InferenceServiceContainerName, Image: "model:latest"}}}
			reconciler, err := NewRawKubeReconciler(t.Context(), kubeClient, clientset, scheme,
				componentMeta, metav1.ObjectMeta{}, componentExt, podSpec, nil, nil, nil, nil, nil, nil)
			require.NoError(t, err)
			owner := &v1beta1.InferenceService{ObjectMeta: metav1.ObjectMeta{Name: "model", Namespace: "default", UID: "model-uid"}}
			_, err = reconciler.Reconcile(t.Context(), owner)
			require.NoError(t, err)
			deployment := &appsv1.Deployment{}
			require.NoError(t, kubeClient.Get(t.Context(), client.ObjectKey{Name: componentMeta.Name, Namespace: componentMeta.Namespace}, deployment))
			require.Equal(t, podSpec.Containers, deployment.Spec.Template.Spec.Containers)
			hpas := &autoscalingv2.HorizontalPodAutoscalerList{}
			require.NoError(t, kubeClient.List(t.Context(), hpas))
			require.Empty(t, hpas.Items)
		})
	}
}

func TestKedaWithoutAutoScalingSpecDeletesHPA(t *testing.T) {
	for name, componentExt := range map[string]*v1beta1.ComponentExtensionSpec{
		"no component extension": nil,
		"no autoScaling spec":    {},
	} {
		t.Run(name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, corev1.AddToScheme(scheme))
			require.NoError(t, appsv1.AddToScheme(scheme))
			require.NoError(t, autoscalingv2.AddToScheme(scheme))
			require.NoError(t, v1beta1.AddToScheme(scheme))
			kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
			clientset := kubernetesfake.NewClientset(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace},
			})
			owner := &v1beta1.InferenceService{ObjectMeta: metav1.ObjectMeta{Name: "model", Namespace: "default", UID: "model-uid"}}
			key := client.ObjectKey{Name: "predictor", Namespace: "default"}
			reconcileWithClass := func(class constants.AutoscalerClassType) {
				componentMeta := metav1.ObjectMeta{
					Name: key.Name, Namespace: key.Namespace,
					Labels: map[string]string{constants.InferenceServiceLabel: "model"},
					Annotations: map[string]string{
						constants.AutoscalerClass: string(class),
						constants.DeploymentMode:  string(constants.Standard),
					},
				}
				podSpec := &corev1.PodSpec{Containers: []corev1.Container{{Name: constants.InferenceServiceContainerName, Image: "model:latest"}}}
				reconciler, err := NewRawKubeReconciler(t.Context(), kubeClient, clientset, scheme,
					componentMeta, metav1.ObjectMeta{}, componentExt, podSpec, nil, nil, nil, nil, nil, nil)
				require.NoError(t, err)
				_, err = reconciler.Reconcile(t.Context(), owner)
				require.NoError(t, err)
			}

			reconcileWithClass(constants.AutoscalerClassHPA)
			require.NoError(t, kubeClient.Get(t.Context(), key, &autoscalingv2.HorizontalPodAutoscaler{}))

			reconcileWithClass(constants.AutoscalerClassKeda)
			err := kubeClient.Get(t.Context(), key, &autoscalingv2.HorizontalPodAutoscaler{})
			assert.True(t, apierr.IsNotFound(err), "the HPA must be deleted, got: %v", err)
			deployment := &appsv1.Deployment{}
			require.NoError(t, kubeClient.Get(t.Context(), key, deployment))
			assert.Equal(t, string(constants.AutoscalerClassNone), deployment.Annotations[constants.AutoscalerClass])
		})
	}
}

type cleanupWorkload struct {
	err    error
	called bool
}

func (r *cleanupWorkload) Reconcile(context.Context) ([]*appsv1.Deployment, error) {
	return nil, nil
}

func (r *cleanupWorkload) GetWorkloads() []metav1.Object {
	return nil
}

func (r *cleanupWorkload) SetControllerReferences(metav1.Object, *runtime.Scheme) error {
	return nil
}

func (r *cleanupWorkload) CleanupOrphans(context.Context, isvcutils.OrphanScope) error {
	r.called = true
	return r.err
}

type cleanupService struct {
	err    error
	called bool
}

func (r *cleanupService) Reconcile(context.Context) ([]*corev1.Service, error) {
	return nil, nil
}

func (r *cleanupService) GetServiceList() []*corev1.Service {
	return nil
}

func (r *cleanupService) SetControllerReferences(metav1.Object, *runtime.Scheme) error {
	return nil
}

func (r *cleanupService) CleanupOrphans(context.Context, isvcutils.OrphanScope) error {
	r.called = true
	return r.err
}

type cleanupAutoscaler struct {
	err    error
	called bool
}

func (r *cleanupAutoscaler) Reconcile(context.Context) error {
	return nil
}

func (r *cleanupAutoscaler) SetControllerReferences(metav1.Object, *runtime.Scheme) error {
	return nil
}

func (r *cleanupAutoscaler) CleanupOrphans(context.Context, isvcutils.OrphanScope) error {
	r.called = true
	return r.err
}

func TestCleanupOrphansAggregatesSubReconcilerErrors(t *testing.T) {
	workloadErr := errors.New("workload cleanup failed")
	serviceErr := errors.New("service cleanup failed")
	scalerErr := errors.New("scaler cleanup failed")
	workload := &cleanupWorkload{err: workloadErr}
	service := &cleanupService{err: serviceErr}
	scaler := &cleanupAutoscaler{err: scalerErr}
	reconciler := &RawKubeReconciler{
		Workload: workload,
		Service:  service,
		Scaler:   &autoscaler.AutoscalerReconciler{Autoscaler: scaler},
	}

	err := reconciler.CleanupOrphans(t.Context(), isvcutils.OrphanScope{Namespace: "default"})

	require.Error(t, err)
	assert.ErrorIs(t, err, workloadErr)
	assert.ErrorIs(t, err, serviceErr)
	assert.ErrorIs(t, err, scalerErr)
	assert.True(t, workload.called)
	assert.True(t, service.called)
	assert.True(t, scaler.called)
}
