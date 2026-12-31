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

package podconfig

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	kernelcacheutil "github.com/kserve/kserve/pkg/kernelcache"
	"github.com/kserve/kserve/pkg/kernelcache/registryauth"
)

func TestCaptureRegistryProjection(t *testing.T) {
	cfg := v1beta1.KernelCacheRegistryConfig{
		Endpoint: "registry.example:5000",
		Auth: v1beta1.KernelCacheRegistryAuth{
			Type:        v1beta1.KernelCacheRegistryAuthTypeServiceAccountToken,
			PushRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-pusher"},
			PullRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-puller"},
		},
		CAConfigMapRef: &v1beta1.KernelCacheConfigMapKeyRef{Name: "registry-ca", Key: "bundle"},
	}
	pod := corev1.PodSpec{ServiceAccountName: "runtime"}
	container := corev1.Container{Name: "mcv"}
	require.NoError(t, ApplyCaptureRegistry(&pod, &container, cfg, "capture-secret"))
	require.NoError(t, ApplyCaptureRegistry(&pod, &container, cfg, "capture-secret"))
	require.Equal(t, "runtime", pod.ServiceAccountName)
	require.Len(t, pod.Volumes, 1)
	require.Len(t, pod.Volumes[0].Projected.Sources, 2)
	require.Len(t, container.VolumeMounts, 1)
	require.Len(t, container.Env, 3)
	require.True(t, container.VolumeMounts[0].ReadOnly)
	require.Equal(t, "access.json", pod.Volumes[0].Projected.Sources[0].Secret.Items[0].Key)
	require.True(t, *pod.Volumes[0].Projected.Sources[0].Secret.Optional)
	require.Nil(t, pod.Volumes[0].Projected.Sources[0].ServiceAccountToken)
	require.Nil(t, pod.AutomountServiceAccountToken)
}

func TestCaptureRegistryCompletesPartialState(t *testing.T) {
	cfg := captureRegistryTestConfig()
	fullPod := corev1.PodSpec{}
	fullContainer := corev1.Container{Name: "mcv"}
	require.NoError(t, ApplyCaptureRegistry(&fullPod, &fullContainer, cfg, "capture-secret"))

	t.Run("volume only", func(t *testing.T) {
		pod := corev1.PodSpec{Volumes: append([]corev1.Volume(nil), fullPod.Volumes...)}
		container := corev1.Container{Name: "mcv"}

		require.NoError(t, ApplyCaptureRegistry(&pod, &container, cfg, "capture-secret"))
		require.Equal(t, fullPod.Volumes, pod.Volumes)
		require.Equal(t, fullContainer.VolumeMounts, container.VolumeMounts)
		require.Equal(t, fullContainer.Env, container.Env)
	})

	t.Run("container configuration only", func(t *testing.T) {
		pod := corev1.PodSpec{}
		container := corev1.Container{
			Name:         "mcv",
			VolumeMounts: append([]corev1.VolumeMount(nil), fullContainer.VolumeMounts...),
			Env:          append([]corev1.EnvVar(nil), fullContainer.Env...),
		}

		require.NoError(t, ApplyCaptureRegistry(&pod, &container, cfg, "capture-secret"))
		require.Equal(t, fullPod.Volumes, pod.Volumes)
		require.Equal(t, fullContainer.VolumeMounts, container.VolumeMounts)
		require.Equal(t, fullContainer.Env, container.Env)
	})
}

func TestCaptureRegistryRejectsConflictsWithoutPartialMutation(t *testing.T) {
	for _, test := range []struct {
		name      string
		pod       corev1.PodSpec
		container corev1.Container
		want      string
	}{
		{
			name: "volume",
			pod: corev1.PodSpec{Volumes: []corev1.Volume{{
				Name: registryVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
			}}},
			want: "conflicting volume",
		},
		{
			name: "volume mount",
			container: corev1.Container{VolumeMounts: []corev1.VolumeMount{{
				Name: "other", MountPath: registryPath,
			}}},
			want: "conflicting volume mount",
		},
		{
			name: "environment variable",
			container: corev1.Container{Env: []corev1.EnvVar{{
				Name: "MCV_REGISTRY_ALLOWED_ENDPOINT", Value: "other.example",
			}}},
			want: "conflicting environment variable",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			podBefore := test.pod.DeepCopy()
			containerBefore := test.container.DeepCopy()

			err := ApplyCaptureRegistry(&test.pod, &test.container, captureRegistryTestConfig(), "capture-secret")
			require.ErrorContains(t, err, test.want)
			require.Equal(t, podBefore, &test.pod)
			require.Equal(t, containerBefore, &test.container)
		})
	}
}

func captureRegistryTestConfig() v1beta1.KernelCacheRegistryConfig {
	return v1beta1.KernelCacheRegistryConfig{
		Endpoint: "registry.example:5000",
		Auth: v1beta1.KernelCacheRegistryAuth{
			Type:        v1beta1.KernelCacheRegistryAuthTypeServiceAccountToken,
			PushRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-pusher"},
			PullRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-puller"},
		},
		CAConfigMapRef: &v1beta1.KernelCacheConfigMapKeyRef{Name: "registry-ca", Key: "bundle"},
	}
}

func TestRegistryCAWithoutAuthentication(t *testing.T) {
	cfg := v1beta1.KernelCacheRegistryConfig{
		Auth:           v1beta1.KernelCacheRegistryAuth{Type: v1beta1.KernelCacheRegistryAuthTypeNone},
		CAConfigMapRef: &v1beta1.KernelCacheConfigMapKeyRef{Name: "ca", Key: "bundle"},
	}
	pod := corev1.PodSpec{}
	container := corev1.Container{}
	require.NoError(t, ApplyCaptureRegistry(&pod, &container, cfg, ""))
	require.Len(t, container.Env, 1)
	require.Equal(t, "MCV_REGISTRY_CA_FILE", container.Env[0].Name)
	cfg.Auth.Type = "invalid"
	require.Error(t, ApplyCaptureRegistry(&pod, &container, cfg, ""))
}

func TestCaptureRegistryInsecureWithoutAuthentication(t *testing.T) {
	cfg := v1beta1.KernelCacheRegistryConfig{Insecure: true}
	container := corev1.Container{}

	require.NoError(t, ApplyCaptureRegistry(&corev1.PodSpec{}, &container, cfg, ""))
	require.Equal(t, []corev1.EnvVar{{Name: kernelcacheutil.RegistryInsecureEnv, Value: "true"}}, container.Env)
}

func TestPullRegistryMountsCAWithoutDeferredAccess(t *testing.T) {
	cfg := captureRegistryTestConfig()
	cfg.CAConfigMapRef = &v1beta1.KernelCacheConfigMapKeyRef{Name: "registry-ca", Key: "bundle"}
	pod := corev1.PodSpec{}
	container := corev1.Container{Name: "extractor"}

	require.NoError(t, ApplyPullRegistry(&pod, &container, cfg, ""))
	require.NoError(t, ApplyPullRegistry(&pod, &container, cfg, ""))
	require.Len(t, pod.Volumes, 1)
	require.Len(t, pod.Volumes[0].Projected.Sources, 1)
	require.Nil(t, pod.Volumes[0].Projected.Sources[0].Secret)
	require.Equal(t, "registry-ca", pod.Volumes[0].Projected.Sources[0].ConfigMap.Name)
	require.Equal(t, []corev1.VolumeMount{{Name: registryVolume, MountPath: registryPath, ReadOnly: true}}, container.VolumeMounts)
	require.Equal(t, []corev1.EnvVar{{Name: "MCV_REGISTRY_CA_FILE", Value: registryPath + "/ca.crt"}}, container.Env)
}

func TestPullRegistryInsecure(t *testing.T) {
	container := corev1.Container{}

	require.NoError(t, ApplyPullRegistry(&corev1.PodSpec{}, &container, v1beta1.KernelCacheRegistryConfig{Insecure: true}, ""))
	require.Equal(t, []corev1.EnvVar{{Name: kernelcacheutil.RegistryInsecureEnv, Value: "true"}}, container.Env)
}

func TestPullRegistryMountsPodAccessSecret(t *testing.T) {
	cfg := captureRegistryTestConfig()
	pod := corev1.PodSpec{ServiceAccountName: "runtime"}
	container := corev1.Container{Name: "kernel-cache-extractor"}

	require.NoError(t, ApplyPullRegistry(&pod, &container, cfg, "mcv-registry-pod"))
	require.NoError(t, ApplyPullRegistry(&pod, &container, cfg, "mcv-registry-pod"))
	require.Equal(t, "runtime", pod.ServiceAccountName)
	require.Len(t, pod.Volumes, 1)
	sources := pod.Volumes[0].Projected.Sources
	require.Len(t, sources, 2)
	require.Equal(t, "mcv-registry-pod", sources[0].Secret.Name)
	require.True(t, *sources[0].Secret.Optional)
	require.Equal(t, []corev1.KeyToPath{{Key: registryauth.AccessKey, Path: registryauth.AccessKey}}, sources[0].Secret.Items)
	require.Equal(t, "registry-ca", sources[1].ConfigMap.Name)
	require.Equal(t, []corev1.VolumeMount{{Name: registryVolume, MountPath: registryPath, ReadOnly: true}}, container.VolumeMounts)
	require.Equal(t, []corev1.EnvVar{
		{Name: "MCV_REGISTRY_ACCESS_FILE", Value: registryPath + "/" + registryauth.AccessKey},
		{Name: "MCV_REGISTRY_ALLOWED_ENDPOINT", Value: "registry.example:5000"},
		{Name: "MCV_REGISTRY_CA_FILE", Value: registryPath + "/ca.crt"},
	}, container.Env)
}
