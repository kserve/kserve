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

package utils

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/onsi/gomega/types"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	knativeV1 "knative.dev/pkg/apis/duck/v1"

	"github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	. "github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

func TestIsMMSPredictor(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	requestedResource := corev1.ResourceRequirements{
		Limits: corev1.ResourceList{
			"cpu": resource.MustParse("100m"),
		},
		Requests: corev1.ResourceList{
			"cpu": resource.MustParse("90m"),
		},
	}

	scenarios := map[string]struct {
		isvc     InferenceService
		expected bool
	}{
		"ModelSpec": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								Container: corev1.Container{
									Image:     "customImage:0.1.0",
									Resources: requestedResource,
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		"ModelWithURI": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearnWithURI",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://someUri"),
								Container: corev1.Container{
									Image:     "customImage:0.1.0",
									Resources: requestedResource,
								},
							},
						},
					},
				},
			},
			expected: false,
		},
		"HuggingFaceModel": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "hg-model",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						HuggingFace: &HuggingFaceRuntimeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{RuntimeVersion: proto.String("latest")},
						},
					},
				},
			},
			expected: false,
		},
		"CustomSpec": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "CustomSpecMMS",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "some-image",
									Env:   []corev1.EnvVar{{Name: constants.CustomSpecMultiModelServerEnvVarKey, Value: strconv.FormatBool(true)}},
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		"CustomSpecWithURI": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "CustomSpecMMSWithURI",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "some-image",
									Env: []corev1.EnvVar{
										{Name: constants.CustomSpecMultiModelServerEnvVarKey, Value: strconv.FormatBool(false)},
										{Name: constants.CustomSpecStorageUriEnvVarKey, Value: "gs://some-uri"},
									},
								},
							},
						},
					},
				},
			},
			expected: false,
		},
		"CustomSpecWithoutURI": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "CustomSpecMMSWithURI",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "some-image",
								},
							},
						},
					},
				},
			},
			expected: false,
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			res := IsMMSPredictor(&scenario.isvc.Spec.Predictor)
			if !g.Expect(res).To(gomega.Equal(scenario.expected)) {
				t.Errorf("got %t, want %t", res, scenario.expected)
			}
		})
	}
}

func TestIsMemoryResourceAvailable(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	reqResourcesScenarios := map[string]struct {
		resource corev1.ResourceRequirements
		expected bool
	}{
		"EnoughMemoryResource": {
			// Enough memory
			resource: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					"cpu":    resource.MustParse("100m"),
					"memory": resource.MustParse("100Gi"),
				},
				Requests: corev1.ResourceList{
					"cpu":    resource.MustParse("90m"),
					"memory": resource.MustParse("100Gi"),
				},
			},
			expected: true,
		},
		"NotEnoughMemoryResource": {
			// Enough memory
			resource: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					"cpu":    resource.MustParse("100m"),
					"memory": resource.MustParse("1Mi"),
				},
				Requests: corev1.ResourceList{
					"cpu":    resource.MustParse("90m"),
					"memory": resource.MustParse("1Mi"),
				},
			},
			expected: false,
		},
	}

	totalReqMemory := resource.MustParse("1Gi")

	protocolV1 := constants.ProtocolV1
	protocolV2 := constants.ProtocolV2

	for _, reqResourcesScenario := range reqResourcesScenarios {
		scenarios := map[string]struct {
			isvc InferenceService
		}{
			"LightGBM": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "lightgbm",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							LightGBM: &LightGBMSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									Container: corev1.Container{
										Image:     "customImage:0.1.0",
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"LightGBMWithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "lightgbmWithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							LightGBM: &LightGBMSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI: proto.String("gs://someUri"),
									Container: corev1.Container{
										Image:     "customImage:0.1.0",
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"Onnx": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "onnx",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							ONNX: &ONNXRuntimeSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									Container: corev1.Container{
										Image:     "mcr.microsoft.com/onnxruntime/server:v0.5.0",
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"OnnxWithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "onnxWithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							ONNX: &ONNXRuntimeSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI: proto.String("gs://someUri"),
									Container: corev1.Container{
										Image:     "mcr.microsoft.com/onnxruntime/server:v0.5.0",
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"Pmml": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "pmml",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							PMML: &PMMLSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"PmmlWithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "pmmlWithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							PMML: &PMMLSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI: proto.String("gs://someUri"),
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"SKLearnV1": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "sklearn",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							SKLearn: &SKLearnSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									ProtocolVersion: &protocolV1,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"SKLearnV2": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "sklearn2",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							SKLearn: &SKLearnSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									ProtocolVersion: &protocolV2,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"SKLearnV1WithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "sklearnWithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							SKLearn: &SKLearnSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI:      proto.String("gs://someUri"),
									ProtocolVersion: &protocolV1,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"SKLearnV2WithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "sklearn2WithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							SKLearn: &SKLearnSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI:      proto.String("gs://someUri"),
									ProtocolVersion: &protocolV2,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"tfserving": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "tfserving",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							Tensorflow: &TFServingSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"TfservingWithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "tfservingWithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							Tensorflow: &TFServingSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI: proto.String("gs://someUri"),
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"PyTorchV1": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "pytorch",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							PyTorch: &TorchServeSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									ProtocolVersion: &protocolV1,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"PyTorchV2": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "pytorch2",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							PyTorch: &TorchServeSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									ProtocolVersion: &protocolV2,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"PyTorchV1WithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "pytorchWithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							PyTorch: &TorchServeSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI:      proto.String("gs://someUri"),
									ProtocolVersion: &protocolV1,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"PyTorchV2WithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "pytorch2WithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							PyTorch: &TorchServeSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI:      proto.String("gs://someUri"),
									ProtocolVersion: &protocolV2,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"Triton": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "triton",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							Triton: &TritonSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									ProtocolVersion: &protocolV1,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"TritonWithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "tritonWithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							Triton: &TritonSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI:      proto.String("gs://someUri"),
									ProtocolVersion: &protocolV1,
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"XGBoostV1": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "xgboost",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							XGBoost: &XGBoostSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									RuntimeVersion: proto.String("0.1.0"),
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"XGBoostV2": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "xgboost2",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							XGBoost: &XGBoostSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									ProtocolVersion: &protocolV2,
									RuntimeVersion:  proto.String("0.1.0"),
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"XGBoostV1WithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "xgboostWithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							XGBoost: &XGBoostSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI:     proto.String("gs://someUri"),
									RuntimeVersion: proto.String("0.1.0"),
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
			"XGBoostV2WithURI": {
				isvc: InferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name: "xgboost2WithURI",
					},
					Spec: InferenceServiceSpec{
						Predictor: PredictorSpec{
							XGBoost: &XGBoostSpec{
								PredictorExtensionSpec: PredictorExtensionSpec{
									StorageURI:      proto.String("gs://someUri"),
									ProtocolVersion: &protocolV2,
									RuntimeVersion:  proto.String("0.1.0"),
									Container: corev1.Container{
										Name:      constants.InferenceServiceContainerName,
										Resources: reqResourcesScenario.resource,
									},
								},
							},
						},
					},
				},
			},
		}

		for name, scenario := range scenarios {
			t.Run(name, func(t *testing.T) {
				scenario.isvc.Spec.Predictor.GetImplementation().Default(nil)
				res := IsMemoryResourceAvailable(&scenario.isvc, totalReqMemory)
				if !g.Expect(res).To(gomega.Equal(reqResourcesScenario.expected)) {
					t.Errorf("got %t, want %t with memory %s vs %s", res, reqResourcesScenario.expected, reqResourcesScenario.resource.Limits.Memory().String(), totalReqMemory.String())
				}
			})
		}
	}
}

func TestMergeRuntimeContainers(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		containerBase     *corev1.Container
		containerOverride *corev1.Container
		expected          *corev1.Container
	}{
		"BasicMerge": {
			containerBase: &corev1.Container{
				Name:  "kserve-container",
				Image: "default-image",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "PORT2", Value: "8081"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			containerOverride: &corev1.Container{
				Args: []string{
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT2", Value: "8082"},
					{Name: "Some", Value: "Var"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
				},
			},
			expected: &corev1.Container{
				Name:  "kserve-container",
				Image: "default-image",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "PORT2", Value: "8082"},
					{Name: "Some", Value: "Var"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			res, _ := MergeRuntimeContainers(scenario.containerBase, scenario.containerOverride)
			if !g.Expect(res).To(gomega.Equal(scenario.expected)) {
				t.Errorf("got %v, want %v", res, scenario.expected)
			}
		})
	}
}

func TestMergeArgs(t *testing.T) {
	tests := []struct {
		name        string
		runtimeArgs []string
		isvcArgs    []string
		expected    []string
	}{
		{
			name:        "no overlap",
			runtimeArgs: []string{"--model_name=foo", "--model_dir=/mnt/models"},
			isvcArgs:    []string{"--http_port=5000"},
			expected:    []string{"--model_name=foo", "--model_dir=/mnt/models", "--http_port=5000"},
		},
		{
			name:        "override equals form",
			runtimeArgs: []string{"--model_name=foo", "--http_port=8080"},
			isvcArgs:    []string{"--http_port=5000"},
			expected:    []string{"--model_name=foo", "--http_port=5000"},
		},
		{
			name:        "override two-element form",
			runtimeArgs: []string{"--model_name", "foo", "--http_port", "8080"},
			isvcArgs:    []string{"--http_port=5000"},
			expected:    []string{"--model_name", "foo", "--http_port=5000"},
		},
		{
			name:        "override mixed forms",
			runtimeArgs: []string{"--model_name=foo", "--http_port", "8080", "--model_dir=/mnt/models"},
			isvcArgs:    []string{"--http_port", "5000"},
			expected:    []string{"--model_name=foo", "--model_dir=/mnt/models", "--http_port", "5000"},
		},
		{
			name:        "empty isvc args",
			runtimeArgs: []string{"--http_port=8080"},
			isvcArgs:    nil,
			expected:    []string{"--http_port=8080"},
		},
		{
			name:        "empty runtime args",
			runtimeArgs: nil,
			isvcArgs:    []string{"--http_port=5000"},
			expected:    []string{"--http_port=5000"},
		},
		{
			name:        "both empty",
			runtimeArgs: nil,
			isvcArgs:    nil,
			expected:    nil,
		},
		{
			name:        "valueless flag does not consume next flag",
			runtimeArgs: []string{"--verbose", "--http_port=8080"},
			isvcArgs:    []string{"--verbose"},
			expected:    []string{"--http_port=8080", "--verbose"},
		},
		{
			name:        "override equals form keeps two-element neighbours",
			runtimeArgs: []string{"--model_name=foo", "--http_port=8080", "--model_dir=/mnt/models"},
			isvcArgs:    []string{"--http_port=5000"},
			expected:    []string{"--model_name=foo", "--model_dir=/mnt/models", "--http_port=5000"},
		},
		{
			name:        "override two-element form keeps equals neighbours",
			runtimeArgs: []string{"--model_name=foo", "--http_port", "8080", "--model_dir=/mnt/models"},
			isvcArgs:    []string{"--http_port", "5000"},
			expected:    []string{"--model_name=foo", "--model_dir=/mnt/models", "--http_port", "5000"},
		},
		{
			name:        "multiple overrides mixed forms",
			runtimeArgs: []string{"--http_port=8080", "--model_name", "default", "--workers=1"},
			isvcArgs:    []string{"--http_port=5000", "--model_name", "custom"},
			expected:    []string{"--workers=1", "--http_port=5000", "--model_name", "custom"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			result := mergeArgs(tt.runtimeArgs, tt.isvcArgs)
			g.Expect(result).To(gomega.Equal(tt.expected))
		})
	}
}

func TestMergePodSpec(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		podSpecBase     *v1alpha1.ServingRuntimePodSpec
		podSpecOverride *PodSpec
		expected        *corev1.PodSpec
	}{
		"BasicMerge": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{
				NodeSelector: map[string]string{
					"foo": "bar",
					"aaa": "bbb",
				},
				Tolerations: []corev1.Toleration{
					{Key: "key1", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule},
				},
				Volumes: []corev1.Volume{
					{
						Name: "foo",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
								ClaimName: "bar",
							},
						},
					},
					{
						Name: "aaa",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
								ClaimName: "bbb",
							},
						},
					},
				},
				ImagePullSecrets: []corev1.LocalObjectReference{
					{Name: "foo"},
				},
			},
			podSpecOverride: &PodSpec{
				NodeSelector: map[string]string{
					"foo": "baz",
					"xxx": "yyy",
				},
				ServiceAccountName: "testAccount",
				Volumes: []corev1.Volume{
					{
						Name: "foo",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
								ClaimName: "baz",
							},
						},
					},
					{
						Name: "xxx",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
								ClaimName: "yyy",
							},
						},
					},
				},
				ImagePullSecrets: []corev1.LocalObjectReference{
					{Name: "foo"},
					{Name: "bar"},
				},
			},
			expected: &corev1.PodSpec{
				NodeSelector: map[string]string{
					"foo": "baz",
					"xxx": "yyy",
					"aaa": "bbb",
				},
				Tolerations: []corev1.Toleration{
					{Key: "key1", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule},
				},
				ServiceAccountName: "testAccount",
				Volumes: []corev1.Volume{
					{
						Name: "foo",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
								ClaimName: "baz",
							},
						},
					},
					{
						Name: "xxx",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
								ClaimName: "yyy",
							},
						},
					},
					{
						Name: "aaa",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
								ClaimName: "bbb",
							},
						},
					},
				},
				ImagePullSecrets: []corev1.LocalObjectReference{
					{Name: "foo"},
					{Name: "bar"},
				},
			},
		},
		"MergeWithSchedulerName": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{
				NodeSelector: map[string]string{
					"foo": "bar",
				},
				SchedulerName: "custom-scheduler",
			},
			podSpecOverride: &PodSpec{
				ServiceAccountName: "testAccount",
			},
			expected: &corev1.PodSpec{
				NodeSelector: map[string]string{
					"foo": "bar",
				},
				ServiceAccountName: "testAccount",
				SchedulerName:      "custom-scheduler",
			},
		},
		"OverrideSchedulerName": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{
				SchedulerName: "runtime-scheduler",
			},
			podSpecOverride: &PodSpec{
				SchedulerName: "isvc-scheduler",
			},
			expected: &corev1.PodSpec{
				SchedulerName: "isvc-scheduler",
			},
		},
		"MergeWithRuntimeClassName": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{
				RuntimeClassName: ptr.To("nvidia"),
			},
			podSpecOverride: &PodSpec{
				ServiceAccountName: "testAccount",
			},
			expected: &corev1.PodSpec{
				ServiceAccountName: "testAccount",
				RuntimeClassName:   ptr.To("nvidia"),
			},
		},
		"OverrideRuntimeClassName": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{
				RuntimeClassName: ptr.To("nvidia"),
			},
			podSpecOverride: &PodSpec{
				RuntimeClassName: ptr.To("gvisor"),
			},
			expected: &corev1.PodSpec{
				RuntimeClassName: ptr.To("gvisor"),
			},
		},
		"RuntimeOnlyResourceClaims": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu-resource",
						ResourceClaimName: ptr.To("gpu-l4-claim"),
					},
				},
			},
			podSpecOverride: &PodSpec{},
			expected: &corev1.PodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu-resource",
						ResourceClaimName: ptr.To("gpu-l4-claim"),
					},
				},
			},
		},
		"RuntimeOnlyResourceClaimTemplate": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:                      "gpu-resource",
						ResourceClaimTemplateName: ptr.To("gpu-claim-template"),
					},
				},
			},
			podSpecOverride: &PodSpec{},
			expected: &corev1.PodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:                      "gpu-resource",
						ResourceClaimTemplateName: ptr.To("gpu-claim-template"),
					},
				},
			},
		},
		"IsvcOnlyResourceClaims": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{},
			podSpecOverride: &PodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu-hardware",
						ResourceClaimName: ptr.To("gpu-l4-claim"),
					},
				},
			},
			expected: &corev1.PodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu-hardware",
						ResourceClaimName: ptr.To("gpu-l4-claim"),
					},
				},
			},
		},
		"BothDistinctResourceClaims": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu-a",
						ResourceClaimName: ptr.To("claim-a"),
					},
				},
			},
			podSpecOverride: &PodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu-b",
						ResourceClaimName: ptr.To("claim-b"),
					},
				},
			},
			expected: &corev1.PodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu-b",
						ResourceClaimName: ptr.To("claim-b"),
					},
					{
						Name:              "gpu-a",
						ResourceClaimName: ptr.To("claim-a"),
					},
				},
			},
		},
		"OverrideSameNameResourceClaims": {
			podSpecBase: &v1alpha1.ServingRuntimePodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu",
						ResourceClaimName: ptr.To("runtime-claim"),
					},
				},
			},
			podSpecOverride: &PodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu",
						ResourceClaimName: ptr.To("isvc-claim"),
					},
				},
			},
			expected: &corev1.PodSpec{
				ResourceClaims: []corev1.PodResourceClaim{
					{
						Name:              "gpu",
						ResourceClaimName: ptr.To("isvc-claim"),
					},
				},
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			res, _ := MergePodSpec(scenario.podSpecBase, scenario.podSpecOverride)
			if !g.Expect(res).To(gomega.Equal(scenario.expected)) {
				t.Errorf("got %v, want %v", res, scenario.expected)
			}
		})
	}
}

func TestGetServingRuntime(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	namespace := "default"

	tfRuntime := "tf-runtime"
	sklearnRuntime := "sklearn-runtime"

	servingRuntimeSpecs := map[string]v1alpha1.ServingRuntimeSpec{
		tfRuntime: {
			SupportedModelFormats: []v1alpha1.SupportedModelFormat{
				{
					Name:    "tensorflow",
					Version: proto.String("1"),
				},
			},
			ServingRuntimePodSpec: v1alpha1.ServingRuntimePodSpec{
				Containers: []corev1.Container{
					{
						Name:  "kserve-container",
						Image: tfRuntime + "-image:latest",
					},
				},
			},
			Disabled: proto.Bool(false),
		},
		sklearnRuntime: {
			SupportedModelFormats: []v1alpha1.SupportedModelFormat{
				{
					Name:    "sklearn",
					Version: proto.String("0"),
				},
			},
			ServingRuntimePodSpec: v1alpha1.ServingRuntimePodSpec{
				Containers: []corev1.Container{
					{
						Name:  "kserve-container",
						Image: sklearnRuntime + "-image:latest",
					},
				},
			},
			Disabled: proto.Bool(false),
		},
	}

	runtimes := &v1alpha1.ServingRuntimeList{
		Items: []v1alpha1.ServingRuntime{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:      tfRuntime,
					Namespace: namespace,
				},
				Spec: servingRuntimeSpecs[tfRuntime],
			},
		},
	}

	clusterRuntimes := &v1alpha1.ClusterServingRuntimeList{
		Items: []v1alpha1.ClusterServingRuntime{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: sklearnRuntime,
				},
				Spec: servingRuntimeSpecs[sklearnRuntime],
			},
		},
	}

	scenarios := map[string]struct {
		runtimeName string
		expected    v1alpha1.ServingRuntimeSpec
	}{
		"NamespaceServingRuntime": {
			runtimeName: tfRuntime,
			expected:    servingRuntimeSpecs[tfRuntime],
		},
		"ClusterServingRuntime": {
			runtimeName: sklearnRuntime,
			expected:    servingRuntimeSpecs[sklearnRuntime],
		},
	}

	s := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(s)

	mockClient := fake.NewClientBuilder().WithLists(runtimes, clusterRuntimes).WithScheme(s).Build()
	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			res, _, _, isClusterServingRuntime := GetServingRuntime(t.Context(), mockClient, scenario.runtimeName, namespace)
			if !g.Expect(res).To(gomega.Equal(&scenario.expected)) {
				t.Errorf("got %v, want %v", res, &scenario.expected)
			}
			// Check if the returned runtime is a cluster serving runtime
			if name == "ClusterServingRuntime" {
				g.Expect(isClusterServingRuntime).To(gomega.BeTrue())
			} else {
				g.Expect(isClusterServingRuntime).To(gomega.BeFalse())
			}
		})
	}

	// Check invalid case
	t.Run("InvalidServingRuntime", func(t *testing.T) {
		res, _, err, _ := GetServingRuntime(t.Context(), mockClient, "foo", namespace)
		if !g.Expect(res).To(gomega.BeNil()) {
			t.Errorf("got %v, want %v", res, nil)
		}
		g.Expect(err.Error()).To(gomega.ContainSubstring("No ServingRuntimes or ClusterServingRuntimes with the name"))
	})
}

func TestReplacePlaceholders(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		container *corev1.Container
		meta      metav1.ObjectMeta
		expected  *corev1.Container
	}{
		"ReplaceArgsAndEnvPlaceholders": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "default-image",
				Args: []string{
					"--foo={{.Name}}",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "MODELS_DIR", Value: "{{.Labels.modelDir}}"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			meta: metav1.ObjectMeta{
				Name: "bar",
				Labels: map[string]string{
					"modelDir": "/mnt/models",
				},
			},
			expected: &corev1.Container{
				Name:  "kserve-container",
				Image: "default-image",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "MODELS_DIR", Value: "/mnt/models"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
		},
	}
	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			_ = ReplacePlaceholders(scenario.container, scenario.meta)
			if !g.Expect(scenario.container).To(gomega.Equal(scenario.expected)) {
				t.Errorf("got %v, want %v", scenario.container, scenario.expected)
			}
		})
	}
}

func TestReplacePlaceholdersKeepsValues(t *testing.T) {
	scenarios := map[string]struct {
		template string
		value    string
	}{
		"plus":                        {template: "{{.Annotations.v}}", value: "a+b"},
		"ampersand":                   {template: "{{.Annotations.v}}", value: "a=1&b=2"},
		"angle brackets":              {template: "{{.Annotations.v}}", value: "<think>"},
		"single quote":                {template: "{{.Annotations.v}}", value: "it's"},
		"json":                        {template: "{{.Annotations.v}}", value: `{"k": "v"}`},
		"backslash":                   {template: "{{.Annotations.v}}", value: `\d+`},
		"newline":                     {template: "{{.Annotations.v}}", value: "a\nb"},
		"quoted key with a hyphen":    {template: `{{index .Annotations "model-name"}}`, value: "bloom"},
		"missing key is empty":        {template: "{{.Labels.missing}}", value: ""},
		"braces in the value are raw": {template: "{{.Annotations.v}}", value: "{{.Name}}"},
	}
	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			runAsUser := int64(9007199254740993)
			newContainer := func(value string) *corev1.Container {
				return &corev1.Container{
					Args:            []string{"--opt=" + value, "a<b&c"},
					Env:             []corev1.EnvVar{{Name: "OPT", Value: value}},
					SecurityContext: &corev1.SecurityContext{RunAsUser: &runAsUser},
				}
			}
			container := newContainer(scenario.template)
			meta := metav1.ObjectMeta{Name: "bar", Annotations: map[string]string{
				"v": scenario.value, "model-name": scenario.value,
			}}

			g.Expect(ReplacePlaceholders(container, meta)).To(gomega.Succeed())
			g.Expect(container).To(gomega.Equal(newContainer(scenario.value)))
		})
	}
}

func TestReplacePlaceholdersResourceName(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	container := &corev1.Container{Resources: corev1.ResourceRequirements{
		Limits: corev1.ResourceList{"{{.Annotations.accelerator}}": resource.MustParse("1")},
	}}
	meta := metav1.ObjectMeta{Annotations: map[string]string{"accelerator": "nvidia.com/gpu"}}

	g.Expect(ReplacePlaceholders(container, meta)).To(gomega.Succeed())
	g.Expect(container.Resources.Limits).To(gomega.Equal(corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}))
}

func TestReplacePlaceholdersSameResourceName(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	meta := metav1.ObjectMeta{Annotations: map[string]string{"accelerator": "nvidia.com/gpu"}}
	for range 50 {
		container := &corev1.Container{Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{
				"nvidia.com/gpu":               resource.MustParse("2"),
				"{{.Annotations.accelerator}}": resource.MustParse("1"),
			},
		}}
		g.Expect(ReplacePlaceholders(container, meta)).To(gomega.Succeed())
		g.Expect(container.Resources.Limits).To(gomega.Equal(corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")}))
	}
}

func TestReplacePlaceholdersInvalidTemplate(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	for _, arg := range []string{"{{.Name", "{{.NoSuchField}}"} {
		g.Expect(ReplacePlaceholders(&corev1.Container{Args: []string{arg}}, metav1.ObjectMeta{})).NotTo(gomega.Succeed())
	}
}

func TestUpdateImageTag(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		container          *corev1.Container
		runtimeVersion     *string
		servingRuntime     string
		runtimeAnnotations map[string]string
		isvcConfig         *InferenceServicesConfig
		expected           string
	}{
		"UpdateRuntimeVersion": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "tfserving",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "MODELS_DIR", Value: "/mnt/models"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: proto.String("2.6.2"),
			servingRuntime: constants.TFServing,
			expected:       "tfserving:2.6.2",
		},
		"UpdateTFServingGPUImageTag": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "tfserving:1.14.0",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "MODELS_DIR", Value: "/mnt/models"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						"nvidia.com/gpu": resource.MustParse("1"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: constants.TFServing,
			expected:       "tfserving:1.14.0-gpu",
		},
		"UpdateHuggingFaceServerGPUImageTag": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "huggingfaceserver:1.14.0",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "MODELS_DIR", Value: "/mnt/models"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						"nvidia.com/gpu": resource.MustParse("1"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: constants.HuggingFaceServer,
			expected:       "huggingfaceserver:1.14.0-gpu",
		},
		"UpdateGPUImageTagWithProxy": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "localhost:8888/tfserving:1.14.0",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "MODELS_DIR", Value: "/mnt/models"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						"nvidia.com/gpu": resource.MustParse("1"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: constants.TFServing,
			expected:       "localhost:8888/tfserving:1.14.0-gpu",
		},
		"UpdateRuntimeVersionWithProxy": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "localhost:8888/tfserving",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "MODELS_DIR", Value: "/mnt/models"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: proto.String("2.6.2"),
			servingRuntime: constants.TFServing,
			expected:       "localhost:8888/tfserving:2.6.2",
		},
		"UpdateRuntimeVersionWithProxyAndTag": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "localhost:8888/tfserving:1.2.3",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "MODELS_DIR", Value: "/mnt/models"},
				},
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: proto.String("2.6.2"),
			servingRuntime: constants.TFServing,
			expected:       "localhost:8888/tfserving:2.6.2",
		},
		"DoNotUpdateWhenDigestSpecified": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "huggingfaceserver@sha256:abcdef1234567890",
				Args: []string{
					"--foo=bar",
					"--test=dummy",
					"--new-arg=baz",
				},
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: "8080"},
					{Name: "MODELS_DIR", Value: "/mnt/models"},
				},
				Resources: corev1.ResourceRequirements{},
			},
			runtimeVersion: proto.String("2.6.2"),
			servingRuntime: constants.TFServing,
			expected:       "huggingfaceserver@sha256:abcdef1234567890",
		},
		"VLLMServerGPUKeepsDefaultImage": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "vllm/vllm-openai:latest",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						"nvidia.com/gpu": resource.MustParse("1"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: constants.VLLMServer,
			expected:       "vllm/vllm-openai:latest",
		},
		"VLLMServerCPURewritesImageName": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "vllm/vllm-openai:latest",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: constants.VLLMServer,
			expected:       "vllm/vllm-openai-cpu:latest",
		},
		"VLLMServerCPUWithProxyRewritesImageName": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "localhost:8888/vllm/vllm-openai:v0.5.0",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: constants.VLLMServer,
			expected:       "localhost:8888/vllm/vllm-openai-cpu:v0.5.0",
		},
		"VLLMServerCPUSkipsWhenImageNameAlreadyCpu": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "vllm/vllm-openai-cpu:v0.5.0",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: constants.VLLMServer,
			expected:       "vllm/vllm-openai-cpu:v0.5.0",
		},
		"VLLMServerCPUSkipsWhenImageHasNoTag": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "vllm/vllm-openai",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: constants.VLLMServer,
			expected:       "vllm/vllm-openai",
		},
		"VLLMServerRuntimeVersionTakesPrecedence": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "vllm/vllm-openai:latest",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: proto.String("v0.5.0"),
			servingRuntime: constants.VLLMServer,
			expected:       "vllm/vllm-openai:v0.5.0",
		},
		"VLLMServerCPURewriteViaAnnotationForCustomRuntime": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "vllm/vllm-openai:latest",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: "my-custom-vllm",
			runtimeAnnotations: map[string]string{
				constants.ServerTypeAnnotationKey: constants.ServerTypeVLLMServer,
			},
			expected: "vllm/vllm-openai-cpu:latest",
		},
		"VLLMServerAnnotationTakesPrecedenceOverRuntimeName": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "vllm/vllm-openai:latest",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: constants.MLServer,
			runtimeAnnotations: map[string]string{
				constants.ServerTypeAnnotationKey: constants.ServerTypeVLLMServer,
			},
			expected: "vllm/vllm-openai-cpu:latest",
		},
		"HuggingFaceServerGPUViaAnnotationForCustomRuntime": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "huggingfaceserver:1.14.0",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						"nvidia.com/gpu": resource.MustParse("1"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: "my-custom-hf",
			runtimeAnnotations: map[string]string{
				constants.ServerTypeAnnotationKey: constants.ServerTypeHuggingFaceServer,
			},
			expected: "huggingfaceserver:1.14.0-gpu",
		},
		"UnknownRuntimeWithoutAnnotationIsLeftAlone": {
			container: &corev1.Container{
				Name:  "kserve-container",
				Image: "vllm/vllm-openai:latest",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			},
			runtimeVersion: nil,
			servingRuntime: "my-custom-vllm",
			expected:       "vllm/vllm-openai:latest",
		},
	}
	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			UpdateImageTag(scenario.container, scenario.runtimeVersion, &scenario.servingRuntime, scenario.runtimeAnnotations)
			if !g.Expect(scenario.container.Image).To(gomega.Equal(scenario.expected)) {
				t.Errorf("got %v, want %v", scenario.container.Image, scenario.expected)
			}
		})
	}
}

func TestGetDeploymentMode(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	scenarios := map[string]struct {
		statusDeploymentMode string
		annotations          map[string]string
		deployConfig         *DeployConfig
		expected             constants.DeploymentModeType
	}{
		"Standard": {
			annotations: map[string]string{
				constants.DeploymentMode: string(constants.Standard),
			},
			deployConfig: &DeployConfig{},
			expected:     constants.Standard,
		},
		"ServerlessDeployment": {
			annotations: map[string]string{
				constants.DeploymentMode: string(constants.Knative),
			},
			deployConfig: &DeployConfig{},
			expected:     constants.Knative,
		},
		"ModelMeshDeployment": {
			annotations: map[string]string{
				constants.DeploymentMode: string(constants.ModelMeshDeployment),
			},
			deployConfig: &DeployConfig{},
			expected:     constants.ModelMeshDeployment,
		},
		"DefaultDeploymentMode": {
			annotations: map[string]string{},
			deployConfig: &DeployConfig{
				DefaultDeploymentMode: string(constants.Knative),
			},
			expected: constants.Knative,
		},
		"LegacyRawDeploymentInStatus": {
			statusDeploymentMode: string(constants.LegacyRawDeployment),
			annotations:          map[string]string{},
			deployConfig:         &DeployConfig{},
			expected:             constants.Standard,
		},
		"LegacyServerlessInStatus": {
			statusDeploymentMode: string(constants.LegacyServerless),
			annotations:          map[string]string{},
			deployConfig:         &DeployConfig{},
			expected:             constants.Knative,
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			deploymentMode := GetDeploymentMode(scenario.statusDeploymentMode, scenario.annotations, scenario.deployConfig)
			if !g.Expect(deploymentMode).To(gomega.Equal(scenario.expected)) {
				t.Errorf("got %v, want %v", deploymentMode, scenario.expected)
			}
		})
	}
}

func TestModelName(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	requestedResource := corev1.ResourceRequirements{
		Limits: corev1.ResourceList{
			"cpu": resource.MustParse("100m"),
		},
		Requests: corev1.ResourceList{
			"cpu": resource.MustParse("90m"),
		},
	}

	scenarios := map[string]struct {
		isvc     InferenceService
		expected string
	}{
		"ModelSpec": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								Container: corev1.Container{
									Image:     "customImage:0.1.0",
									Resources: requestedResource,
								},
							},
						},
					},
				},
			},
			expected: "sklearn",
		},
		"CustomModelName": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn-iris",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://someUri"),
								Container: corev1.Container{
									Args:      []string{"--model_name=sklearn-custom"},
									Resources: requestedResource,
								},
							},
						},
					},
				},
			},
			expected: "sklearn-custom",
		},
		"CustomSpec": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "CustomSpecMMS",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "some-image",
								},
							},
						},
					},
				},
			},
			expected: "CustomSpecMMS",
		},
		"CustomSpecWithModelNameArg": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "Custom",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "some-image",
									Args:  []string{"--model_name=custom-model"},
								},
							},
						},
					},
				},
			},
			expected: "custom-model",
		},
		"ModelSpecWithModelNameEnv": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn-iris-v2",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								Container: corev1.Container{
									Env:       []corev1.EnvVar{{Name: constants.MLServerModelNameEnv, Value: "sklearn-custom"}},
									Resources: requestedResource,
								},
							},
						},
					},
				},
			},
			expected: "sklearn-custom",
		},
		"TransformerWithModelNameArg": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn-iris-transformer",
				},
				Spec: InferenceServiceSpec{
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "some-image",
									Args:  []string{"--model_name=custom-model"},
								},
							},
						},
					},
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								Container: corev1.Container{
									Resources: requestedResource,
								},
							},
						},
					},
				},
			},
			expected: "custom-model",
		},
		"multiple modelname arguments": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},

							PredictorExtensionSpec: PredictorExtensionSpec{
								Container: corev1.Container{
									Image:     "customImage:0.1.0",
									Resources: requestedResource,
									Args:      []string{"--model_name=sklearn", "--model_dir", "/mnt/models", "--model_name", "iris"},
								},
							},
						},
					},
				},
			},
			expected: "iris",
		},
		"modelname argument and value in single string": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},

							PredictorExtensionSpec: PredictorExtensionSpec{
								Container: corev1.Container{
									Image:     "customImage:0.1.0",
									Resources: requestedResource,
									Args:      []string{"--model_dir", "/mnt/models", "--model_name iris"}, // This format is not recognized by the modelserver. So we ignore this format.
								},
							},
						},
					},
				},
			},
			expected: "sklearn",
		},
		"modelname value in separate string": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},

							PredictorExtensionSpec: PredictorExtensionSpec{
								Container: corev1.Container{
									Image:     "customImage:0.1.0",
									Resources: requestedResource,
									Args:      []string{"--model_dir", "/mnt/models", "--model_name", "iris"},
								},
							},
						},
					},
				},
			},
			expected: "iris",
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			res := GetModelName(&scenario.isvc)
			if !g.Expect(res).To(gomega.Equal(scenario.expected)) {
				t.Errorf("got %s, want %s", res, scenario.expected)
			}
		})
	}
}

func TestGetPredictorEndpoint(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	requestedResource := corev1.ResourceRequirements{
		Limits: corev1.ResourceList{
			"cpu": resource.MustParse("100m"),
		},
		Requests: corev1.ResourceList{
			"cpu": resource.MustParse("90m"),
		},
	}
	namespace := "default"

	s := runtime.NewScheme()
	err := v1alpha1.AddToScheme(s)
	if err != nil {
		t.Errorf("Failed to add v1alpha1 to scheme %s", err)
	}
	protocolV1Runtime := &v1alpha1.ServingRuntime{
		TypeMeta: metav1.TypeMeta{},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mocked-v1-runtime",
			Namespace: namespace,
		},
		Spec: v1alpha1.ServingRuntimeSpec{
			ProtocolVersions: []constants.InferenceServiceProtocol{"v1"},
		},
	}
	protocolV2Runtime := &v1alpha1.ServingRuntime{
		TypeMeta: metav1.TypeMeta{},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mocked-v2-runtime",
			Namespace: namespace,
		},
		Spec: v1alpha1.ServingRuntimeSpec{
			ProtocolVersions: []constants.InferenceServiceProtocol{"v2"},
		},
	}
	mockClient := fake.NewClientBuilder().WithScheme(s).WithObjects(protocolV1Runtime, protocolV2Runtime).Build()

	scenarios := map[string]struct {
		isvc        InferenceService
		expectedUrl string
		expectedErr types.GomegaMatcher
	}{
		"MMSPredictor": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								Container: corev1.Container{
									Image:     "customImage:0.1.0",
									Resources: requestedResource,
								},
							},
						},
					},
				},
				Status: InferenceServiceStatus{
					Address: &knativeV1.Addressable{
						URL: &apis.URL{
							Scheme: "http",
							Host:   "sklearn-predictor.default.svc.cluster.local",
						},
					},
				},
			},
			expectedUrl: "http://sklearn-predictor.default.svc.cluster.local",
			expectedErr: gomega.BeNil(),
		},
		"DefaultProtocol": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("s3://test"),
							},
						},
					},
				},
				Status: InferenceServiceStatus{
					Address: &knativeV1.Addressable{
						URL: &apis.URL{
							Scheme: "http",
							Host:   "sklearn-predictor.default.svc.cluster.local",
						},
					},
				},
			},
			expectedUrl: "http://sklearn-predictor.default.svc.cluster.local/v1/models/sklearn:predict",
			expectedErr: gomega.BeNil(),
		},
		"DefaultProtocolVersionWithTransformer": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("s3://test"),
							},
						},
					},
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "kserve/transformer:1.0",
								},
							},
						},
					},
				},
				Status: InferenceServiceStatus{
					Address: &knativeV1.Addressable{
						URL: &apis.URL{
							Scheme: "http",
							Host:   "sklearn-transformer.default.svc.cluster.local",
						},
					},
				},
			},
			expectedUrl: "http://sklearn-transformer.default.svc.cluster.local/v1/models/sklearn:predict",
			expectedErr: gomega.BeNil(),
		},
		"ProtocolSpecified": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI:      proto.String("s3://test"),
								ProtocolVersion: (*constants.InferenceServiceProtocol)(proto.String(string(constants.ProtocolV2))),
							},
						},
					},
				},
				Status: InferenceServiceStatus{
					Address: &knativeV1.Addressable{
						URL: &apis.URL{
							Scheme: "http",
							Host:   "sklearn-predictor.default.svc.cluster.local",
						},
					},
				},
			},
			expectedUrl: "http://sklearn-predictor.default.svc.cluster.local/v2/models/sklearn/infer",
			expectedErr: gomega.BeNil(),
		},
		"ProtocolSpecifiedWithTransformer": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("s3://test"),
							},
						},
					},
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "kserve/transformer:1.0",
									Env: []corev1.EnvVar{
										{
											Name:  constants.CustomSpecProtocolEnvVarKey,
											Value: string(constants.ProtocolV2),
										},
									},
								},
							},
						},
					},
				},
				Status: InferenceServiceStatus{
					Address: &knativeV1.Addressable{
						URL: &apis.URL{
							Scheme: "http",
							Host:   "sklearn-transformer.default.svc.cluster.local",
						},
					},
				},
			},
			expectedUrl: "http://sklearn-transformer.default.svc.cluster.local/v2/models/sklearn/infer",
			expectedErr: gomega.BeNil(),
		},
		"CustomModel": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn-iris",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:      constants.InferenceServiceContainerName,
									Image:     "kserve/custom-image:1.0",
									Args:      []string{"--model_name=sklearn-custom"},
									Resources: requestedResource,
									Env: []corev1.EnvVar{
										{
											Name:  constants.CustomSpecProtocolEnvVarKey,
											Value: string(constants.ProtocolV2),
										},
										{
											Name:  constants.CustomSpecStorageUriEnvVarKey,
											Value: "s3://test",
										},
										{
											Name:  constants.CustomSpecMultiModelServerEnvVarKey,
											Value: strconv.FormatBool(false),
										},
									},
								},
							},
						},
					},
				},
				Status: InferenceServiceStatus{
					Address: &knativeV1.Addressable{
						URL: &apis.URL{
							Scheme: "http",
							Host:   "sklearn-predictor.default.svc.cluster.local",
						},
					},
				},
			},
			expectedUrl: "http://sklearn-predictor.default.svc.cluster.local/v2/models/sklearn-custom/infer",
			expectedErr: gomega.BeNil(),
		},
		"IsvcIsNotReady": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sklearn",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("s3://test"),
							},
						},
					},
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Name:  constants.InferenceServiceContainerName,
									Image: "kserve/transformer:1.0",
									Env: []corev1.EnvVar{
										{
											Name:  constants.CustomSpecProtocolEnvVarKey,
											Value: string(constants.ProtocolV2),
										},
									},
								},
							},
						},
					},
				},
				Status: InferenceServiceStatus{
					Address: &knativeV1.Addressable{
						URL: nil,
					},
				},
			},
			expectedUrl: "",
			expectedErr: gomega.MatchError("service sklearn is not ready"),
		},
		"NoProtocolWithRuntimeProtocolV1": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "sklearn",
					Namespace: namespace,
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							Runtime: ptr.To("mocked-v1-runtime"),
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("s3://test"),
							},
						},
					},
				},
				Status: InferenceServiceStatus{
					Address: &knativeV1.Addressable{
						URL: &apis.URL{
							Scheme: "http",
							Host:   "sklearn-predictor.default.svc.cluster.local",
						},
					},
				},
			},
			expectedUrl: "http://sklearn-predictor.default.svc.cluster.local/v1/models/sklearn:predict",
			expectedErr: gomega.BeNil(),
		},
		"NoProtocolWithRuntimeProtocolV2": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "sklearn",
					Namespace: namespace,
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							Runtime: ptr.To("mocked-v2-runtime"),
							ModelFormat: ModelFormat{
								Name: "sklearn",
							},
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("s3://test"),
							},
						},
					},
				},
				Status: InferenceServiceStatus{
					Address: &knativeV1.Addressable{
						URL: &apis.URL{
							Scheme: "http",
							Host:   "sklearn-predictor.default.svc.cluster.local",
						},
					},
				},
			},
			expectedUrl: "http://sklearn-predictor.default.svc.cluster.local/v2/models/sklearn/infer",
			expectedErr: gomega.BeNil(),
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			res, err := GetPredictorEndpoint(t.Context(), mockClient, &scenario.isvc)
			g.Expect(err).To(scenario.expectedErr)
			if !g.Expect(res).To(gomega.Equal(scenario.expectedUrl)) {
				t.Errorf("got %s, want %s", res, scenario.expectedUrl)
			}
		})
	}
}

func TestValidateStorageURIForDefaultStorageInitializer(t *testing.T) {
	validUris := []string{
		"https://kfserving.blob.core.windows.net/triton/simple_string/",
		"https://kfserving.blob.core.windows.net/triton/simple_string",
		"https://kfserving.blob.core.windows.net/triton/",
		"https://kfserving.blob.core.windows.net/triton",
		"https://raw.githubusercontent.com/someOrg/someRepo/model.tar.gz",
		"http://raw.githubusercontent.com/someOrg/someRepo/model.tar.gz",
		"hdfs://",
		"webhdfs://",
		"oci+native://ghcr.io/kserve/oci-native-test-fixture:v1",
		"oci+fetch://ghcr.io/kserve/oci-fetch-test-fixture:v1",
		"oci+csi://registry.example.com/kserve/oci-csi-test-fixture:v1",
		"some/relative/path",
		"/",
		"foo",
		"",
	}
	s := runtime.NewScheme()
	err := v1alpha1.AddToScheme(s)
	if err != nil {
		t.Errorf("Failed to add v1alpha1 to scheme %s", err)
	}
	mockClient := fake.NewClientBuilder().WithScheme(s).Build()
	for _, uri := range validUris {
		if err := ValidateStorageURI(t.Context(), &uri, mockClient); err != nil {
			t.Errorf("%q validation failed: %s", uri, err)
		}
	}
}

func TestValidateStorageURIRejectsInternalHTTP(t *testing.T) {
	for _, uri := range []string{
		"http://127.0.0.1/model",
		"http://169.254.169.254/latest/meta-data",
		"https://kubernetes.default.svc/api",
	} {
		t.Run(uri, func(t *testing.T) {
			if err := ValidateStorageURI(t.Context(), &uri, nil); err == nil {
				t.Fatal("expected internal HTTP storage URI to be rejected")
			}
		})
	}
}

func TestValidateStorageURIForCustomPrefix(t *testing.T) {
	invalidUris := []string{
		"custom://custom.com/model",
	}
	s := runtime.NewScheme()
	err := v1alpha1.AddToScheme(s)
	if err != nil {
		t.Errorf("Failed to add v1alpha1 to scheme %s", err)
	}
	mockClient := fake.NewClientBuilder().WithScheme(s).Build()
	for _, uri := range invalidUris {
		if err := ValidateStorageURI(t.Context(), &uri, mockClient); err == nil {
			t.Errorf("%q validation failed: error expected", uri)
		}
	}
}

func TestValidateStorageURIForDefaultStorageInitializerCRD(t *testing.T) {
	customSpec := v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "custom",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Image: "kserve/storage-initializer:latest",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("200Mi"),
					},
				},
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{{Prefix: "custom://"}},
			WorkloadType:        v1alpha1.InitContainer,
		},
	}

	storageContainerSpecs := &v1alpha1.ClusterStorageContainerList{
		Items: []v1alpha1.ClusterStorageContainer{customSpec},
	}
	validUris := []string{
		"custom://custom.com/model/",
	}
	s := runtime.NewScheme()
	err := v1alpha1.AddToScheme(s)
	if err != nil {
		t.Errorf("Failed to add v1alpha1 to scheme %s", err)
	}
	mockClient := fake.NewClientBuilder().WithLists(storageContainerSpecs).WithScheme(s).Build()
	for _, uri := range validUris {
		if err := ValidateStorageURI(t.Context(), &uri, mockClient); err != nil {
			t.Errorf("%q validation failed: %s", uri, err)
		}
	}
}

func TestAddEnvVarToPodSpec(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		pod                 *corev1.Pod
		targetContainerName string
		envName             string
		envValue            string
		expectedPodSpec     *corev1.PodSpec
		expectedErr         gomega.OmegaMatcher
	}{
		"addNewEnv": {
			targetContainerName: "test-container",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-pod",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "test-container",
							Env: []corev1.EnvVar{
								{
									Name:  "EXISTING_VAR",
									Value: "existing_value",
								},
							},
						},
					},
				},
			},
			envName:  "NEW_ENV",
			envValue: "new_value",
			expectedPodSpec: &corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name: "test-container",
						Env: []corev1.EnvVar{
							{
								Name:  "EXISTING_VAR",
								Value: "existing_value",
							},
							{
								Name:  "NEW_ENV",
								Value: "new_value",
							},
						},
					},
				},
			},
			expectedErr: gomega.BeNil(),
		},
		"updateExistingEnv": {
			targetContainerName: "test-container",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-pod",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "test-container",
							Env: []corev1.EnvVar{
								{
									Name:  "EXISTING_VAR",
									Value: "existing_value",
								},
							},
						},
					},
				},
			},
			envName:  "EXISTING_VAR",
			envValue: "updated_value",
			expectedPodSpec: &corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name: "test-container",
						Env: []corev1.EnvVar{
							{
								Name:  "EXISTING_VAR",
								Value: "updated_value",
							},
						},
					},
				},
			},
			expectedErr: gomega.BeNil(),
		},
		"updateExistingEnvWithSpecificContainer": {
			targetContainerName: "target-container",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-pod",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "target-container",
							Env: []corev1.EnvVar{
								{
									Name:  "EXISTING_VAR",
									Value: "existing_value",
								},
							},
						},
						{
							Name: "test-container",
							Env: []corev1.EnvVar{
								{
									Name:  "EXISTING_VAR",
									Value: "existing_value",
								},
							},
						},
					},
				},
			},
			envName:  "EXISTING_VAR",
			envValue: "updated_value",
			expectedPodSpec: &corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name: "target-container",
						Env: []corev1.EnvVar{
							{
								Name:  "EXISTING_VAR",
								Value: "updated_value",
							},
						},
					},
					{
						Name: "test-container",
						Env: []corev1.EnvVar{
							{
								Name:  "EXISTING_VAR",
								Value: "existing_value",
							},
						},
					},
				},
			},
			expectedErr: gomega.BeNil(),
		},
		"addNewEnvWithSpecificContainer": {
			targetContainerName: "target-container",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-pod",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "target-container",
							Env: []corev1.EnvVar{
								{
									Name:  "EXISTING_VAR",
									Value: "existing_value",
								},
							},
						},
						{
							Name: "test-container",
							Env: []corev1.EnvVar{
								{
									Name:  "EXISTING_VAR",
									Value: "existing_value",
								},
							},
						},
					},
				},
			},
			envName:  "NEW_ENV",
			envValue: "new_value",
			expectedPodSpec: &corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name: "target-container",
						Env: []corev1.EnvVar{
							{
								Name:  "EXISTING_VAR",
								Value: "existing_value",
							},
							{
								Name:  "NEW_ENV",
								Value: "new_value",
							},
						},
					},
					{
						Name: "test-container",
						Env: []corev1.EnvVar{
							{
								Name:  "EXISTING_VAR",
								Value: "existing_value",
							},
						},
					},
				},
			},
			expectedErr: gomega.BeNil(),
		},
		"AddEnvToWrongContainer": {
			targetContainerName: "test-container",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-pod",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "wrong-container",
							Env: []corev1.EnvVar{
								{
									Name:  "EXISTING_VAR",
									Value: "existing_value",
								},
							},
						},
					},
				},
			},
			envName:  "EXISTING_VAR",
			envValue: "updated_value",
			expectedPodSpec: &corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name: "test-container",
						Env: []corev1.EnvVar{
							{
								Name:  "EXISTING_VAR",
								Value: "existing_value",
							},
						},
					},
				},
			},
			expectedErr: gomega.Equal(errors.New("target container(test-container) does not exist")),
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			err := AddEnvVarToPodSpec(&scenario.pod.Spec, scenario.targetContainerName, scenario.envName, scenario.envValue)
			g.Expect(err).To(scenario.expectedErr)
			g.Expect(scenario.pod.Spec.Containers[0].Env).Should(gomega.Equal(scenario.expectedPodSpec.Containers[0].Env))
		})
	}
}

func TestMergeServingRuntimeAndInferenceServiceSpecs(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		srContainers        []corev1.Container
		isvcContainer       corev1.Container
		isvc                *InferenceService
		targetContainerName string
		srPodSpec           v1alpha1.ServingRuntimePodSpec
		isvcPodSpec         PodSpec
		expectedContainer   *corev1.Container
		expectedPodSpec     *corev1.PodSpec
		expectedErr         gomega.OmegaMatcher
	}{
		"Merge container when there is no target container": {
			srContainers: []corev1.Container{
				{Name: "containerA"},
			},
			isvcContainer:       corev1.Container{Name: "containerA"},
			isvc:                &InferenceService{},
			targetContainerName: "containerA",
			srPodSpec:           v1alpha1.ServingRuntimePodSpec{},
			isvcPodSpec:         PodSpec{},
			expectedContainer:   &corev1.Container{Name: "containerA"},
			expectedPodSpec:     &corev1.PodSpec{},
			expectedErr:         gomega.BeNil(),
		},
		"Merge container when there is target container": {
			srContainers: []corev1.Container{
				{Name: "containerA"},
			},
			isvcContainer: corev1.Container{
				Name: "containerA",
				Env:  []corev1.EnvVar{{Name: "test", Value: "test"}},
			},
			isvc:                &InferenceService{},
			targetContainerName: "containerA",
			srPodSpec:           v1alpha1.ServingRuntimePodSpec{},
			isvcPodSpec:         PodSpec{},
			expectedContainer: &corev1.Container{
				Name: "containerA",
				Env:  []corev1.EnvVar{{Name: "test", Value: "test"}},
			},
			expectedPodSpec: &corev1.PodSpec{},
			expectedErr:     gomega.BeNil(),
		},
		"Return error when invalid container name": {
			srContainers:        []corev1.Container{{Name: "containerA"}},
			isvcContainer:       corev1.Container{Name: "containerB"},
			isvc:                &InferenceService{},
			targetContainerName: "nonExistentContainer",
			srPodSpec:           v1alpha1.ServingRuntimePodSpec{},
			isvcPodSpec:         PodSpec{},
			expectedContainer:   nil,
			expectedPodSpec:     nil,
			expectedErr:         gomega.HaveOccurred(),
		},
		"Merge podSpec when there is target container": {
			srContainers: []corev1.Container{
				{Name: "containerA"},
			},
			isvcContainer:       corev1.Container{Name: "containerA"},
			isvc:                &InferenceService{},
			targetContainerName: "containerA",
			srPodSpec:           v1alpha1.ServingRuntimePodSpec{Containers: []corev1.Container{{Name: "containerA", Env: []corev1.EnvVar{{Name: "original", Value: "original"}}}}},
			isvcPodSpec:         PodSpec{Containers: []corev1.Container{{Name: "containerA", Env: []corev1.EnvVar{{Name: "test", Value: "test"}}}}},
			expectedContainer:   &corev1.Container{Name: "containerA"},
			expectedPodSpec:     &corev1.PodSpec{Containers: []corev1.Container{{Name: "containerA", Env: []corev1.EnvVar{{Name: "original", Value: "original"}, {Name: "test", Value: "test"}}}}},
			expectedErr:         gomega.BeNil(),
		},
		"Merge podSpec when there is no target container": {
			srContainers: []corev1.Container{
				{Name: "containerA"},
			},
			isvcContainer:       corev1.Container{Name: "containerA"},
			isvc:                &InferenceService{},
			targetContainerName: "containerA",
			srPodSpec:           v1alpha1.ServingRuntimePodSpec{Containers: []corev1.Container{{Name: "containerA", Env: []corev1.EnvVar{{Name: "original", Value: "original"}}}}},
			isvcPodSpec:         PodSpec{Containers: []corev1.Container{{Name: "containerB", Env: []corev1.EnvVar{{Name: "test", Value: "test"}}}}},
			expectedContainer:   &corev1.Container{Name: "containerA"},
			expectedPodSpec:     &corev1.PodSpec{Containers: []corev1.Container{{Name: "containerA", Env: []corev1.EnvVar{{Name: "original", Value: "original"}}}}},
			expectedErr:         gomega.BeNil(),
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			index, mergedContainer, mergedPodSpec, err := MergeServingRuntimeAndInferenceServiceSpecs(
				scenario.srContainers,
				scenario.isvcContainer,
				scenario.isvc,
				scenario.targetContainerName,
				scenario.srPodSpec,
				scenario.isvcPodSpec,
			)

			if scenario.expectedErr == gomega.BeNil() {
				g.Expect(index).To(gomega.Equal(0))
				g.Expect(err).To(scenario.expectedErr)
				g.Expect(mergedContainer).To(gomega.Equal(scenario.expectedContainer))
				g.Expect(mergedPodSpec).To(gomega.Equal(scenario.expectedPodSpec))
			} else {
				g.Expect(index).NotTo(gomega.Equal(-1))
				g.Expect(err).To(scenario.expectedErr)
			}
		})
	}
}

func TestSortPodsByCreatedTimestampDescIsDeterministic(t *testing.T) {
	// CreationTimestamp is serialized as RFC3339, so replicas of the same
	// ReplicaSet share it to the second. The cache lists pods in random map
	// order, so an unstable sort with a timestamp-only comparator would hand
	// callers a different Items[0] on every reconcile.
	sameSecond := metav1.NewTime(time.Date(2026, 8, 14, 10, 0, 0, 0, time.UTC))
	older := metav1.NewTime(sameSecond.Add(-time.Minute))

	pods := []corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "predictor-xyz-1", CreationTimestamp: sameSecond}},
		{ObjectMeta: metav1.ObjectMeta{Name: "predictor-xyz-2", CreationTimestamp: sameSecond}},
		{ObjectMeta: metav1.ObjectMeta{Name: "predictor-xyz-3", CreationTimestamp: sameSecond}},
		{ObjectMeta: metav1.ObjectMeta{Name: "predictor-abc-0", CreationTimestamp: older}},
	}

	// Feeding the same set in two opposite orders is enough: a comparator that
	// leaves ties unordered carries the input order through to the output, so
	// the two runs disagree. Fixed inputs keep a CI failure reproducible.
	reversed := slices.Clone(pods)
	slices.Reverse(reversed)

	for name, input := range map[string][]corev1.Pod{"forward": pods, "reversed": reversed} {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			list := &corev1.PodList{Items: slices.Clone(input)}

			sortPodsByCreatedTimestampDesc(list)

			names := make([]string, 0, len(list.Items))
			for _, p := range list.Items {
				names = append(names, p.Name)
			}
			g.Expect(names).To(gomega.Equal([]string{
				"predictor-xyz-1", "predictor-xyz-2", "predictor-xyz-3", "predictor-abc-0",
			}))
		})
	}
}
