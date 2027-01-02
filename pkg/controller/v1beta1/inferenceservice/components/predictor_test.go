/*
Copyright 2024 The KServe Authors.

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
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

func TestComputeMpNodeAndGPUs(t *testing.T) {
	tests := []struct {
		name                 string
		pipelineParallelSize int
		tensorParallelSize   int
		expectedNodeCount    int
		expectedWorkerGPU    int
		expectedHeadGPU      int
	}{
		{
			name:                 "PP=2, TP=2: 2 nodes, 2 GPUs per node",
			pipelineParallelSize: 2,
			tensorParallelSize:   2,
			expectedNodeCount:    2,
			expectedWorkerGPU:    2,
			expectedHeadGPU:      2,
		},
		{
			name:                 "PP=4, TP=8: 4 nodes, 8 GPUs per node",
			pipelineParallelSize: 4,
			tensorParallelSize:   8,
			expectedNodeCount:    4,
			expectedWorkerGPU:    8,
			expectedHeadGPU:      8,
		},
		{
			name:                 "PP=1, TP=4: 1 node, 4 GPUs",
			pipelineParallelSize: 1,
			tensorParallelSize:   4,
			expectedNodeCount:    1,
			expectedWorkerGPU:    4,
			expectedHeadGPU:      4,
		},
		{
			name:                 "PP=2, TP=1: 2 nodes, 1 GPU per node",
			pipelineParallelSize: 2,
			tensorParallelSize:   1,
			expectedNodeCount:    2,
			expectedWorkerGPU:    1,
			expectedHeadGPU:      1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodeCount, workerGPU, headGPU := computeMpNodeAndGPUs(tt.pipelineParallelSize, tt.tensorParallelSize)
			assert.Equal(t, tt.expectedNodeCount, nodeCount)
			assert.Equal(t, tt.expectedWorkerGPU, workerGPU)
			assert.Equal(t, tt.expectedHeadGPU, headGPU)
		})
	}
}

func TestAddStorageInitializerAnnotationsOciNative(t *testing.T) {
	// oci+native:// must pass ValidateStorageURI (it's in SupportedStorageURIPrefixList)
	// and set StorageInitializerSourceUriInternalAnnotationKey so InjectModelcar can fire.
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("failed to add v1alpha1 to scheme: %v", err)
	}
	fakeClient := fake.NewClientBuilder().WithScheme(s).Build()
	p := &Predictor{client: fakeClient}

	ociNativeURI := constants.OciNativeURIPrefix + "ghcr.io/kserve/oci-native-test-fixture:v1"
	model := &v1beta1.ModelSpec{
		PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
			StorageURI: &ociNativeURI,
		},
	}
	annotations := map[string]string{}

	err := p.addStorageInitializerAnnotations(context.Background(), model, annotations, nil)
	assert.NoError(t, err, "oci+native:// must pass ValidateStorageURI without error")
	annotationVal, hasAnnotation := annotations[constants.StorageInitializerSourceUriInternalAnnotationKey]
	assert.True(t, hasAnnotation, "oci+native:// must set StorageInitializerSourceUriInternalAnnotationKey so InjectModelcar can inject the ImageVolume")
	assert.Equal(t, ociNativeURI, annotationVal)
}

func TestAddLoggerAnnotationsLogAllResponses(t *testing.T) {
	cases := map[string]struct {
		logAllResponses *bool
		expected        string
		expectSet       bool
	}{
		"unset leaves the annotation off": {logAllResponses: nil, expectSet: false},
		"true propagates":                 {logAllResponses: ptr.To(true), expected: "true", expectSet: true},
		"false propagates":                {logAllResponses: ptr.To(false), expected: "false", expectSet: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			annotations := map[string]string{}
			addLoggerAnnotations(&v1beta1.LoggerSpec{LogAllResponses: tc.logAllResponses}, annotations)

			val, ok := annotations[constants.LoggerLogAllResponsesInternalAnnotationKey]
			assert.Equal(t, tc.expectSet, ok)
			if tc.expectSet {
				assert.Equal(t, tc.expected, val)
			}
		})
	}
}

func ptrInt32(v int32) *int32 { return &v }

func TestAdjustStableMinReplicasForCanaries(t *testing.T) {
	tests := []struct {
		name             string
		stableMinReplica *int32
		servingReplicas  int32
		expectedStable   *int32
	}{
		{"no canary replica available - unchanged", ptrInt32(10), 0, ptrInt32(10)},
		{"available canary replicas are taken off", ptrInt32(10), 2, ptrInt32(8)},
		{"reduction floored at 1", ptrInt32(2), 2, ptrInt32(1)},
		{"minReplicas not set - left alone", nil, 2, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			componentExt := v1beta1.ComponentExtensionSpec{MinReplicas: tt.stableMinReplica}
			adjustStableMinReplicasForCanaries(&componentExt, tt.servingReplicas)
			assert.Equal(t, tt.expectedStable, componentExt.MinReplicas)
		})
	}
}

func TestServingCanaryReplicasAndTraffic(t *testing.T) {
	tests := []struct {
		name            string
		available       int32
		wanted          int32
		trafficPercent  int32
		expectedServing int32
		expectedTraffic int32
	}{
		{"none available", 0, 3, 75, 0, 0},
		{"one of three available", 1, 3, 75, 1, 25},
		{"two of three available", 2, 3, 75, 2, 50},
		{"all available", 3, 3, 75, 3, 75},
		{"share lowered while the surplus replicas still run", 3, 1, 25, 1, 25},
		{"small share keeps one percent", 1, 4, 2, 1, 1},
		{"zero share", 1, 1, 0, 1, 0},
		{"product beyond int32", 30_000_000, 30_000_000, 100, 30_000_000, 100},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deploy := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "canary", Namespace: "default"},
				Status:     appsv1.DeploymentStatus{AvailableReplicas: tt.available},
			}
			serving, err := servingCanaryReplicas(t.Context(), fake.NewClientBuilder().WithObjects(deploy).Build(), client.ObjectKeyFromObject(deploy), tt.wanted)
			require.NoError(t, err)
			assert.Equal(t, tt.expectedServing, serving)
			assert.Equal(t, tt.expectedTraffic, effectiveTrafficPercent(tt.trafficPercent, serving, tt.wanted))
		})
	}
}

// A canary whose Deployment cannot be read must not pass for one without capacity.
func TestReconcileCanaryDeploymentsReturnsReadError(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, v1beta1.AddToScheme(scheme))
	require.NoError(t, v1alpha1.AddToScheme(scheme))

	container := corev1.Container{Name: constants.InferenceServiceContainerName, Image: "model:1"}
	isvc := &v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name: "llm", Namespace: "default", UID: "1",
			Annotations: map[string]string{constants.AutoscalerClass: string(constants.AutoscalerClassNone)},
		},
		Spec: v1beta1.InferenceServiceSpec{
			Predictor: v1beta1.PredictorSpec{
				ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{MinReplicas: ptrInt32(4)},
				PodSpec:                v1beta1.PodSpec{Containers: []corev1.Container{container}},
			},
			Canary: []v1beta1.CanarySpec{{TrafficPercent: 25, Predictor: v1beta1.PredictorSpec{
				Name: "v2",
				// The canary may scale to zero, and a replica that runs still serves its share.
				ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{MinReplicas: ptrInt32(0)},
			}}},
		},
	}

	for name, readErr := range map[string]error{"readable": nil, "unreadable": errors.New("the API server does not answer")} {
		t.Run(name, func(t *testing.T) {
			created := false
			available := int32(1)
			c := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if _, ok := obj.(*appsv1.Deployment); ok {
						created = true
					}
					return c.Create(ctx, obj, opts...)
				},
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*appsv1.Deployment); ok && created && readErr != nil {
						return readErr
					}
					err := c.Get(ctx, key, obj, opts...)
					if deploy, ok := obj.(*appsv1.Deployment); ok && err == nil {
						deploy.Status.AvailableReplicas = available
					}
					return err
				},
			}).Build()
			clientset := k8sfake.NewSimpleClientset(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace},
			})
			p := NewPredictor(c, clientset, scheme, &v1beta1.InferenceServicesConfig{}, constants.Standard).(*Predictor)

			current := isvc.DeepCopy()
			_, serving, err := p.reconcileCanaryDeployments(t.Context(), current)
			require.True(t, created)
			if readErr != nil {
				require.ErrorIs(t, err, readErr)
				require.ErrorContains(t, err, "fails to read the deployment of canary v2")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, available, serving)
			assert.Equal(t, []v1beta1.CanaryStatus{{Name: "v2", Ready: true, TrafficPercent: 25}}, current.Status.CanaryStatuses)
		})
	}
}

func TestServingCanaryReplicasReadErrors(t *testing.T) {
	key := client.ObjectKey{Name: "canary", Namespace: "default"}

	serving, err := servingCanaryReplicas(t.Context(), fake.NewClientBuilder().Build(), key, 3)
	require.NoError(t, err)
	assert.Zero(t, serving)

	unreachable := errors.New("the API server does not answer")
	failing := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return unreachable
		},
	}).Build()
	_, err = servingCanaryReplicas(t.Context(), failing, key, 3)
	require.ErrorIs(t, err, unreachable)
}
