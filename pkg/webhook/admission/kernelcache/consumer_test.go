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

package kernelcache

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/kernelcache/registryauth"
)

func TestInjectKernelCacheMountResolvesOptionalContainerPath(t *testing.T) {
	tests := []struct {
		name          string
		requestedPath string
		env           []corev1.EnvVar
		mountType     v1alpha1.KernelCacheMountType
		wantPath      string
	}{
		{
			name:          "preserves explicit path",
			requestedPath: "/explicit/cache",
			env:           []corev1.EnvVar{{Name: "VLLM_CACHE_ROOT", Value: "/runtime/cache"}},
			mountType:     v1alpha1.KernelCacheMountTypeOCI,
			wantPath:      "/explicit/cache",
		},
		{
			name:      "uses runtime environment",
			env:       []corev1.EnvVar{{Name: "VLLM_CACHE_ROOT", Value: "/runtime/cache"}},
			mountType: v1alpha1.KernelCacheMountTypeOCI,
			wantPath:  "/runtime/cache",
		},
		{
			name:      "uses fallback",
			mountType: "",
			wantPath:  "/root/.cache/vllm",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "model-pod", Namespace: "team"},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: constants.InferenceServiceContainerName,
					Env:  test.env,
				}}},
			}
			cache := &v1alpha1.KernelCache{
				ObjectMeta: metav1.ObjectMeta{Name: "manual-cache", Namespace: "team"},
				Spec: v1alpha1.KernelCacheSpec{
					MountType: test.mountType,
					Artifact: v1alpha1.KernelCacheArtifact{
						ImageReference: "registry.example/cache@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
						CachePaths: []v1alpha1.KernelCachePath{{
							ContainerPath: test.requestedPath,
							OCIPath:       "io.vllm.cache",
						}},
					},
				},
			}

			err := injectKernelCacheMount(pod, cache, &v1beta1.KernelCacheConfig{})
			require.NoError(t, err)
			require.Contains(t, pod.Spec.Containers[0].VolumeMounts, corev1.VolumeMount{
				Name:      "kernel-cache-runtime-0",
				MountPath: test.wantPath,
			})
			require.Len(t, pod.Spec.InitContainers, 1)
			require.Contains(t, pod.Spec.InitContainers[0].Args, test.wantPath)
		})
	}
}

func TestInjectKernelCacheMountRejectsUnresolvedEnvironment(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "model-pod", Namespace: "team"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: constants.InferenceServiceContainerName,
			Env: []corev1.EnvVar{{
				Name:      "VLLM_CACHE_ROOT",
				ValueFrom: &corev1.EnvVarSource{},
			}},
		}}},
	}
	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "manual-cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			MountType: v1alpha1.KernelCacheMountTypeOCI,
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example/cache@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				CachePaths:     []v1alpha1.KernelCachePath{{OCIPath: "io.vllm.cache"}},
			},
		},
	}

	err := injectKernelCacheMount(pod, cache, &v1beta1.KernelCacheConfig{})
	require.ErrorContains(t, err, "VLLM_CACHE_ROOT uses valueFrom")
}

func TestInjectKernelCacheMountExtractUnpacksIntoEmptyDir(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "model-pod", Namespace: "team"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: constants.InferenceServiceContainerName,
		}}},
	}
	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "manual-cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			MountType: v1alpha1.KernelCacheMountTypeExtract,
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example/cache@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				CachePaths: []v1alpha1.KernelCachePath{{
					OCIPath: "io.vllm.cache",
				}},
			},
		},
	}

	err := injectKernelCacheMount(pod, cache, &v1beta1.KernelCacheConfig{MCVImage: "example/mcv:test"})
	require.NoError(t, err)

	require.Len(t, pod.Spec.Volumes, 2)
	var source corev1.Volume
	for _, volume := range pod.Spec.Volumes {
		if volume.Name == kernelCacheSourceVolumeName {
			source = volume
		}
	}
	require.NotNil(t, source.EmptyDir)
	require.Nil(t, source.Image)

	require.Len(t, pod.Spec.InitContainers, 2)
	extractor := pod.Spec.InitContainers[0]
	require.Equal(t, kernelCacheExtractorName, extractor.Name)
	require.Equal(t, "example/mcv:test", extractor.Image)
	require.Equal(t, []string{"/mcv"}, extractor.Command)
	require.Equal(t, []string{
		"--extract",
		"--image", cache.Spec.Artifact.ImageReference,
		"--dir", "/var/run/gkm/kernel-cache/io.vllm.cache",
		"--no-gpu",
	}, extractor.Args)
	require.Contains(t, extractor.VolumeMounts, corev1.VolumeMount{
		Name:      kernelCacheSourceVolumeName,
		MountPath: kernelCacheSourceMountPath,
	})

	linker := pod.Spec.InitContainers[1]
	require.Equal(t, kernelCacheLinkerName, linker.Name)
	require.Contains(t, linker.Args, "/var/run/gkm/kernel-cache/io.vllm.cache")
	require.Contains(t, linker.Args, "/root/.cache/vllm")
}

func TestInjectKernelCacheMountExtractRejectsMultipleOCIPaths(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "model-pod", Namespace: "team"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: constants.InferenceServiceContainerName,
		}}},
	}
	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "manual-cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			MountType: v1alpha1.KernelCacheMountTypeExtract,
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example/cache@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				CachePaths: []v1alpha1.KernelCachePath{
					{ContainerPath: "/cache/vllm", OCIPath: "io.vllm.cache"},
					{ContainerPath: "/cache/triton", OCIPath: "io.triton.cache"},
				},
			},
		},
	}

	err := injectKernelCacheMount(pod, cache, &v1beta1.KernelCacheConfig{})
	require.ErrorContains(t, err, "extract mount type supports a single ociPath")
}

func TestInjectKernelCacheMountRejectsUnknownMountType(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "model-pod", Namespace: "team"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: constants.InferenceServiceContainerName,
		}}},
	}
	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "manual-cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			MountType: "hostPath",
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example/cache@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				CachePaths:     []v1alpha1.KernelCachePath{{OCIPath: "io.vllm.cache"}},
			},
		},
	}

	err := injectKernelCacheMount(pod, cache, &v1beta1.KernelCacheConfig{})
	require.ErrorContains(t, err, `unsupported KernelCache mount type "hostPath"`)
}

func TestKernelCacheExtractorDirRequiresSinglePath(t *testing.T) {
	dir, err := kernelCacheExtractorDir([]v1alpha1.KernelCachePath{{OCIPath: "io.vllm.cache"}})
	require.NoError(t, err)
	require.Equal(t, "/var/run/gkm/kernel-cache/io.vllm.cache", dir)

	_, err = kernelCacheExtractorDir(nil)
	require.ErrorContains(t, err, "no cache paths")
}

func TestInjectKernelCacheMountExtractorUsesRegistryConfig(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "model-pod", Namespace: "team"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: constants.InferenceServiceContainerName,
		}}},
	}
	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "manual-cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			MountType: v1alpha1.KernelCacheMountTypeExtract,
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example:5000/cache@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				CachePaths:     []v1alpha1.KernelCachePath{{OCIPath: "io.vllm.cache"}},
			},
		},
	}
	cfg := &v1beta1.KernelCacheConfig{Registry: v1beta1.KernelCacheRegistryConfig{
		Endpoint: "registry.example:5000",
		Auth: v1beta1.KernelCacheRegistryAuth{
			Type:        v1beta1.KernelCacheRegistryAuthTypeServiceAccountToken,
			PushRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-pusher"},
			PullRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-puller"},
		},
		CAConfigMapRef: &v1beta1.KernelCacheConfigMapKeyRef{Name: "registry-ca", Key: "bundle"},
	}}

	require.NoError(t, injectKernelCacheMount(pod, cache, cfg))

	extractor := pod.Spec.InitContainers[0]
	require.Equal(t, kernelCacheExtractorName, extractor.Name)
	accessSecretName := pod.Annotations[registryauth.AccessSecretAnnotation]
	require.True(t, strings.HasPrefix(accessSecretName, registryauth.AccessNamePrefix), "annotation %q", accessSecretName)
	require.Greater(t, len(accessSecretName), len(registryauth.AccessNamePrefix))
	require.Equal(t, []corev1.EnvVar{
		{Name: "MCV_REGISTRY_ACCESS_FILE", Value: "/var/run/secrets/mcv-registry/access.json"},
		{Name: "MCV_REGISTRY_ALLOWED_ENDPOINT", Value: "registry.example:5000"},
		{Name: "MCV_REGISTRY_CA_FILE", Value: "/var/run/secrets/mcv-registry/ca.crt"},
	}, extractor.Env)
	require.Contains(t, extractor.VolumeMounts, corev1.VolumeMount{Name: "mcv-registry-access", MountPath: "/var/run/secrets/mcv-registry", ReadOnly: true})
	var registry *corev1.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == "mcv-registry-access" {
			registry = &pod.Spec.Volumes[i]
		}
	}
	require.NotNil(t, registry)
	require.Len(t, registry.Projected.Sources, 2)
	require.Equal(t, accessSecretName, registry.Projected.Sources[0].Secret.Name)
	require.Equal(t, "registry-ca", registry.Projected.Sources[1].ConfigMap.Name)

	linker := pod.Spec.InitContainers[1]
	require.Empty(t, linker.Env)
	require.NotContains(t, linker.VolumeMounts, corev1.VolumeMount{Name: "mcv-registry-access", MountPath: "/var/run/secrets/mcv-registry", ReadOnly: true})
}

func TestInjectKernelCacheMountExtractorUsesInsecureRegistry(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "model-pod", Namespace: "team"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: constants.InferenceServiceContainerName,
		}}},
	}
	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "manual-cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.local:5000/cache@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				CachePaths:     []v1alpha1.KernelCachePath{{OCIPath: "io.vllm.cache"}},
			},
		},
	}
	cfg := &v1beta1.KernelCacheConfig{
		DefaultMountType: string(v1alpha1.KernelCacheMountTypeExtract),
		Registry:         v1beta1.KernelCacheRegistryConfig{Insecure: true},
	}

	require.NoError(t, injectKernelCacheMount(pod, cache, cfg))

	extractor := pod.Spec.InitContainers[0]
	require.Equal(t, kernelCacheExtractorName, extractor.Name)
	require.Equal(t, []corev1.EnvVar{{Name: "MCV_REGISTRY_INSECURE", Value: "true"}}, extractor.Env)
}
