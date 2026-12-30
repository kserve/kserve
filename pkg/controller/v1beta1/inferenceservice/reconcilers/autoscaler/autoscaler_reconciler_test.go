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

package autoscaler

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	isvcutils "github.com/kserve/kserve/pkg/controller/v1beta1/inferenceservice/utils"
)

func TestAutoscalerWithMissingCPUAverageValue(t *testing.T) {
	for _, autoscalerClass := range []string{"", "hpa", "none", "external"} {
		for _, existingOwner := range []string{"absent", "kserve", "external"} {
			t.Run(autoscalerClass+"/"+existingOwner, func(t *testing.T) {
				scheme := runtime.NewScheme()
				require.NoError(t, autoscalingv2.AddToScheme(scheme))
				componentMeta := metav1.ObjectMeta{Name: "predictor", Namespace: "default"}
				if autoscalerClass != "" {
					componentMeta.Annotations = map[string]string{constants.AutoscalerClass: autoscalerClass}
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
				kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
				existing := &autoscalingv2.HorizontalPodAutoscaler{
					ObjectMeta: metav1.ObjectMeta{Name: componentMeta.Name, Namespace: componentMeta.Namespace},
					Spec:       autoscalingv2.HorizontalPodAutoscalerSpec{MaxReplicas: 3},
				}
				if existingOwner != "absent" {
					owner := metav1.OwnerReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "owner", UID: "owner-uid", Controller: ptr.To(true)}
					if existingOwner == "kserve" {
						owner.APIVersion = "serving.kserve.io/v1beta1"
						owner.Kind = "InferenceService"
					}
					existing.OwnerReferences = []metav1.OwnerReference{owner}
					require.NoError(t, kubeClient.Create(t.Context(), existing))
				}

				reconciler, err := NewAutoscalerReconciler(kubeClient, scheme, componentMeta, componentExt, nil)
				if autoscalerClass == "" || autoscalerClass == "hpa" {
					require.ErrorContains(t, err, "averageValue must be set for cpu metric with AverageValue target")
					require.Nil(t, reconciler)
					return
				}
				require.NoError(t, err)
				for range 2 {
					require.NoError(t, reconciler.Reconcile(t.Context()))
					actual := &autoscalingv2.HorizontalPodAutoscaler{}
					err := kubeClient.Get(t.Context(), client.ObjectKeyFromObject(existing), actual)
					if existingOwner == "external" {
						require.NoError(t, err)
						require.Equal(t, existing, actual)
					} else {
						require.True(t, apierrors.IsNotFound(err), "expected no HPA, got %v", err)
					}
				}
			})
		}
	}
}

func TestGetAutoscalerClass(t *testing.T) {
	serviceName := "my-model"
	namespace := "test"
	testCases := []struct {
		name                   string
		isvcMetaData           *metav1.ObjectMeta
		expectedAutoScalerType constants.AutoscalerClassType
	}{
		{
			name: "Return default AutoScaler,if the autoscalerClass annotation is not set",
			isvcMetaData: &metav1.ObjectMeta{
				Name:        serviceName,
				Namespace:   namespace,
				Annotations: map[string]string{},
			},

			expectedAutoScalerType: constants.AutoscalerClassHPA,
		},
		{
			name: "Return default AutoScaler,if the autoscalerClass annotation set hpa",
			isvcMetaData: &metav1.ObjectMeta{
				Name:        serviceName,
				Namespace:   namespace,
				Annotations: map[string]string{"serving.kserve.io/autoscalerClass": "hpa"},
			},

			expectedAutoScalerType: constants.AutoscalerClassHPA,
		},
		{
			name: "Return external AutoScaler,if the autoscalerClass annotation set external",
			isvcMetaData: &metav1.ObjectMeta{
				Name:        serviceName,
				Namespace:   namespace,
				Annotations: map[string]string{"serving.kserve.io/autoscalerClass": "external"},
			},
			expectedAutoScalerType: constants.AutoscalerClassExternal,
		},
		{
			name: "Return none AutoScaler,if the autoscalerClass annotation set none",
			isvcMetaData: &metav1.ObjectMeta{
				Name:        serviceName,
				Namespace:   namespace,
				Annotations: map[string]string{"serving.kserve.io/autoscalerClass": "none"},
			},
			expectedAutoScalerType: constants.AutoscalerClassNone,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			result := getAutoscalerClass(*tt.isvcMetaData)
			if diff := cmp.Diff(tt.expectedAutoScalerType, result); diff != "" {
				t.Errorf("Test %q unexpected result (-want +got): %v", t.Name(), diff)
			}
		})
	}
}

func TestCreateAutoscaler(t *testing.T) {
	serviceName := "my-model"
	namespace := "test"
	baseMeta := metav1.ObjectMeta{
		Name:      serviceName,
		Namespace: namespace,
	}
	tests := []struct {
		name        string
		annotations map[string]string
		wantType    string
		wantErr     bool
	}{
		{
			name:        "Return HPAReconciler for default (no annotation)",
			annotations: map[string]string{},
			wantType:    "*hpa.HPAReconciler",
			wantErr:     false,
		},
		{
			name:        "Return HPAReconciler for hpa annotation",
			annotations: map[string]string{"serving.kserve.io/autoscalerClass": "hpa"},
			wantType:    "*hpa.HPAReconciler",
			wantErr:     false,
		},
		{
			name:        "Return HPAReconciler for external annotation",
			annotations: map[string]string{"serving.kserve.io/autoscalerClass": "external"},
			wantType:    "*hpa.HPAReconciler",
			wantErr:     false,
		},
		{
			name:        "Return HPAReconciler for none annotation",
			annotations: map[string]string{"serving.kserve.io/autoscalerClass": "none"},
			wantType:    "*hpa.HPAReconciler",
			wantErr:     false,
		},
		{
			name:        "Return error for unknown annotation",
			annotations: map[string]string{"serving.kserve.io/autoscalerClass": "unknown"},
			wantType:    "",
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta := baseMeta
			meta.Annotations = tt.annotations

			// Use nils for client, scheme as we only test type selection logic
			as, err := createAutoscaler(nil, nil, meta, &v1beta1.ComponentExtensionSpec{}, nil)
			if (err != nil) != tt.wantErr {
				t.Errorf("createAutoscaler() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr {
				if as != nil {
					t.Errorf("Expected nil Autoscaler on error, got %T", as)
				}
				return
			}
			if as == nil {
				t.Errorf("Expected Autoscaler, got nil")
				return
			}
			gotType := fmt.Sprintf("%T", as)
			if gotType != tt.wantType {
				t.Errorf("Expected Autoscaler type %s, got %s", tt.wantType, gotType)
			}
		})
	}
}

func TestNewAutoscalerReconciler(t *testing.T) {
	serviceName := "my-model"
	namespace := "test"
	baseMeta := metav1.ObjectMeta{
		Name:      serviceName,
		Namespace: namespace,
	}
	tests := []struct {
		name        string
		annotations map[string]string
		wantType    string
		wantErr     bool
	}{
		{
			name:        "Return AutoscalerReconciler with HPAReconciler for default (no annotation)",
			annotations: map[string]string{},
			wantType:    "*hpa.HPAReconciler",
			wantErr:     false,
		},
		{
			name:        "Return AutoscalerReconciler with HPAReconciler for hpa annotation",
			annotations: map[string]string{"serving.kserve.io/autoscalerClass": "hpa"},
			wantType:    "*hpa.HPAReconciler",
			wantErr:     false,
		},
		{
			name:        "Return AutoscalerReconciler with HPAReconciler for external annotation",
			annotations: map[string]string{"serving.kserve.io/autoscalerClass": "external"},
			wantType:    "*hpa.HPAReconciler",
			wantErr:     false,
		},
		{
			name:        "Return AutoscalerReconciler with HPAReconciler for none annotation",
			annotations: map[string]string{"serving.kserve.io/autoscalerClass": "none"},
			wantType:    "*hpa.HPAReconciler",
			wantErr:     false,
		},
		{
			name:        "Return error for unknown annotation",
			annotations: map[string]string{"serving.kserve.io/autoscalerClass": "unknown"},
			wantType:    "",
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta := baseMeta
			meta.Annotations = tt.annotations

			ar, err := NewAutoscalerReconciler(nil, nil, meta, &v1beta1.ComponentExtensionSpec{}, nil)
			if (err != nil) != tt.wantErr {
				t.Errorf("NewAutoscalerReconciler() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr {
				if ar != nil {
					t.Errorf("Expected nil AutoscalerReconciler on error, got %T", ar)
				}
				return
			}
			if ar == nil {
				t.Errorf("Expected AutoscalerReconciler, got nil")
				return
			}
			if ar.Autoscaler == nil {
				t.Errorf("Expected Autoscaler in AutoscalerReconciler, got nil")
				return
			}
			gotType := fmt.Sprintf("%T", ar.Autoscaler)
			if gotType != tt.wantType {
				t.Errorf("Expected Autoscaler type %s, got %s", tt.wantType, gotType)
			}
		})
	}
}

type fakeAutoscaler struct {
	reconcileCalled bool
	reconcileErr    error
}

var _ Autoscaler = &fakeAutoscaler{}

// Implement Autoscaler interface
func (f *fakeAutoscaler) Reconcile(ctx context.Context) error {
	f.reconcileCalled = true
	return f.reconcileErr
}

func (f *fakeAutoscaler) SetControllerReferences(owner metav1.Object, scheme *runtime.Scheme) error {
	return nil
}

func (f *fakeAutoscaler) CleanupOrphans(_ context.Context, _ isvcutils.OrphanScope) error {
	return nil
}

func TestAutoscalerReconciler_Reconcile(t *testing.T) {
	tests := []struct {
		name         string
		reconcileErr error
		wantErr      bool
	}{
		{
			name:         "Reconcile succeeds",
			reconcileErr: nil,
			wantErr:      false,
		},
		{
			name:         "Reconcile returns error",
			reconcileErr: errors.New("some error"),
			wantErr:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeAutoscaler{reconcileErr: tt.reconcileErr}
			ar := &AutoscalerReconciler{
				Autoscaler: fake,
			}
			err := ar.Reconcile(t.Context())
			if (err != nil) != tt.wantErr {
				t.Errorf("Reconcile() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !fake.reconcileCalled {
				t.Errorf("Expected Reconcile to be called on Autoscaler")
			}
		})
	}
}

func TestExternalAutoscalerWithNilComponentExt(t *testing.T) {
	serviceName := "my-model"
	namespace := "test"
	meta := metav1.ObjectMeta{
		Name:        serviceName,
		Namespace:   namespace,
		Annotations: map[string]string{"serving.kserve.io/autoscalerClass": "external"},
	}

	// Test with nil componentExt - this should not panic
	as, err := createAutoscaler(nil, nil, meta, nil, nil)
	if err != nil {
		t.Errorf("createAutoscaler() with nil componentExt should not error for external class, got: %v", err)
	}

	if as == nil {
		t.Errorf("Expected HPAReconciler, got nil")
		return
	}

	gotType := fmt.Sprintf("%T", as)
	expectedType := "*hpa.HPAReconciler"
	if gotType != expectedType {
		t.Errorf("Expected autoscaler type %s, got %s", expectedType, gotType)
	}
}

func TestNoneAutoscalerWithNilComponentExt(t *testing.T) {
	serviceName := "my-model"
	namespace := "test"
	meta := metav1.ObjectMeta{
		Name:        serviceName,
		Namespace:   namespace,
		Annotations: map[string]string{"serving.kserve.io/autoscalerClass": "none"},
	}

	// Test with nil componentExt - this should not panic
	as, err := createAutoscaler(nil, nil, meta, nil, nil)
	if err != nil {
		t.Errorf("createAutoscaler() with nil componentExt should not error for none class, got: %v", err)
	}

	if as == nil {
		t.Errorf("Expected HPAReconciler, got nil")
		return
	}

	gotType := fmt.Sprintf("%T", as)
	expectedType := "*hpa.HPAReconciler"
	if gotType != expectedType {
		t.Errorf("Expected autoscaler type %s, got %s", expectedType, gotType)
	}
}
