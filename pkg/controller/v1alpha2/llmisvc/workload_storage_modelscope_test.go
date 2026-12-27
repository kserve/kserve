/*
Copyright 2026 The KServe Authors.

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

package llmisvc

import (
	"encoding/json"
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/credentials"
	"github.com/kserve/kserve/pkg/credentials/ms"
	kserveTypes "github.com/kserve/kserve/pkg/types"
	"github.com/kserve/kserve/pkg/utils"
)

func TestAttachModelScopeArtifacts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		container string
		private   bool
		disabled  bool
		customCA  bool
		caMount   *corev1.VolumeMount
	}{
		{name: "public model", container: mainContainerName},
		{name: "private model", container: mainContainerName, private: true},
		{name: "private model with custom CA", container: mainContainerName, private: true, customCA: true},
		{
			name: "private model with existing CA volume and custom path", container: mainContainerName, private: true, customCA: true,
			caMount: &corev1.VolumeMount{Name: CaBundleVolumeName, MountPath: "/custom/ca", ReadOnly: true},
		},
		{
			name: "private model with CA path already mounted", container: mainContainerName, private: true, customCA: true,
			caMount: &corev1.VolumeMount{Name: "user-ca", MountPath: constants.DefaultCaBundleVolumeMountPath, ReadOnly: true},
		},
		{name: "tokenizer", container: tokenizerContainerName, private: true},
		{name: "disabled initializer", container: mainContainerName, disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, corev1.AddToScheme(scheme))
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "modelscope-token", Namespace: "test"},
				Data:       map[string][]byte{ms.MSTokenKey: []byte("test-token")},
			}
			sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "modelscope", Namespace: "test"}}
			if tc.private {
				sa.Secrets = []corev1.ObjectReference{{Name: secret.Name}}
			}
			r := &LLMISVCReconciler{
				Clientset: k8sfake.NewClientset(secret),
				Client:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(sa, secret).Build(),
			}
			modelURI := "modelscope://Qwen/Qwen3-0.6B:master"
			u, err := apis.ParseURL(modelURI)
			require.NoError(t, err)
			svc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "test"},
				Spec:       v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{URI: *u}},
			}
			if tc.disabled {
				svc.Spec.StorageInitializer = &v1alpha2.StorageInitializerSpec{Enabled: ptr.To(false)}
			}
			cfg := &Config{
				StorageConfig: &kserveTypes.StorageInitializerConfig{
					Image:         "storage-initializer:test",
					CpuRequest:    "100m",
					CpuLimit:      "1",
					MemoryRequest: "100Mi",
					MemoryLimit:   "1Gi",
				},
				CredentialConfig: &credentials.CredentialConfig{},
			}
			if tc.customCA {
				cfg.StorageConfig.CaBundleConfigMapName = constants.DefaultGlobalCaBundleConfigMapName
			}
			pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: tc.container}}}
			if tc.caMount != nil {
				pod.Volumes = []corev1.Volume{{
					Name: tc.caMount.Name,
					VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: "user-ca"},
					}},
				}}
				pod.InitContainers = []corev1.Container{{
					Name: constants.StorageInitializerContainerName, VolumeMounts: []corev1.VolumeMount{*tc.caMount},
				}}
			}
			require.NoError(t, r.attachModelArtifacts(t.Context(), sa, svc, corev1.PodSpec{}, pod, cfg, tc.container, "/mnt/models", false))
			init := utils.GetInitContainerWithName(pod, constants.StorageInitializerContainerName)
			if tc.disabled {
				require.Nil(t, init)
				return
			}
			require.NotNil(t, init)
			require.Equal(t, []string{modelURI, "/mnt/models"}, init.Args)
			require.Contains(t, init.VolumeMounts, corev1.VolumeMount{Name: constants.StorageInitializerVolumeName, MountPath: "/mnt/models"})
			require.Contains(t, pod.Containers[0].VolumeMounts, corev1.VolumeMount{Name: constants.StorageInitializerVolumeName, MountPath: "/mnt/models", ReadOnly: true})
			for _, env := range init.Env {
				require.False(t, strings.HasPrefix(env.Name, "HF_"), "ModelScope should not receive HF defaults")
			}
			if tc.private {
				require.Contains(t, init.Env, corev1.EnvVar{
					Name: ms.MSTokenKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: secret.Name},
							Key:                  ms.MSTokenKey,
						},
					},
				})
			}
			if tc.container == tokenizerContainerName {
				require.Contains(t, init.Env, tokenizerOnlyDownload)
			}
			if tc.customCA {
				mount := corev1.VolumeMount{Name: CaBundleVolumeName, MountPath: constants.DefaultCaBundleVolumeMountPath, ReadOnly: true}
				configMap := constants.DefaultGlobalCaBundleConfigMapName
				if tc.caMount != nil {
					mount = *tc.caMount
					configMap = "user-ca"
				}
				require.Len(t, pod.Volumes, 2)
				require.Len(t, init.VolumeMounts, 2)
				require.Contains(t, pod.Volumes, corev1.Volume{
					Name: mount.Name,
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{Name: configMap},
						},
					},
				})
				require.Contains(t, init.VolumeMounts, mount)
				require.Contains(t, init.Env, corev1.EnvVar{
					Name: constants.CaBundleConfigMapNameEnvVarKey, Value: configMap,
				})
				require.Contains(t, init.Env, corev1.EnvVar{
					Name: constants.CaBundleVolumeMountPathEnvVarKey, Value: mount.MountPath,
				})
			}
		})
	}
}

// A ModelScope base model is subject to the same fail-closed gate as hf:// and
// s3:// models: a workload that opted into local-model-cache-policy:
// CacheRequired without a matching shared-PVC cache binding must wait for the
// import instead of downloading the model from modelscope.com through the
// storage-initializer.
func TestAttachModelScopeArtifacts_CacheRequiredUnboundFailsClosed(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	r := &LLMISVCReconciler{
		Clientset:     k8sfake.NewClientset(),
		Client:        fake.NewClientBuilder().WithScheme(scheme).Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}
	const modelURI = "modelscope://Qwen/Qwen3-0.6B:master"
	u, err := apis.ParseURL(modelURI)
	require.NoError(t, err)
	svc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test",
			Namespace: "test",
			// No LocalModelLabel: no cache is bound to the base model.
			Annotations: map[string]string{
				constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{URI: *u}},
	}
	cfg := &Config{
		StorageConfig: &kserveTypes.StorageInitializerConfig{
			Image:         "storage-initializer:test",
			CpuRequest:    "100m",
			CpuLimit:      "1",
			MemoryRequest: "100Mi",
			MemoryLimit:   "1Gi",
		},
		CredentialConfig: &credentials.CredentialConfig{},
	}
	pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: mainContainerName}}}

	err = r.attachModelArtifacts(t.Context(), nil, svc, corev1.PodSpec{}, pod, cfg, mainContainerName, "/mnt/models", false)
	require.Error(t, err)
	require.ErrorIs(t, err, errLocalModelCacheNotReady)
	require.Contains(t, err.Error(), "requires a local model cache")
	require.Contains(t, err.Error(), modelURI)
	// The storage-initializer must not be configured to download from the source.
	require.Nil(t, utils.GetInitContainerWithName(pod, constants.StorageInitializerContainerName))
}

// An unbound CacheRequired OCI base model fails closed like the downloadable
// schemes: with no usable cache the node would pull the whole model image onto
// its root disk, which is what CacheRequired exists to prevent (#6280). This
// matches the pod mutator's rule for InferenceServices.
func TestAttachOciArtifacts_CacheRequiredUnboundFailsClosed(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	r := &LLMISVCReconciler{
		Clientset:     k8sfake.NewClientset(),
		Client:        fake.NewClientBuilder().WithScheme(scheme).Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}
	for _, modelURI := range []string{
		"oci://registry.local/model:tag",
		"oci+native://registry.local/model:tag",
		"oci+modelcar://registry.local/model:tag",
	} {
		u, err := apis.ParseURL(modelURI)
		require.NoError(t, err)
		svc := &v1alpha2.LLMInferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test",
				Namespace: "test",
				// No LocalModelLabel: no cache is bound to the base model.
				Annotations: map[string]string{
					constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
				},
			},
			Spec: v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{URI: *u}},
		}
		cfg := &Config{
			StorageConfig: &kserveTypes.StorageInitializerConfig{
				Image:         "storage-initializer:test",
				CpuRequest:    "100m",
				CpuLimit:      "1",
				MemoryRequest: "100Mi",
				MemoryLimit:   "1Gi",
			},
			CredentialConfig: &credentials.CredentialConfig{},
		}
		pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: mainContainerName}}}

		err = r.attachModelArtifacts(t.Context(), nil, svc, corev1.PodSpec{}, pod, cfg, mainContainerName, "/mnt/models", false)
		require.Error(t, err)
		require.ErrorIs(t, err, errLocalModelCacheNotReady)
		require.Contains(t, err.Error(), "requires a local model cache")
		require.Contains(t, err.Error(), modelURI)
		// No modelcar container or ImageVolume is configured while the model waits.
		require.Nil(t, utils.GetInitContainerWithName(pod, constants.StorageInitializerContainerName))
	}
}

func TestExpectedTokenizerDeploymentModelScope(t *testing.T) {
	t.Parallel()

	const modelURI = "modelscope://Qwen/Qwen3-0.6B:master"
	u, err := apis.ParseURL(modelURI)
	require.NoError(t, err)
	r := disaggTestReconciler(t)
	require.NoError(t, r.Create(t.Context(), roleTestInferenceServiceConfigMap()))
	svc := disaggTestService(t)
	svc.Spec.Model.URI = *u
	svc.Spec.Router = &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
		Tokenizer: &v1alpha2.TokenizerSpec{
			Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}},
		},
	}}

	d, err := r.expectedTokenizerDeployment(t.Context(), svc)
	require.NoError(t, err)
	init := utils.GetInitContainerWithName(&d.Spec.Template.Spec, constants.StorageInitializerContainerName)
	require.NotNil(t, init)
	require.Equal(t, []string{modelURI, constants.DefaultModelLocalMountPath}, init.Args)
	value, ok := utils.GetEnvVarValue(init.Env, "STORAGE_ALLOW_PATTERNS")
	require.True(t, ok)
	var patterns []string
	require.NoError(t, json.Unmarshal([]byte(value), &patterns))
	for _, tc := range []struct {
		file string
		want bool
	}{
		{file: "tokenizer.json", want: true},
		{file: "tokenizer.model", want: true},
		{file: "spiece.model", want: true},
		{file: "sentencepiece.bpe.model", want: true},
		{file: "vocab.txt", want: true},
		{file: "added_tokens.json", want: true},
		{file: "model-00001-of-00002.safetensors", want: false},
		{file: "pytorch_model.bin", want: false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			allowed := false
			for _, pattern := range patterns {
				matched, err := path.Match(pattern, tc.file)
				require.NoError(t, err)
				allowed = allowed || matched
			}
			require.Equal(t, tc.want, allowed)
		})
	}
}

func TestExpectedTokenizerDeploymentPrivateModelScope(t *testing.T) {
	const workloadServiceAccount = "modelscope-main"

	for _, tc := range []struct {
		name                    string
		tokenizerServiceAccount string
		deployedServiceAccount  string
		wantServiceAccount      string
	}{
		{name: "inherits main workload", wantServiceAccount: workloadServiceAccount},
		{name: "uses tokenizer template", tokenizerServiceAccount: "tokenizer", wantServiceAccount: "tokenizer"},
		{name: "keeps deployed identity", deployedServiceAccount: "deployed-tokenizer", wantServiceAccount: "deployed-tokenizer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri, err := apis.ParseURL("modelscope://org/private-model")
			require.NoError(t, err)
			svc := disaggTestService(t)
			svc.Spec.Model.URI = *uri
			svc.Spec.Template.ServiceAccountName = workloadServiceAccount
			svc.Spec.Router = &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				Template: &corev1.PodSpec{ServiceAccountName: "scheduler"},
				Tokenizer: &v1alpha2.TokenizerSpec{
					Template: &corev1.PodSpec{
						ServiceAccountName: tc.tokenizerServiceAccount,
						Containers:         []corev1.Container{{Name: "main"}},
					},
				},
			}}

			r := disaggTestReconciler(t)
			require.NoError(t, r.Create(t.Context(), roleTestInferenceServiceConfigMap()))
			require.NoError(t, r.Create(t.Context(), &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{Name: "scheduler", Namespace: svc.Namespace},
			}))
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "modelscope-token", Namespace: svc.Namespace},
				Data:       map[string][]byte{ms.MSTokenKey: []byte("test-token")},
			}
			r.Clientset = k8sfake.NewClientset(secret)
			account := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{Name: tc.wantServiceAccount, Namespace: svc.Namespace},
				Secrets:    []corev1.ObjectReference{{Name: secret.Name}},
			}
			require.NoError(t, r.Create(t.Context(), account))
			if tc.deployedServiceAccount != "" {
				require.NoError(t, r.Create(t.Context(), &appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: tokenizerDeploymentName(svc), Namespace: svc.Namespace},
					Spec: appsv1.DeploymentSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{ServiceAccountName: tc.deployedServiceAccount},
						},
					},
				}))
			}

			deployment, err := r.expectedTokenizerDeployment(t.Context(), svc)
			require.NoError(t, err)
			pod := &deployment.Spec.Template.Spec
			require.Equal(t, tc.wantServiceAccount, pod.ServiceAccountName)
			init := utils.GetInitContainerWithName(pod, constants.StorageInitializerContainerName)
			require.NotNil(t, init)
			require.Contains(t, init.Env, corev1.EnvVar{
				Name: ms.MSTokenKey,
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: secret.Name},
					Key:                  ms.MSTokenKey,
				}},
			})
			require.Contains(t, init.Env, tokenizerOnlyDownload)
		})
	}
}

func TestAttachModelScopeWithHuggingFaceAdapter(t *testing.T) {
	t.Parallel()

	const (
		modelURI   = "modelscope://Qwen/Qwen3-0.6B:master"
		adapterURI = "hf://org/adapter"
		adapterDir = "/mnt/lora/adapter"
	)
	modelURL, err := apis.ParseURL(modelURI)
	require.NoError(t, err)
	spec := loRASpec(t, "adapter", adapterURI)
	spec.Model.URI = *modelURL
	adapters, err := enumerateLoRAAdapters(spec)
	require.NoError(t, err)

	svc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"},
		Spec:       spec,
	}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: svc.Namespace}}
	r := &LLMISVCReconciler{Client: selectorTestClient(t), Clientset: k8sfake.NewSimpleClientset()}
	cfg := &Config{
		StorageConfig:        testStorageConfig(),
		CredentialConfig:     &credentials.CredentialConfig{},
		ResolvedLoRAAdapters: adapters,
	}
	pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: mainContainerName}}}
	require.NoError(t, r.attachModelArtifacts(t.Context(), sa, svc, corev1.PodSpec{}, pod, cfg, mainContainerName, constants.DefaultModelLocalMountPath, true))

	init := utils.GetInitContainerWithName(pod, constants.StorageInitializerContainerName)
	require.NotNil(t, init)
	require.Equal(t, []string{modelURI, constants.DefaultModelLocalMountPath, adapterURI, adapterDir}, init.Args)
	require.ElementsMatch(t, defaultHFEnv, hfEnv(init))
	require.Contains(t, pod.Containers[0].Args, "--lora-modules")
	require.Contains(t, strings.Join(pod.Containers[0].Args, " "), adapterDir)
}
