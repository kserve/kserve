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

package v1beta1

import (
	"strconv"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/constants"

	"github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestInferenceServiceDefaults(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	defaultResource := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("1"),
		corev1.ResourceMemory: resource.MustParse("2Gi"),
	}
	scenarios := map[string]struct {
		config       *InferenceServicesConfig
		deployConfig *DeployConfig
		isvc         InferenceService
		runtime      string
		matcher      map[string]types.GomegaMatcher
	}{
		"Knative": {
			config: &InferenceServicesConfig{
				Explainers: ExplainersConfig{
					ARTExplainer: ExplainerConfig{
						ContainerImage:      "art",
						DefaultImageVersion: "v0.4.0",
					},
				},
				Resource: ResourceConfig{
					CPULimit:      "1",
					MemoryLimit:   "2Gi",
					CPURequest:    "1",
					MemoryRequest: "2Gi",
				},
			},
			deployConfig: &DeployConfig{
				DefaultDeploymentMode: string(constants.Knative),
			},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Env: []corev1.EnvVar{
										{
											Name:  "STORAGE_URI",
											Value: "s3://transformer",
										},
									},
								},
							},
						},
					},
					Explainer: &ExplainerSpec{
						ART: &ARTExplainerSpec{
							ExplainerExtensionSpec: ExplainerExtensionSpec{
								StorageURI: "gs://testbucket/testmodel",
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"Annotations": gomega.HaveKeyWithValue(constants.ModelFormatAnnotationKey, constants.SupportedModelTensorflow),
			},
		},
		"When annotations is nil in raw deployment": {
			config: &InferenceServicesConfig{
				Explainers: ExplainersConfig{
					ARTExplainer: ExplainerConfig{
						ContainerImage:      "art",
						DefaultImageVersion: "v0.4.0",
					},
				},
				Resource: ResourceConfig{
					CPULimit:      "1",
					MemoryLimit:   "2Gi",
					CPURequest:    "1",
					MemoryRequest: "2Gi",
				},
			},
			deployConfig: &DeployConfig{
				DefaultDeploymentMode: string(constants.Standard),
			},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Env: []corev1.EnvVar{
										{
											Name:  "STORAGE_URI",
											Value: "s3://transformer",
										},
									},
								},
							},
						},
					},
					Explainer: &ExplainerSpec{
						ART: &ARTExplainerSpec{
							ExplainerExtensionSpec: ExplainerExtensionSpec{
								StorageURI: "gs://testbucket/testmodel",
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"Annotations": gomega.Equal(map[string]string{
					constants.DeploymentMode:           string(constants.Standard),
					constants.ModelFormatAnnotationKey: constants.SupportedModelTensorflow,
				}),
			},
		},
		"ONNX": {
			config: &InferenceServicesConfig{
				Explainers: ExplainersConfig{
					ARTExplainer: ExplainerConfig{
						ContainerImage:      "art",
						DefaultImageVersion: "v0.4.0",
					},
				},
				Resource: ResourceConfig{
					CPULimit:      "1",
					MemoryLimit:   "2Gi",
					CPURequest:    "1",
					MemoryRequest: "2Gi",
				},
			},
			deployConfig: &DeployConfig{
				DefaultDeploymentMode: string(constants.Knative),
			},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						ONNX: &ONNXRuntimeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Env: []corev1.EnvVar{
										{
											Name:  "STORAGE_URI",
											Value: "s3://transformer",
										},
									},
								},
							},
						},
					},
					Explainer: &ExplainerSpec{
						ART: &ARTExplainerSpec{
							ExplainerExtensionSpec: ExplainerExtensionSpec{
								StorageURI: "gs://testbucket/testmodel",
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"Annotations": gomega.HaveKeyWithValue(constants.ModelFormatAnnotationKey, constants.SupportedModelONNX),
			},
		},
		"PMML": {
			config: &InferenceServicesConfig{
				Explainers: ExplainersConfig{
					ARTExplainer: ExplainerConfig{
						ContainerImage:      "art",
						DefaultImageVersion: "v0.4.0",
					},
				},
				Resource: ResourceConfig{
					CPULimit:      "1",
					MemoryLimit:   "2Gi",
					CPURequest:    "1",
					MemoryRequest: "2Gi",
				},
			},
			deployConfig: &DeployConfig{
				DefaultDeploymentMode: string(constants.Knative),
			},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PMML: &PMMLSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Env: []corev1.EnvVar{
										{
											Name:  "STORAGE_URI",
											Value: "s3://transformer",
										},
									},
								},
							},
						},
					},
					Explainer: &ExplainerSpec{
						ART: &ARTExplainerSpec{
							ExplainerExtensionSpec: ExplainerExtensionSpec{
								StorageURI: "gs://testbucket/testmodel",
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"Annotations": gomega.HaveKeyWithValue(constants.ModelFormatAnnotationKey, constants.SupportedModelPMML),
			},
		},
		"Paddle": {
			config: &InferenceServicesConfig{
				Explainers: ExplainersConfig{
					ARTExplainer: ExplainerConfig{
						ContainerImage:      "art",
						DefaultImageVersion: "v0.4.0",
					},
				},
				Resource: ResourceConfig{
					CPULimit:      "1",
					MemoryLimit:   "2Gi",
					CPURequest:    "1",
					MemoryRequest: "2Gi",
				},
			},
			deployConfig: &DeployConfig{
				DefaultDeploymentMode: string(constants.Knative),
			},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Paddle: &PaddleServerSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Env: []corev1.EnvVar{
										{
											Name:  "STORAGE_URI",
											Value: "s3://transformer",
										},
									},
								},
							},
						},
					},
					Explainer: &ExplainerSpec{
						ART: &ARTExplainerSpec{
							ExplainerExtensionSpec: ExplainerExtensionSpec{
								StorageURI: "gs://testbucket/testmodel",
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"Annotations": gomega.HaveKeyWithValue(constants.ModelFormatAnnotationKey, constants.SupportedModelPaddle),
			},
		},
	}

	for _, scenario := range scenarios {
		resources := corev1.ResourceRequirements{Requests: defaultResource, Limits: defaultResource}
		scenario.isvc.Spec.DeepCopy()
		scenario.isvc.DefaultInferenceService(scenario.config, scenario.deployConfig, nil, nil, nil)

		g.Expect(scenario.isvc.Spec.Predictor.Tensorflow).To(gomega.BeNil())
		g.Expect(scenario.isvc.Spec.Predictor.ONNX).To(gomega.BeNil())
		g.Expect(scenario.isvc.Spec.Predictor.PMML).To(gomega.BeNil())
		g.Expect(scenario.isvc.Spec.Predictor.Paddle).To(gomega.BeNil())
		g.Expect(scenario.isvc.ObjectMeta.Annotations).To(scenario.matcher["Annotations"])
		g.Expect(scenario.isvc.Spec.Predictor.Model).NotTo(gomega.BeNil())
		g.Expect(scenario.isvc.Spec.Transformer.PodSpec.Containers[0].Resources).To(gomega.Equal(resources))
		g.Expect(*scenario.isvc.Spec.Explainer.ART.RuntimeVersion).To(gomega.Equal("v0.4.0"))
		g.Expect(scenario.isvc.Spec.Explainer.ART.Resources).To(gomega.Equal(resources))
	}
}

func TestCustomPredictorDefaultsConfig(t *testing.T) {
	expectedResource := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("2"),
		corev1.ResourceMemory: resource.MustParse("4Gi"),
	}
	g := gomega.NewGomegaWithT(t)
	config := &InferenceServicesConfig{
		Explainers: ExplainersConfig{
			ARTExplainer: ExplainerConfig{
				ContainerImage:      "art",
				DefaultImageVersion: "v0.4.0",
			},
		},
		Resource: ResourceConfig{
			CPULimit:      "2",
			MemoryLimit:   "4Gi",
			CPURequest:    "2",
			MemoryRequest: "4Gi",
		},
	}
	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}
	isvc := InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo",
			Namespace: "default",
		},
		Spec: InferenceServiceSpec{
			Predictor: PredictorSpec{
				PodSpec: PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  "STORAGE_URI",
									Value: "s3://transformer",
								},
							},
						},
					},
				},
			},
		},
	}
	resources := corev1.ResourceRequirements{Requests: expectedResource, Limits: expectedResource}
	isvc.Spec.DeepCopy()
	isvc.DefaultInferenceService(config, deployConfig, nil, nil, nil)
	g.Expect(isvc.Spec.Predictor.PodSpec.Containers[0].Resources).To(gomega.Equal(resources))

	isvcWithoutContainerName := InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo",
			Namespace: "default",
		},
		Spec: InferenceServiceSpec{
			Predictor: PredictorSpec{
				PodSpec: PodSpec{
					Containers: []corev1.Container{
						{
							Env: []corev1.EnvVar{
								{
									Name:  "STORAGE_URI",
									Value: "s3://transformer",
								},
							},
						},
					},
				},
			},
		},
	}
	isvcWithoutContainerName.Spec.DeepCopy()
	isvcWithoutContainerName.DefaultInferenceService(config, deployConfig, nil, nil, nil)
	g.Expect(isvcWithoutContainerName.Spec.Predictor.PodSpec.Containers[0].Resources).To(gomega.Equal(resources))
}

func TestInferenceServiceDefaultsModelMeshAnnotation(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	config := &InferenceServicesConfig{}
	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}
	isvc := InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "foo",
			Namespace: "default",
			Annotations: map[string]string{
				constants.DeploymentMode: string(constants.ModelMeshDeployment),
			},
		},
		Spec: InferenceServiceSpec{
			Predictor: PredictorSpec{
				Tensorflow: &TFServingSpec{
					PredictorExtensionSpec: PredictorExtensionSpec{
						StorageURI: proto.String("gs://testbucket/testmodel"),
					},
				},
			},
		},
	}
	isvc.Spec.DeepCopy()
	isvc.DefaultInferenceService(config, deployConfig, nil, nil, nil)
	g.Expect(isvc.Spec.Predictor.Model).To(gomega.BeNil())
	g.Expect(isvc.Spec.Predictor.Tensorflow).ToNot(gomega.BeNil())
}

func TestRuntimeDefaults(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}
	scenarios := map[string]struct {
		config     *InferenceServicesConfig
		isvc       InferenceService
		runtime    string
		serverType string
		matcher    types.GomegaMatcher
	}{
		"PyTorch": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PyTorch: &TorchServeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			runtime:    constants.TorchServe,
			serverType: constants.ServerTypeTorchServe,
			matcher:    gomega.Equal(constants.ProtocolV1),
		},
		"Triton": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Triton: &TritonSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			runtime:    constants.TritonServer,
			serverType: constants.ServerTypeTritonServer,
			matcher:    gomega.Equal(constants.ProtocolV2),
		},
		"MlServer": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						XGBoost: &XGBoostSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			runtime:    constants.MLServer,
			serverType: constants.ServerTypeMLServer,
			matcher:    gomega.Equal(constants.ProtocolV2),
		},
	}
	for name, scenario := range scenarios {
		scenario.isvc.DefaultInferenceService(scenario.config, deployConfig, nil, nil, nil)
		scenario.isvc.Spec.Predictor.Model.Runtime = &scenario.runtime
		// Create mock runtime annotations with serverType
		runtimeAnnotations := map[string]string{
			constants.ServerTypeAnnotationKey: scenario.serverType,
		}
		scenario.isvc.SetRuntimeDefaults(runtimeAnnotations)
		g.Expect(scenario.isvc.Spec.Predictor.Model).ToNot(gomega.BeNil())
		switch name {
		case "PyTorch":
			g.Expect(scenario.isvc.Spec.Predictor.PyTorch).To(gomega.BeNil())

		case "Triton":
			g.Expect(scenario.isvc.Spec.Predictor.Triton).To(gomega.BeNil())

		case "MlServer":
			g.Expect(scenario.isvc.Spec.Predictor.XGBoost).To(gomega.BeNil())
		}
		g.Expect(*scenario.isvc.Spec.Predictor.Model.ProtocolVersion).To(scenario.matcher)
	}
}

func TestTorchServeDefaults(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}
	protocolVersion := constants.ProtocolV2
	scenarios := map[string]struct {
		config  *InferenceServicesConfig
		isvc    InferenceService
		matcher types.GomegaMatcher
	}{
		"pytorch with protocol version 2": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PyTorch: &TorchServeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI:      proto.String("gs://testbucket/testmodel"),
								ProtocolVersion: &protocolVersion,
							},
						},
					},
				},
			},
			matcher: gomega.HaveKeyWithValue(constants.ServiceEnvelope, constants.ServiceEnvelopeKServeV2),
		},
		"pytorch with labels": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Labels: map[string]string{
						"Purpose": "Testing",
					},
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PyTorch: &TorchServeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			matcher: gomega.HaveKeyWithValue("Purpose", "Testing"),
		},
	}
	runtime := constants.TorchServe
	for _, scenario := range scenarios {
		scenario.isvc.DefaultInferenceService(scenario.config, deployConfig, nil, nil, nil)
		scenario.isvc.Spec.Predictor.Model.Runtime = &runtime
		scenario.isvc.SetTorchServeDefaults()
		g.Expect(scenario.isvc.Spec.Predictor.Model).ToNot(gomega.BeNil())
		g.Expect(scenario.isvc.Spec.Predictor.PyTorch).To(gomega.BeNil())
		g.Expect(scenario.isvc.ObjectMeta.Labels).To(scenario.matcher)
	}
}

func TestSetTritonDefaults(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}
	scenarios := map[string]struct {
		config  *InferenceServicesConfig
		isvc    InferenceService
		matcher types.GomegaMatcher
	}{
		"Storage URI is nil": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Triton: &TritonSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{},
						},
					},
				},
			},
			matcher: gomega.ContainElement("--model-control-mode=explicit"),
		},
		"Default Protocol": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{
							ModelFormat:            ModelFormat{Name: "triton"},
							PredictorExtensionSpec: PredictorExtensionSpec{},
						},
					},
				},
			},
			matcher: gomega.ContainElement("--model-control-mode=explicit"),
		},
	}
	runtime := constants.TritonServer
	for _, scenario := range scenarios {
		scenario.isvc.DefaultInferenceService(scenario.config, deployConfig, nil, nil, nil)
		scenario.isvc.Spec.Predictor.Model.Runtime = &runtime
		scenario.isvc.SetTritonDefaults()
		g.Expect(scenario.isvc.Spec.Predictor.Model).ToNot(gomega.BeNil())
		g.Expect(*scenario.isvc.Spec.Predictor.Model.ProtocolVersion).To(gomega.Equal(constants.ProtocolV2))
		g.Expect(scenario.isvc.Spec.Predictor.Triton).To(gomega.BeNil())
		g.Expect(scenario.isvc.Spec.Predictor.Model.Args).To(scenario.matcher)
	}
}

func TestMlServerDefaults(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}
	scenarios := map[string]struct {
		config  *InferenceServicesConfig
		isvc    InferenceService
		matcher map[string]types.GomegaMatcher
	}{
		"Storage URI is nil": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						SKLearn: &SKLearnSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"env": gomega.ContainElement(corev1.EnvVar{
					Name:  constants.MLServerLoadModelsStartupEnv,
					Value: strconv.FormatBool(false),
				}),
				"protocolVersion": gomega.Equal(constants.ProtocolV2),
				"labels":          gomega.HaveKeyWithValue(constants.ModelClassLabel, constants.MLServerModelClassSKLearn),
			},
		},
		"XGBoost model": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						XGBoost: &XGBoostSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"env": gomega.ContainElement(
					corev1.EnvVar{
						Name:  constants.MLServerModelURIEnv,
						Value: constants.DefaultModelLocalMountPath,
					}),
				"protocolVersion": gomega.Equal(constants.ProtocolV2),
				"labels":          gomega.HaveKeyWithValue(constants.ModelClassLabel, constants.MLServerModelClassXGBoost),
			},
		},
		"LightGBM model": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						LightGBM: &LightGBMSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"env": gomega.ContainElement(
					corev1.EnvVar{
						Name:  constants.MLServerModelURIEnv,
						Value: constants.DefaultModelLocalMountPath,
					}),
				"protocolVersion": gomega.Equal(constants.ProtocolV2),
				"labels":          gomega.HaveKeyWithValue(constants.ModelClassLabel, constants.MLServerModelClassLightGBM),
			},
		},
		"LightGBM model with labels": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Labels: map[string]string{
						"Purpose": "Testing",
					},
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						LightGBM: &LightGBMSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"env": gomega.ContainElement(
					corev1.EnvVar{
						Name:  constants.MLServerModelURIEnv,
						Value: constants.DefaultModelLocalMountPath,
					}),
				"protocolVersion": gomega.Equal(constants.ProtocolV2),
				"labels":          gomega.And(gomega.HaveKeyWithValue("Purpose", "Testing"), gomega.HaveKeyWithValue(constants.ModelClassLabel, constants.MLServerModelClassLightGBM)),
			},
		},
	}
	runtime := constants.MLServer
	for _, scenario := range scenarios {
		scenario.isvc.DefaultInferenceService(scenario.config, deployConfig, nil, nil, nil)
		scenario.isvc.Spec.Predictor.Model.Runtime = &runtime
		scenario.isvc.SetMlServerDefaults()
		g.Expect(scenario.isvc.Spec.Predictor.Model).ToNot(gomega.BeNil())
		g.Expect(scenario.isvc.Spec.Predictor.Model.Env).To(scenario.matcher["env"])
		g.Expect(*scenario.isvc.Spec.Predictor.Model.ProtocolVersion).To(scenario.matcher["protocolVersion"])
		if labelsMatcher, ok := scenario.matcher["labels"]; ok {
			g.Expect(scenario.isvc.ObjectMeta.Labels).To(labelsMatcher)
		}
	}
}

func TestLocalModelAnnotation(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}
	protocolVersion := constants.ProtocolV2
	gpu1, gpu2 := "gpu1", "gpu2"
	model1 := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model1",
		},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "gs://bucket/model",
			ModelSize:      resource.MustParse("123Gi"),
			NodeGroups:     []string{gpu1, gpu2},
		},
	}
	model2 := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model2",
		},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "gs://bucket/model2",
			ModelSize:      resource.MustParse("123Gi"),
			NodeGroups:     []string{gpu1, gpu2},
		},
	}
	localModels := &v1alpha1.LocalModelCacheList{Items: []v1alpha1.LocalModelCache{*model1, *model2}}

	scenarios := map[string]struct {
		config            *InferenceServicesConfig
		isvc              InferenceService
		labelMatcher      types.GomegaMatcher
		annotationMatcher types.GomegaMatcher
	}{
		"isvc without node group annotation with LocalModelCache": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PyTorch: &TorchServeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI:      proto.String("gs://bucket/model"),
								ProtocolVersion: &protocolVersion,
							},
						},
					},
				},
			},
			labelMatcher:      gomega.HaveKeyWithValue(constants.LocalModelLabel, model1.Name),
			annotationMatcher: gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, model1.Name+"-"+gpu1),
		},
		"isvc with node group annotation with LocalModelCache": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						constants.NodeGroupAnnotationKey: gpu2, // should append this to PVC name
					},
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PyTorch: &TorchServeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI:      proto.String("gs://bucket/model"),
								ProtocolVersion: &protocolVersion,
							},
						},
					},
				},
			},
			labelMatcher:      gomega.HaveKeyWithValue(constants.LocalModelLabel, model1.Name),
			annotationMatcher: gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, model1.Name+"-"+gpu2),
		},
		"isvc with overlapping storage URIs": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						constants.NodeGroupAnnotationKey: gpu2, // should append this to PVC name
					},
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PyTorch: &TorchServeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI:      proto.String("gs://bucket/model2"),
								ProtocolVersion: &protocolVersion,
							},
						},
					},
				},
			},
			labelMatcher:      gomega.HaveKeyWithValue(constants.LocalModelLabel, model2.Name),
			annotationMatcher: gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, model2.Name+"-"+gpu2),
		},
		"isvc without LocalModelCache": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Labels: map[string]string{
						"Purpose": "Testing",
					},
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PyTorch: &TorchServeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								// This is not considered a match for "gs://bucket/model" on the LocalModelCache
								StorageURI: proto.String("gs://bucket/model3"),
							},
						},
					},
				},
			},
			labelMatcher:      gomega.Not(gomega.HaveKey(constants.LocalModelLabel)),
			annotationMatcher: gomega.Not(gomega.HaveKey(constants.LocalModelPVCNameAnnotationKey)),
		},
		"isvc with node group annotation without LocalModelCache": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						constants.NodeGroupAnnotationKey: "some-random-gpu", // should not match any local model cache
					},
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PyTorch: &TorchServeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI:      proto.String("gs://bucket/model"),
								ProtocolVersion: &protocolVersion,
							},
						},
					},
				},
			},
			labelMatcher:      gomega.Not(gomega.HaveKey(constants.LocalModelLabel)),
			annotationMatcher: gomega.Not(gomega.HaveKey(constants.LocalModelPVCNameAnnotationKey)),
		},
	}

	for _, scenario := range scenarios {
		scenario.isvc.DefaultInferenceService(scenario.config, deployConfig, nil, localModels, nil)
		g.Expect(scenario.isvc.ObjectMeta.Labels).To(scenario.labelMatcher)
		g.Expect(scenario.isvc.ObjectMeta.Annotations).To(scenario.annotationMatcher)
	}
}

func TestLocalModelAnnotationWithTensorflow(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}
	gpu1, gpu2 := "gpu1", "gpu2"
	model1 := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model1",
		},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "gs://bucket/model",
			ModelSize:      resource.MustParse("123Gi"),
			NodeGroups:     []string{gpu1, gpu2},
		},
	}
	model2 := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model2",
		},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "gs://bucket/model2",
			ModelSize:      resource.MustParse("123Gi"),
			NodeGroups:     []string{gpu1, gpu2},
		},
	}
	localModels := &v1alpha1.LocalModelCacheList{Items: []v1alpha1.LocalModelCache{*model1, *model2}}

	scenarios := map[string]struct {
		isvc    InferenceService
		matcher map[string]types.GomegaMatcher
	}{
		"Match model1": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://bucket/model"),
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"labels":              gomega.HaveKeyWithValue(constants.LocalModelLabel, "model1"),
				"sourceUriAnnotation": gomega.HaveKeyWithValue(constants.LocalModelSourceUriAnnotationKey, "gs://bucket/model"),
				"pvcNameAnnotation":   gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "model1-gpu1"),
			},
		},
		"Match model2": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://bucket/model2"),
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"labels":              gomega.HaveKeyWithValue(constants.LocalModelLabel, "model2"),
				"sourceUriAnnotation": gomega.HaveKeyWithValue(constants.LocalModelSourceUriAnnotationKey, "gs://bucket/model2"),
				"pvcNameAnnotation":   gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "model2-gpu1"),
			},
		},
		"With node group annotation": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
					Annotations: map[string]string{
						constants.NodeGroupAnnotationKey: gpu2,
					},
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://bucket/model"),
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"labels":              gomega.HaveKeyWithValue(constants.LocalModelLabel, "model1"),
				"sourceUriAnnotation": gomega.HaveKeyWithValue(constants.LocalModelSourceUriAnnotationKey, "gs://bucket/model"),
				"pvcNameAnnotation":   gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "model1-gpu2"),
			},
		},
		"No model match": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://bucket/model3"),
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"labels": gomega.Not(gomega.HaveKey(constants.LocalModelLabel)),
			},
		},
		"No storage URI": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Env: []corev1.EnvVar{
										{
											Name:  "MODEL_NAME",
											Value: "test-model",
										},
									},
								},
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"labels": gomega.Not(gomega.HaveKey(constants.LocalModelLabel)),
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			scenario.isvc.DefaultInferenceService(nil, deployConfig, nil, localModels, nil)
			g.Expect(scenario.isvc.ObjectMeta.Labels).To(scenario.matcher["labels"])
			if _, ok := scenario.matcher["sourceUriAnnotation"]; ok {
				g.Expect(scenario.isvc.ObjectMeta.Annotations).To(scenario.matcher["sourceUriAnnotation"])
				g.Expect(scenario.isvc.ObjectMeta.Annotations).To(scenario.matcher["pvcNameAnnotation"])
			}
		})
	}
}

func TestDisableAutomountServiceAccountToken(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}
	securityConfig := &SecurityConfig{
		AutoMountServiceAccountToken: false,
	}

	scenarios := map[string]struct {
		isvc    InferenceService
		matcher map[string]types.GomegaMatcher
	}{
		"Predictor only": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"predictor": gomega.Equal(false),
			},
		},
		"With transformer": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
					Transformer: &TransformerSpec{
						PodSpec: PodSpec{
							Containers: []corev1.Container{
								{
									Env: []corev1.EnvVar{
										{
											Name:  "STORAGE_URI",
											Value: "s3://transformer",
										},
									},
								},
							},
						},
					},
				},
			},
			matcher: map[string]types.GomegaMatcher{
				"predictor":   gomega.Equal(false),
				"transformer": gomega.Equal(false),
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			scenario.isvc.DefaultInferenceService(nil, deployConfig, securityConfig, nil, nil)
			g.Expect(*scenario.isvc.Spec.Predictor.AutomountServiceAccountToken).To(scenario.matcher["predictor"])

			if scenario.isvc.Spec.Transformer != nil {
				g.Expect(*scenario.isvc.Spec.Transformer.AutomountServiceAccountToken).To(scenario.matcher["transformer"])
			}

			if scenario.isvc.Spec.Explainer != nil {
				g.Expect(*scenario.isvc.Spec.Explainer.AutomountServiceAccountToken).To(scenario.matcher["explainer"])
			}
		})
	}
}

func TestDefault(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	// defaulter := &InferenceServiceDefaulter{}

	scenarios := map[string]struct {
		isvc       InferenceService
		mutateFunc func(*InferenceService) *InferenceService
		verify     func(g *gomega.WithT, isvc *InferenceService)
	}{
		"DefaultWithTensorflowPredictor": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "tensorflow-model",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			verify: func(g *gomega.WithT, isvc *InferenceService) {
				g.Expect(isvc.Spec.Predictor.Tensorflow).To(gomega.BeNil())
				g.Expect(isvc.Spec.Predictor.Model).NotTo(gomega.BeNil())
				g.Expect(isvc.Spec.Predictor.Model.ModelFormat.Name).To(gomega.Equal(constants.SupportedModelTensorflow))
				g.Expect(isvc.Spec.Predictor.Model.StorageURI).To(gomega.Equal(proto.String("gs://testbucket/testmodel")))
			},
		},
		"DefaultWithTritonPredictor": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "triton-model",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Triton: &TritonSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			verify: func(g *gomega.WithT, isvc *InferenceService) {
				g.Expect(isvc.Spec.Predictor.Triton).To(gomega.BeNil())
				g.Expect(isvc.Spec.Predictor.Model).NotTo(gomega.BeNil())
				g.Expect(isvc.Spec.Predictor.Model.ModelFormat.Name).To(gomega.Equal(constants.SupportedModelTriton))
				g.Expect(isvc.Spec.Predictor.Model.StorageURI).To(gomega.Equal(proto.String("gs://testbucket/testmodel")))
				g.Expect(*isvc.Spec.Predictor.Model.ProtocolVersion).To(gomega.Equal(constants.ProtocolV2))
			},
		},
		"DefaultWithSecurityDisabledServiceAccountToken": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "security-model",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						SKLearn: &SKLearnSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			mutateFunc: func(isvc *InferenceService) *InferenceService {
				// Simulate a security config with AutoMountServiceAccountToken set to false
				isvc.DefaultInferenceService(nil, nil, &SecurityConfig{AutoMountServiceAccountToken: false}, nil, nil)
				return isvc
			},
			verify: func(g *gomega.WithT, isvc *InferenceService) {
				g.Expect(isvc.Spec.Predictor.AutomountServiceAccountToken).NotTo(gomega.BeNil())
				g.Expect(*isvc.Spec.Predictor.AutomountServiceAccountToken).To(gomega.BeFalse())
			},
		},
		"DefaultWithModelMeshDeployment": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "modelmesh-model",
					Namespace: "default",
					Annotations: map[string]string{
						constants.DeploymentMode: string(constants.ModelMeshDeployment),
					},
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			verify: func(g *gomega.WithT, isvc *InferenceService) {
				// For ModelMesh deployment, predictor shouldn't be converted to Model type
				g.Expect(isvc.Spec.Predictor.Tensorflow).NotTo(gomega.BeNil())
				g.Expect(isvc.Spec.Predictor.Model).To(gomega.BeNil())
			},
		},
		"DefaultWithRawDeploymentMode": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "raw-deployment-model",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						ONNX: &ONNXRuntimeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/testmodel"),
							},
						},
					},
				},
			},
			mutateFunc: func(isvc *InferenceService) *InferenceService {
				// Simulate a DeployConfig with Standard as default
				deployConfig := &DeployConfig{
					DefaultDeploymentMode: string(constants.Standard),
				}
				isvc.DefaultInferenceService(nil, deployConfig, nil, nil, nil)
				return isvc
			},
			verify: func(g *gomega.WithT, isvc *InferenceService) {
				g.Expect(isvc.ObjectMeta.Annotations).NotTo(gomega.BeNil())
				g.Expect(isvc.ObjectMeta.Annotations[constants.DeploymentMode]).To(gomega.Equal(string(constants.Standard)))

				// Should still convert ONNX to Model
				g.Expect(isvc.Spec.Predictor.ONNX).To(gomega.BeNil())
				g.Expect(isvc.Spec.Predictor.Model).NotTo(gomega.BeNil())
				g.Expect(isvc.Spec.Predictor.Model.ModelFormat.Name).To(gomega.Equal(constants.SupportedModelONNX))
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			isvc := scenario.isvc.DeepCopy()

			// If there's a custom mutation function, use it
			if scenario.mutateFunc != nil {
				isvc = scenario.mutateFunc(isvc)
			} else {
				// Otherwise apply default settings
				isvc.DefaultInferenceService(nil, &DeployConfig{DefaultDeploymentMode: string(constants.Knative)}, nil, nil, nil)
			}

			// Verify the results
			scenario.verify(g, isvc)
		})
	}
}

func TestLocalModelLabelAssignment(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	gpu1, gpu2 := "gpu1", "gpu2"
	model1 := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model1",
		},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "gs://bucket/model",
			ModelSize:      resource.MustParse("123Gi"),
			NodeGroups:     []string{gpu1, gpu2},
		},
	}

	model2 := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{
			Name: "model2",
		},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "gs://bucket/model2",
			ModelSize:      resource.MustParse("123Gi"),
			NodeGroups:     []string{gpu1, gpu2},
		},
	}

	localModels := &v1alpha1.LocalModelCacheList{Items: []v1alpha1.LocalModelCache{*model1, *model2}}

	scenarios := map[string]struct {
		isvc         InferenceService
		expectMatch  bool
		matchedModel string
		nodeGroup    string
	}{
		"ModelMatches": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "matching-model",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://bucket/model"),
							},
						},
					},
				},
			},
			expectMatch:  true,
			matchedModel: "model1",
			nodeGroup:    gpu1,
		},
		"ModelMatchesWithNodeGroupAnnotation": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "matching-model-with-annotation",
					Namespace: "default",
					Annotations: map[string]string{
						constants.NodeGroupAnnotationKey: gpu2,
					},
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://bucket/model"),
							},
						},
					},
				},
			},
			expectMatch:  true,
			matchedModel: "model1",
			nodeGroup:    gpu2,
		},
		"ModelDoesNotMatch": {
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "non-matching-model",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Tensorflow: &TFServingSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://bucket/non-matching-model"),
							},
						},
					},
				},
			},
			expectMatch: false,
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			isvc := scenario.isvc.DeepCopy()

			// Apply defaults first (converts to Model)
			isvc.DefaultInferenceService(nil, &DeployConfig{DefaultDeploymentMode: string(constants.Knative)}, nil, nil, nil)

			// Set local model label
			isvc.setLocalModelLabel(localModels, nil)

			if scenario.expectMatch {
				g.Expect(isvc.Labels).NotTo(gomega.BeNil())
				g.Expect(isvc.Labels[constants.LocalModelLabel]).To(gomega.Equal(scenario.matchedModel))
				g.Expect(isvc.Annotations).NotTo(gomega.BeNil())
				g.Expect(isvc.Annotations[constants.LocalModelSourceUriAnnotationKey]).To(gomega.Equal(model1.Spec.SourceModelUri))

				expectedPVC := scenario.matchedModel + "-" + scenario.nodeGroup
				g.Expect(isvc.Annotations[constants.LocalModelPVCNameAnnotationKey]).To(gomega.Equal(expectedPVC))
			} else {
				if isvc.Labels != nil {
					g.Expect(isvc.Labels[constants.LocalModelLabel]).To(gomega.BeEmpty())
				}
				if isvc.Annotations != nil {
					g.Expect(isvc.Annotations[constants.LocalModelSourceUriAnnotationKey]).To(gomega.BeEmpty())
					g.Expect(isvc.Annotations[constants.LocalModelPVCNameAnnotationKey]).To(gomega.BeEmpty())
				}
			}
		})
	}
}

func TestAssignHuggingFaceRuntime(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}

	scenarios := map[string]struct {
		config   *InferenceServicesConfig
		isvc     InferenceService
		matchers map[string]types.GomegaMatcher
	}{
		"HuggingFace without protocol version": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "huggingface-model",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						HuggingFace: &HuggingFaceRuntimeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/huggingface-model"),
							},
						},
					},
				},
			},
			matchers: map[string]types.GomegaMatcher{
				"modelFormat":     gomega.Equal(constants.SupportedModelHuggingFace),
				"protocolVersion": gomega.Equal(constants.ProtocolV2),
				"storageURI":      gomega.Equal("gs://testbucket/huggingface-model"),
				"huggingFaceSpec": gomega.BeNil(),
			},
		},
		"HuggingFace with explicit protocol version": {
			config: &InferenceServicesConfig{},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "huggingface-model-v1",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						HuggingFace: &HuggingFaceRuntimeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI:      proto.String("gs://testbucket/huggingface-model"),
								ProtocolVersion: (*constants.InferenceServiceProtocol)(proto.String(string(constants.ProtocolV1))),
							},
						},
					},
				},
			},
			matchers: map[string]types.GomegaMatcher{
				"modelFormat":     gomega.Equal(constants.SupportedModelHuggingFace),
				"protocolVersion": gomega.Equal(constants.ProtocolV1),
				"storageURI":      gomega.Equal("gs://testbucket/huggingface-model"),
				"huggingFaceSpec": gomega.BeNil(),
			},
		},
		"HuggingFace with resource config": {
			config: &InferenceServicesConfig{
				Resource: ResourceConfig{
					CPULimit:      "2",
					MemoryLimit:   "4Gi",
					CPURequest:    "1",
					MemoryRequest: "2Gi",
				},
			},
			isvc: InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "huggingface-with-resources",
					Namespace: "default",
				},
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						HuggingFace: &HuggingFaceRuntimeSpec{
							PredictorExtensionSpec: PredictorExtensionSpec{
								StorageURI: proto.String("gs://testbucket/huggingface-model"),
							},
						},
					},
				},
			},
			matchers: map[string]types.GomegaMatcher{
				"modelFormat":     gomega.Equal(constants.SupportedModelHuggingFace),
				"protocolVersion": gomega.Equal(constants.ProtocolV2),
				"storageURI":      gomega.Equal("gs://testbucket/huggingface-model"),
				"huggingFaceSpec": gomega.BeNil(),
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			isvc := scenario.isvc.DeepCopy()
			isvc.DefaultInferenceService(scenario.config, deployConfig, nil, nil, nil)

			g.Expect(isvc.Spec.Predictor.Model).ToNot(gomega.BeNil())
			g.Expect(isvc.Spec.Predictor.HuggingFace).To(scenario.matchers["huggingFaceSpec"])
			g.Expect(isvc.Spec.Predictor.Model.ModelFormat.Name).To(scenario.matchers["modelFormat"])
			g.Expect(*isvc.Spec.Predictor.Model.ProtocolVersion).To(scenario.matchers["protocolVersion"])
			g.Expect(*isvc.Spec.Predictor.Model.StorageURI).To(scenario.matchers["storageURI"])
		})
	}
}

func TestDefaultInferenceServiceWithLocalModel(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	localModel := v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{
			Name: "local-model",
		},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "gs://testbucket/testmodel",
			NodeGroups:     []string{"node-group-1"},
		},
	}
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{localModel},
	}

	isvc := InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-isvc",
			Namespace: "default",
		},
		Spec: InferenceServiceSpec{
			Predictor: PredictorSpec{
				Tensorflow: &TFServingSpec{
					PredictorExtensionSpec: PredictorExtensionSpec{
						StorageURI: proto.String("gs://testbucket/testmodel"),
					},
				},
			},
		},
	}

	isvc.DefaultInferenceService(nil, nil, nil, models, nil)

	// Verify local model labels and annotations
	g.Expect(isvc.ObjectMeta.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "local-model"))
	g.Expect(isvc.ObjectMeta.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelSourceUriAnnotationKey, "gs://testbucket/testmodel"))
	g.Expect(isvc.ObjectMeta.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "local-model-node-group-1"))
}

func TestDefaultInferenceServiceNormalizesLegacyDeploymentMode(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	deployConfig := &DeployConfig{
		DefaultDeploymentMode: string(constants.Knative),
	}

	// Test RawDeployment -> Standard normalization
	isvcRaw := InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-raw",
			Namespace: "default",
			Annotations: map[string]string{
				constants.DeploymentMode: string(constants.LegacyRawDeployment),
			},
		},
		Spec: InferenceServiceSpec{
			Predictor: PredictorSpec{
				Tensorflow: &TFServingSpec{
					PredictorExtensionSpec: PredictorExtensionSpec{
						StorageURI: proto.String("gs://testbucket/testmodel"),
					},
				},
			},
		},
	}
	isvcRaw.DefaultInferenceService(nil, deployConfig, nil, nil, nil)
	g.Expect(isvcRaw.Annotations[constants.DeploymentMode]).To(gomega.Equal(string(constants.Standard)))

	// Test Serverless -> Knative normalization
	isvcServerless := InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-serverless",
			Namespace: "default",
			Annotations: map[string]string{
				constants.DeploymentMode: string(constants.LegacyServerless),
			},
		},
		Spec: InferenceServiceSpec{
			Predictor: PredictorSpec{
				Tensorflow: &TFServingSpec{
					PredictorExtensionSpec: PredictorExtensionSpec{
						StorageURI: proto.String("gs://testbucket/testmodel"),
					},
				},
			},
		},
	}
	isvcServerless.DefaultInferenceService(nil, deployConfig, nil, nil, nil)
	g.Expect(isvcServerless.Annotations[constants.DeploymentMode]).To(gomega.Equal(string(constants.Knative)))
}

func TestDefaultInferenceServiceWithLocalModelNamespaceCache(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	storageUri := "gs://testbucket/testmodel"

	nsModelCache := &v1alpha1.LocalModelNamespaceCacheList{
		Items: []v1alpha1.LocalModelNamespaceCache{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-ns-cache",
					Namespace: "default",
				},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: storageUri,
					ModelSize:      resource.MustParse("1Gi"),
					NodeGroups:     []string{"gpu"},
				},
			},
		},
	}

	isvc := InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-isvc",
			Namespace: "default",
		},
		Spec: InferenceServiceSpec{
			Predictor: PredictorSpec{
				Model: &ModelSpec{
					PredictorExtensionSpec: PredictorExtensionSpec{
						StorageURI: proto.String(storageUri),
					},
				},
			},
		},
	}

	isvc.DefaultInferenceService(nil, nil, nil, nil, nsModelCache)

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "test-ns-cache"))
	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelNamespaceLabel, "default"))
}

func makeSharedPVCNSCache(ready bool) *v1alpha1.LocalModelNamespaceCacheList {
	ref := "shared-pvc"
	cache := v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-ns-cache", Namespace: "default", Generation: 1},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: "gs://testbucket/testmodel",
			ModelSize:      resource.MustParse("1Gi"),
			PVCRef:         &ref,
		},
	}
	if ready {
		cache.Status.MarkReady(1)
	}
	return &v1alpha1.LocalModelNamespaceCacheList{Items: []v1alpha1.LocalModelNamespaceCache{cache}}
}

func makeSharedPVCTestISVC() InferenceService {
	return InferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "test-isvc", Namespace: "default"},
		Spec: InferenceServiceSpec{
			Predictor: PredictorSpec{
				Model: &ModelSpec{
					PredictorExtensionSpec: PredictorExtensionSpec{
						StorageURI: proto.String("gs://testbucket/testmodel"),
					},
				},
			},
		},
	}
}

// cacheRequiredISVC returns a copy of the shared-PVC test ISVC with the
// local-model-cache-policy annotation set to CacheRequired.
func cacheRequiredISVC() InferenceService {
	isvc := makeSharedPVCTestISVC()
	isvc.Annotations = map[string]string{constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired}
	return isvc
}

func TestSetLocalModelLabel_SharedPVCReady(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeSharedPVCTestISVC()
	isvc.setLocalModelLabel(nil, makeSharedPVCNSCache(true))

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "shared-ns-cache"))
	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelNamespaceLabel, "default"))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "shared-pvc"))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelCachePolicyInternalAnnotationKey, constants.LocalModelCachePolicyFallbackToSource))
}

// Default policy: an unbound ISVC is never routed to a not-ready shared-PVC
// cache (FallbackToSource keeps the #6590 behavior) and the internal policy
// annotation stays unset.
func TestSetLocalModelLabel_SharedPVCNotReadyDefaultPolicyNotSelected(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeSharedPVCTestISVC()
	isvc.setLocalModelLabel(nil, makeSharedPVCNSCache(false))

	g.Expect(isvc.Labels).ToNot(gomega.HaveKey(constants.LocalModelLabel))
	g.Expect(isvc.Annotations).ToNot(gomega.HaveKey(constants.LocalModelPVCNameAnnotationKey))
}

// CacheRequired: a not-ready shared-PVC cache is still selected for an unbound
// ISVC: the binding records the intent to serve from that cache, and the pod
// mutator gates pods on the cache's import record for the current claim (fail
// closed) instead of letting the workload start from its original source URI.
func TestSetLocalModelLabel_SharedPVCNotReadySelected(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := cacheRequiredISVC()
	isvc.setLocalModelLabel(nil, makeSharedPVCNSCache(false))

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "shared-ns-cache"))
	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelNamespaceLabel, "default"))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "shared-pvc"))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelCachePolicyInternalAnnotationKey, constants.LocalModelCachePolicyCacheRequired))
	// The not-ready binding is a wait intent: the pod mutator holds the pods
	// until the cache reports Ready, and re-import of the claim is not blocked
	// by this service.
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelCacheWaitIntentInternalAnnotationKey, constants.LocalModelCacheWaitIntentValue))
}

// CacheRequired: when a ready shared-PVC cache serves the ISVC the wait-intent
// annotation is absent.
func TestSetLocalModelLabel_SharedPVCReadyHasNoWaitIntent(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := cacheRequiredISVC()
	isvc.setLocalModelLabel(nil, makeSharedPVCNSCache(true))

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "shared-ns-cache"))
	g.Expect(isvc.Annotations).ToNot(gomega.HaveKey(constants.LocalModelCacheWaitIntentInternalAnnotationKey))
}

// CacheRequired: a bound ISVC that is still waiting keeps its wait-intent
// annotation while the cache is ReimportBlocked (not Ready with the old
// import record still attesting the claim). The workload has never served
// from that record, so counting it as a consumer would block the very
// replacement import its pods are waiting for.
func TestSetLocalModelLabel_SharedPVCWaitIntentSticksThroughReimportBlocked(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	nsCaches := makeSharedPVCNSCache(false)
	nsCaches.Items[0].Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "shared-pvc-uid"}
	isvc := cacheRequiredISVC()
	isvc.Annotations[constants.LocalModelCacheWaitIntentInternalAnnotationKey] = constants.LocalModelCacheWaitIntentValue
	isvc.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-ns-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	isvc.setLocalModelLabel(nil, nsCaches)

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "shared-ns-cache"))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(
		constants.LocalModelCacheWaitIntentInternalAnnotationKey, constants.LocalModelCacheWaitIntentValue))
}

// CacheRequired: once the cache reports Ready the sticky wait intent is
// released, so the held pods are admitted.
func TestSetLocalModelLabel_SharedPVCWaitIntentReleasedOnceReady(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := cacheRequiredISVC()
	isvc.Annotations[constants.LocalModelCacheWaitIntentInternalAnnotationKey] = constants.LocalModelCacheWaitIntentValue
	isvc.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-ns-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	isvc.setLocalModelLabel(nil, makeSharedPVCNSCache(true))

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "shared-ns-cache"))
	g.Expect(isvc.Annotations).ToNot(gomega.HaveKey(constants.LocalModelCacheWaitIntentInternalAnnotationKey))
}

// CacheRequired: the wait intent is never re-added once it has been cleared
// (the cache reported Ready): a workload that served from the import record
// legitimately counts as a consumer of a later blocked re-import.
func TestSetLocalModelLabel_SharedPVCWaitIntentNotReaddedAfterRelease(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	nsCaches := makeSharedPVCNSCache(false)
	nsCaches.Items[0].Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "shared-pvc-uid"}
	isvc := cacheRequiredISVC()
	isvc.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-ns-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	isvc.setLocalModelLabel(nil, nsCaches)

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "shared-ns-cache"))
	g.Expect(isvc.Annotations).ToNot(gomega.HaveKey(constants.LocalModelCacheWaitIntentInternalAnnotationKey))
}

// CacheRequired with no matching cache: the opt-in is preserved through the
// internal policy annotation (the pod mutator holds the predictor's pods
// instead of letting them download from the original source URI, and the cache
// reconciler re-runs the selection to bind the ISVC once a cache appears).
func TestSetLocalModelLabel_NoMatchPreservesCacheRequiredPolicy(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := cacheRequiredISVC()
	isvc.setLocalModelLabel(nil, nil)

	g.Expect(isvc.Labels).ToNot(gomega.HaveKey(constants.LocalModelLabel))
	g.Expect(isvc.Annotations).ToNot(gomega.HaveKey(constants.LocalModelPVCNameAnnotationKey))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelCachePolicyInternalAnnotationKey, constants.LocalModelCachePolicyCacheRequired))
	g.Expect(isvc.Annotations).ToNot(gomega.HaveKey(constants.LocalModelCacheWaitIntentInternalAnnotationKey))
}

// CacheRequired: a bound workload whose cache is not Ready but still holds an
// import record for the current claim has served from that claim and must
// keep serving (no wait intent), so replacement pods are admitted. The record
// lookup must match the bound cache by name and namespace: an unrelated cache
// without a record — in the same namespace or another one, listed before or
// after the bound cache — must not be read instead.
func TestSetLocalModelLabel_UnrelatedCacheInListDoesNotReAddWaitIntent(t *testing.T) {
	for name, tt := range map[string]struct {
		unrelatedNamespace string
		unrelatedFirst     bool
	}{
		"unrelated cache in another namespace first":   {unrelatedNamespace: "other-ns", unrelatedFirst: true},
		"unrelated cache in the same namespace first":  {unrelatedNamespace: "default", unrelatedFirst: true},
		"unrelated cache listed after the bound cache": {unrelatedNamespace: "other-ns", unrelatedFirst: false},
	} {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			nsCaches := makeSharedPVCNSCache(false)
			nsCaches.Items[0].Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "shared-pvc-uid"}
			unrelated := nsCaches.Items[0].DeepCopy()
			unrelated.Name = "unrelated-cache"
			unrelated.Namespace = tt.unrelatedNamespace
			unrelated.Status.SharedPVCImport = nil
			if tt.unrelatedFirst {
				nsCaches.Items = []v1alpha1.LocalModelNamespaceCache{*unrelated, nsCaches.Items[0]}
			} else {
				nsCaches.Items = append(nsCaches.Items, *unrelated)
			}
			isvc := cacheRequiredISVC()
			isvc.Labels = map[string]string{
				constants.LocalModelLabel:          "shared-ns-cache",
				constants.LocalModelNamespaceLabel: "default",
			}
			isvc.setLocalModelLabel(nil, nsCaches)

			g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "shared-ns-cache"))
			g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "shared-pvc"))
			g.Expect(isvc.Annotations).ToNot(gomega.HaveKey(constants.LocalModelCacheWaitIntentInternalAnnotationKey))
		})
	}
}

// Default policy (#6280 rule): a bound ISVC keeps its binding while the
// NotReady cache still records a completed import onto the claim (re-import
// blocked, spec-generation bump); once the record is gone the claim holds no
// usable data and the binding is released. CacheRequired fails closed: the
// binding is kept regardless of the record and the serving gate keys on the
// import record instead.
func TestSetLocalModelLabel_SharedPVCNotReadyKeepsBoundISVC(t *testing.T) {
	for name, tt := range map[string]struct {
		cacheRequired bool
		withRecord    bool
		expectBound   bool
	}{
		"default policy with import record keeps binding": {withRecord: true, expectBound: true},
		"default policy without record releases binding":  {},
		"CacheRequired keeps binding without record":      {cacheRequired: true, expectBound: true},
		"CacheRequired keeps binding with import record":  {cacheRequired: true, withRecord: true, expectBound: true},
	} {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			nsCaches := makeSharedPVCNSCache(false)
			if tt.withRecord {
				nsCaches.Items[0].Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "shared-pvc-uid"}
			}
			isvc := makeSharedPVCTestISVC()
			if tt.cacheRequired {
				isvc = cacheRequiredISVC()
			}
			isvc.Labels = map[string]string{
				constants.LocalModelLabel:          "shared-ns-cache",
				constants.LocalModelNamespaceLabel: "default",
			}
			isvc.setLocalModelLabel(nil, nsCaches)

			if tt.expectBound {
				g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "shared-ns-cache"))
				g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "shared-pvc"))
			} else {
				g.Expect(isvc.Labels).ToNot(gomega.HaveKey(constants.LocalModelLabel))
				g.Expect(isvc.Annotations).ToNot(gomega.HaveKey(constants.LocalModelPVCNameAnnotationKey))
			}
		})
	}
}

// CacheRequired: an ISVC bound to a cache that no longer matches is re-bound
// to the deterministically selected cache, even while it is not Ready, rather
// than being reverted to its original source URI. (For the default policy the
// not-ready cache matches nothing, so the ISVC stays unbound.)
func TestSetLocalModelLabel_SharedPVCNotReadyRebindsISVCBoundElsewhere(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := cacheRequiredISVC()
	isvc.Labels = map[string]string{
		constants.LocalModelLabel:          "some-other-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	isvc.setLocalModelLabel(nil, makeSharedPVCNSCache(false))

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "shared-ns-cache"))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "shared-pvc"))

	defaultPolicy := makeSharedPVCTestISVC()
	defaultPolicy.Labels = map[string]string{
		constants.LocalModelLabel:          "some-other-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	defaultPolicy.setLocalModelLabel(nil, makeSharedPVCNSCache(false))
	g.Expect(defaultPolicy.Labels).ToNot(gomega.HaveKey(constants.LocalModelLabel))
}

func makeClusterCacheList() *v1alpha1.LocalModelCacheList {
	return &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-cache"},
			Spec: v1alpha1.LocalModelCacheSpec{
				SourceModelUri: "gs://testbucket/testmodel",
				ModelSize:      resource.MustParse("1Gi"),
				NodeGroups:     []string{"gpu1"},
			},
		}},
	}
}

// A ready cluster-scoped cache wins over the not-ready shared-PVC wait intent
// (CacheRequired workloads included), so workloads that the cluster cache can
// serve keep being served.
func TestSetLocalModelLabel_SharedPVCNotReadyFallsBackToReadyClusterCache(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := cacheRequiredISVC()
	isvc.setLocalModelLabel(makeClusterCacheList(), makeSharedPVCNSCache(false))

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "cluster-cache"))
	g.Expect(isvc.Labels).ToNot(gomega.HaveKey(constants.LocalModelNamespaceLabel))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "cluster-cache-gpu1"))
}

// An ISVC bound to a cluster-scoped cache keeps that binding while a
// not-ready namespace-scoped cache for the same source exists.
func TestSetLocalModelLabel_SharedPVCNotReadyKeepsClusterBoundISVC(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeSharedPVCTestISVC()
	isvc.Labels = map[string]string{constants.LocalModelLabel: "cluster-cache"}
	isvc.setLocalModelLabel(makeClusterCacheList(), makeSharedPVCNSCache(false))

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "cluster-cache"))
	g.Expect(isvc.Labels).ToNot(gomega.HaveKey(constants.LocalModelNamespaceLabel))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "cluster-cache-gpu1"))
}

func makeSharedPVCNSCacheAt(name, pvcRef string, age time.Duration) v1alpha1.LocalModelNamespaceCache {
	ref := pvcRef
	cache := v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         "default",
			Generation:        1,
			CreationTimestamp: metav1.NewTime(metav1.Now().Add(-age)),
		},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: "gs://testbucket/testmodel",
			ModelSize:      resource.MustParse("1Gi"),
			PVCRef:         &ref,
		},
	}
	cache.Status.MarkReady(1)
	return cache
}

// Two ready shared-PVC caches for the same source on different PVCs: repeated
// defaulting selects the same (oldest) cache regardless of list order.
func TestSetLocalModelLabel_SharedPVCDeterministicAcrossListOrder(t *testing.T) {
	older := makeSharedPVCNSCacheAt("older-cache", "older-pvc", 2*time.Hour)
	newer := makeSharedPVCNSCacheAt("newer-cache", "newer-pvc", time.Hour)

	for _, items := range [][]v1alpha1.LocalModelNamespaceCache{
		{older, newer},
		{newer, older},
	} {
		g := gomega.NewGomegaWithT(t)
		isvc := makeSharedPVCTestISVC()
		isvc.setLocalModelLabel(nil, &v1alpha1.LocalModelNamespaceCacheList{Items: items})

		g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "older-cache"))
		g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "older-pvc"))
	}
}

// A bound ISVC does not flap between eligible caches when a newer one appears:
// the established binding keeps winning.
func TestSetLocalModelLabel_SharedPVCStaysBoundAcrossCaches(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	isvc := makeSharedPVCTestISVC()
	isvc.Labels = map[string]string{
		constants.LocalModelLabel:          "newer-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	isvc.setLocalModelLabel(nil, &v1alpha1.LocalModelNamespaceCacheList{Items: []v1alpha1.LocalModelNamespaceCache{
		makeSharedPVCNSCacheAt("older-cache", "older-pvc", 2*time.Hour),
		makeSharedPVCNSCacheAt("newer-cache", "newer-pvc", time.Hour),
	}})

	g.Expect(isvc.Labels).To(gomega.HaveKeyWithValue(constants.LocalModelLabel, "newer-cache"))
	g.Expect(isvc.Annotations).To(gomega.HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "newer-pvc"))
}

func TestDefaultInferenceServiceTracing(t *testing.T) {
	customEndpoint := "https://collector.example.com:4317"
	customSampler := "always_on"
	customSamplerArg := "1.0"
	customExporter := "custom"

	tests := map[string]struct {
		tracing  *TracingSpec
		expected *TracingSpec
	}{
		"omitted tracing remains disabled": {
			tracing:  nil,
			expected: nil,
		},
		"empty tracing receives defaults": {
			tracing: &TracingSpec{},
			expected: &TracingSpec{
				ExporterEndpoint: proto.String(DefaultTracingExporterEndpoint),
				Sampler:          proto.String(DefaultTracingSampler),
				SamplerArg:       proto.String(DefaultTracingSamplerArg),
				Exporter:         proto.String(DefaultTracingExporter),
			},
		},
		"partial tracing preserves explicit values": {
			tracing: &TracingSpec{
				ExporterEndpoint: &customEndpoint,
				Sampler:          &customSampler,
			},
			expected: &TracingSpec{
				ExporterEndpoint: &customEndpoint,
				Sampler:          &customSampler,
				SamplerArg:       proto.String(DefaultTracingSamplerArg),
				Exporter:         proto.String(DefaultTracingExporter),
			},
		},
		"fully configured tracing remains unchanged": {
			tracing: &TracingSpec{
				ExporterEndpoint: &customEndpoint,
				Sampler:          &customSampler,
				SamplerArg:       &customSamplerArg,
				Exporter:         &customExporter,
			},
			expected: &TracingSpec{
				ExporterEndpoint: &customEndpoint,
				Sampler:          &customSampler,
				SamplerArg:       &customSamplerArg,
				Exporter:         &customExporter,
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			isvc := InferenceService{
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{ModelFormat: ModelFormat{Name: "sklearn"}},
					},
					Tracing: tt.tracing,
				},
			}

			isvc.DefaultInferenceService(nil, nil, nil, nil, nil)

			g.Expect(isvc.Spec.Tracing).To(gomega.Equal(tt.expected))
		})
	}
}

func TestDefaultInferenceServiceSuspend(t *testing.T) {
	tests := map[string]struct {
		suspend  *bool
		expected *bool
	}{
		"omitted suspend is left unset": {
			suspend:  nil,
			expected: nil,
		},
		"explicit true survives defaulting": {
			suspend:  proto.Bool(true),
			expected: proto.Bool(true),
		},
		"explicit false survives defaulting": {
			suspend:  proto.Bool(false),
			expected: proto.Bool(false),
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			isvc := InferenceService{
				Spec: InferenceServiceSpec{
					Predictor: PredictorSpec{
						Model: &ModelSpec{ModelFormat: ModelFormat{Name: "sklearn"}},
					},
					Suspend: tt.suspend,
				},
			}

			isvc.DefaultInferenceService(nil, nil, nil, nil, nil)

			g.Expect(isvc.Spec.Suspend).To(gomega.Equal(tt.expected))
		})
	}
}

// Suspend is a pointer field, so a DeepCopy must not share its backing value
// with the original spec.
func TestInferenceServiceSpecDeepCopySuspend(t *testing.T) {
	g := gomega.NewWithT(t)
	original := InferenceServiceSpec{
		Predictor: PredictorSpec{
			Model: &ModelSpec{ModelFormat: ModelFormat{Name: "sklearn"}},
		},
		Suspend: proto.Bool(true),
	}

	copied := original.DeepCopy()
	g.Expect(copied.Suspend).ToNot(gomega.BeIdenticalTo(original.Suspend))

	*copied.Suspend = false
	g.Expect(*original.Suspend).To(gomega.BeTrue())
}
