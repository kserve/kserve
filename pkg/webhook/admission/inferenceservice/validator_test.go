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

package inferenceservice

import (
	"fmt"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

func TestInvalidNameInSKLearnPredictor(t *testing.T) {
	isvc := v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-isvc",
		},
		Spec: v1beta1.InferenceServiceSpec{
			Predictor: v1beta1.PredictorSpec{
				SKLearn: &v1beta1.SKLearnSpec{
					PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
						Container: corev1.Container{
							Name:  "invalid-name",
							Image: "dummy-image",
						},
						StorageURI: proto.String("gs://kfserving-examples/models/sklearn/1.0/model"),
					},
				},
			},
		},
	}
	err := validatePredictor(&isvc)
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("Expected error for name field in SKLearn predictor, got: %v", err)
	}
}

func makeTestInferenceService() v1beta1.InferenceService {
	inferenceservice := v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo",
			Namespace: "default",
		},
		Spec: v1beta1.InferenceServiceSpec{
			Predictor: v1beta1.PredictorSpec{
				Tensorflow: &v1beta1.TFServingSpec{
					PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
						StorageURI:     proto.String("gs://testbucket/testmodel"),
						RuntimeVersion: proto.String("0.14.0"),
					},
				},
			},
		},
	}
	return inferenceservice
}

func TestAutoscalerClassHPA(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	scenarios := map[string]struct {
		isvc       *v1beta1.InferenceService
		errMatcher gomega.OmegaMatcher
	}{
		"Valid HPA CPU metrics with ScaleMetric": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricCPU),
							ScaleTarget: ptr.To(int32(80)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Valid HPA CPU metrics with Autoscaling spec": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							AutoScaling: &v1beta1.AutoScalingSpec{
								Metrics: []v1beta1.MetricsSpec{
									{
										Type: v1beta1.ResourceMetricSourceType,
										Resource: &v1beta1.ResourceMetricSource{
											Name: v1beta1.ResourceMetricCPU,
											Target: v1beta1.MetricTarget{
												AverageUtilization: ptr.To(int32(80)),
											},
										},
									},
								},
							},
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Valid HPA Memory metrics with Autoscaling spec": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							AutoScaling: &v1beta1.AutoScalingSpec{
								Metrics: []v1beta1.MetricsSpec{
									{
										Type: v1beta1.ResourceMetricSourceType,
										Resource: &v1beta1.ResourceMetricSource{
											Name: v1beta1.ResourceMetricMemory,
											Target: v1beta1.MetricTarget{
												AverageValue: v1beta1.NewMetricQuantity("1Gi"),
											},
										},
									},
								},
							},
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Invalid HPA CPU metrics without resource type": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							AutoScaling: &v1beta1.AutoScalingSpec{
								Metrics: []v1beta1.MetricsSpec{
									{
										Type: v1beta1.ResourceMetricSourceType,
									},
								},
							},
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError("metricSpec.Resource is not set for resource metric source type"),
		},
		"Invalid HPA CPU metrics with wrong metric source": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							AutoScaling: &v1beta1.AutoScalingSpec{
								Metrics: []v1beta1.MetricsSpec{
									{
										Type: v1beta1.ExternalMetricSourceType,
									},
								},
							},
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError("invalid HPA metric source type with value [External],valid metric source types are Resource"),
		},
		"Valid HPA CPU metrics with target utilization": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric:     ptr.To(v1beta1.MetricCPU),
							ScaleMetricType: ptr.To(v1beta1.UtilizationMetricType),
							ScaleTarget:     ptr.To(int32(80)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"HPA CPU metrics with invalid target utilization": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric:     ptr.To(v1beta1.MetricCPU),
							ScaleMetricType: ptr.To(v1beta1.UtilizationMetricType),
							ScaleTarget:     ptr.To(int32(120)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError("the target utilization percentage should be a [1-100] integer"),
		},
		"Valid HPA Memory metrics with ScaleMetric": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricMemory),
							ScaleTarget: ptr.To(int32(10)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"HPA CPU metrics with target=0 (invalid)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricCPU),
							ScaleTarget: ptr.To(int32(0)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError("the target utilization percentage should be a [1-100] integer"),
		},
		"HPA CPU metrics with target=1 (valid)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricCPU),
							ScaleTarget: ptr.To(int32(1)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"HPA CPU metrics with target=100 (valid)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricCPU),
							ScaleTarget: ptr.To(int32(100)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"HPA CPU metrics with target=101 (invalid)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricCPU),
							ScaleTarget: ptr.To(int32(101)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError("the target utilization percentage should be a [1-100] integer"),
		},
		"HPA Memory metrics with target=0 (invalid)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricMemory),
							ScaleTarget: ptr.To(int32(0)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError("the target utilization percentage should be a [1-100] integer"),
		},
		"HPA Memory metrics with target=1 (valid)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricMemory),
							ScaleTarget: ptr.To(int32(1)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"HPA Memory metrics with target=100 (valid)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricMemory),
							ScaleTarget: ptr.To(int32(100)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"HPA Memory metrics with target=101 (invalid)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "hpa",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricMemory),
							ScaleTarget: ptr.To(int32(101)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError("the target utilization percentage should be a [1-100] integer"),
		},
		"Invalid autoscaler class": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "test",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							ScaleMetric: ptr.To(v1beta1.MetricMemory),
							ScaleTarget: ptr.To(int32(10)),
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError("[test] is not a supported autoscaler class type"),
		},
	}
	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			validator := InferenceServiceValidator{}
			_, err := validator.ValidateCreate(t.Context(), scenario.isvc)
			g.Expect(err).Should(scenario.errMatcher)
		})
	}
}

func TestHPACPUAverageValueAdmission(t *testing.T) {
	base := &v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cpu-target",
			Namespace: "default",
			Annotations: map[string]string{
				"serving.kserve.io/deploymentMode":  "Standard",
				"serving.kserve.io/autoscalerClass": "hpa",
			},
		},
		Spec: v1beta1.InferenceServiceSpec{
			Predictor: v1beta1.PredictorSpec{
				ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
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
				Tensorflow: &v1beta1.TFServingSpec{
					PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
						StorageURI:     proto.String("gs://testbucket/testmodel"),
						RuntimeVersion: proto.String("0.14.0"),
					},
				},
			},
		},
	}
	tests := []struct {
		name    string
		target  v1beta1.MetricTarget
		wantErr string
	}{
		{
			name:    "missing average value",
			target:  v1beta1.MetricTarget{Type: v1beta1.AverageValueMetricType},
			wantErr: "the AverageValue type should be set",
		},
		{
			name:    "utilization cannot replace missing average value",
			target:  v1beta1.MetricTarget{Type: v1beta1.AverageValueMetricType, AverageUtilization: ptr.To(int32(80))},
			wantErr: "the AverageValue type should be set",
		},
		{
			name:   "valid average value",
			target: v1beta1.MetricTarget{Type: v1beta1.AverageValueMetricType, AverageValue: v1beta1.NewMetricQuantity("500m")},
		},
		{
			name:   "default utilization",
			target: v1beta1.MetricTarget{},
		},
		{
			name:   "explicit utilization",
			target: v1beta1.MetricTarget{Type: v1beta1.UtilizationMetricType, AverageUtilization: ptr.To(int32(60))},
		},
		{
			name:   "utilization without type",
			target: v1beta1.MetricTarget{AverageUtilization: ptr.To(int32(60))},
		},
		{
			name:   "utilization without percentage uses default",
			target: v1beta1.MetricTarget{Type: v1beta1.UtilizationMetricType},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, operation := range []string{"create", "update"} {
				t.Run(operation, func(t *testing.T) {
					g := gomega.NewGomegaWithT(t)
					isvc := base.DeepCopy()
					isvc.Spec.Predictor.AutoScaling.Metrics[0].Resource.Target = tc.target
					validator := InferenceServiceValidator{}
					var err error
					if operation == "create" {
						_, err = validator.ValidateCreate(t.Context(), isvc)
					} else {
						_, err = validator.ValidateUpdate(t.Context(), base.DeepCopy(), isvc)
					}
					if tc.wantErr != "" {
						g.Expect(err).To(gomega.MatchError(tc.wantErr))
					} else {
						g.Expect(err).NotTo(gomega.HaveOccurred())
					}
				})
			}
		})
	}
}

func TestAutoscalerClassKEDA(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	scenarios := map[string]struct {
		isvc       *v1beta1.InferenceService
		errMatcher gomega.OmegaMatcher
	}{
		"Valid KEDA CPU metrics with Autoscaling spec": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "keda",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							AutoScaling: &v1beta1.AutoScalingSpec{
								Metrics: []v1beta1.MetricsSpec{
									{
										Type: v1beta1.ResourceMetricSourceType,
										Resource: &v1beta1.ResourceMetricSource{
											Name: v1beta1.ResourceMetricCPU,
											Target: v1beta1.MetricTarget{
												Type:               v1beta1.UtilizationMetricType,
												AverageUtilization: ptr.To(int32(80)),
											},
										},
									},
								},
							},
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Valid KEDA Memory metrics with Autoscaling spec": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "keda",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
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
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Invalid KEDA CPU metrics without resource type": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "keda",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							AutoScaling: &v1beta1.AutoScalingSpec{
								Metrics: []v1beta1.MetricsSpec{
									{
										Type: v1beta1.ResourceMetricSourceType,
									},
								},
							},
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError("metricSpec.Resource is not set for resource metric source type"),
		},
		"Valid KEDA CPU metrics with external metric source": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "keda",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							AutoScaling: &v1beta1.AutoScalingSpec{
								Metrics: []v1beta1.MetricsSpec{
									{
										Type: v1beta1.ExternalMetricSourceType,
										External: &v1beta1.ExternalMetricSource{
											Metric: v1beta1.ExternalMetrics{
												Backend: v1beta1.PrometheusBackend,
												Query:   "avg(vllm_requests_running)",
											},
											Target: v1beta1.MetricTarget{
												Type:  v1beta1.ValueMetricType,
												Value: v1beta1.NewMetricQuantity("10"),
											},
										},
									},
								},
							},
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Valid KEDA CPU metrics with pod metric source": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "keda",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							AutoScaling: &v1beta1.AutoScalingSpec{
								Metrics: []v1beta1.MetricsSpec{
									{
										Type: v1beta1.PodMetricSourceType,
										PodMetric: &v1beta1.PodMetricSource{
											Metric: v1beta1.PodMetrics{
												Backend: v1beta1.OpenTelemetryBackend,
												Query:   "avg(vllm_requests_running)",
											},
											Target: v1beta1.MetricTarget{
												Type:  v1beta1.ValueMetricType,
												Value: v1beta1.NewMetricQuantity("10"),
											},
										},
									},
								},
							},
						},
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Reject KEDA without any autoScaling spec": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "RawDeployment",
						"serving.kserve.io/autoscalerClass": "keda",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError(gomega.ContainSubstring("requires at least one component")),
		},
		"Reject KEDA with transformer but no autoScaling on any component": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "RawDeployment",
						"serving.kserve.io/autoscalerClass": "keda",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
					Transformer: &v1beta1.TransformerSpec{
						PodSpec: v1beta1.PodSpec{
							Containers: []corev1.Container{
								{Image: "some-transformer:latest"},
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError(gomega.ContainSubstring("requires at least one component")),
		},
		"Valid KEDA with autoScaling on transformer only": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						"serving.kserve.io/deploymentMode":  "Standard",
						"serving.kserve.io/autoscalerClass": "keda",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
					Transformer: &v1beta1.TransformerSpec{
						ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
							AutoScaling: &v1beta1.AutoScalingSpec{
								Metrics: []v1beta1.MetricsSpec{
									{
										Type: v1beta1.ResourceMetricSourceType,
										Resource: &v1beta1.ResourceMetricSource{
											Name: v1beta1.ResourceMetricCPU,
											Target: v1beta1.MetricTarget{
												Type:               v1beta1.UtilizationMetricType,
												AverageUtilization: ptr.To(int32(80)),
											},
										},
									},
								},
							},
						},
						PodSpec: v1beta1.PodSpec{
							Containers: []corev1.Container{
								{Image: "some-transformer:latest"},
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
	}
	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			validator := InferenceServiceValidator{}
			_, err := validator.ValidateCreate(t.Context(), scenario.isvc)
			g.Expect(err).Should(scenario.errMatcher)
		})
	}
}

func TestRejectMultipleModelSpecs(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Predictor.XGBoost = &v1beta1.XGBoostSpec{}
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.ExactlyOneErrorFor(&isvc.Spec.Predictor)))
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestCustomizeDeploymentStrategyUnsupportedForServerless(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Predictor.PodSpec = v1beta1.PodSpec{ServiceAccountName: "test"}
	isvc.Spec.Predictor.DeploymentStrategy = &appsv1.DeploymentStrategy{
		Type: appsv1.RecreateDeploymentStrategyType,
	}
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError("customizing deploymentStrategy is only supported for raw deployment mode"))
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestModelSpecAndCustomOverridesIsValid(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Predictor.PodSpec = v1beta1.PodSpec{ServiceAccountName: "test"}
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.Succeed())
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestRejectModelSpecMissing(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Predictor.Tensorflow = nil
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.ExactlyOneErrorFor(&isvc.Spec.Predictor)))
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestBadParallelismValues(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Predictor.ContainerConcurrency = proto.Int64(-1)
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.ParallelismLowerBoundExceededError))
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestBadReplicaValues(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Predictor.MinReplicas = ptr.To(int32(-1))
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.MinReplicasLowerBoundExceededError))
	g.Expect(warnings).Should(gomega.BeEmpty())

	isvc.Spec.Predictor.MinReplicas = ptr.To(int32(1))
	isvc.Spec.Predictor.MaxReplicas = -1
	warnings, err = validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.MaxReplicasLowerBoundExceededError))
	g.Expect(warnings).Should(gomega.BeEmpty())

	isvc.Spec.Predictor.MinReplicas = ptr.To(int32(2))
	isvc.Spec.Predictor.MaxReplicas = 1
	warnings, err = validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.MinReplicasShouldBeLessThanMaxError))
	g.Expect(warnings).Should(gomega.BeEmpty())

	// Now test transformer and explainer, so set correct value for predictor
	isvc.Spec.Predictor.MinReplicas = ptr.To(int32(0))
	isvc.Spec.Predictor.MaxReplicas = 0

	isvc.Spec.Transformer = &v1beta1.TransformerSpec{}
	isvc.Spec.Transformer.PodSpec = v1beta1.PodSpec{
		Containers: []corev1.Container{
			{
				Image: "some-image",
			},
		},
	}
	isvc.Spec.Transformer.MinReplicas = ptr.To(int32(-1))
	warnings, err = validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.MinReplicasLowerBoundExceededError))
	g.Expect(warnings).Should(gomega.BeEmpty())

	isvc.Spec.Transformer.MinReplicas = ptr.To(int32(1))
	isvc.Spec.Transformer.MaxReplicas = -1
	warnings, err = validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.MaxReplicasLowerBoundExceededError))
	g.Expect(warnings).Should(gomega.BeEmpty())

	isvc.Spec.Transformer.MinReplicas = ptr.To(int32(2))
	isvc.Spec.Transformer.MaxReplicas = 1
	warnings, err = validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.MinReplicasShouldBeLessThanMaxError))
	g.Expect(warnings).Should(gomega.BeEmpty())

	// Now test explainer, so ignore transformer
	isvc.Spec.Transformer = nil

	isvc.Spec.Explainer = &v1beta1.ExplainerSpec{
		ART: &v1beta1.ARTExplainerSpec{
			ExplainerExtensionSpec: v1beta1.ExplainerExtensionSpec{
				StorageURI: "gs://testbucket/testmodel",
			},
		},
	}
	isvc.Spec.Explainer.MinReplicas = ptr.To(int32(-1))
	warnings, err = validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.MinReplicasLowerBoundExceededError))
	g.Expect(warnings).Should(gomega.BeEmpty())

	isvc.Spec.Explainer.MinReplicas = ptr.To(int32(1))
	isvc.Spec.Explainer.MaxReplicas = -1
	warnings, err = validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.MaxReplicasLowerBoundExceededError))
	g.Expect(warnings).Should(gomega.BeEmpty())

	isvc.Spec.Explainer.MinReplicas = ptr.To(int32(2))
	isvc.Spec.Explainer.MaxReplicas = 1
	warnings, err = validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.MinReplicasShouldBeLessThanMaxError))
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestCustomOK(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Predictor.Tensorflow = nil
	isvc.Spec.Predictor.PodSpec = v1beta1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  constants.InferenceServiceContainerName,
				Image: "some-image",
			},
		},
	}
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.Succeed())
	g.Expect(warnings).Should(gomega.BeEmpty())

	isvc.Spec.Predictor.PodSpec = v1beta1.PodSpec{
		Containers: []corev1.Container{
			{
				Image: "some-image",
			},
		},
	}
	validator = InferenceServiceValidator{}
	warnings, err = validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.Succeed())
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestRejectBadTransformer(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Transformer = &v1beta1.TransformerSpec{}
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.ExactlyOneErrorFor(isvc.Spec.Transformer)))
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestRejectBadExplainer(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Explainer = &v1beta1.ExplainerSpec{}
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.ExactlyOneErrorFor(isvc.Spec.Explainer)))
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestGoodExplainer(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Spec.Explainer = &v1beta1.ExplainerSpec{
		ART: &v1beta1.ARTExplainerSpec{
			ExplainerExtensionSpec: v1beta1.ExplainerExtensionSpec{
				StorageURI: "gs://testbucket/testmodel",
			},
		},
	}
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.Succeed())
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestGoodName(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Name = "abc-123"
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.Succeed())
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestRejectBadNameStartWithNumber(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Name = "1abcde"
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).ShouldNot(gomega.Succeed())
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestRejectBadNameIncludeDot(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeTestInferenceService()
	isvc.Name = "abc.de"
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).ShouldNot(gomega.Succeed())
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestValidateTwoPredictorImplementationCollocation(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo",
			Namespace: "default",
		},
		Spec: v1beta1.InferenceServiceSpec{
			Predictor: v1beta1.PredictorSpec{
				Model: &v1beta1.ModelSpec{
					ModelFormat: v1beta1.ModelFormat{
						Name: "huggingface",
					},
					PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
						StorageURI: proto.String("gs://testbucket/testmodel"),
					},
				},
				PodSpec: v1beta1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  constants.InferenceServiceContainerName,
							Image: "test/predictor:latest",
						},
						{
							Name:  constants.TransformerContainerName,
							Image: "test/transformer:latest",
						},
					},
				},
			},
		},
	}
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateCreate(t.Context(), &isvc)
	g.Expect(err).Should(gomega.MatchError(v1beta1.ExactlyOneErrorFor(&isvc.Spec.Predictor)))
	g.Expect(warnings).Should(gomega.BeEmpty())
}

func TestValidateCollocationStorageURI(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	scenarios := map[string]struct {
		isvc       *v1beta1.InferenceService
		errMatcher gomega.OmegaMatcher
	}{
		"Collocation with transformer has storage uri specified": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						PodSpec: v1beta1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "test/predictor:latest",
									Env: []corev1.EnvVar{
										{
											Name:  constants.CustomSpecStorageUriEnvVarKey,
											Value: "gs://test/model",
										},
									},
								},
								{
									Name:  constants.TransformerContainerName,
									Image: "test/transformer:latest",
									Env: []corev1.EnvVar{
										{
											Name:  constants.CustomSpecStorageUriEnvVarKey,
											Value: "gs://test/model",
										},
									},
								},
							},
						},
					},
				},
			},
			errMatcher: gomega.MatchError(StorageUriPresentInTransformerError),
		},
		"Collocation with no storage uri specified": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						PodSpec: v1beta1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "test/predictor:latest",
								},
								{
									Name:  constants.TransformerContainerName,
									Image: "test/transformer:latest",
								},
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Collocation with predictor has storage uri specified": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						PodSpec: v1beta1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "test/predictor:latest",
									Env: []corev1.EnvVar{
										{
											Name:  constants.CustomSpecStorageUriEnvVarKey,
											Value: "gs://test/model",
										},
									},
								},
								{
									Name:  constants.TransformerContainerName,
									Image: "test/transformer:latest",
								},
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Predictor with no collocation": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Tensorflow: &v1beta1.TFServingSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI:     proto.String("gs://testbucket/testmodel"),
								RuntimeVersion: proto.String("0.14.0"),
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Custom predictor with no collocation": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						PodSpec: v1beta1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "test/predictor:latest",
									Env: []corev1.EnvVar{
										{
											Name:  constants.CustomSpecStorageUriEnvVarKey,
											Value: "gs://test/model",
										},
									},
								},
							},
						},
					},
				},
			},
			errMatcher: gomega.BeNil(),
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			err := validateCollocationStorageURI(scenario.isvc.Spec.Predictor)
			g.Expect(err).Should(scenario.errMatcher)
		})
	}
}

func TestValidateMultiNodeVariables(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	s3StorageUri := "s3://test"
	pvcStorageUri := "pvc://test"
	ociStorageUri := "oci://test"
	scenarios := map[string]struct {
		isvc     *v1beta1.InferenceService
		expected gomega.OmegaMatcher
	}{
		"When TENSOR_PARALLEL_SIZE set as an environment variable, it should return an error": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-1-1",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassNone),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
								Container: corev1.Container{
									Env: []corev1.EnvVar{
										{Name: constants.TensorParallelSizeEnvName, Value: "2"},
									},
								},
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{},
					},
				},
			},
			expected: gomega.Equal(fmt.Errorf(v1beta1.DisallowedWorkerSpecTensorParallelSizeEnvError, "foo-1-1")),
		},
		"When PIPELINE_PARALLEL_SIZE set as an environment variable, it should return an error": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-1-2",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassNone),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
								Container: corev1.Container{
									Env: []corev1.EnvVar{
										{Name: constants.PipelineParallelSizeEnvName, Value: "3"},
									},
								},
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{},
					},
				},
			},
			expected: gomega.Equal(fmt.Errorf(v1beta1.DisallowedWorkerSpecPipelineParallelSizeEnvError, "foo-1-2")),
		},
		"When workerSpec.TensorParallelSize set less than 1, it should return error": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-2-1",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassNone),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{
							PodSpec:            v1beta1.PodSpec{},
							TensorParallelSize: intPtr(0),
						},
					},
				},
			},
			expected: gomega.Equal(fmt.Errorf(v1beta1.InvalidWorkerSpecTensorParallelSizeValueError, "foo-2-1", "0")),
		},
		"When WorkerSpec.PipelineParallelSize set less than 1, it should return error": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-2-2",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassNone),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{
							PodSpec:              v1beta1.PodSpec{},
							PipelineParallelSize: intPtr(0),
						},
					},
				},
			},
			expected: gomega.Equal(fmt.Errorf(v1beta1.InvalidWorkerSpecPipelineParallelSizeValueError, "foo-2-2", "0")),
		},
		"When unknownGPUResource set in Predictor.Model, it should return error": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-3-1",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassNone),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
								Container: corev1.Container{
									Resources: corev1.ResourceRequirements{
										Limits: corev1.ResourceList{
											"unknownGPU.com/gpu": resource.MustParse("1"),
										},
										Requests: corev1.ResourceList{
											"unknownGPU.com/gpu": resource.MustParse("1"),
										},
									},
								},
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{},
					},
				},
			},
			expected: gomega.Equal(fmt.Errorf(v1beta1.InvalidUnknownGPUTypeError, "foo-3-1")),
		},
		"When unknownGPUResource set in Predictor.WorkerSpec, it should return error": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-3-2",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassNone),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{
							PodSpec: v1beta1.PodSpec{
								Containers: []corev1.Container{
									{
										Resources: corev1.ResourceRequirements{
											Limits: corev1.ResourceList{
												"unknownGPU.com/gpu": resource.MustParse("1"),
											},
											Requests: corev1.ResourceList{
												"unknownGPU.com/gpu": resource.MustParse("1"),
											},
										},
									},
								},
							},
						},
					},
				},
			},
			expected: gomega.Equal(fmt.Errorf(v1beta1.InvalidUnknownGPUTypeError, "foo-3-2")),
		},
		"When customGPUResourceTypes set to annotations, unknownGPUResource in Predictor.Model do not return an error and function correctly": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-3-3",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass:                     string(constants.AutoscalerClassNone),
						constants.CustomGPUResourceTypesAnnotationKey: "[\"unknownGPU.com/gpu\"]",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
								Container: corev1.Container{
									Resources: corev1.ResourceRequirements{
										Limits: corev1.ResourceList{
											"unknownGPU.com/gpu": resource.MustParse("1"),
										},
										Requests: corev1.ResourceList{
											"unknownGPU.com/gpu": resource.MustParse("1"),
										},
									},
								},
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{},
					},
				},
			},
			expected: gomega.BeNil(),
		},
		"When customGPUResourceTypes set to annotations, unknownGPUResource in Predictor.WorkerSpec do not return an error and function correctly": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-3-4",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass:                     string(constants.AutoscalerClassNone),
						constants.CustomGPUResourceTypesAnnotationKey: "[\"unknownGPU.com/gpu\"]",
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{
							PodSpec: v1beta1.PodSpec{
								Containers: []corev1.Container{
									{
										Resources: corev1.ResourceRequirements{
											Limits: corev1.ResourceList{
												"unknownGPU.com/gpu": resource.MustParse("1"),
											},
											Requests: corev1.ResourceList{
												"unknownGPU.com/gpu": resource.MustParse("1"),
											},
										},
									},
								},
							},
						},
					},
				},
			},
			expected: gomega.BeNil(),
		},
		"When unsupported storageURI set, it should return error": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-4-1",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassNone),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &s3StorageUri,
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{},
					},
				},
			},
			expected: gomega.Equal(fmt.Errorf(v1beta1.InvalidNotSupportedStorageURIProtocolError, "foo-4-1", "s3")),
		},
		"When using OCI storageURI set, validation should succeed": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-4-3",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassNone),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &ociStorageUri,
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{},
					},
				},
			},
			expected: gomega.BeNil(),
		},
		"When none autoscaler is not set, then it should return error": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-4-2",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassHPA),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{},
					},
				},
			},
			expected: gomega.Equal(fmt.Errorf(v1beta1.InvalidAutoScalerError, "foo-4-2", constants.AutoscalerClassHPA)),
		},
		"When multiple containers set in WorkerSpec, it should return error": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-9",
					Namespace: "default",
					Annotations: map[string]string{
						constants.AutoscalerClass: string(constants.AutoscalerClassNone),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{
								Name: "huggingface",
							},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: &pvcStorageUri,
							},
						},
						WorkerSpec: &v1beta1.WorkerSpec{
							PodSpec: v1beta1.PodSpec{
								Containers: []corev1.Container{
									{},
									{},
								},
							},
						},
					},
				},
			},
			expected: gomega.Equal(fmt.Errorf(v1beta1.DisallowedMultipleContainersInWorkerSpecError, "foo-9")),
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			err := validateMultiNodeVariables(scenario.isvc)
			g.Expect(err).To(scenario.expected)
		})
	}
}

func TestDeploymentModeUpdate(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	oldIsvc := makeTestInferenceService()
	oldIsvc.Status = v1beta1.InferenceServiceStatus{
		DeploymentMode: string(constants.Knative),
	}
	updatedIsvc := oldIsvc.DeepCopy()
	updatedIsvc.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.Standard),
	}
	validator := InferenceServiceValidator{}
	warnings, err := validator.ValidateUpdate(t.Context(), &oldIsvc, updatedIsvc)
	// Annotation does not match status, update should be rejected
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).ShouldNot(gomega.Succeed())

	updatedIsvc1 := oldIsvc.DeepCopy()
	updatedIsvc1.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.Knative),
	}
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvc, updatedIsvc1)
	// Annotation matches status, update is accepted
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: Legacy status "RawDeployment" should accept normalized annotation "Standard"
	oldIsvcLegacy := makeTestInferenceService()
	oldIsvcLegacy.Status = v1beta1.InferenceServiceStatus{
		DeploymentMode: string(constants.LegacyRawDeployment),
	}
	updatedIsvcLegacy := oldIsvcLegacy.DeepCopy()
	updatedIsvcLegacy.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.Standard),
	}
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcLegacy, updatedIsvcLegacy)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: Legacy status "Serverless" should accept normalized annotation "Knative"
	oldIsvcLegacySl := makeTestInferenceService()
	oldIsvcLegacySl.Status = v1beta1.InferenceServiceStatus{
		DeploymentMode: string(constants.LegacyServerless),
	}
	updatedIsvcLegacySl := oldIsvcLegacySl.DeepCopy()
	updatedIsvcLegacySl.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.Knative),
	}
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcLegacySl, updatedIsvcLegacySl)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: Legacy status "RawDeployment" with different mode "Knative" should still be rejected
	oldIsvcLegacyReject := makeTestInferenceService()
	oldIsvcLegacyReject.Status = v1beta1.InferenceServiceStatus{
		DeploymentMode: string(constants.LegacyRawDeployment),
	}
	updatedIsvcLegacyReject := oldIsvcLegacyReject.DeepCopy()
	updatedIsvcLegacyReject.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.Knative),
	}
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcLegacyReject, updatedIsvcLegacyReject)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).ShouldNot(gomega.Succeed())

	// Test: Mismatched deploymentMode should be allowed during deletion (DeletionTimestamp set)
	// This allows finalizer cleanup when annotation differs from status
	deletingIsvc := oldIsvc.DeepCopy()
	deletingIsvc.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.Standard), // Mismatches status (Knative)
	}
	now := metav1.Now()
	deletingIsvc.DeletionTimestamp = &now
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvc, deletingIsvc)
	// During deletion, deploymentMode mismatch should be allowed
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: Empty Status.DeploymentMode with a non-Standard annotation should be accepted.
	// This is the first-reconcile finalizer patch case: the controller adds a finalizer via
	// r.Patch(...) before updateStatus runs, so oldIsvc.Status.DeploymentMode is "". The
	// validator must treat that as "no prior state" and not synthesize "Standard" from it.
	// Regression test for issue #5793.
	oldIsvcEmptyStatus := makeTestInferenceService()
	oldIsvcEmptyStatus.Status = v1beta1.InferenceServiceStatus{
		DeploymentMode: "",
	}
	updatedIsvcKnativeAnnotation := oldIsvcEmptyStatus.DeepCopy()
	updatedIsvcKnativeAnnotation.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.Knative),
	}
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcEmptyStatus, updatedIsvcKnativeAnnotation)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: Empty Status.DeploymentMode with a legacy Serverless annotation should also be accepted.
	updatedIsvcLegacySlAnnotation := oldIsvcEmptyStatus.DeepCopy()
	updatedIsvcLegacySlAnnotation.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.LegacyServerless),
	}
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcEmptyStatus, updatedIsvcLegacySlAnnotation)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: Empty Status.DeploymentMode with a Standard annotation should also be accepted.
	updatedIsvcStandardAnnotation := oldIsvcEmptyStatus.DeepCopy()
	updatedIsvcStandardAnnotation.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.Standard),
	}
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcEmptyStatus, updatedIsvcStandardAnnotation)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: Empty Status.DeploymentMode with no deploymentMode annotation should be accepted.
	updatedIsvcNoAnnotation := oldIsvcEmptyStatus.DeepCopy()
	updatedIsvcNoAnnotation.Annotations = map[string]string{}
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcEmptyStatus, updatedIsvcNoAnnotation)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: unchanged legacy alias annotation ("Serverless") should be accepted once the
	// controller has normalized the status to "Knative". Regression test for issue #5885:
	// the annotation here is untouched by the user, but the raw string differs from the
	// normalized status, so the pre-fix comparison rejected the update anyway.
	oldIsvcNormalizedStatus := makeTestInferenceService()
	oldIsvcNormalizedStatus.Status = v1beta1.InferenceServiceStatus{
		DeploymentMode: string(constants.Knative),
	}
	oldIsvcNormalizedStatus.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.LegacyServerless),
	}
	unchangedIsvcLegacySl := oldIsvcNormalizedStatus.DeepCopy()
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcNormalizedStatus, unchangedIsvcLegacySl)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: same as above for the "RawDeployment" / "Standard" legacy pair.
	oldIsvcNormalizedStandard := makeTestInferenceService()
	oldIsvcNormalizedStandard.Status = v1beta1.InferenceServiceStatus{
		DeploymentMode: string(constants.Standard),
	}
	oldIsvcNormalizedStandard.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.LegacyRawDeployment),
	}
	unchangedIsvcLegacyRaw := oldIsvcNormalizedStandard.DeepCopy()
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcNormalizedStandard, unchangedIsvcLegacyRaw)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())

	// Test: a legacy alias annotation that genuinely changes mode must still be rejected.
	changedIsvcLegacySl := oldIsvcNormalizedStandard.DeepCopy()
	changedIsvcLegacySl.Annotations = map[string]string{
		constants.DeploymentMode: string(constants.LegacyServerless),
	}
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvcNormalizedStandard, changedIsvcLegacySl)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).ShouldNot(gomega.Succeed())
}

func TestValidateUpdateDuringDeletion(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	validator := InferenceServiceValidator{}
	pvcStorageUri := "pvc://my-pvc/model"

	oldIsvc := v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "multinode-isvc",
			Namespace: "default",
			Annotations: map[string]string{
				constants.AutoscalerClass: string(constants.AutoscalerClassExternal),
				constants.DeploymentMode:  string(constants.LegacyRawDeployment),
			},
		},
		Spec: v1beta1.InferenceServiceSpec{
			Predictor: v1beta1.PredictorSpec{
				Model: &v1beta1.ModelSpec{
					ModelFormat: v1beta1.ModelFormat{Name: "huggingface"},
					PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
						StorageURI: &pvcStorageUri,
					},
				},
				WorkerSpec: &v1beta1.WorkerSpec{},
			},
		},
	}

	// Without DeletionTimestamp, this ISVC should be rejected (autoscalerClass: external is invalid for multinode)
	warnings, err := validator.ValidateUpdate(t.Context(), &oldIsvc, oldIsvc.DeepCopy())
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).ShouldNot(gomega.Succeed())

	// With DeletionTimestamp set, the same ISVC should be accepted so finalizers can be removed
	deletingIsvc := oldIsvc.DeepCopy()
	now := metav1.Now()
	deletingIsvc.DeletionTimestamp = &now
	warnings, err = validator.ValidateUpdate(t.Context(), &oldIsvc, deletingIsvc)
	g.Expect(warnings).Should(gomega.BeEmpty())
	g.Expect(err).Should(gomega.Succeed())
}

func TestValidateDelete(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	validator := InferenceServiceValidator{}

	t.Run("Valid InferenceService object", func(t *testing.T) {
		isvc := makeTestInferenceService()
		warnings, err := validator.ValidateDelete(t.Context(), &isvc)
		g.Expect(err).ShouldNot(gomega.HaveOccurred())
		g.Expect(warnings).Should(gomega.BeEmpty())
	})
}

func TestValidateScalingKedaCompExtension(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	validCPU := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ResourceMetricSourceType,
					Resource: &v1beta1.ResourceMetricSource{
						Name: v1beta1.ResourceMetricCPU,
						Target: v1beta1.MetricTarget{
							Type:               v1beta1.UtilizationMetricType,
							AverageUtilization: ptr.To(int32(80)),
						},
					},
				},
			},
		},
	}
	validMemory := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ResourceMetricSourceType,
					Resource: &v1beta1.ResourceMetricSource{
						Name: v1beta1.ResourceMetricMemory,
						Target: v1beta1.MetricTarget{
							Type:         v1beta1.AverageValueMetricType,
							AverageValue: v1beta1.NewMetricQuantity("2Gi"),
						},
					},
				},
			},
		},
	}
	invalidScaleMetric := &v1beta1.ComponentExtensionSpec{
		ScaleMetric: ptr.To(v1beta1.MetricCPU),
	}
	missingResource := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ResourceMetricSourceType,
				},
			},
		},
	}
	invalidCPUType := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ResourceMetricSourceType,
					Resource: &v1beta1.ResourceMetricSource{
						Name: v1beta1.ResourceMetricCPU,
						Target: v1beta1.MetricTarget{
							Type: v1beta1.AverageValueMetricType,
						},
					},
				},
			},
		},
	}
	invalidMemoryType := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ResourceMetricSourceType,
					Resource: &v1beta1.ResourceMetricSource{
						Name: v1beta1.ResourceMetricMemory,
						Target: v1beta1.MetricTarget{
							Type: v1beta1.ValueMetricType,
						},
					},
				},
			},
		},
	}
	invalidMemoryValue := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ResourceMetricSourceType,
					Resource: &v1beta1.ResourceMetricSource{
						Name: v1beta1.ResourceMetricMemory,
						Target: v1beta1.MetricTarget{
							Type:         v1beta1.AverageValueMetricType,
							AverageValue: v1beta1.NewMetricQuantity("512Ki"),
						},
					},
				},
			},
		},
	}
	unsupportedResource := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ResourceMetricSourceType,
					Resource: &v1beta1.ResourceMetricSource{
						Name: "disk",
						Target: v1beta1.MetricTarget{
							Type: v1beta1.UtilizationMetricType,
						},
					},
				},
			},
		},
	}
	invalidExternal := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ExternalMetricSourceType,
					External: &v1beta1.ExternalMetricSource{
						Metric: v1beta1.ExternalMetrics{
							Backend: v1beta1.PrometheusBackend,
							Query:   "",
						},
						Target: v1beta1.MetricTarget{
							Type:  v1beta1.ValueMetricType,
							Value: nil,
						},
					},
				},
			},
		},
	}
	validExternal := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ExternalMetricSourceType,
					External: &v1beta1.ExternalMetricSource{
						Metric: v1beta1.ExternalMetrics{
							Backend: v1beta1.PrometheusBackend,
							Query:   "avg(requests)",
						},
						Target: v1beta1.MetricTarget{
							Type:  v1beta1.ValueMetricType,
							Value: v1beta1.NewMetricQuantity("10"),
						},
					},
				},
			},
		},
	}
	validExternalWithoutType := validExternal.DeepCopy()
	validExternalWithoutType.AutoScaling.Metrics[0].External.Target.Type = ""
	validExternalAverageValue := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ExternalMetricSourceType,
					External: &v1beta1.ExternalMetricSource{
						Metric: v1beta1.ExternalMetrics{
							Backend: v1beta1.PrometheusBackend,
							Query:   "avg(requests)",
						},
						Target: v1beta1.MetricTarget{
							Type:         v1beta1.AverageValueMetricType,
							AverageValue: v1beta1.NewMetricQuantity("10"),
						},
					},
				},
			},
		},
	}
	invalidExternalUtilization := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.ExternalMetricSourceType,
					External: &v1beta1.ExternalMetricSource{
						Metric: v1beta1.ExternalMetrics{
							Backend: v1beta1.PrometheusBackend,
							Query:   "avg(requests)",
						},
						Target: v1beta1.MetricTarget{
							Type:               v1beta1.UtilizationMetricType,
							AverageUtilization: ptr.To(int32(50)),
						},
					},
				},
			},
		},
	}
	invalidPodMetric := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.PodMetricSourceType,
					PodMetric: &v1beta1.PodMetricSource{
						Metric: v1beta1.PodMetrics{
							Backend: v1beta1.OpenTelemetryBackend,
							Query:   "",
						},
						Target: v1beta1.MetricTarget{
							Type:  v1beta1.ValueMetricType,
							Value: nil,
						},
					},
				},
			},
		},
	}
	validPodMetric := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.PodMetricSourceType,
					PodMetric: &v1beta1.PodMetricSource{
						Metric: v1beta1.PodMetrics{
							Backend: v1beta1.OpenTelemetryBackend,
							Query:   "avg(requests)",
						},
						Target: v1beta1.MetricTarget{
							Type:  v1beta1.ValueMetricType,
							Value: v1beta1.NewMetricQuantity("5"),
						},
					},
				},
			},
		},
	}
	validPodMetricWithoutType := validPodMetric.DeepCopy()
	validPodMetricWithoutType.AutoScaling.Metrics[0].PodMetric.Target.Type = ""
	validPodMetricAverageValue := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.PodMetricSourceType,
					PodMetric: &v1beta1.PodMetricSource{
						Metric: v1beta1.PodMetrics{
							Backend: v1beta1.OpenTelemetryBackend,
							Query:   "avg(requests)",
						},
						Target: v1beta1.MetricTarget{
							Type:         v1beta1.AverageValueMetricType,
							AverageValue: v1beta1.NewMetricQuantity("5"),
						},
					},
				},
			},
		},
	}
	invalidPodMetricUtilization := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: v1beta1.PodMetricSourceType,
					PodMetric: &v1beta1.PodMetricSource{
						Metric: v1beta1.PodMetrics{
							Backend: v1beta1.OpenTelemetryBackend,
							Query:   "avg(requests)",
						},
						Target: v1beta1.MetricTarget{
							Type:               v1beta1.UtilizationMetricType,
							AverageUtilization: ptr.To(int32(50)),
						},
					},
				},
			},
		},
	}
	unknownMetricType := &v1beta1.ComponentExtensionSpec{
		AutoScaling: &v1beta1.AutoScalingSpec{
			Metrics: []v1beta1.MetricsSpec{
				{
					Type: "UnknownType",
				},
			},
		},
	}

	tests := []struct {
		name    string
		spec    *v1beta1.ComponentExtensionSpec
		wantErr string
	}{
		{"valid cpu", validCPU, ""},
		{"valid memory", validMemory, ""},
		{"invalid: ScaleMetric set", invalidScaleMetric, "ScaleMetric is not supported for KEDA"},
		{"invalid: missing resource", missingResource, "metricSpec.Resource is not set for resource metric source type"},
		{"invalid: cpu wrong type", invalidCPUType, "the cpu target value type should be Utilization"},
		{"invalid: memory wrong type", invalidMemoryType, "the memory target value type should be AverageValue or Utilization"},
		{"invalid: memory value too low", invalidMemoryValue, "the memory target value should be greater than 1 MiB"},
		{"invalid: unsupported resource", unsupportedResource, "resource type disk is not supported"},
		{"invalid: external metric missing query/value", invalidExternal, "the query should not be empty"},
		{"valid: external metric", validExternal, ""},
		{"valid: external metric without target type", validExternalWithoutType, ""},
		{"valid: external AverageValue metric", validExternalAverageValue, ""},
		{"invalid: external Utilization metric", invalidExternalUtilization, "Utilization is not supported"},
		{"invalid: pod metric missing query/value", invalidPodMetric, "the query should not be empty"},
		{"valid: pod metric", validPodMetric, ""},
		{"valid: pod metric without target type", validPodMetricWithoutType, ""},
		{"valid: pod AverageValue metric", validPodMetricAverageValue, ""},
		{"invalid: pod Utilization metric", invalidPodMetricUtilization, "Utilization is not supported"},
		{"invalid: unknown metric type", unknownMetricType, "unknown KEDA metric type with value [UnknownType].Valid types are Resource,External,PodMetric"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateScalingKedaCompExtension(tt.spec)
			if tt.wantErr == "" {
				g.Expect(err).ToNot(gomega.HaveOccurred())
			} else {
				g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring(tt.wantErr)))
			}
		})
	}
}

func intPtr(i int) *int {
	return &i
}

func TestValidateStorageUriSpec(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		storageUri *v1beta1.StorageUri
		expected   gomega.OmegaMatcher
	}{
		"ValidStorageUriSpec": {
			storageUri: &v1beta1.StorageUri{
				Uri:       "gs://bucket/model",
				MountPath: "/mnt/models",
			},
			expected: gomega.BeNil(),
		},
		"ValidStorageUriSpecWithRootPath": {
			storageUri: &v1beta1.StorageUri{
				Uri:       "s3://bucket/model",
				MountPath: "/",
			},
			expected: gomega.MatchError("storage path cannot be empty"),
		},
		"EmptyUri": {
			storageUri: &v1beta1.StorageUri{
				Uri:       "",
				MountPath: "/mnt/models",
			},
			expected: gomega.MatchError("storage URI cannot be empty"),
		},
		"RelativePath": {
			storageUri: &v1beta1.StorageUri{
				Uri:       "gs://bucket/model",
				MountPath: "mnt/models",
			},
			expected: gomega.MatchError("storage path must be absolute: mnt/models"),
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			err := validateStorageURISpec(scenario.storageUri)
			g.Expect(err).To(scenario.expected)
		})
	}
}

func TestValidateStorageUri(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		storageUris []v1beta1.StorageUri
		expected    gomega.OmegaMatcher
	}{
		"EmptyList": {
			storageUris: []v1beta1.StorageUri{},
			expected:    gomega.BeNil(),
		},
		"SingleValidStorageUri": {
			storageUris: []v1beta1.StorageUri{
				{
					Uri:       "gs://bucket/model1",
					MountPath: "/mnt/models",
				},
			},
			expected: gomega.BeNil(),
		},
		"MultipleValidStorageUrisWithCommonParent": {
			storageUris: []v1beta1.StorageUri{
				{
					Uri:       "gs://bucket/model1",
					MountPath: "/mnt/models/model1",
				},
				{
					Uri:       "s3://bucket/model2",
					MountPath: "/mnt/models/model2",
				},
			},
			expected: gomega.BeNil(),
		},
		"MultipleStorageUrisWithoutCommonParent": {
			storageUris: []v1beta1.StorageUri{
				{
					Uri:       "gs://bucket/model1",
					MountPath: "/mnt/models",
				},
				{
					Uri:       "s3://bucket/model2",
					MountPath: "/opt/models",
				},
			},
			expected: gomega.MatchError(gomega.ContainSubstring("storage paths must have a common parent directory")),
		},
		"InvalidStorageUriInList": {
			storageUris: []v1beta1.StorageUri{
				{
					Uri:       "gs://bucket/model1",
					MountPath: "/mnt/models",
				},
				{
					Uri:       "",
					MountPath: "/mnt/models/model2",
				},
			},
			expected: gomega.MatchError("storage URI cannot be empty"),
		},
		"RelativePathInList": {
			storageUris: []v1beta1.StorageUri{
				{
					Uri:       "gs://bucket/model1",
					MountPath: "/mnt/models",
				},
				{
					Uri:       "s3://bucket/model2",
					MountPath: "mnt/models/model2",
				},
			},
			expected: gomega.MatchError("storage path must be absolute: mnt/models/model2"),
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			err := validateMultipleStorageURIsSpec(scenario.storageUris)
			g.Expect(err).To(scenario.expected)
		})
	}
}

func TestValidateBlockedEnvVars(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	scenarios := map[string]struct {
		isvc      *v1beta1.InferenceService
		expectErr bool
	}{
		"PYTHONPATH in predictor model env should be rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								Container: corev1.Container{
									Env: []corev1.EnvVar{
										{Name: "PYTHONPATH", Value: "/custom"},
									},
								},
							},
						},
					},
				},
			},
			expectErr: true,
		},
		"PYTHONPATH in predictor custom container should be rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						PodSpec: v1beta1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "kserve-container",
									Env: []corev1.EnvVar{
										{Name: "PYTHONPATH", Value: "/injected"},
									},
								},
							},
						},
					},
				},
			},
			expectErr: true,
		},
		"PYTHONPATH in workerSpec container should be rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "huggingface"},
						},
						WorkerSpec: &v1beta1.WorkerSpec{
							PodSpec: v1beta1.PodSpec{
								Containers: []corev1.Container{
									{
										Name: "worker",
										Env: []corev1.EnvVar{
											{Name: "PYTHONPATH", Value: "/bad"},
										},
									},
								},
							},
						},
					},
				},
			},
			expectErr: true,
		},
		"PYTHONPATH in transformer container should be rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
					Transformer: &v1beta1.TransformerSpec{
						PodSpec: v1beta1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "transformer",
									Env: []corev1.EnvVar{
										{Name: "PYTHONPATH", Value: "/evil"},
									},
								},
							},
						},
					},
				},
			},
			expectErr: true,
		},
		"allowed env vars should pass": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								Container: corev1.Container{
									Env: []corev1.EnvVar{
										{Name: "MODEL_NAME", Value: "my-model"},
									},
								},
							},
						},
					},
				},
			},
			expectErr: false,
		},
		"PYTHONPATH in explainer ART container should be rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
					Explainer: &v1beta1.ExplainerSpec{
						ART: &v1beta1.ARTExplainerSpec{
							ExplainerExtensionSpec: v1beta1.ExplainerExtensionSpec{
								Container: corev1.Container{
									Env: []corev1.EnvVar{
										{Name: "PYTHONPATH", Value: "/injected"},
									},
								},
							},
						},
					},
				},
			},
			expectErr: true,
		},
		"PYTHONPATH in predictor initContainer should be rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
						},
						PodSpec: v1beta1.PodSpec{
							InitContainers: []corev1.Container{
								{
									Name: "init-setup",
									Env: []corev1.EnvVar{
										{Name: "PYTHONPATH", Value: "/injected"},
									},
								},
							},
						},
					},
				},
			},
			expectErr: true,
		},
		"PYTHONPATH in workerSpec initContainer should be rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "huggingface"},
						},
						WorkerSpec: &v1beta1.WorkerSpec{
							PodSpec: v1beta1.PodSpec{
								InitContainers: []corev1.Container{
									{
										Name: "init-worker",
										Env: []corev1.EnvVar{
											{Name: "PYTHONPATH", Value: "/injected"},
										},
									},
								},
							},
						},
					},
				},
			},
			expectErr: true,
		},
		"PYTHONPATH in explainer initContainer should be rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
					Explainer: &v1beta1.ExplainerSpec{
						PodSpec: v1beta1.PodSpec{
							InitContainers: []corev1.Container{
								{
									Name: "init-explainer",
									Env: []corev1.EnvVar{
										{Name: "PYTHONPATH", Value: "/evil"},
									},
								},
							},
						},
					},
				},
			},
			expectErr: true,
		},
		"PYTHONPATH in transformer initContainer should be rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
					Transformer: &v1beta1.TransformerSpec{
						PodSpec: v1beta1.PodSpec{
							InitContainers: []corev1.Container{
								{
									Name: "init-transform",
									Env: []corev1.EnvVar{
										{Name: "PYTHONPATH", Value: "/evil"},
									},
								},
							},
						},
					},
				},
			},
			expectErr: true,
		},
		"no env vars should pass": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
				},
			},
			expectErr: false,
		},
	}

	for name, tc := range scenarios {
		t.Run(name, func(t *testing.T) {
			err := validateBlockedEnvVars(tc.isvc)
			if tc.expectErr {
				g.Expect(err).To(gomega.HaveOccurred())
				g.Expect(err.Error()).To(gomega.ContainSubstring("PYTHONPATH"))
			} else {
				g.Expect(err).ToNot(gomega.HaveOccurred())
			}
		})
	}
}

func TestValidateConfidential(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	validResourceId := "kbs:///default/key/model-key"

	scenarios := map[string]struct {
		isvc             v1beta1.InferenceService
		expectedErr      gomega.OmegaMatcher
		expectedWarnings gomega.OmegaMatcher
	}{
		"confidential nil": {
			isvc: v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "foo", Namespace: "default"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: proto.String("s3://bucket/model"),
							},
						},
					},
				},
			},
			expectedErr:      gomega.BeNil(),
			expectedWarnings: gomega.BeEmpty(),
		},
		"confidential disabled": {
			isvc: v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "foo", Namespace: "default"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: proto.String("s3://bucket/model"),
								Confidential: &v1beta1.ConfidentialSpec{
									Enabled: false,
								},
							},
						},
					},
				},
			},
			expectedErr:      gomega.BeNil(),
			expectedWarnings: gomega.BeEmpty(),
		},
		"confidential enabled with storageUri and resourceId": {
			isvc: v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "foo", Namespace: "default"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: proto.String("s3://bucket/model"),
								Confidential: &v1beta1.ConfidentialSpec{
									Enabled:    true,
									ResourceId: &validResourceId,
								},
							},
						},
					},
				},
			},
			expectedErr:      gomega.BeNil(),
			expectedWarnings: gomega.BeEmpty(),
		},
		"confidential enabled with storageUri no resourceId": {
			isvc: v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "foo", Namespace: "default"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: proto.String("s3://bucket/model"),
								Confidential: &v1beta1.ConfidentialSpec{
									Enabled: true,
								},
							},
						},
					},
				},
			},
			expectedErr:      gomega.BeNil(),
			expectedWarnings: gomega.BeEmpty(),
		},
		"confidential enabled without storageUri": {
			isvc: v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "foo", Namespace: "default"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								Confidential: &v1beta1.ConfidentialSpec{
									Enabled: true,
								},
							},
						},
					},
				},
			},
			expectedErr:      gomega.MatchError("confidential model serving requires storageUri to be set"),
			expectedWarnings: gomega.BeEmpty(),
		},
		"confidential enabled with OCI URI warns": {
			isvc: v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "foo", Namespace: "default"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: proto.String("oci://registry/model:latest"),
								Confidential: &v1beta1.ConfidentialSpec{
									Enabled: true,
								},
							},
						},
					},
				},
			},
			expectedErr:      gomega.BeNil(),
			expectedWarnings: gomega.ContainElement(gomega.ContainSubstring("OCI URIs")),
		},
		"confidential enabled with PVC URI warns": {
			isvc: v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "foo", Namespace: "default"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: proto.String("pvc://my-pvc/model-dir"),
								Confidential: &v1beta1.ConfidentialSpec{
									Enabled: true,
								},
							},
						},
					},
				},
			},
			expectedErr:      gomega.BeNil(),
			expectedWarnings: gomega.ContainElement(gomega.ContainSubstring("PVC URIs")),
		},
		"confidential with malformed resourceId": {
			isvc: v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "foo", Namespace: "default"},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: proto.String("s3://bucket/model"),
								Confidential: &v1beta1.ConfidentialSpec{
									Enabled:    true,
									ResourceId: proto.String("invalid-resource-id"),
								},
							},
						},
					},
				},
			},
			expectedErr:      gomega.MatchError(gomega.ContainSubstring("must be in the format kbs:///<repo>/<type>/<tag>")),
			expectedWarnings: gomega.BeEmpty(),
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			validator := InferenceServiceValidator{}
			warnings, err := validator.ValidateCreate(t.Context(), &scenario.isvc)
			g.Expect(err).To(scenario.expectedErr)
			g.Expect(warnings).To(scenario.expectedWarnings)
		})
	}
}

func TestValidateCanarySpecs(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	validator := InferenceServiceValidator{}

	makeISVC := func(canaries []v1beta1.CanarySpec) *v1beta1.InferenceService {
		return &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name: "foo", Namespace: "default",
				Annotations: map[string]string{
					constants.DeploymentMode: string(constants.Standard),
				},
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{
					ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
						MinReplicas: proto.Int32(4),
					},
					Model: &v1beta1.ModelSpec{
						ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
						PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
							StorageURI: proto.String("gs://test/model-v1"),
						},
					},
				},
				Canary: canaries,
			},
		}
	}

	validCanary := func(name string, traffic int32) v1beta1.CanarySpec {
		return v1beta1.CanarySpec{
			TrafficPercent: traffic,
			Predictor: v1beta1.PredictorSpec{
				Name: name,
				Model: &v1beta1.ModelSpec{
					ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
					PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
						StorageURI: proto.String("gs://test/model-" + name),
					},
				},
			},
		}
	}

	scenarios := map[string]struct {
		isvc       *v1beta1.InferenceService
		errMatcher gomega.OmegaMatcher
	}{
		"No canaries passes validation": {
			isvc:       makeISVC(nil),
			errMatcher: gomega.BeNil(),
		},
		"Single valid canary": {
			isvc:       makeISVC([]v1beta1.CanarySpec{validCanary("v2", 10)}),
			errMatcher: gomega.BeNil(),
		},
		"Multiple valid canaries": {
			isvc:       makeISVC([]v1beta1.CanarySpec{validCanary("v2", 25), validCanary("v3", 25)}),
			errMatcher: gomega.BeNil(),
		},
		"Traffic sum = 100 accepted": {
			isvc:       makeISVC([]v1beta1.CanarySpec{validCanary("v2", 50), validCanary("v3", 50)}),
			errMatcher: gomega.BeNil(),
		},
		"Traffic percent = 0 accepted (dark launch)": {
			isvc:       makeISVC([]v1beta1.CanarySpec{validCanary("v2", 0)}),
			errMatcher: gomega.BeNil(),
		},
		"Canary rejected in Knative mode": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "foo", Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
								StorageURI: proto.String("gs://test/model-v1"),
							},
						},
					},
					Canary: []v1beta1.CanarySpec{validCanary("v2", 10)},
				},
			},
			errMatcher: gomega.MatchError(gomega.ContainSubstring("only supported in Standard deployment mode")),
		},
		"Missing predictor.name rejected": {
			isvc: makeISVC([]v1beta1.CanarySpec{{
				TrafficPercent: 10,
				Predictor: v1beta1.PredictorSpec{
					Model: &v1beta1.ModelSpec{
						ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/v2")},
					},
				},
			}}),
			errMatcher: gomega.MatchError(gomega.ContainSubstring("predictor.name is required")),
		},
		"Duplicate predictor.name rejected": {
			isvc:       makeISVC([]v1beta1.CanarySpec{validCanary("v2", 10), validCanary("v2", 20)}),
			errMatcher: gomega.MatchError(gomega.ContainSubstring("duplicated")),
		},
		"Canary name conflicts with stable name rejected": {
			isvc: func() *v1beta1.InferenceService {
				isvc := makeISVC([]v1beta1.CanarySpec{validCanary("stable", 10)})
				isvc.Spec.Predictor.Name = "stable"
				return isvc
			}(),
			errMatcher: gomega.MatchError(gomega.ContainSubstring("conflicts with stable")),
		},
		"Traffic sum > 100 rejected": {
			isvc:       makeISVC([]v1beta1.CanarySpec{validCanary("v2", 60), validCanary("v3", 50)}),
			errMatcher: gomega.MatchError(gomega.ContainSubstring("must be <= 100")),
		},
		"Canary with maxReplicas rejected": {
			isvc: makeISVC([]v1beta1.CanarySpec{{
				TrafficPercent: 10,
				Predictor: v1beta1.PredictorSpec{
					Name:                   "v2",
					ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{MaxReplicas: 5},
					Model: &v1beta1.ModelSpec{
						ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/v2")},
					},
				},
			}}),
			errMatcher: gomega.MatchError(gomega.ContainSubstring("must not set maxReplicas")),
		},
		"Canary minReplicas equal to stable accepted": {
			isvc: makeISVC([]v1beta1.CanarySpec{{
				TrafficPercent: 10,
				Predictor: v1beta1.PredictorSpec{
					Name:                   "v2",
					ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{MinReplicas: proto.Int32(4)},
					Model: &v1beta1.ModelSpec{
						ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/v2")},
					},
				},
			}}),
			errMatcher: gomega.BeNil(),
		},
		"Canary minReplicas exceeds stable rejected": {
			isvc: makeISVC([]v1beta1.CanarySpec{{
				TrafficPercent: 10,
				Predictor: v1beta1.PredictorSpec{
					Name:                   "v2",
					ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{MinReplicas: proto.Int32(5)},
					Model: &v1beta1.ModelSpec{
						ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/v2")},
					},
				},
			}}),
			errMatcher: gomega.MatchError(gomega.ContainSubstring("must not exceed stable")),
		},
		"Canary minReplicas equal to default stable accepted": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "foo", Namespace: "default",
					Annotations: map[string]string{
						constants.DeploymentMode: string(constants.Standard),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/model-v1")},
						},
					},
					Canary: []v1beta1.CanarySpec{{
						TrafficPercent: 10,
						Predictor: v1beta1.PredictorSpec{
							Name:                   "v2",
							ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{MinReplicas: proto.Int32(1)},
							Model: &v1beta1.ModelSpec{
								ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
								PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/v2")},
							},
						},
					}},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Canary minReplicas exceeds default stable rejected": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "foo", Namespace: "default",
					Annotations: map[string]string{
						constants.DeploymentMode: string(constants.Standard),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/model-v1")},
						},
					},
					Canary: []v1beta1.CanarySpec{{
						TrafficPercent: 10,
						Predictor: v1beta1.PredictorSpec{
							Name:                   "v2",
							ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{MinReplicas: proto.Int32(2)},
							Model: &v1beta1.ModelSpec{
								ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
								PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/v2")},
							},
						},
					}},
				},
			},
			errMatcher: gomega.MatchError(gomega.ContainSubstring("must not exceed stable")),
		},
		"Canary minReplicas accepted when nil (derived from traffic)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "foo", Namespace: "default",
					Annotations: map[string]string{
						constants.DeploymentMode: string(constants.Standard),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/model-v1")},
						},
					},
					Canary: []v1beta1.CanarySpec{validCanary("v2", 10)},
				},
			},
			errMatcher: gomega.BeNil(),
		},
		"Canary with workerSpec rejected": {
			isvc: makeISVC([]v1beta1.CanarySpec{{
				TrafficPercent: 10,
				Predictor: v1beta1.PredictorSpec{
					Name:       "v2",
					WorkerSpec: &v1beta1.WorkerSpec{},
					Model: &v1beta1.ModelSpec{
						ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: proto.String("gs://test/v2")},
					},
				},
			}}),
			errMatcher: gomega.MatchError(gomega.ContainSubstring("must not set workerSpec")),
		},
		"Canary rejected when stable uses custom container (no model)": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "foo", Namespace: "default",
					Annotations: map[string]string{
						constants.DeploymentMode: string(constants.Standard),
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						PodSpec: v1beta1.PodSpec{
							Containers: []corev1.Container{{
								Name:  "kserve-container",
								Image: "custom-server:latest",
							}},
						},
					},
					Canary: []v1beta1.CanarySpec{validCanary("v2", 10)},
				},
			},
			errMatcher: gomega.MatchError(gomega.ContainSubstring("requires a stable predictor with a model")),
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			_, err := validator.ValidateCreate(t.Context(), scenario.isvc)
			g.Expect(err).Should(scenario.errMatcher)
		})
	}
}

func TestValidatePredictorNameChange(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	validator := InferenceServiceValidator{}

	makeISVC := func(name, storageURI string) *v1beta1.InferenceService {
		return &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name: "foo", Namespace: "default",
				Annotations: map[string]string{
					constants.DeploymentMode: string(constants.Standard),
				},
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{
					Name: name,
					Model: &v1beta1.ModelSpec{
						ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
						PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
							StorageURI: proto.String(storageURI),
						},
					},
				},
			},
		}
	}

	t.Run("Name change with model change accepted (promotion)", func(t *testing.T) {
		oldISVC := makeISVC("", "gs://test/model-v1")
		newISVC := makeISVC("v2", "gs://test/model-v2")
		_, err := validator.ValidateUpdate(t.Context(), oldISVC, newISVC)
		g.Expect(err).ShouldNot(gomega.HaveOccurred())
	})

	t.Run("Name change without model change rejected", func(t *testing.T) {
		oldISVC := makeISVC("", "gs://test/model-v1")
		newISVC := makeISVC("v2", "gs://test/model-v1")
		_, err := validator.ValidateUpdate(t.Context(), oldISVC, newISVC)
		g.Expect(err).Should(gomega.MatchError(gomega.ContainSubstring("predictor.name change requires a model change")))
	})

	t.Run("Model change without name change accepted (normal update)", func(t *testing.T) {
		oldISVC := makeISVC("v2", "gs://test/model-v1")
		newISVC := makeISVC("v2", "gs://test/model-v2")
		_, err := validator.ValidateUpdate(t.Context(), oldISVC, newISVC)
		g.Expect(err).ShouldNot(gomega.HaveOccurred())
	})

	t.Run("No changes accepted", func(t *testing.T) {
		oldISVC := makeISVC("v2", "gs://test/model-v1")
		newISVC := makeISVC("v2", "gs://test/model-v1")
		_, err := validator.ValidateUpdate(t.Context(), oldISVC, newISVC)
		g.Expect(err).ShouldNot(gomega.HaveOccurred())
	})
}

func TestValidateInferenceServiceTracing(t *testing.T) {
	tests := map[string]struct {
		tracing    *v1beta1.TracingSpec
		errorField string
	}{
		"omitted tracing is valid": {
			tracing: nil,
		},
		"empty tracing is valid": {
			tracing: &v1beta1.TracingSpec{},
		},
		"default tracing values are valid": {
			tracing: &v1beta1.TracingSpec{
				ExporterEndpoint: proto.String(v1beta1.DefaultTracingExporterEndpoint),
				Sampler:          proto.String(v1beta1.DefaultTracingSampler),
			},
		},
		"unsupported sampler is invalid": {
			tracing: &v1beta1.TracingSpec{
				ExporterEndpoint: proto.String(v1beta1.DefaultTracingExporterEndpoint),
				Sampler:          proto.String("sometimes"),
			},
			errorField: "spec.tracing.sampler",
		},
		"endpoint without scheme is invalid": {
			tracing: &v1beta1.TracingSpec{
				ExporterEndpoint: proto.String("otel-collector:4317"),
				Sampler:          proto.String(v1beta1.DefaultTracingSampler),
			},
			errorField: "spec.tracing.exporterEndpoint",
		},
		"endpoint with unsupported scheme is invalid": {
			tracing: &v1beta1.TracingSpec{
				ExporterEndpoint: proto.String("grpc://otel-collector:4317"),
				Sampler:          proto.String(v1beta1.DefaultTracingSampler),
			},
			errorField: "spec.tracing.exporterEndpoint",
		},
		"endpoint without host is invalid": {
			tracing: &v1beta1.TracingSpec{
				ExporterEndpoint: proto.String("http:///v1/traces"),
				Sampler:          proto.String(v1beta1.DefaultTracingSampler),
			},
			errorField: "spec.tracing.exporterEndpoint",
		},
		"malformed endpoint is invalid": {
			tracing: &v1beta1.TracingSpec{
				ExporterEndpoint: proto.String("://collector"),
				Sampler:          proto.String(v1beta1.DefaultTracingSampler),
			},
			errorField: "spec.tracing.exporterEndpoint",
		},
	}
	for _, sampler := range []string{
		"always_on",
		"always_off",
		"traceidratio",
		"parentbased_always_on",
		"parentbased_always_off",
		"parentbased_traceidratio",
	} {
		tests["supported sampler "+sampler] = struct {
			tracing    *v1beta1.TracingSpec
			errorField string
		}{
			tracing: &v1beta1.TracingSpec{
				ExporterEndpoint: proto.String("https://collector.example.com:4317/v1/traces"),
				Sampler:          proto.String(sampler),
			},
		}
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			isvc := makeTestInferenceService()
			isvc.Spec.Tracing = tt.tracing

			_, err := (&InferenceServiceValidator{}).ValidateCreate(t.Context(), &isvc)
			if tt.errorField == "" {
				g.Expect(err).NotTo(gomega.HaveOccurred())
				return
			}

			g.Expect(err).To(gomega.HaveOccurred())
			g.Expect(err.Error()).To(gomega.ContainSubstring(tt.errorField))
		})
	}
}

func TestValidateCreateRejectsUnsupportedLocalModelCachePolicyAnnotation(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	for _, tt := range []struct {
		name    string
		missing bool
		value   string
		wantErr bool
	}{
		{name: "unset is the default and admitted", missing: true},
		{name: "CacheRequired is admitted", value: " CacheRequired "},
		{name: "FallbackToSource is admitted case-insensitively", value: "fallbacktosource"},
		{name: "typo is rejected", value: "CacheRequire", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isvc := makeTestInferenceService()
			if !tt.missing {
				isvc.Annotations = map[string]string{constants.LocalModelCachePolicyAnnotationKey: tt.value}
			}

			_, err := (&InferenceServiceValidator{}).ValidateCreate(t.Context(), &isvc)

			if !tt.wantErr {
				g.Expect(err).NotTo(gomega.HaveOccurred())
				return
			}
			g.Expect(err).To(gomega.HaveOccurred())
			g.Expect(err.Error()).To(gomega.ContainSubstring(constants.LocalModelCachePolicyAnnotationKey))
		})
	}
}

func TestValidateCreateRejectsCacheRequiredWithStorageUris(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	isvc := makeTestInferenceService()
	isvc.Spec.Predictor.Tensorflow.StorageURI = nil
	isvc.Spec.Predictor.StorageUris = []v1beta1.StorageUri{{Uri: "s3://bucket/model", MountPath: "/mnt/models"}}
	isvc.Annotations = map[string]string{constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired}

	_, err := (&InferenceServiceValidator{}).ValidateCreate(t.Context(), &isvc)

	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("storageUris"))
	g.Expect(err.Error()).To(gomega.ContainSubstring(constants.LocalModelCachePolicyCacheRequired))

	// Without the CacheRequired opt-in the combination stays admitted.
	isvc.Annotations = nil
	_, err = (&InferenceServiceValidator{}).ValidateCreate(t.Context(), &isvc)
	g.Expect(err).NotTo(gomega.HaveOccurred())
}

func TestValidateCreateRejectsCacheRequiredWithModelStorage(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	isvc := makeTestInferenceService()
	isvc.Spec.Predictor.Tensorflow.StorageURI = proto.String("s3://testbucket/testmodel")
	isvc.Spec.Predictor.Tensorflow.Storage = &v1beta1.ModelStorageSpec{StorageSpec: v1beta1.StorageSpec{Path: proto.String("/model")}}
	isvc.Annotations = map[string]string{constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired}

	_, err := (&InferenceServiceValidator{}).ValidateCreate(t.Context(), &isvc)

	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("storage"))
	g.Expect(err.Error()).To(gomega.ContainSubstring(constants.LocalModelCachePolicyCacheRequired))

	// Without the CacheRequired opt-in the combination stays admitted.
	isvc.Annotations = nil
	_, err = (&InferenceServiceValidator{}).ValidateCreate(t.Context(), &isvc)
	g.Expect(err).NotTo(gomega.HaveOccurred())
}
