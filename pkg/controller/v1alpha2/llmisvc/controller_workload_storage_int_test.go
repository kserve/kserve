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

package llmisvc_test

import (
	"context"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	"github.com/kserve/kserve/pkg/credentials"
	"github.com/kserve/kserve/pkg/credentials/hf"
	"github.com/kserve/kserve/pkg/credentials/ms"
	"github.com/kserve/kserve/pkg/credentials/s3"
	"github.com/kserve/kserve/pkg/utils"
)

var (
	isvcConfigPatchStorageInit = `{
			"memoryRequest": "100Mi",
			"memoryLimit": "1Gi",
			"cpuRequest": "100m",
			"cpuLimit": "1",
			"cpuModelcar": "10m",
			"memoryModelcar": "15Mi",
			"enableModelcar": true,
			"caBundleConfigMapName": "global-s3-custom-certs",
			"caBundleVolumeMountPath": "/path/to/globalcerts"
		}`
	isvcConfigPatchLocalModelEnabled = `{
			"enabled": true,
			"jobNamespace": "kserve-localmodel-jobs"
		}`
	isvcConfigPatchCredentials = `{
       		"s3": {
           		"s3AccessKeyIDName": "AWS_ACCESS_KEY_ID",
           		"s3SecretAccessKeyName": "AWS_SECRET_ACCESS_KEY",
           		"s3CABundleConfigMap": "local-s3-custom-certs",
           		"s3CABundle": "/path/to/localcerts.crt"
       		}
    	}` // #nosec G101
)

var _ = Describe("LLMInferenceService Controller - Storage configuration", func() {
	Context("Single node", func() {
		It("should configure direct PVC mount when model uri starts with pvc://", func(ctx SpecContext) {
			// given
			svcName := "test-llm-storage-pvc"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("pvc://facebook-models/opt-125m")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			validatePvcStorageIsConfigured(expectedMainDeployment)
			validatePvcStorageIsConfigured(expectedPrefillDeployment)
		})

		It("should configure a modelcar when model uri starts with oci://", func(ctx SpecContext) {
			// given
			svcName := "test-llm-storage-oci"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("oci://registry.io/user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			validateOciStorageIsConfigured(expectedMainDeployment)
			validateOciStorageIsConfigured(expectedPrefillDeployment)
		})

		It("should mount the model through the model CSI driver when model uri starts with oci+csi://", func(ctx SpecContext) {
			// given
			svcName := "test-llm-storage-oci-csi"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("oci+csi://registry.io/user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			validateOciCsiStorageForPodSpec(&expectedMainDeployment.Spec.Template.Spec)
			validateOciCsiStorageForPodSpec(&expectedPrefillDeployment.Spec.Template.Spec)
		})

		DescribeTable("should use storage-initializer to download model from a model hub URI", func(ctx SpecContext, modelURI string) {
			// given
			svcName := "test-llm-storage-hf"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL(modelURI)
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			validateStorageInitializerIsConfigured(expectedMainDeployment, modelURI)
			validateStorageInitializerIsConfigured(expectedPrefillDeployment, modelURI)
		},
			Entry("Hugging Face", "hf://user-id/repo-id:tag"),
			Entry("ModelScope", "modelscope://user-id/repo-id:tag"),
		)

		It("should merge user-provided env vars into storage-initializer for hf:// URI", func(ctx SpecContext) {
			svcName := "test-llm-storage-hf-user-envs"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("hf://user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							InitContainers: []corev1.Container{
								{
									Name: constants.StorageInitializerContainerName,
									Env: []corev1.EnvVar{
										{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"},
										{Name: "TOKIO_WORKER_THREADS", Value: "1"},
									},
								},
							},
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							InitContainers: []corev1.Container{
								{
									Name: constants.StorageInitializerContainerName,
									Env: []corev1.EnvVar{
										{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"},
										{Name: "TOKIO_WORKER_THREADS", Value: "1"},
									},
								},
							},
						},
					},
				},
			}

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Validate storage-initializer is fully configured (args, volume mounts)
			validateStorageInitializerIsConfigured(expectedMainDeployment, "hf://user-id/repo-id:tag")
			validateStorageInitializerIsConfigured(expectedPrefillDeployment, "hf://user-id/repo-id:tag")

			// Validate user-provided env vars survived the merge
			userEnvVars := []corev1.EnvVar{
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"},
				{Name: "TOKIO_WORKER_THREADS", Value: "1"},
			}
			validateStorageInitializerCredentials(expectedMainDeployment, userEnvVars)
			validateStorageInitializerCredentials(expectedPrefillDeployment, userEnvVars)
		})

		DescribeTable("should use storage-initializer and set proper env variables from a model hub URI and credentials are configured", func(ctx SpecContext, modelURI string, tokenKey string) {
			// setup test dependencies
			svcName := "test-llm-storage-hf-with-credentials"
			testNs := NewTestNamespace(ctx, envTest)

			secretName := kmeta.ChildName(svcName, "-secret")
			hfTokenValue := "test-token"
			credentialSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: testNs.Name,
				},
				StringData: map[string]string{
					tokenKey: hfTokenValue,
				},
			}
			Expect(envTest.Client.Create(ctx, credentialSecret)).To(Succeed())

			serviceAccountName := kmeta.ChildName(svcName, "-sa")
			serviceAccount := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      serviceAccountName,
					Namespace: testNs.Name,
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      secretName,
						Namespace: testNs.Name,
					},
				},
			}
			Expect(envTest.Client.Create(ctx, serviceAccount)).To(Succeed())

			modelURL, err := apis.ParseURL(modelURI)
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
						},
					},
				},
			}

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// retrieve the created deployments
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the deployments
			validateStorageInitializerIsConfigured(expectedMainDeployment, modelURI)
			validateStorageInitializerIsConfigured(expectedPrefillDeployment, modelURI)

			// validate the storage initializer credentials are properly set
			expectedEnvVars := []corev1.EnvVar{
				{
					Name: tokenKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: secretName,
							},
							Key: tokenKey,
						},
					},
				},
			}
			validateStorageInitializerCredentials(expectedMainDeployment, expectedEnvVars)
			validateStorageInitializerCredentials(expectedPrefillDeployment, expectedEnvVars)
		},
			Entry("Hugging Face", "hf://user-id/repo-id:tag", hf.HFTokenKey),
			Entry("ModelScope", "modelscope://user-id/repo-id:tag", ms.MSTokenKey),
		)

		It("should use storage-initializer to download model when uri starts with s3://", func(ctx SpecContext) {
			// create the global s3 ca bundle configmap
			globalS3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "global-s3-custom-certs",
					Namespace: constants.KServeNamespace,
				},
				Data: map[string]string{
					"cabundle.crt": "global-test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			defer func() {
				Expect(envTest.Client.Delete(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			}()

			// patch the infernceservice-config configmap
			patchInferenceServiceConfig(ctx, "storageInitializer", isvcConfigPatchStorageInit)
			defer restoreInferenceServiceConfig(ctx)

			// setup test dependencies
			svcName := "test-llm-storage-s3"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("s3://user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// Ensure the global-ca-bundle config map is created in the llmisvc's namespace
			generatedGlobalCaBundleConfigMap := &corev1.ConfigMap{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      constants.DefaultGlobalCaBundleConfigMapName,
					Namespace: testNs.Name,
				}, generatedGlobalCaBundleConfigMap)
			}).WithContext(ctx).Should(Succeed())

			// retrieve the created deployments
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the deployments
			validateStorageInitializerIsConfigured(expectedMainDeployment, "s3://user-id/repo-id:tag")
			validateStorageInitializerIsConfigured(expectedPrefillDeployment, "s3://user-id/repo-id:tag")

			// validate the storage initializer credentials are properly set
			expectedEnvVars := []corev1.EnvVar{
				{
					Name:  constants.CaBundleConfigMapNameEnvVarKey,
					Value: constants.DefaultGlobalCaBundleConfigMapName,
				},
				{
					Name:  constants.CaBundleVolumeMountPathEnvVarKey,
					Value: "/path/to/globalcerts",
				},
			}
			validateStorageInitializerCredentials(expectedMainDeployment, expectedEnvVars)
			validateStorageInitializerCredentials(expectedPrefillDeployment, expectedEnvVars)

			var defaultMode int32 = 420
			expectedCaBundleVolume := []corev1.Volume{
				{
					Name: CaBundleVolumeName,
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: constants.DefaultGlobalCaBundleConfigMapName,
							},
							DefaultMode: &defaultMode,
						},
					},
				},
			}
			validateStorageInitializerVolumes(expectedMainDeployment, expectedCaBundleVolume)
			validateStorageInitializerVolumes(expectedPrefillDeployment, expectedCaBundleVolume)

			expectedCaBundleVolumeMount := []corev1.VolumeMount{
				{
					Name:      CaBundleVolumeName,
					MountPath: "/path/to/globalcerts",
					ReadOnly:  true,
				},
			}
			validateStorageInitializerVolumeMounts(expectedMainDeployment, expectedCaBundleVolumeMount)
			validateStorageInitializerVolumeMounts(expectedPrefillDeployment, expectedCaBundleVolumeMount)
		})

		It("should use storage-initializer to download model when uri starts with s3:// and s3 config is configured", func(ctx SpecContext) {
			// patch the infernceservice-config configmap
			patchInferenceServiceConfig(ctx, "credentials", isvcConfigPatchCredentials)
			defer restoreInferenceServiceConfig(ctx)

			// setup test dependencies
			svcName := "test-llm-storage-s3-config"
			testNs := NewTestNamespace(ctx, envTest)

			localCaBundleConfigMapName := "local-s3-custom-certs"
			localCaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      localCaBundleConfigMapName,
					Namespace: testNs.Name,
				},
				Data: map[string]string{
					"localcerts.crt": "test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, localCaBundleconfigMap)).To(Succeed())

			secretName := kmeta.ChildName(svcName, "-secret")
			s3Endpoint := "s3-config-credentials-test.kserve:9000"
			s3UseHttps := "0"
			s3Region := "us-south"
			s3Anon := "false"
			credentialSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: testNs.Name,
					Annotations: map[string]string{
						s3.InferenceServiceS3SecretEndpointAnnotation: s3Endpoint,
						s3.InferenceServiceS3SecretHttpsAnnotation:    s3UseHttps,
						s3.InferenceServiceS3SecretRegionAnnotation:   s3Region,
						s3.InferenceServiceS3UseAnonymousCredential:   s3Anon,
					},
				},
				StringData: map[string]string{
					s3.AWSAccessKeyId:     "test-id",
					s3.AWSSecretAccessKey: "test-secret",
				},
			}
			Expect(envTest.Client.Create(ctx, credentialSecret)).To(Succeed())

			serviceAccountName := kmeta.ChildName(svcName, "-sa")
			serviceAccount := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      serviceAccountName,
					Namespace: testNs.Name,
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      secretName,
						Namespace: testNs.Name,
					},
				},
			}
			Expect(envTest.Client.Create(ctx, serviceAccount)).To(Succeed())

			modelURL, err := apis.ParseURL("s3://user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
						},
					},
				},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// retrieve the created deployments
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the deployments
			validateStorageInitializerIsConfigured(expectedMainDeployment, "s3://user-id/repo-id:tag")
			validateStorageInitializerIsConfigured(expectedPrefillDeployment, "s3://user-id/repo-id:tag")

			// validate the storage initializer credentials are properly set
			expectedEnvVars := createExpectedS3ConfigEnvVars(
				secretName,
				s3UseHttps,
				s3Endpoint,
				s3Anon,
				"http://"+s3Endpoint,
				s3Region,
				localCaBundleConfigMapName,
				"/path/to",
				"/path/to/localcerts.crt",
			)
			validateStorageInitializerCredentials(expectedMainDeployment, expectedEnvVars)
			validateStorageInitializerCredentials(expectedPrefillDeployment, expectedEnvVars)

			var defaultMode int32 = 420
			expectedCaBundleVolume := []corev1.Volume{
				{
					Name: CaBundleVolumeName,
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: localCaBundleConfigMapName,
							},
							DefaultMode: &defaultMode,
						},
					},
				},
			}
			validateStorageInitializerVolumes(expectedMainDeployment, expectedCaBundleVolume)
			validateStorageInitializerVolumes(expectedPrefillDeployment, expectedCaBundleVolume)

			expectedCaBundleVolumeMount := []corev1.VolumeMount{
				{
					Name:      CaBundleVolumeName,
					MountPath: "/path/to",
					ReadOnly:  true,
				},
			}
			validateStorageInitializerVolumeMounts(expectedMainDeployment, expectedCaBundleVolumeMount)
			validateStorageInitializerVolumeMounts(expectedPrefillDeployment, expectedCaBundleVolumeMount)
		})

		It("should use storage-initializer and set proper env variables when uri starts with s3:// and credentials are configured", func(ctx SpecContext) {
			// create the global s3 ca bundle configmap
			globalS3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "global-s3-custom-certs",
					Namespace: constants.KServeNamespace,
				},
				Data: map[string]string{
					"cabundle.crt": "global-test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			defer func() {
				Expect(envTest.Client.Delete(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			}()

			// patch the infernceservice-config configmap
			patchInferenceServiceConfig(ctx, "storageInitializer", isvcConfigPatchStorageInit)
			defer restoreInferenceServiceConfig(ctx)

			// setup test dependencies
			svcName := "test-llm-storage-s3-with-credentials"
			testNs := NewTestNamespace(ctx, envTest)

			s3CaBundleConfigMapName := "s3-custom-certs"
			s3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s3CaBundleConfigMapName,
					Namespace: testNs.Name,
				},
				Data: map[string]string{
					"s3.crt": "test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, s3CaBundleconfigMap)).To(Succeed())

			secretName := kmeta.ChildName(svcName, "-secret")
			s3Endpoint := "s3-credentials-test.kserve:9000"
			s3UseHttps := "0"
			s3Region := "us-south"
			s3Anon := "false"
			credentialSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: testNs.Name,
					Annotations: map[string]string{
						s3.InferenceServiceS3SecretEndpointAnnotation:    s3Endpoint,
						s3.InferenceServiceS3SecretHttpsAnnotation:       s3UseHttps,
						s3.InferenceServiceS3SecretRegionAnnotation:      s3Region,
						s3.InferenceServiceS3UseAnonymousCredential:      s3Anon,
						s3.InferenceServiceS3CABundleConfigMapAnnotation: s3CaBundleConfigMapName,
						s3.InferenceServiceS3CABundleAnnotation:          "/path/to/s3.crt",
					},
				},
				StringData: map[string]string{
					s3.AWSAccessKeyId:     "test-id",
					s3.AWSSecretAccessKey: "test-secret",
				},
			}
			Expect(envTest.Client.Create(ctx, credentialSecret)).To(Succeed())

			serviceAccountName := kmeta.ChildName(svcName, "-sa")
			serviceAccount := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      serviceAccountName,
					Namespace: testNs.Name,
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      secretName,
						Namespace: testNs.Name,
					},
				},
			}
			Expect(envTest.Client.Create(ctx, serviceAccount)).To(Succeed())

			modelURL, err := apis.ParseURL("s3://bucket/model")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
						},
					},
				},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// retrieve the created deployments
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the deployments
			validateStorageInitializerIsConfigured(expectedMainDeployment, "s3://bucket/model")
			validateStorageInitializerIsConfigured(expectedPrefillDeployment, "s3://bucket/model")

			// validate the storage initializer credentials are properly set
			expectedEnvVars := createExpectedS3ConfigEnvVars(
				credentialSecret.Name,
				s3UseHttps,
				s3Endpoint,
				s3Anon,
				"http://"+s3Endpoint,
				s3Region,
				s3CaBundleConfigMapName,
				"/path/to",
				"/path/to/s3.crt",
			)
			validateStorageInitializerCredentials(expectedMainDeployment, expectedEnvVars)
			validateStorageInitializerCredentials(expectedPrefillDeployment, expectedEnvVars)

			var defaultMode int32 = 420
			expectedCaBundleVolume := []corev1.Volume{
				{
					Name: CaBundleVolumeName,
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: s3CaBundleConfigMapName,
							},
							DefaultMode: &defaultMode,
						},
					},
				},
			}
			validateStorageInitializerVolumes(expectedMainDeployment, expectedCaBundleVolume)
			validateStorageInitializerVolumes(expectedPrefillDeployment, expectedCaBundleVolume)

			expectedCaBundleVolumeMount := []corev1.VolumeMount{
				{
					Name:      CaBundleVolumeName,
					MountPath: "/path/to",
					ReadOnly:  true,
				},
			}
			validateStorageInitializerVolumeMounts(expectedMainDeployment, expectedCaBundleVolumeMount)
			validateStorageInitializerVolumeMounts(expectedPrefillDeployment, expectedCaBundleVolumeMount)
		})

		It("should use storage-initializer and set proper env variables when uri starts with s3:// and credentials are configured for IAM", func(ctx SpecContext) {
			// create the global s3 ca bundle configmap
			globalS3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "global-s3-custom-certs",
					Namespace: constants.KServeNamespace,
				},
				Data: map[string]string{
					"cabundle.crt": "global-test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			defer func() {
				Expect(envTest.Client.Delete(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			}()

			// patch the infernceservice-config configmap
			patchInferenceServiceConfig(ctx, "storageInitializer", isvcConfigPatchStorageInit)
			defer restoreInferenceServiceConfig(ctx)

			// setup test dependencies
			svcName := "test-llm-storage-s3-with-iam-credentials"
			testNs := NewTestNamespace(ctx, envTest)

			s3CaBundleConfigMapName := "s3-custom-certs"
			s3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s3CaBundleConfigMapName,
					Namespace: testNs.Name,
				},
				Data: map[string]string{
					"s3.crt": "test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, s3CaBundleconfigMap)).To(Succeed())

			serviceAccountName := kmeta.ChildName(svcName, "-sa")
			s3IamRole := "arn:aws:iam::123456789012:role/s3access"
			s3Endpoint := "s3-credentials-test.kserve:9000"
			s3UseHttps := "0"
			s3Region := "us-south"
			s3Anon := "false"
			serviceAccount := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      serviceAccountName,
					Namespace: testNs.Name,
					Annotations: map[string]string{
						credentials.AwsIrsaAnnotationKey:                 s3IamRole,
						s3.InferenceServiceS3SecretEndpointAnnotation:    s3Endpoint,
						s3.InferenceServiceS3SecretHttpsAnnotation:       s3UseHttps,
						s3.InferenceServiceS3SecretRegionAnnotation:      s3Region,
						s3.InferenceServiceS3UseAnonymousCredential:      s3Anon,
						s3.InferenceServiceS3CABundleConfigMapAnnotation: s3CaBundleConfigMapName,
						s3.InferenceServiceS3CABundleAnnotation:          "/path/to/s3.crt",
					},
				},
			}
			Expect(envTest.Client.Create(ctx, serviceAccount)).To(Succeed())

			modelURL, err := apis.ParseURL("s3://bucket/model")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
						},
					},
				},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// retrieve the created deployments
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the deployments
			validateStorageInitializerIsConfigured(expectedMainDeployment, "s3://bucket/model")
			validateStorageInitializerIsConfigured(expectedPrefillDeployment, "s3://bucket/model")

			// validate the storage initializer credentials are properly set
			expectedEnvVars := createExpectedS3ConfigEnvVars(
				"",
				s3UseHttps,
				s3Endpoint,
				s3Anon,
				"http://"+s3Endpoint,
				s3Region,
				s3CaBundleConfigMapName,
				"/path/to",
				"/path/to/s3.crt",
			)
			validateStorageInitializerCredentials(expectedMainDeployment, expectedEnvVars)
			validateStorageInitializerCredentials(expectedPrefillDeployment, expectedEnvVars)

			var defaultMode int32 = 420
			expectedCaBundleVolume := []corev1.Volume{
				{
					Name: CaBundleVolumeName,
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: s3CaBundleConfigMapName,
							},
							DefaultMode: &defaultMode,
						},
					},
				},
			}
			validateStorageInitializerVolumes(expectedMainDeployment, expectedCaBundleVolume)
			validateStorageInitializerVolumes(expectedPrefillDeployment, expectedCaBundleVolume)

			expectedCaBundleVolumeMount := []corev1.VolumeMount{
				{
					Name:      CaBundleVolumeName,
					MountPath: "/path/to",
					ReadOnly:  true,
				},
			}
			validateStorageInitializerVolumeMounts(expectedMainDeployment, expectedCaBundleVolumeMount)
			validateStorageInitializerVolumeMounts(expectedPrefillDeployment, expectedCaBundleVolumeMount)

			// validate the role-arn annotation was properly propagated to the created service account
			expectedServiceAccount := &corev1.ServiceAccount{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      serviceAccountName,
					Namespace: testNs.Name,
				}, expectedServiceAccount)
			}).WithContext(ctx).Should(Succeed())
			Expect(expectedServiceAccount.Annotations[credentials.AwsIrsaAnnotationKey]).To(BeEquivalentTo(s3IamRole))
		})

		It("should NOT create storage-initializer when explicitly disabled for s3:// URI", func(ctx SpecContext) {
			// given
			svcName := "test-llm-storage-s3-disabled"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("s3://user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					StorageInitializer: &v1alpha2.StorageInitializerSpec{
						Enabled: ptr.To(false),
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Validate NO storage-initializer was created
			validateNoStorageInitializer(expectedMainDeployment)
			validateNoStorageInitializer(expectedPrefillDeployment)
		})

		It("should NOT create storage-initializer when explicitly disabled for hf:// URI", func(ctx SpecContext) {
			// given
			svcName := "test-llm-storage-hf-disabled"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("hf://meta-llama/Llama-3.2-1B-Instruct")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					StorageInitializer: &v1alpha2.StorageInitializerSpec{
						Enabled: ptr.To(false),
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Validate NO storage-initializer was created
			validateNoStorageInitializer(expectedMainDeployment)
			validateNoStorageInitializer(expectedPrefillDeployment)
		})

		It("should NOT configure PVC storage when storage-initializer is disabled", func(ctx SpecContext) {
			// given
			svcName := "test-llm-storage-pvc-si-disabled"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("pvc://facebook-models/opt-125m")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					StorageInitializer: &v1alpha2.StorageInitializerSpec{
						Enabled: ptr.To(false),
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Validate NO PVC storage is configured when storage-initializer is disabled
			validateNoPvcStorage(expectedMainDeployment)
			validateNoPvcStorage(expectedPrefillDeployment)
			// Validate NO storage-initializer was created
			validateNoStorageInitializer(expectedMainDeployment)
			validateNoStorageInitializer(expectedPrefillDeployment)
		})

		It("should NOT configure OCI storage when storage-initializer is disabled", func(ctx SpecContext) {
			// given
			svcName := "test-llm-storage-oci-si-disabled"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("oci://registry.io/user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					StorageInitializer: &v1alpha2.StorageInitializerSpec{
						Enabled: ptr.To(false),
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Validate NO OCI storage is configured when storage-initializer is disabled
			validateNoOciStorage(expectedMainDeployment)
			validateNoOciStorage(expectedPrefillDeployment)
			// Validate NO storage-initializer was created
			validateNoStorageInitializer(expectedMainDeployment)
			validateNoStorageInitializer(expectedPrefillDeployment)
		})

		It("should rewrite model URI to PVC when local model cache labels are present", func(ctx SpecContext) {
			// given
			patchInferenceServiceConfig(ctx, "localModel", isvcConfigPatchLocalModelEnabled)
			defer restoreInferenceServiceConfig(ctx)

			svcName := "test-llm-storage-local-cache"
			testNs := NewTestNamespace(ctx, envTest)

			sourceUri := "hf://meta-llama/Llama-3.2-1B"
			modelURL, err := apis.ParseURL(sourceUri)
			Expect(err).ToNot(HaveOccurred())

			storageKey := v1alpha1.GetStorageKey(sourceUri)
			nodeGroup := "gpu1"

			// The defaulting webhook, not the test, owns the local model cache labels and
			// annotations the controller reads - it derives them from a matching cache.
			localModelCache := &v1alpha1.LocalModelCache{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-cache",
				},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: sourceUri,
					ModelSize:      resource.MustParse("10Gi"),
					NodeGroups:     []string{nodeGroup},
				},
			}
			Expect(envTest.Create(ctx, localModelCache)).To(Succeed())
			defer func() {
				Expect(envTest.Delete(ctx, localModelCache)).To(Succeed())
			}()

			pvcName := localModelCache.Name + "-" + nodeGroup

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - the defaulter resolved the cache onto the resource
			Eventually(func(g Gomega, ctx context.Context) error {
				defaulted := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), defaulted); err != nil {
					return err
				}
				g.Expect(defaulted.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, localModelCache.Name))
				g.Expect(defaulted.Annotations).To(HaveKeyWithValue(constants.LocalModelSourceUriAnnotationKey, sourceUri))
				g.Expect(defaulted.Annotations).To(HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, pvcName))
				return nil
			}).WithContext(ctx).Should(Succeed())

			// and - main deployment uses PVC mount with rewritten URI
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			mainContainer := utils.GetContainerWithName(&expectedMainDeployment.Spec.Template.Spec, "main")
			Expect(mainContainer).ToNot(BeNil())

			Expect(expectedMainDeployment.Spec.Template.Spec.Volumes).To(ContainElement(And(
				HaveField("Name", constants.PvcSourceMountName),
				HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", pvcName),
			)))

			Expect(mainContainer.VolumeMounts).To(ContainElement(And(
				HaveField("Name", constants.PvcSourceMountName),
				HaveField("MountPath", constants.DefaultModelLocalMountPath),
				HaveField("ReadOnly", BeTrue()),
				HaveField("SubPath", "models/"+storageKey+"/"),
			)))

			// Verify NO storage-initializer was created (model comes from local cache PVC)
			validateNoStorageInitializer(expectedMainDeployment)
		})

		It("should fail closed while the shared-PVC cache is not ready, then serve from the cache once ready", func(ctx SpecContext) {
			// given
			patchInferenceServiceConfig(ctx, "localModel", isvcConfigPatchLocalModelEnabled)
			defer restoreInferenceServiceConfig(ctx)

			svcName := "test-llm-storage-shared-cache-wait"
			testNs := NewTestNamespace(ctx, envTest)

			sourceUri := "hf://meta-llama/Llama-3.2-1B"
			modelURL, err := apis.ParseURL(sourceUri)
			Expect(err).ToNot(HaveOccurred())

			pvcRef := "shared-model-pvc"
			claim := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: pvcRef, Namespace: testNs.Name},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
					},
				},
			}
			Expect(envTest.Create(ctx, claim)).To(Succeed())
			// The fail-closed wait requires opting into the CacheRequired policy;
			// the default (FallbackToSource) policy is not gated.
			annotations := map[string]string{
				constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
			}
			// The defaulting webhook binds the workload to the matching shared-PVC
			// cache even though it is not Ready yet (fail-closed intent).
			sharedCache := &v1alpha1.LocalModelNamespaceCache{
				ObjectMeta: metav1.ObjectMeta{Name: "shared-wait-cache", Namespace: testNs.Name},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: sourceUri,
					ModelSize:      resource.MustParse("10Gi"),
					PVCRef:         &pvcRef,
				},
			}
			Expect(envTest.Create(ctx, sharedCache)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, sharedCache)
				Expect(envTest.Delete(ctx, claim)).To(Succeed())
			}()

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:        svcName,
					Namespace:   testNs.Name,
					Annotations: annotations,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - the defaulter records the binding to the not-ready cache
			Eventually(func(g Gomega, ctx context.Context) error {
				defaulted := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), defaulted); err != nil {
					return err
				}
				g.Expect(defaulted.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, sharedCache.Name))
				g.Expect(defaulted.Labels).To(HaveKeyWithValue(constants.LocalModelNamespaceLabel, testNs.Name))
				g.Expect(defaulted.Annotations).To(HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, pvcRef))
				return nil
			}).WithContext(ctx).Should(Succeed())

			// and - the workload waits for the cache instead of falling back to the
			// original source URI: no deployment is created while the cache is not Ready
			Consistently(func(ctx context.Context) bool {
				return apierrors.IsNotFound(envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, &appsv1.Deployment{}))
			}).WithContext(ctx).WithTimeout(10 * time.Second).Should(BeTrue())

			// when - the cache import completes: the controller both reports
			// Ready and records that the import landed on the current claim
			Eventually(func(ctx context.Context) error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(sharedCache), current); err != nil {
					return err
				}
				live := &corev1.PersistentVolumeClaim{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(claim), live); err != nil {
					return err
				}
				current.Status.MarkReady(current.Generation)
				current.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: live.UID}
				return envTest.Status().Update(ctx, current)
			}).WithContext(ctx).Should(Succeed())

			// then - the workload is created and serves from the cache PVC
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedMainDeployment.Spec.Template.Spec.Volumes).To(ContainElement(And(
				HaveField("Name", constants.PvcSourceMountName),
				HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", pvcRef),
			)))
			validateNoStorageInitializer(expectedMainDeployment)
		})

		It("should bind a CacheRequired workload that was created before its matching shared-PVC cache", func(ctx SpecContext) {
			// given
			patchInferenceServiceConfig(ctx, "localModel", isvcConfigPatchLocalModelEnabled)
			defer restoreInferenceServiceConfig(ctx)

			svcName := "test-llm-storage-cache-created-late"
			testNs := NewTestNamespace(ctx, envTest)

			sourceUri := "hf://meta-llama/Llama-3.2-1B"
			modelURL, err := apis.ParseURL(sourceUri)
			Expect(err).ToNot(HaveOccurred())

			// The workload opts into the CacheRequired policy, but no matching
			// cache exists yet: the defaulting webhook finds nothing to bind,
			// so reconciliation waits for a cache without falling back to the
			// source URI.
			annotations := map[string]string{
				constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
			}
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:        svcName,
					Namespace:   testNs.Name,
					Annotations: annotations,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// and - the matching cache (and its claim) appear while the
			// workload is waiting
			pvcRef := "late-model-pvc"
			claim := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: pvcRef, Namespace: testNs.Name},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
					},
				},
			}
			Expect(envTest.Create(ctx, claim)).To(Succeed())
			sharedCache := &v1alpha1.LocalModelNamespaceCache{
				ObjectMeta: metav1.ObjectMeta{Name: "late-cache", Namespace: testNs.Name},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: sourceUri,
					ModelSize:      resource.MustParse("10Gi"),
					PVCRef:         &pvcRef,
				},
			}
			Expect(envTest.Create(ctx, sharedCache)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, sharedCache)
				Expect(envTest.Delete(ctx, claim)).To(Succeed())
			}()

			// then - the controller re-runs the cache selection and binds the
			// waiting workload without any edit to its spec
			Eventually(func(g Gomega, ctx context.Context) error {
				defaulted := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), defaulted); err != nil {
					return err
				}
				g.Expect(defaulted.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, sharedCache.Name))
				g.Expect(defaulted.Labels).To(HaveKeyWithValue(constants.LocalModelNamespaceLabel, testNs.Name))
				g.Expect(defaulted.Annotations).To(HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, pvcRef))
				return nil
			}).WithContext(ctx).Should(Succeed())

			// when - the cache import completes on the current claim
			Eventually(func(ctx context.Context) error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(sharedCache), current); err != nil {
					return err
				}
				live := &corev1.PersistentVolumeClaim{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(claim), live); err != nil {
					return err
				}
				current.Status.MarkReady(current.Generation)
				current.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: live.UID}
				return envTest.Status().Update(ctx, current)
			}).WithContext(ctx).Should(Succeed())

			// then - the workload is created and serves from the cache PVC
			// instead of keeping the fail-closed wait
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedMainDeployment.Spec.Template.Spec.Volumes).To(ContainElement(And(
				HaveField("Name", constants.PvcSourceMountName),
				HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", pvcRef),
			)))
			validateNoStorageInitializer(expectedMainDeployment)
		})

		It("should fall back to the source URI while the shared-PVC cache is not ready without the CacheRequired policy", func(ctx SpecContext) {
			// given
			patchInferenceServiceConfig(ctx, "localModel", isvcConfigPatchLocalModelEnabled)
			defer restoreInferenceServiceConfig(ctx)

			svcName := "test-llm-storage-shared-cache-fallback"
			testNs := NewTestNamespace(ctx, envTest)

			sourceUri := "hf://meta-llama/Llama-3.2-1B"
			modelURL, err := apis.ParseURL(sourceUri)
			Expect(err).ToNot(HaveOccurred())

			pvcRef := "shared-model-pvc"
			sharedCache := &v1alpha1.LocalModelNamespaceCache{
				ObjectMeta: metav1.ObjectMeta{Name: "shared-fallback-cache", Namespace: testNs.Name},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: sourceUri,
					ModelSize:      resource.MustParse("10Gi"),
					PVCRef:         &pvcRef,
				},
			}
			Expect(envTest.Create(ctx, sharedCache)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, sharedCache)
			}()

			// No local-model-cache-policy annotation: the FallbackToSource default
			// keeps the pre-gate behavior - the workload is not bound to the
			// not-ready cache and downloads from the original source URI.
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - the workload downloads from the source URI and no cache
			// condition is reported.
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			validateStorageInitializerIsConfigured(expectedMainDeployment, sourceUri)
			Consistently(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.GetCondition(v1alpha2.LocalModelCacheReady)).To(BeNil())
			}).WithContext(ctx).WithTimeout(5 * time.Second).Should(Succeed())
		})

		It("should keep serving a bound CacheRequired workload from the import record of a degraded shared-PVC cache, while a newly-bound workload waits", func(ctx SpecContext) {
			// given
			patchInferenceServiceConfig(ctx, "localModel", isvcConfigPatchLocalModelEnabled)
			defer restoreInferenceServiceConfig(ctx)

			svcName := "test-llm-storage-shared-cache-degraded"
			testNs := NewTestNamespace(ctx, envTest)

			sourceUri := "hf://meta-llama/Llama-3.2-1B"
			modelURL, err := apis.ParseURL(sourceUri)
			Expect(err).ToNot(HaveOccurred())

			pvcRef := "shared-degraded-pvc"
			claim := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: pvcRef, Namespace: testNs.Name},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
					},
				},
			}
			Expect(envTest.Create(ctx, claim)).To(Succeed())

			// A cache that completed an import onto the claim and is Ready: the
			// workload binds and starts serving from the claim first.
			sharedCache := &v1alpha1.LocalModelNamespaceCache{
				ObjectMeta: metav1.ObjectMeta{Name: "shared-degraded-cache", Namespace: testNs.Name},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: sourceUri,
					ModelSize:      resource.MustParse("10Gi"),
					PVCRef:         &pvcRef,
				},
			}
			Expect(envTest.Create(ctx, sharedCache)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, sharedCache)
				Expect(envTest.Delete(ctx, claim)).To(Succeed())
			}()
			markSharedCacheImported := func(ctx SpecContext, ready bool) error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(sharedCache), current); err != nil {
					return err
				}
				live := &corev1.PersistentVolumeClaim{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(claim), live); err != nil {
					return err
				}
				if ready {
					current.Status.MarkReady(current.Generation)
				} else {
					current.Status.MarkNotReady(v1alpha1.ReasonReimportBlocked, "node agents behind", current.Generation)
				}
				current.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: live.UID}
				return envTest.Status().Update(ctx, current)
			}
			Eventually(markSharedCacheImported).WithContext(ctx).WithArguments(true).Should(Succeed())

			newCacheRequiredLlmSvc := func(name string) *v1alpha2.LLMInferenceService {
				return &v1alpha2.LLMInferenceService{
					ObjectMeta: metav1.ObjectMeta{
						Name:      name,
						Namespace: testNs.Name,
						Annotations: map[string]string{
							constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
						},
					},
					Spec: v1alpha2.LLMInferenceServiceSpec{
						Model: v1alpha2.LLMModelSpec{
							Name: ptr.To("foo"),
							URI:  *modelURL,
						},
						WorkloadSpec: v1alpha2.WorkloadSpec{},
						Router: &v1alpha2.RouterSpec{
							Route:     &v1alpha2.GatewayRoutesSpec{},
							Gateway:   &v1alpha2.GatewaySpec{},
							Scheduler: &v1alpha2.SchedulerSpec{},
						},
						Prefill: &v1alpha2.WorkloadSpec{},
					},
				}
			}

			llmSvc := newCacheRequiredLlmSvc(svcName)
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// The workload binds while the cache is Ready and serves from the claim.
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())
			Expect(expectedMainDeployment.Spec.Template.Spec.Volumes).To(ContainElement(And(
				HaveField("Name", constants.PvcSourceMountName),
				HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", pvcRef),
			)))
			validateNoStorageInitializer(expectedMainDeployment)

			// The service sets spec.prefill, and the controller creates the prefill
			// Deployment after the main one. Wait for it too, so prefill is bound
			// while the cache is still Ready and is not treated as a new role.
			prefill := getDeployment(ctx, svcName+"-kserve-prefill", testNs.Name)
			Expect(prefill.Spec.Template.Spec.Volumes).To(ContainElement(And(
				HaveField("Name", constants.PvcSourceMountName),
				HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", pvcRef),
			)))

			// when - the cache is degraded (e.g. node agents behind, re-import
			// blocked) while the import record still attests the live claim
			Eventually(markSharedCacheImported).WithContext(ctx).WithArguments(false).Should(Succeed())

			// then - the already-bound workload keeps serving from the attested
			// claim, and the agent-side degradation surfaces through the
			// LocalModelCacheReady condition rather than a reconcile error.
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				cond := current.Status.GetCondition(v1alpha2.LocalModelCacheReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
				g.Expect(cond.Reason).To(Equal(v1alpha2.SharedPVCServingFromImportRecordReason))
				g.Expect(cond.Message).To(ContainSubstring(v1alpha1.ReasonReimportBlocked))
			}).WithContext(ctx).Should(Succeed())

			// and - the sidecar rewrites (scheduler, prefill) run with the same
			// unresolved model config: only the main workload owns the
			// LocalModelCacheReady condition, so the degraded reason persists
			// instead of being reset by a sidecar that only sees the base model.
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, &appsv1.Deployment{})
			}).WithContext(ctx).Should(Succeed())
			Consistently(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				cond := current.Status.GetCondition(v1alpha2.LocalModelCacheReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
				g.Expect(cond.Reason).To(Equal(v1alpha2.SharedPVCServingFromImportRecordReason))
			}).WithContext(ctx).WithTimeout(10 * time.Second).Should(Succeed())

			Consistently(func(g Gomega, ctx context.Context) {
				serving := &appsv1.Deployment{}
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, serving)).To(Succeed())
				g.Expect(serving.Spec.Template.Spec.Volumes).To(ContainElement(And(
					HaveField("Name", constants.PvcSourceMountName),
					HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", pvcRef),
				)))
				validateNoStorageInitializer(serving)
			}).WithContext(ctx).WithTimeout(10 * time.Second).Should(Succeed())

			// and - a workload first bound while the cache is degraded has never
			// served from the claim, so it waits for a Ready cache instead of
			// serving a copy of unknown freshness.
			waitingSvc := newCacheRequiredLlmSvc(svcName + "-late")
			Expect(envTest.Create(ctx, waitingSvc)).To(Succeed())
			Consistently(func(ctx context.Context) bool {
				return apierrors.IsNotFound(envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-late-kserve",
					Namespace: testNs.Name,
				}, &appsv1.Deployment{}))
			}).WithContext(ctx).WithTimeout(10 * time.Second).Should(BeTrue())

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(waitingSvc), current)).To(Succeed())
				cond := current.Status.GetCondition(v1alpha2.LocalModelCacheReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
				g.Expect(cond.Reason).To(Equal(v1alpha2.SharedPVCImportIncompleteReason))
				g.Expect(cond.Message).To(ContainSubstring(v1alpha1.ReasonReimportBlocked))
			}).WithContext(ctx).Should(Succeed())
		})

		It("should keep an established binding while the shared-PVC cache is transiently not ready", func(ctx SpecContext) {
			// given
			patchInferenceServiceConfig(ctx, "localModel", isvcConfigPatchLocalModelEnabled)
			defer restoreInferenceServiceConfig(ctx)

			svcName := "test-llm-storage-shared-cache-stay-bound"
			testNs := NewTestNamespace(ctx, envTest)

			sourceUri := "hf://meta-llama/Llama-3.2-1B"
			modelURL, err := apis.ParseURL(sourceUri)
			Expect(err).ToNot(HaveOccurred())

			pvcRef := "shared-model-pvc"
			sharedCache := &v1alpha1.LocalModelNamespaceCache{
				ObjectMeta: metav1.ObjectMeta{Name: "shared-bound-cache", Namespace: testNs.Name},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: sourceUri,
					ModelSize:      resource.MustParse("10Gi"),
					PVCRef:         &pvcRef,
				},
			}
			Expect(envTest.Create(ctx, sharedCache)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, sharedCache)
			}()
			Eventually(func(ctx context.Context) error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(sharedCache), current); err != nil {
					return err
				}
				current.Status.MarkReady(current.Generation)
				return envTest.Status().Update(ctx, current)
			}).WithContext(ctx).Should(Succeed())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// the workload is bound and its deployment serves from the cache PVC
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			// when - the cache drops to NotReady while the import record still
			// attests the claim: under the default policy the #6590 selection
			// semantics keep the binding (a bound consumer is released only when
			// the import record is cleared).
			Eventually(func(ctx context.Context) error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(sharedCache), current); err != nil {
					return err
				}
				current.Status.MarkNotReady(v1alpha1.ReasonImportRunning, "Import Job is running", current.Generation)
				current.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "shared-model-pvc-uid"}
				return envTest.Status().Update(ctx, current)
			}).WithContext(ctx).Should(Succeed())

			// then - an update through the defaulting webhook keeps the binding
			// instead of reverting the workload to its original source URI
			Eventually(func(g Gomega, ctx context.Context) error {
				current := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
					return err
				}
				metav1.SetMetaDataLabel(&current.ObjectMeta, "rebind-test", "true")
				return envTest.Update(ctx, current)
			}).WithContext(ctx).Should(Succeed())

			Consistently(func(g Gomega, ctx context.Context) {
				defaulted := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), defaulted)).To(Succeed())
				g.Expect(defaulted.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, sharedCache.Name))
				g.Expect(defaulted.Annotations).To(HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, pvcRef))
			}).WithContext(ctx).WithTimeout(10 * time.Second).Should(Succeed())
		})

		It("should fail closed while a LoRA adapter's shared-PVC cache is not ready, then mount the adapter once ready", func(ctx SpecContext) {
			// given
			patchInferenceServiceConfig(ctx, "localModel", isvcConfigPatchLocalModelEnabled)
			defer restoreInferenceServiceConfig(ctx)

			svcName := "test-llm-storage-shared-cache-lora-wait"
			testNs := NewTestNamespace(ctx, envTest)

			baseUri := "hf://meta-llama/Llama-3.2-1B"
			adapterUri := "hf://org/lora-adapter"
			modelURL, err := apis.ParseURL(baseUri)
			Expect(err).ToNot(HaveOccurred())
			adapterURL, err := apis.ParseURL(adapterUri)
			Expect(err).ToNot(HaveOccurred())
			adapterStorageKey := v1alpha1.GetStorageKey(adapterUri)

			pvcRef := "shared-adapter-pvc"
			claim := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: pvcRef, Namespace: testNs.Name},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
					},
				},
			}
			Expect(envTest.Create(ctx, claim)).To(Succeed())
			// The defaulting webhook binds the adapter to the matching shared-PVC cache
			// even though it is not Ready yet (fail-closed intent). The fail-closed wait
			// requires opting into the CacheRequired policy.
			sharedCache := &v1alpha1.LocalModelNamespaceCache{
				ObjectMeta: metav1.ObjectMeta{Name: "shared-adapter-cache", Namespace: testNs.Name},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: adapterUri,
					ModelSize:      resource.MustParse("10Gi"),
					PVCRef:         &pvcRef,
				},
			}
			Expect(envTest.Create(ctx, sharedCache)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, sharedCache)
				Expect(envTest.Delete(ctx, claim)).To(Succeed())
			}()

			// The base model has its own shared-PVC cache as well: a CacheRequired
			// workload must not download its uncached base model from the original
			// source URI while an adapter import is pending - it fails closed for
			// the base model too and serves both from their claims once imported.
			basePvcRef := "shared-base-pvc"
			baseClaim := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: basePvcRef, Namespace: testNs.Name},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
					},
				},
			}
			Expect(envTest.Create(ctx, baseClaim)).To(Succeed())
			baseStorageKey := v1alpha1.GetStorageKey(baseUri)
			baseCache := &v1alpha1.LocalModelNamespaceCache{
				ObjectMeta: metav1.ObjectMeta{Name: "shared-base-cache", Namespace: testNs.Name},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: baseUri,
					ModelSize:      resource.MustParse("10Gi"),
					PVCRef:         &basePvcRef,
				},
			}
			Expect(envTest.Create(ctx, baseCache)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, baseCache)
				Expect(envTest.Delete(ctx, baseClaim)).To(Succeed())
			}()

			markCacheImported := func(cache *v1alpha1.LocalModelNamespaceCache, pvcName string) func(ctx SpecContext) error {
				return func(ctx SpecContext) error {
					current := &v1alpha1.LocalModelNamespaceCache{}
					if err := envTest.Get(ctx, client.ObjectKeyFromObject(cache), current); err != nil {
						return err
					}
					live := &corev1.PersistentVolumeClaim{}
					if err := envTest.Get(ctx, types.NamespacedName{Name: pvcName, Namespace: current.Namespace}, live); err != nil {
						return err
					}
					current.Status.MarkReady(current.Generation)
					current.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: live.UID}
					return envTest.Status().Update(ctx, current)
				}
			}

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
					Annotations: map[string]string{
						constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
					},
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
						LoRA: &v1alpha2.LoRASpec{
							Adapters: []v1alpha2.LLMModelSpec{{Name: ptr.To("my-adapter"), URI: *adapterURL}},
						},
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - the defaulter records the adapter's wait binding
			Eventually(func(g Gomega, ctx context.Context) error {
				defaulted := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), defaulted); err != nil {
					return err
				}
				g.Expect(defaulted.Annotations).To(HaveKeyWithValue(constants.LocalModelLoRAAnnotationKey,
					fmt.Sprintf(`{"my-adapter":{"cache":%q,"namespace":%q}}`, sharedCache.Name, testNs.Name)))
				return nil
			}).WithContext(ctx).Should(Succeed())

			// and - the workload waits for the adapter import instead of mounting the
			// incomplete claim: no deployment is created while the cache is not Ready
			Consistently(func(ctx context.Context) bool {
				return apierrors.IsNotFound(envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, &appsv1.Deployment{}))
			}).WithContext(ctx).WithTimeout(10 * time.Second).Should(BeTrue())

			// and - the wait surfaces as an actionable warning event
			Eventually(func(g Gomega, ctx context.Context) {
				events := &corev1.EventList{}
				g.Expect(envTest.List(ctx, events, client.InNamespace(testNs.Name))).To(Succeed())
				found := false
				for i := range events.Items {
					if events.Items[i].Reason == "LocalModelCacheNotReady" &&
						events.Items[i].InvolvedObject.Kind == "LLMInferenceService" &&
						events.Items[i].InvolvedObject.Name == svcName {
						found = true
					}
				}
				g.Expect(found).To(BeTrue())
			}).WithContext(ctx).Should(Succeed())

			// when - both imports complete
			Eventually(markCacheImported(sharedCache, pvcRef)).WithContext(ctx).Should(Succeed())
			Eventually(markCacheImported(baseCache, basePvcRef)).WithContext(ctx).Should(Succeed())

			// then - the workload is created: the base model and the adapter both
			// mount from their cache PVCs instead of downloading from source
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			mainContainer := utils.GetContainerWithName(&expectedMainDeployment.Spec.Template.Spec, "main")
			Expect(mainContainer).ToNot(BeNil())
			Expect(mainContainer.VolumeMounts).To(ContainElement(And(
				HaveField("MountPath", "/mnt/lora/my-adapter"),
				HaveField("ReadOnly", BeTrue()),
				HaveField("SubPath", "models/"+adapterStorageKey+"/"),
			)))
			Expect(expectedMainDeployment.Spec.Template.Spec.Volumes).To(ContainElement(And(
				HaveField("Name", "lora-pvc-my-adapter"),
				HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", pvcRef),
			)))
			Expect(expectedMainDeployment.Spec.Template.Spec.Volumes).To(ContainElement(And(
				HaveField("Name", constants.PvcSourceMountName),
				HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", basePvcRef),
			)))
			Expect(mainContainer.VolumeMounts).To(ContainElement(And(
				HaveField("Name", constants.PvcSourceMountName),
				HaveField("MountPath", constants.DefaultModelLocalMountPath),
				HaveField("ReadOnly", BeTrue()),
				HaveField("SubPath", "models/"+baseStorageKey+"/"),
			)))
			Expect(mainContainer.Args).To(ContainElement("--enable-lora"))
			Expect(mainContainer.Args).To(ContainElement("--lora-modules"))
			validateNoStorageInitializer(expectedMainDeployment)
		})

		It("should fail closed when a CacheRequired LoRA adapter has no cache entry at all", func(ctx SpecContext) {
			// given
			patchInferenceServiceConfig(ctx, "localModel", isvcConfigPatchLocalModelEnabled)
			defer restoreInferenceServiceConfig(ctx)

			svcName := "test-llm-storage-lora-uncached"
			testNs := NewTestNamespace(ctx, envTest)

			baseUri := "hf://meta-llama/Llama-3.2-1B"
			adapterUri := "hf://org/never-cached-adapter"
			modelURL, err := apis.ParseURL(baseUri)
			Expect(err).ToNot(HaveOccurred())
			adapterURL, err := apis.ParseURL(adapterUri)
			Expect(err).ToNot(HaveOccurred())

			// The base model has a Ready shared-PVC cache; the adapter has no
			// LocalModelNamespaceCache at all (e.g. created before the admin
			// defines one). Under the CacheRequired policy the workload must
			// wait for the adapter cache instead of silently downloading the
			// adapter from its original source URI.
			basePvcRef := "lora-uncached-base-pvc"
			baseClaim := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: basePvcRef, Namespace: testNs.Name},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
					},
				},
			}
			Expect(envTest.Create(ctx, baseClaim)).To(Succeed())
			baseCache := &v1alpha1.LocalModelNamespaceCache{
				ObjectMeta: metav1.ObjectMeta{Name: "lora-uncached-base-cache", Namespace: testNs.Name},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: baseUri,
					ModelSize:      resource.MustParse("10Gi"),
					PVCRef:         &basePvcRef,
				},
			}
			Expect(envTest.Create(ctx, baseCache)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, baseCache)
				Expect(envTest.Delete(ctx, baseClaim)).To(Succeed())
			}()
			Eventually(func(ctx context.Context) error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(baseCache), current); err != nil {
					return err
				}
				live := &corev1.PersistentVolumeClaim{}
				if err := envTest.Get(ctx, types.NamespacedName{Name: basePvcRef, Namespace: current.Namespace}, live); err != nil {
					return err
				}
				current.Status.MarkReady(current.Generation)
				current.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: live.UID}
				return envTest.Status().Update(ctx, current)
			}).WithContext(ctx).Should(Succeed())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
					Annotations: map[string]string{
						constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
					},
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
						LoRA: &v1alpha2.LoRASpec{
							Adapters: []v1alpha2.LLMModelSpec{{Name: ptr.To("my-adapter"), URI: *adapterURL}},
						},
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - no workload deployment is created (main or prefill) and no
			// storage-initializer ever downloads the uncached adapter from its
			// source URI
			Consistently(func(g Gomega, ctx context.Context) {
				for _, name := range []string{svcName + "-kserve", svcName + "-kserve-prefill"} {
					g.Expect(apierrors.IsNotFound(envTest.Get(ctx, types.NamespacedName{
						Name:      name,
						Namespace: testNs.Name,
					}, &appsv1.Deployment{}))).To(BeTrue())
				}
			}).WithContext(ctx).WithTimeout(10 * time.Second).Should(Succeed())

			// and - the wait surfaces through the cache condition and an
			// actionable warning event naming the adapter
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				cond := current.Status.GetCondition(v1alpha2.LocalModelCacheReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
				g.Expect(cond.Reason).To(Equal(v1alpha2.SharedPVCImportIncompleteReason))
				g.Expect(cond.Message).To(ContainSubstring(adapterUri))

				events := &corev1.EventList{}
				g.Expect(envTest.List(ctx, events, client.InNamespace(testNs.Name))).To(Succeed())
				found := false
				for i := range events.Items {
					if events.Items[i].Reason == "LocalModelCacheNotReady" &&
						events.Items[i].InvolvedObject.Kind == "LLMInferenceService" &&
						events.Items[i].InvolvedObject.Name == svcName {
						found = strings.Contains(events.Items[i].Message, adapterUri)
					}
				}
				g.Expect(found).To(BeTrue())
			}).WithContext(ctx).Should(Succeed())
		})

		It("should keep the degraded adapter condition while sidecars only see the healthy base model", func(ctx SpecContext) {
			// given
			patchInferenceServiceConfig(ctx, "localModel", isvcConfigPatchLocalModelEnabled)
			defer restoreInferenceServiceConfig(ctx)

			svcName := "test-llm-storage-lora-degraded-sidecar"
			testNs := NewTestNamespace(ctx, envTest)

			baseUri := "hf://meta-llama/Llama-3.2-1B"
			adapterUri := "hf://org/lora-degraded-adapter"
			modelURL, err := apis.ParseURL(baseUri)
			Expect(err).ToNot(HaveOccurred())
			adapterURL, err := apis.ParseURL(adapterUri)
			Expect(err).ToNot(HaveOccurred())

			markCache := func(cache *v1alpha1.LocalModelNamespaceCache, pvcName string, ready bool) func(ctx SpecContext) error {
				return func(ctx SpecContext) error {
					current := &v1alpha1.LocalModelNamespaceCache{}
					if err := envTest.Get(ctx, client.ObjectKeyFromObject(cache), current); err != nil {
						return err
					}
					live := &corev1.PersistentVolumeClaim{}
					if err := envTest.Get(ctx, types.NamespacedName{Name: pvcName, Namespace: current.Namespace}, live); err != nil {
						return err
					}
					if ready {
						current.Status.MarkReady(current.Generation)
					} else {
						current.Status.MarkNotReady(v1alpha1.ReasonReimportBlocked, "node agents behind", current.Generation)
					}
					current.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: live.UID}
					return envTest.Status().Update(ctx, current)
				}
			}
			newSharedCache := func(name, pvcName, sourceUri string) (*v1alpha1.LocalModelNamespaceCache, *corev1.PersistentVolumeClaim) {
				pvc := &corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{Name: pvcName, Namespace: testNs.Name},
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
						},
					},
				}
				Expect(envTest.Create(ctx, pvc)).To(Succeed())
				cache := &v1alpha1.LocalModelNamespaceCache{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNs.Name},
					Spec: v1alpha1.LocalModelNamespaceCacheSpec{
						SourceModelUri: sourceUri,
						ModelSize:      resource.MustParse("10Gi"),
						PVCRef:         &pvcName,
					},
				}
				Expect(envTest.Create(ctx, cache)).To(Succeed())
				return cache, pvc
			}

			// Both the base model and the adapter bind to Ready shared-PVC caches
			// first, so the workload is established on both claims. Only the
			// adapter cache then degrades: the base model's view stays all-clear,
			// which is exactly the sidecar (scheduler / tokenizer) configuration.
			baseCache, baseClaim := newSharedCache("lora-degraded-base-cache", "lora-degraded-base-pvc", baseUri)
			adapterCache, adapterClaim := newSharedCache("lora-degraded-adapter-cache", "lora-degraded-adapter-pvc", adapterUri)
			defer func() {
				testNs.DeleteAndWait(ctx, baseCache)
				Expect(envTest.Delete(ctx, baseClaim)).To(Succeed())
				testNs.DeleteAndWait(ctx, adapterCache)
				Expect(envTest.Delete(ctx, adapterClaim)).To(Succeed())
			}()
			Eventually(markCache(baseCache, "lora-degraded-base-pvc", true)).WithContext(ctx).Should(Succeed())
			Eventually(markCache(adapterCache, "lora-degraded-adapter-pvc", true)).WithContext(ctx).Should(Succeed())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
					Annotations: map[string]string{
						constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
					},
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
						LoRA: &v1alpha2.LoRASpec{
							Adapters: []v1alpha2.LLMModelSpec{{Name: ptr.To("my-adapter"), URI: *adapterURL}},
						},
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{},
					Router: &v1alpha2.RouterSpec{
						Route:   &v1alpha2.GatewayRoutesSpec{},
						Gateway: &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{
							// A tokenizer sidecar in the scheduler template runs
							// the sidecar attach path: it re-loads the model
							// config without the merged adapter list.
							Template: &corev1.PodSpec{
								Containers: []corev1.Container{{Name: "tokenizer", Image: "tokenizer"}},
							},
						},
					},
				},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// The workload binds while both caches are Ready and serves from both claims.
			expectedMainDeployment := &appsv1.Deployment{}
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedMainDeployment)
			}).WithContext(ctx).WithTimeout(time.Minute).Should(Succeed())

			// when - only the adapter cache degrades while its import record
			// still attests the live claim
			Eventually(markCache(adapterCache, "lora-degraded-adapter-pvc", false)).WithContext(ctx).Should(Succeed())

			// then - the main workload computes the condition from the combined
			// base + adapter state and reports degraded adapter serving.
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				cond := current.Status.GetCondition(v1alpha2.LocalModelCacheReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
				g.Expect(cond.Reason).To(Equal(v1alpha2.SharedPVCServingFromImportRecordReason))
				g.Expect(cond.Message).To(ContainSubstring(v1alpha1.ReasonReimportBlocked))
			}).WithContext(ctx).WithTimeout(time.Minute).Should(Succeed())

			// and - the persisted value survives sidecar rebuilds: the scheduler
			// and tokenizer re-load the model config without the merged adapter
			// list, so their base-model-only view must not overwrite the
			// degraded condition with an all-clear. Force a sidecar rebuild
			// after the degradation (delete the scheduler Deployment so the
			// controller recreates it) to exercise the sidecar attach path.
			schedulerName := kmeta.ChildName(svcName, "-kserve-router-scheduler")
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      schedulerName,
					Namespace: testNs.Name,
				}, &appsv1.Deployment{})
			}).WithContext(ctx).WithTimeout(time.Minute).Should(Succeed())
			Expect(envTest.Delete(ctx, &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: schedulerName, Namespace: testNs.Name},
			})).To(Succeed())
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      schedulerName,
					Namespace: testNs.Name,
				}, &appsv1.Deployment{})
			}).WithContext(ctx).WithTimeout(time.Minute).Should(Succeed())
			Consistently(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				cond := current.Status.GetCondition(v1alpha2.LocalModelCacheReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
				g.Expect(cond.Reason).To(Equal(v1alpha2.SharedPVCServingFromImportRecordReason))
				g.Expect(cond.Message).To(ContainSubstring("my-adapter"))
			}).WithContext(ctx).WithTimeout(10 * time.Second).Should(Succeed())

			Consistently(func(g Gomega, ctx context.Context) {
				serving := &appsv1.Deployment{}
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, serving)).To(Succeed())
				g.Expect(serving.Spec.Template.Spec.Volumes).To(ContainElement(And(
					HaveField("Name", "lora-pvc-my-adapter"),
					HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", "lora-degraded-adapter-pvc"),
				)))
			}).WithContext(ctx).WithTimeout(10 * time.Second).Should(Succeed())
		})
	})

	Context("Multi node", func() {
		It("should configure direct PVC mount when model uri starts with pvc://", func(ctx SpecContext) {
			// given
			svcName := "test-llm-storage-pvc-mn"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("pvc://facebook-models/opt-125m")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{Containers: []corev1.Container{}},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{Containers: []corev1.Container{}},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, expectedMainLWS)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillLWS)
			}).WithContext(ctx).Should(Succeed())

			validatePvcStorageIsConfiguredForLWS(expectedMainLWS)
			validatePvcStorageIsConfiguredForLWS(expectedPrefillLWS)
		})

		It("should configure a modelcar when model uri starts with oci://", func(ctx SpecContext) {
			// given
			svcName := "test-llm-storage-oci-mn"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("oci://registry.io/user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{Containers: []corev1.Container{}},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, expectedMainLWS)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillLWS)
			}).WithContext(ctx).Should(Succeed())

			validateOciStorageIsConfiguredForLWS(expectedMainLWS)
			validateOciStorageIsConfiguredForLWS(expectedPrefillLWS)
		})

		DescribeTable("should use storage-initializer to download model from a model hub URI", func(ctx SpecContext, modelURI string) {
			// given
			svcName := "test-llm-storage-hf-mn"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL(modelURI)
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{Containers: []corev1.Container{}},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
				},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedMainLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, expectedMainLWS)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillLWS)
			}).WithContext(ctx).Should(Succeed())

			validateStorageInitializerIsConfiguredForLWS(expectedMainLWS, modelURI)
			validateStorageInitializerIsConfiguredForLWS(expectedPrefillLWS, modelURI)
		},
			Entry("Hugging Face", "hf://user-id/repo-id:tag"),
			Entry("ModelScope", "modelscope://user-id/repo-id:tag"),
		)

		DescribeTable("multi node should use storage-initializer and set proper env variables from a model hub URI and credentials are configured", func(ctx SpecContext, modelURI string, tokenKey string) {
			// setup test dependencies
			svcName := "test-llm-storage-hf-mn-with-credentials"
			testNs := NewTestNamespace(ctx, envTest)

			secretName := kmeta.ChildName(svcName, "-secret")
			hfTokenValue := "test-token"
			credentialSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: testNs.Name,
				},
				StringData: map[string]string{
					tokenKey: hfTokenValue,
				},
			}
			Expect(envTest.Client.Create(ctx, credentialSecret)).To(Succeed())

			serviceAccountName := kmeta.ChildName(svcName, "-sa")
			serviceAccount := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      serviceAccountName,
					Namespace: testNs.Name,
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      secretName,
						Namespace: testNs.Name,
					},
				},
			}
			Expect(envTest.Client.Create(ctx, serviceAccount)).To(Succeed())

			modelURL, err := apis.ParseURL(modelURI)
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Worker: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Worker: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
				},
			}

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// retrieve the created LeaderWorkerSets
			expectedMainLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, expectedMainLWS)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillLWS)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the leader worker sets
			validateStorageInitializerIsConfiguredForLWS(expectedMainLWS, modelURI)
			validateStorageInitializerIsConfiguredForLWS(expectedPrefillLWS, modelURI)

			// validate the storage initializer credentials in the leader worker sets
			expectedEnvVars := []corev1.EnvVar{
				{
					Name: tokenKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: secretName,
							},
							Key: tokenKey,
						},
					},
				},
			}
			validateStorageInitializerCredentialsForLWS(expectedMainLWS, expectedEnvVars)
			validateStorageInitializerCredentialsForLWS(expectedPrefillLWS, expectedEnvVars)
		},
			Entry("Hugging Face", "hf://user-id/repo-id:tag", hf.HFTokenKey),
			Entry("ModelScope", "modelscope://user-id/repo-id:tag", ms.MSTokenKey),
		)

		It("should use storage-initializer to download model when uri starts with s3://", func(ctx SpecContext) {
			// create the global s3 ca bundle configmap
			globalS3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "global-s3-custom-certs",
					Namespace: constants.KServeNamespace,
				},
				Data: map[string]string{
					"cabundle.crt": "global-test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			defer func() {
				Expect(envTest.Client.Delete(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			}()

			// patch the infernceservice-config configmap
			patchInferenceServiceConfig(ctx, "storageInitializer", isvcConfigPatchStorageInit)
			defer restoreInferenceServiceConfig(ctx)

			// setup test dependencies
			svcName := "test-llm-storage-s3-mn"
			testNs := NewTestNamespace(ctx, envTest)

			modelURL, err := apis.ParseURL("s3://user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{Containers: []corev1.Container{}},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
				},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// Ensure the global-ca-bundle config map is created in the llmisvc's namespace
			generatedGlobalCaBundleConfigMap := &corev1.ConfigMap{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      constants.DefaultGlobalCaBundleConfigMapName,
					Namespace: testNs.Name,
				}, generatedGlobalCaBundleConfigMap)
			}).WithContext(ctx).Should(Succeed())

			// retrieve the created leader worker sets
			expectedMainLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, expectedMainLWS)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillLWS)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the leader worker sets
			validateStorageInitializerIsConfiguredForLWS(expectedMainLWS, "s3://user-id/repo-id:tag")
			validateStorageInitializerIsConfiguredForLWS(expectedPrefillLWS, "s3://user-id/repo-id:tag")

			// validate the storage initializer credentials are properly set
			expectedEnvVars := []corev1.EnvVar{
				{
					Name:  constants.CaBundleConfigMapNameEnvVarKey,
					Value: constants.DefaultGlobalCaBundleConfigMapName,
				},
				{
					Name:  constants.CaBundleVolumeMountPathEnvVarKey,
					Value: "/path/to/globalcerts",
				},
			}
			validateStorageInitializerCredentialsForLWS(expectedMainLWS, expectedEnvVars)
			validateStorageInitializerCredentialsForLWS(expectedPrefillLWS, expectedEnvVars)

			expectedCaBundleVolume := []corev1.Volume{
				{
					Name: CaBundleVolumeName,
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: constants.DefaultGlobalCaBundleConfigMapName,
							},
						},
					},
				},
			}
			validateStorageInitializerVolumesForLWS(expectedMainLWS, expectedCaBundleVolume)
			validateStorageInitializerVolumesForLWS(expectedPrefillLWS, expectedCaBundleVolume)

			expectedCaBundleVolumeMount := []corev1.VolumeMount{
				{
					Name:      CaBundleVolumeName,
					MountPath: "/path/to/globalcerts",
					ReadOnly:  true,
				},
			}
			validateStorageInitializerVolumeMountsForLWS(expectedMainLWS, expectedCaBundleVolumeMount)
			validateStorageInitializerVolumeMountsForLWS(expectedPrefillLWS, expectedCaBundleVolumeMount)
		})

		It("should use storage-initializer to download model when uri starts with s3:// and s3 config is configured", func(ctx SpecContext) {
			// patch the infernceservice-config configmap
			patchInferenceServiceConfig(ctx, "credentials", isvcConfigPatchCredentials)
			defer restoreInferenceServiceConfig(ctx)

			// setup test dependencies
			svcName := "test-llm-storage-s3-config-mn"
			testNs := NewTestNamespace(ctx, envTest)

			localCaBundleConfigMapName := "local-s3-custom-certs"
			localCaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      localCaBundleConfigMapName,
					Namespace: testNs.Name,
				},
				Data: map[string]string{
					"localcerts.crt": "test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, localCaBundleconfigMap)).To(Succeed())

			secretName := kmeta.ChildName(svcName, "-secret")
			s3Endpoint := "s3-config-credentials-test.kserve:9000"
			s3UseHttps := "0"
			s3Region := "us-south"
			s3Anon := "false"
			credentialSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: testNs.Name,
					Annotations: map[string]string{
						s3.InferenceServiceS3SecretEndpointAnnotation: s3Endpoint,
						s3.InferenceServiceS3SecretHttpsAnnotation:    s3UseHttps,
						s3.InferenceServiceS3SecretRegionAnnotation:   s3Region,
						s3.InferenceServiceS3UseAnonymousCredential:   s3Anon,
					},
				},
				StringData: map[string]string{
					s3.AWSAccessKeyId:     "test-id",
					s3.AWSSecretAccessKey: "test-secret",
				},
			}
			Expect(envTest.Client.Create(ctx, credentialSecret)).To(Succeed())

			serviceAccountName := kmeta.ChildName(svcName, "-sa")
			serviceAccount := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      serviceAccountName,
					Namespace: testNs.Name,
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      secretName,
						Namespace: testNs.Name,
					},
				},
			}
			Expect(envTest.Client.Create(ctx, serviceAccount)).To(Succeed())

			modelURL, err := apis.ParseURL("s3://user-id/repo-id:tag")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Worker: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Worker: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
				},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// retrieve the created leader worker sets
			expectedMainLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, expectedMainLWS)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillLWS)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the leader worker sets
			validateStorageInitializerIsConfiguredForLWS(expectedMainLWS, "s3://user-id/repo-id:tag")
			validateStorageInitializerIsConfiguredForLWS(expectedPrefillLWS, "s3://user-id/repo-id:tag")

			// validate the storage initializer credentials are properly set
			expectedEnvVars := createExpectedS3ConfigEnvVars(
				secretName,
				s3UseHttps,
				s3Endpoint,
				s3Anon,
				"http://"+s3Endpoint,
				s3Region,
				localCaBundleConfigMapName,
				"/path/to",
				"/path/to/localcerts.crt",
			)
			validateStorageInitializerCredentialsForLWS(expectedMainLWS, expectedEnvVars)
			validateStorageInitializerCredentialsForLWS(expectedPrefillLWS, expectedEnvVars)

			expectedCaBundleVolume := []corev1.Volume{
				{
					Name: CaBundleVolumeName,
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: localCaBundleConfigMapName,
							},
						},
					},
				},
			}
			validateStorageInitializerVolumesForLWS(expectedMainLWS, expectedCaBundleVolume)
			validateStorageInitializerVolumesForLWS(expectedPrefillLWS, expectedCaBundleVolume)

			expectedCaBundleVolumeMount := []corev1.VolumeMount{
				{
					Name:      CaBundleVolumeName,
					MountPath: "/path/to",
					ReadOnly:  true,
				},
			}
			validateStorageInitializerVolumeMountsForLWS(expectedMainLWS, expectedCaBundleVolumeMount)
			validateStorageInitializerVolumeMountsForLWS(expectedPrefillLWS, expectedCaBundleVolumeMount)
		})

		It("should use storage-initializer and set proper env variables when uri starts with s3:// and credentials are configured", func(ctx SpecContext) {
			// create the global s3 ca bundle configmap
			globalS3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "global-s3-custom-certs",
					Namespace: constants.KServeNamespace,
				},
				Data: map[string]string{
					"cabundle.crt": "global-test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			defer func() {
				Expect(envTest.Client.Delete(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			}()

			// patch the infernceservice-config configmap
			patchInferenceServiceConfig(ctx, "storageInitializer", isvcConfigPatchStorageInit)
			defer restoreInferenceServiceConfig(ctx)

			// setup test dependencies
			svcName := "test-llm-storage-s3-mn-with-credentials"
			testNs := NewTestNamespace(ctx, envTest)

			s3CaBundleConfigMapName := "s3-custom-certs"
			s3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s3CaBundleConfigMapName,
					Namespace: testNs.Name,
				},
				Data: map[string]string{
					"s3.crt": "test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, s3CaBundleconfigMap)).To(Succeed())

			secretName := kmeta.ChildName(svcName, "-secret")
			s3Endpoint := "s3-credentials-test.kserve:9000"
			s3UseHttps := "0"
			s3Region := "us-south"
			s3Anon := "false"
			credentialSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: testNs.Name,
					Annotations: map[string]string{
						s3.InferenceServiceS3SecretEndpointAnnotation:    s3Endpoint,
						s3.InferenceServiceS3SecretHttpsAnnotation:       s3UseHttps,
						s3.InferenceServiceS3SecretRegionAnnotation:      s3Region,
						s3.InferenceServiceS3UseAnonymousCredential:      s3Anon,
						s3.InferenceServiceS3CABundleConfigMapAnnotation: s3CaBundleConfigMapName,
						s3.InferenceServiceS3CABundleAnnotation:          "/path/to/s3.crt",
					},
				},
				StringData: map[string]string{
					s3.AWSAccessKeyId:     "test-id",
					s3.AWSSecretAccessKey: "test-secret",
				},
			}
			Expect(envTest.Client.Create(ctx, credentialSecret)).To(Succeed())

			serviceAccountName := kmeta.ChildName(svcName, "-sa")
			serviceAccount := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      serviceAccountName,
					Namespace: testNs.Name,
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      secretName,
						Namespace: testNs.Name,
					},
				},
			}
			Expect(envTest.Client.Create(ctx, serviceAccount)).To(Succeed())

			modelURL, err := apis.ParseURL("s3://bucket/model")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Worker: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Worker: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
				},
			}

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// retrieve the created leader worker sets
			expectedMainLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, expectedMainLWS)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillLWS)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the leader worker sets
			validateStorageInitializerIsConfiguredForLWS(expectedMainLWS, "s3://bucket/model")
			validateStorageInitializerIsConfiguredForLWS(expectedPrefillLWS, "s3://bucket/model")

			// validate the storage initializer credentials are properly set
			expectedEnvVars := createExpectedS3ConfigEnvVars(
				credentialSecret.Name,
				s3UseHttps,
				s3Endpoint,
				s3Anon,
				"http://"+s3Endpoint,
				s3Region,
				s3CaBundleConfigMapName,
				"/path/to",
				"/path/to/s3.crt",
			)
			validateStorageInitializerCredentialsForLWS(expectedMainLWS, expectedEnvVars)
			validateStorageInitializerCredentialsForLWS(expectedPrefillLWS, expectedEnvVars)

			expectedCaBundleVolume := []corev1.Volume{
				{
					Name: CaBundleVolumeName,
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: s3CaBundleConfigMapName,
							},
						},
					},
				},
			}
			validateStorageInitializerVolumesForLWS(expectedMainLWS, expectedCaBundleVolume)
			validateStorageInitializerVolumesForLWS(expectedPrefillLWS, expectedCaBundleVolume)

			expectedCaBundleVolumeMount := []corev1.VolumeMount{
				{
					Name:      CaBundleVolumeName,
					MountPath: "/path/to",
					ReadOnly:  true,
				},
			}
			validateStorageInitializerVolumeMountsForLWS(expectedMainLWS, expectedCaBundleVolumeMount)
			validateStorageInitializerVolumeMountsForLWS(expectedPrefillLWS, expectedCaBundleVolumeMount)
		})

		It("should use storage-initializer and set proper env variables when uri starts with s3:// and credentials are configured for IAM", func(ctx SpecContext) {
			// create the global s3 ca bundle configmap
			globalS3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "global-s3-custom-certs",
					Namespace: constants.KServeNamespace,
				},
				Data: map[string]string{
					"cabundle.crt": "global-test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			defer func() {
				Expect(envTest.Client.Delete(ctx, globalS3CaBundleconfigMap)).To(Succeed())
			}()

			// patch the infernceservice-config configmap
			patchInferenceServiceConfig(ctx, "storageInitializer", isvcConfigPatchStorageInit)
			defer restoreInferenceServiceConfig(ctx)

			// setup test dependencies
			svcName := "test-llm-storage-s3-mn-with-iam-credentials"
			testNs := NewTestNamespace(ctx, envTest)

			s3CaBundleConfigMapName := "s3-custom-certs"
			s3CaBundleconfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s3CaBundleConfigMapName,
					Namespace: testNs.Name,
				},
				Data: map[string]string{
					"s3.crt": "test-cert",
				},
			}
			Expect(envTest.Client.Create(ctx, s3CaBundleconfigMap)).To(Succeed())

			serviceAccountName := kmeta.ChildName(svcName, "-sa")
			s3IamRole := "arn:aws:iam::123456789012:role/s3access"
			s3Endpoint := "s3-credentials-test.kserve:9000"
			s3UseHttps := "0"
			s3Region := "us-south"
			s3Anon := "false"
			serviceAccount := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      serviceAccountName,
					Namespace: testNs.Name,
					Annotations: map[string]string{
						credentials.AwsIrsaAnnotationKey:                 s3IamRole,
						s3.InferenceServiceS3SecretEndpointAnnotation:    s3Endpoint,
						s3.InferenceServiceS3SecretHttpsAnnotation:       s3UseHttps,
						s3.InferenceServiceS3SecretRegionAnnotation:      s3Region,
						s3.InferenceServiceS3UseAnonymousCredential:      s3Anon,
						s3.InferenceServiceS3CABundleConfigMapAnnotation: s3CaBundleConfigMapName,
						s3.InferenceServiceS3CABundleAnnotation:          "/path/to/s3.crt",
					},
				},
			}
			Expect(envTest.Client.Create(ctx, serviceAccount)).To(Succeed())

			modelURL, err := apis.ParseURL("s3://bucket/model")
			Expect(err).ToNot(HaveOccurred())

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      svcName,
					Namespace: testNs.Name,
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("foo"),
						URI:  *modelURL,
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Worker: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Worker: &corev1.PodSpec{
							ServiceAccountName: serviceAccountName,
							Containers:         []corev1.Container{},
						},
						Parallelism: &v1alpha2.ParallelismSpec{
							Data:      ptr.To[int32](1),
							DataLocal: ptr.To[int32](1),
						},
					},
				},
			}

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// retrieve the created leader worker sets
			expectedMainLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, expectedMainLWS)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve-mn-prefill",
					Namespace: testNs.Name,
				}, expectedPrefillLWS)
			}).WithContext(ctx).Should(Succeed())

			// validate the storage initializer configuration in the leader worker sets
			validateStorageInitializerIsConfiguredForLWS(expectedMainLWS, "s3://bucket/model")
			validateStorageInitializerIsConfiguredForLWS(expectedPrefillLWS, "s3://bucket/model")

			// validate the storage initializer credentials are properly set
			expectedEnvVars := createExpectedS3ConfigEnvVars(
				"",
				s3UseHttps,
				s3Endpoint,
				s3Anon,
				"http://"+s3Endpoint,
				s3Region,
				s3CaBundleConfigMapName,
				"/path/to",
				"/path/to/s3.crt",
			)
			validateStorageInitializerCredentialsForLWS(expectedMainLWS, expectedEnvVars)
			validateStorageInitializerCredentialsForLWS(expectedPrefillLWS, expectedEnvVars)

			expectedCaBundleVolume := []corev1.Volume{
				{
					Name: CaBundleVolumeName,
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: s3CaBundleConfigMapName,
							},
						},
					},
				},
			}
			validateStorageInitializerVolumesForLWS(expectedMainLWS, expectedCaBundleVolume)
			validateStorageInitializerVolumesForLWS(expectedPrefillLWS, expectedCaBundleVolume)

			expectedCaBundleVolumeMount := []corev1.VolumeMount{
				{
					Name:      CaBundleVolumeName,
					MountPath: "/path/to",
					ReadOnly:  true,
				},
			}
			validateStorageInitializerVolumeMountsForLWS(expectedMainLWS, expectedCaBundleVolumeMount)
			validateStorageInitializerVolumeMountsForLWS(expectedPrefillLWS, expectedCaBundleVolumeMount)

			// validate the role-arn annotation was properly propagated to the created service account
			expectedMainServiceAccount := &corev1.ServiceAccount{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-sa",
					Namespace: testNs.Name,
				}, expectedMainServiceAccount)
			}).WithContext(ctx).Should(Succeed())

			expectedPrefillServiceAccount := &corev1.ServiceAccount{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-sa",
					Namespace: testNs.Name,
				}, expectedPrefillServiceAccount)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedMainServiceAccount.Annotations[credentials.AwsIrsaAnnotationKey]).To(BeEquivalentTo(s3IamRole))
			Expect(expectedPrefillServiceAccount.Annotations[credentials.AwsIrsaAnnotationKey]).To(BeEquivalentTo(s3IamRole))
		})
	})
})

func validatePvcStorageIsConfigured(deployment *appsv1.Deployment) {
	validatePvcStorageForPodSpec(&deployment.Spec.Template.Spec)
}

func validateOciStorageIsConfigured(deployment *appsv1.Deployment) {
	validateOciStorageForPodSpec(&deployment.Spec.Template.Spec)
}

func validateStorageInitializerIsConfigured(deployment *appsv1.Deployment, storageUri string) {
	validateStorageInitializerForPodSpec(&deployment.Spec.Template.Spec, storageUri)
}

func validateStorageInitializerCredentials(deployment *appsv1.Deployment, envVars []corev1.EnvVar) {
	validatePodSpecEnvVars(&deployment.Spec.Template.Spec, envVars)
}

func validateStorageInitializerVolumes(deployment *appsv1.Deployment, volumes []corev1.Volume) {
	validatePodSpecVolumes(&deployment.Spec.Template.Spec, volumes)
}

func validateStorageInitializerVolumeMounts(deployment *appsv1.Deployment, volumeMounts []corev1.VolumeMount) {
	validatePodSpecVolumeMounts(&deployment.Spec.Template.Spec, volumeMounts)
}

func validatePvcStorageIsConfiguredForLWS(lws *lwsapi.LeaderWorkerSet) {
	workerSpec := lws.Spec.LeaderWorkerTemplate.WorkerTemplate.Spec
	validatePvcStorageForPodSpec(&workerSpec)
}

func validatePvcStorageForPodSpec(podSpec *corev1.PodSpec) {
	mainContainer := utils.GetContainerWithName(podSpec, "main")
	Expect(mainContainer).ToNot(BeNil())

	Expect(podSpec.Volumes).To(ContainElement(And(
		HaveField("Name", constants.PvcSourceMountName),
		HaveField("VolumeSource.PersistentVolumeClaim.ClaimName", "facebook-models"),
	)))

	Expect(mainContainer.VolumeMounts).To(ContainElement(And(
		HaveField("Name", constants.PvcSourceMountName),
		HaveField("MountPath", constants.DefaultModelLocalMountPath),
		HaveField("ReadOnly", BeTrue()),
		HaveField("SubPath", "opt-125m"),
	)))
}

func validateOciStorageIsConfiguredForLWS(lws *lwsapi.LeaderWorkerSet) {
	workerSpec := lws.Spec.LeaderWorkerTemplate.WorkerTemplate.Spec
	validateOciStorageForPodSpec(&workerSpec)
}

func validateOciStorageForPodSpec(podSpec *corev1.PodSpec) {
	// Check the main container and modelcar container are present.
	mainContainer := utils.GetContainerWithName(podSpec, "main")
	Expect(mainContainer).ToNot(BeNil())
	modelcarContainer := utils.GetContainerWithName(podSpec, constants.ModelcarContainerName)
	Expect(modelcarContainer).ToNot(BeNil())

	// Check container are sharing resources.
	Expect(podSpec.ShareProcessNamespace).To(Not(BeNil()))
	Expect(*podSpec.ShareProcessNamespace).To(BeTrue())

	// Check the model server has an envvar indicating that the model may not be mounted immediately.
	Expect(mainContainer.Env).To(ContainElement(And(
		HaveField("Name", constants.ModelInitModeEnvVarKey),
		HaveField("Value", "async"),
	)))

	// Check OCI init container for the pre-fetch
	Expect(podSpec.InitContainers).To(ContainElement(And(
		HaveField("Name", constants.ModelcarInitContainerName),
		HaveField("Resources.Limits", And(HaveKey(corev1.ResourceCPU), HaveKey(corev1.ResourceMemory))),
		HaveField("Resources.Requests", And(HaveKey(corev1.ResourceCPU), HaveKey(corev1.ResourceMemory))),
	)))

	// Basic check of empty dir volume is configured (shared mount between the containers)
	Expect(podSpec.Volumes).To(ContainElement(HaveField("Name", constants.StorageInitializerVolumeName)))

	// Check that the empty-dir volume is mounted to the modelcar and main container (shared storage)
	Expect(mainContainer.VolumeMounts).To(ContainElement(And(
		HaveField("Name", constants.StorageInitializerVolumeName),
		HaveField("MountPath", "/mnt"),
	)))
	Expect(modelcarContainer.VolumeMounts).To(ContainElement(And(
		HaveField("Name", constants.StorageInitializerVolumeName),
		HaveField("MountPath", "/mnt"),
		HaveField("ReadOnly", false),
	)))
}

func validateOciCsiStorageForPodSpec(podSpec *corev1.PodSpec) {
	mainContainer := utils.GetContainerWithName(podSpec, "main")
	Expect(mainContainer).ToNot(BeNil())

	Expect(podSpec.Volumes).To(ContainElement(And(
		HaveField("Name", "mnt-models"),
		HaveField("VolumeSource.CSI.Driver", constants.OciCsiDriverName),
		HaveField("VolumeSource.CSI.ReadOnly", HaveValue(BeTrue())),
		HaveField("VolumeSource.CSI.VolumeAttributes", HaveKeyWithValue(constants.OciCsiReferenceAttribute, "registry.io/user-id/repo-id:tag")),
	)))
	Expect(mainContainer.VolumeMounts).To(ContainElement(And(
		HaveField("Name", "mnt-models"),
		HaveField("MountPath", constants.DefaultModelLocalMountPath),
		HaveField("ReadOnly", BeTrue()),
		HaveField("SubPath", ""),
	)))

	Expect(utils.GetContainerWithName(podSpec, constants.ModelcarContainerName)).To(BeNil())
	Expect(podSpec.ShareProcessNamespace).To(BeNil())
	Expect(utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName)).To(BeNil())
	Expect(utils.GetInitContainerWithName(podSpec, constants.ModelcarInitContainerName)).To(BeNil())
	Expect(podSpec.Volumes).ToNot(ContainElement(HaveField("Name", constants.StorageInitializerVolumeName)))
}

func validateStorageInitializerIsConfiguredForLWS(lws *lwsapi.LeaderWorkerSet, storageUri string) {
	workerSpec := lws.Spec.LeaderWorkerTemplate.WorkerTemplate.Spec
	validateStorageInitializerForPodSpec(&workerSpec, storageUri)
}

func validateStorageInitializerCredentialsForLWS(lws *lwsapi.LeaderWorkerSet, envVars []corev1.EnvVar) {
	leaderSpec := lws.Spec.LeaderWorkerTemplate.LeaderTemplate.Spec
	workerSpec := lws.Spec.LeaderWorkerTemplate.WorkerTemplate.Spec
	validatePodSpecEnvVars(&leaderSpec, envVars)
	validatePodSpecEnvVars(&workerSpec, envVars)
}

func validateStorageInitializerVolumesForLWS(lws *lwsapi.LeaderWorkerSet, volumes []corev1.Volume) {
	leaderSpec := lws.Spec.LeaderWorkerTemplate.LeaderTemplate.Spec
	workerSpec := lws.Spec.LeaderWorkerTemplate.WorkerTemplate.Spec
	validatePodSpecVolumes(&leaderSpec, volumes)
	validatePodSpecVolumes(&workerSpec, volumes)
}

func validateStorageInitializerVolumeMountsForLWS(lws *lwsapi.LeaderWorkerSet, volumeMounts []corev1.VolumeMount) {
	leaderSpec := lws.Spec.LeaderWorkerTemplate.LeaderTemplate.Spec
	workerSpec := lws.Spec.LeaderWorkerTemplate.WorkerTemplate.Spec
	validatePodSpecVolumeMounts(&leaderSpec, volumeMounts)
	validatePodSpecVolumeMounts(&workerSpec, volumeMounts)
}

func validateStorageInitializerForPodSpec(podSpec *corev1.PodSpec, storageUri string) {
	// Check the volume to store the model exists
	Expect(podSpec.Volumes).To(ContainElement(And(
		HaveField("Name", constants.StorageInitializerVolumeName),
		HaveField("EmptyDir", Not(BeNil())),
	)))

	// Check the storage-initializer container is present.
	Expect(podSpec.InitContainers).To(ContainElement(And(
		HaveField("Name", constants.StorageInitializerContainerName),
		HaveField("Args", ContainElements(storageUri, constants.DefaultModelLocalMountPath)),
		HaveField("VolumeMounts", ContainElement(And(
			HaveField("Name", constants.StorageInitializerVolumeName),
			HaveField("MountPath", constants.DefaultModelLocalMountPath),
		))),
	)))

	// Check the main container has the model mounted
	mainContainer := utils.GetContainerWithName(podSpec, "main")
	Expect(mainContainer).ToNot(BeNil())
	Expect(mainContainer.VolumeMounts).To(ContainElement(And(
		HaveField("Name", constants.StorageInitializerVolumeName),
		HaveField("MountPath", constants.DefaultModelLocalMountPath),
		HaveField("ReadOnly", BeTrue()),
	)))
}

func validatePodSpecEnvVars(podSpec *corev1.PodSpec, envVars []corev1.EnvVar) {
	initContainer := utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName)
	Expect(initContainer).NotTo(BeNil())
	Expect(initContainer.Env).To(ContainElements(envVars))
}

func validatePodSpecVolumes(podSpec *corev1.PodSpec, volumes []corev1.Volume) {
	Expect(podSpec).NotTo(BeNil())
	Expect(podSpec.Volumes).To(ContainElements(volumes))
}

func validatePodSpecVolumeMounts(podSpec *corev1.PodSpec, volumeMounts []corev1.VolumeMount) {
	initContainer := utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName)
	Expect(initContainer).NotTo(BeNil())
	Expect(initContainer.VolumeMounts).To(ContainElements(volumeMounts))
}

func validateNoStorageInitializer(deployment *appsv1.Deployment) {
	podSpec := &deployment.Spec.Template.Spec

	// Check that storage-initializer container does NOT exist
	initContainer := utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName)
	Expect(initContainer).To(BeNil())

	// Check that storage-initializer volume does NOT exist
	for _, vol := range podSpec.Volumes {
		Expect(vol.Name).NotTo(Equal(constants.StorageInitializerVolumeName))
	}
}

func validateNoPvcStorage(deployment *appsv1.Deployment) {
	podSpec := &deployment.Spec.Template.Spec
	mainContainer := utils.GetContainerWithName(podSpec, "main")
	Expect(mainContainer).ToNot(BeNil())

	// Check that PVC volume does NOT exist
	for _, vol := range podSpec.Volumes {
		Expect(vol.Name).NotTo(Equal(constants.PvcSourceMountName))
	}

	// Check that PVC volume mount does NOT exist in main container
	for _, mount := range mainContainer.VolumeMounts {
		Expect(mount.Name).NotTo(Equal(constants.PvcSourceMountName))
	}
}

func validateNoOciStorage(deployment *appsv1.Deployment) {
	podSpec := &deployment.Spec.Template.Spec

	// Check that modelcar container does NOT exist
	modelcarContainer := utils.GetContainerWithName(podSpec, constants.ModelcarContainerName)
	Expect(modelcarContainer).To(BeNil())

	// Check that modelcar init container does NOT exist
	modelcarInitContainer := utils.GetInitContainerWithName(podSpec, constants.ModelcarInitContainerName)
	Expect(modelcarInitContainer).To(BeNil())

	// Check that main container does NOT have async model init mode env var
	mainContainer := utils.GetContainerWithName(podSpec, "main")
	if mainContainer != nil {
		for _, env := range mainContainer.Env {
			if env.Name == constants.ModelInitModeEnvVarKey {
				Expect(env.Value).NotTo(Equal("async"))
			}
		}
	}
}

func patchInferenceServiceConfig(ctx context.Context, patchKey string, patchValue string) {
	isvcConfigMap := &corev1.ConfigMap{}
	Expect(envTest.Client.Get(ctx, types.NamespacedName{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace}, isvcConfigMap)).To(Succeed())
	patchedIsvcConfigMap := client.MergeFrom(isvcConfigMap.DeepCopy())
	isvcConfigMap.Data[patchKey] = patchValue
	Expect(envTest.Client.Patch(ctx, isvcConfigMap, patchedIsvcConfigMap)).To(Succeed())
}

func restoreInferenceServiceConfig(ctx context.Context) {
	isvcConfigMap := &corev1.ConfigMap{}
	Expect(envTest.Client.Get(ctx, types.NamespacedName{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace}, isvcConfigMap)).To(Succeed())
	restoredIsvcConfigMap := client.MergeFrom(isvcConfigMap.DeepCopy())
	isvcConfigMap.Data = InferenceServiceCfgMap(constants.KServeNamespace).Data
	Expect(envTest.Client.Patch(ctx, isvcConfigMap, restoredIsvcConfigMap)).To(Succeed())
}

//nolint:unparam // keeping params for test flexibility
func createExpectedS3ConfigEnvVars(
	credentialSecretName string,
	s3UseHttps string,
	s3Endpoint string,
	s3Anon string,
	s3EndpointUrl string,
	s3Region string,
	s3CaBundleConfigMapName string,
	s3CABundleDirPath string,
	s3CABundleFilePath string,
) []corev1.EnvVar {
	envVars := []corev1.EnvVar{}
	if credentialSecretName != "" {
		envVars = append(
			envVars,
			[]corev1.EnvVar{
				{
					Name: s3.AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: credentialSecretName,
							},
							Key: s3.AWSAccessKeyId,
						},
					},
				},
				{
					Name: s3.AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: credentialSecretName,
							},
							Key: s3.AWSSecretAccessKey,
						},
					},
				},
			}...,
		)
	}
	if s3UseHttps != "" {
		envVars = append(
			envVars,
			corev1.EnvVar{
				Name:  s3.S3UseHttps,
				Value: s3UseHttps,
			},
		)
	}
	if s3Endpoint != "" {
		envVars = append(
			envVars,
			corev1.EnvVar{
				Name:  s3.S3Endpoint,
				Value: s3Endpoint,
			},
		)
	}
	if s3Anon != "" {
		envVars = append(
			envVars,
			corev1.EnvVar{
				Name:  s3.AWSAnonymousCredential,
				Value: s3Anon,
			},
		)
	}
	if s3EndpointUrl != "" {
		envVars = append(
			envVars,
			corev1.EnvVar{
				Name:  s3.AWSEndpointUrl,
				Value: s3EndpointUrl,
			},
		)
	}
	if s3Region != "" {
		envVars = append(
			envVars,
			corev1.EnvVar{
				Name:  s3.AWSRegion,
				Value: s3Region,
			},
		)
	}
	if s3CaBundleConfigMapName != "" {
		envVars = append(
			envVars,
			[]corev1.EnvVar{
				{
					Name:  s3.AWSCABundleConfigMap,
					Value: s3CaBundleConfigMapName,
				},
				{
					Name:  constants.CaBundleConfigMapNameEnvVarKey,
					Value: s3CaBundleConfigMapName,
				},
			}...,
		)
	}
	if s3CABundleDirPath != "" {
		envVars = append(
			envVars,
			corev1.EnvVar{
				Name:  constants.CaBundleVolumeMountPathEnvVarKey,
				Value: s3CABundleDirPath,
			},
		)
	}
	if s3CABundleFilePath != "" {
		envVars = append(
			envVars,
			corev1.EnvVar{
				Name:  s3.AWSCABundle,
				Value: s3CABundleFilePath,
			},
		)
	}
	return envVars
}
