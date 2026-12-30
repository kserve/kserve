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
	"regexp"
	"testing"

	"github.com/onsi/gomega"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/types"
)

func TestShellQuote(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		input    string
		expected string
	}{
		"SafeAbsolutePath": {
			input:    "/mnt/models",
			expected: "/mnt/models",
		},
		"SafeNestedPath": {
			input:    "/mnt/models/base",
			expected: "/mnt/models/base",
		},
		"SafePathWithDash": {
			input:    "/mnt/my-models/v1.0",
			expected: "/mnt/my-models/v1.0",
		},
		"SafePathWithUnderscore": {
			input:    "/mnt/my_models",
			expected: "/mnt/my_models",
		},
		"PathWithSpace": {
			input:    "/mnt/my models",
			expected: "'/mnt/my models'",
		},
		"PathWithSingleQuote": {
			input:    "/mnt/it's",
			expected: "'/mnt/it'\\''s'",
		},
		"PathWithSemicolon": {
			input:    "/mnt/models;rm -rf /",
			expected: "'/mnt/models;rm -rf /'",
		},
		"PathWithPlus": {
			input:    "/mnt/models/llama-3.1+quant",
			expected: "'/mnt/models/llama-3.1+quant'",
		},
		"PathWithTilde": {
			input:    "~/models",
			expected: "'~/models'",
		},
		"EmptyString": {
			input:    "",
			expected: "''",
		},
		"PathWithDollarParens": {
			input:    "/mnt/$(rm -rf /)",
			expected: "'/mnt/$(rm -rf /)'",
		},
		"PathWithBackticks": {
			input:    "/mnt/`id`",
			expected: "'/mnt/`id`'",
		},
		"PathWithPipe": {
			input:    "/mnt/models|cat /etc/passwd",
			expected: "'/mnt/models|cat /etc/passwd'",
		},
		"PathWithAmpersand": {
			input:    "/mnt/models&rm -rf /",
			expected: "'/mnt/models&rm -rf /'",
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			result := ShellQuote(scenario.input)
			g.Expect(result).To(gomega.Equal(scenario.expected))
		})
	}
}

func TestModelcarCommand(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	t.Run("DefaultPath produces unquoted command", func(t *testing.T) {
		cmd := modelcarCommand(constants.DefaultModelLocalMountPath)
		g.Expect(cmd).To(gomega.Equal(
			"ln -sf /proc/$$$$/root/models /mnt/models && sleep infinity"))
	})

	t.Run("NonDefaultSafePath produces mkdir with unquoted paths", func(t *testing.T) {
		cmd := modelcarCommand("/mnt/models/base")
		g.Expect(cmd).To(gomega.Equal(
			"mkdir -p /mnt/models && ln -sf /proc/$$$$/root/models /mnt/models/base && sleep infinity"))
	})

	t.Run("NonDefaultUnsafePath produces mkdir with quoted paths", func(t *testing.T) {
		cmd := modelcarCommand("/mnt/my models/base")
		g.Expect(cmd).To(gomega.Equal(
			"mkdir -p '/mnt/my models' && ln -sf /proc/$$$$/root/models '/mnt/my models/base' && sleep infinity"))
	})

	t.Run("NonDefaultPathWithSingleQuote produces correctly escaped command", func(t *testing.T) {
		cmd := modelcarCommand("/mnt/it's/model")
		g.Expect(cmd).To(gomega.Equal(
			"mkdir -p '/mnt/it'\\''s' && ln -sf /proc/$$$$/root/models '/mnt/it'\\''s/model' && sleep infinity"))
	})
}

func TestFindCommonParentPath(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		paths    []string
		expected string
	}{
		"EmptyPaths": {
			paths:    []string{},
			expected: "",
		},
		"SinglePath": {
			paths:    []string{"/mnt/models"},
			expected: "/mnt/models",
		},
		"CommonParent": {
			paths: []string{
				"/mnt/models/model1",
				"/mnt/models/model2",
			},
			expected: "/mnt/models",
		},
		"DifferentRoots": {
			paths: []string{
				"/mnt/models",
				"/opt/models",
			},
			expected: "/",
		},
		"NestedCommonParent": {
			paths: []string{
				"/mnt/models/pytorch/model1",
				"/mnt/models/pytorch/model2",
				"/mnt/models/pytorch/",
			},
			expected: "/mnt/models/pytorch",
		},
		"NoCommonParent": {
			paths: []string{
				"/mnt/models",
				"/opt/data",
				"/var/cache",
			},
			expected: "/",
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			result := FindCommonParentPath(scenario.paths)
			g.Expect(result).To(gomega.Equal(scenario.expected))
		})
	}
}

func TestGetVolumeNameFromPath(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		path     string
		expected string
	}{
		"RootPath": {
			path:     "/",
			expected: "",
		},
		"SimplePath": {
			path:     "/mnt/models",
			expected: "mnt-models",
		},
		"NestedPath": {
			path:     "/mnt/models/subdir",
			expected: "mnt-models-subdir",
		},
		"PathWithTrailingSlash": {
			path:     "/mnt/models/",
			expected: "mnt-models",
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			result := GetVolumeNameFromPath(scenario.path)
			g.Expect(result).To(gomega.Equal(scenario.expected))
		})
	}

	// Path segments may carry characters that are valid in paths but not in
	// volume names; the result must still be a valid name and distinct paths
	// must not collapse into the same one.
	validLabel := regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	for _, path := range []string{"/mnt/lora/Qwen2.5-SQL", "/mnt/lora/adapter.v1"} {
		g.Expect(GetVolumeNameFromPath(path)).To(gomega.MatchRegexp(validLabel.String()), "path %s", path)
	}
	g.Expect(GetVolumeNameFromPath("/mnt/a/b")).ToNot(gomega.Equal(GetVolumeNameFromPath("/mnt/a.b")))
}

func TestAddDefaultHuggingFaceEnvVars(t *testing.T) {
	scenarios := map[string]struct {
		initialEnvVars  []corev1.EnvVar
		expectedEnvVars []corev1.EnvVar
		description     string
	}{
		"EmptyContainer": {
			initialEnvVars: []corev1.EnvVar{},
			expectedEnvVars: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
			},
			description: "Should add all HF env vars when container has no env vars",
		},
		"UserOverridesOneEnvVar": {
			initialEnvVars: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "0"},
			},
			expectedEnvVars: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "0"}, // User value preserved
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
			},
			description: "Should preserve user-defined HF env var and add missing ones",
		},
		"UserDefinesWithValueFrom": {
			initialEnvVars: []corev1.EnvVar{
				{
					Name: "HF_HUB_ENABLE_HF_TRANSFER",
					ValueFrom: &corev1.EnvVarSource{
						ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "hf-config"},
							Key:                  "transfer-enabled",
						},
					},
				},
			},
			expectedEnvVars: []corev1.EnvVar{
				{
					Name: "HF_HUB_ENABLE_HF_TRANSFER",
					ValueFrom: &corev1.EnvVarSource{
						ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "hf-config"},
							Key:                  "transfer-enabled",
						},
					},
				},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
			},
			description: "Should preserve user-defined HF env var with ValueFrom",
		},
		"UserDefinesAllEnvVars": {
			initialEnvVars: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "0"},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "4"},
			},
			expectedEnvVars: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "0"},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "4"},
			},
			description: "Should not add any env vars when user defines all of them",
		},
		"ContainerWithOtherEnvVars": {
			initialEnvVars: []corev1.EnvVar{
				{Name: "SOME_OTHER_VAR", Value: "value"},
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "0"},
			},
			expectedEnvVars: []corev1.EnvVar{
				{Name: "SOME_OTHER_VAR", Value: "value"},
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "0"},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
			},
			description: "Should add missing HF env vars without affecting other env vars",
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			container := &corev1.Container{
				Env: make([]corev1.EnvVar, len(scenario.initialEnvVars)),
			}
			copy(container.Env, scenario.initialEnvVars)

			AddDefaultHuggingFaceEnvVars(container)

			// Verify the number of env vars
			g.Expect(container.Env).To(gomega.HaveLen(len(scenario.expectedEnvVars)), scenario.description)

			// Verify each expected env var exists with correct value
			for _, expectedEnv := range scenario.expectedEnvVars {
				found := false
				for _, actualEnv := range container.Env {
					if actualEnv.Name == expectedEnv.Name {
						found = true
						if expectedEnv.Value != "" {
							g.Expect(actualEnv.Value).To(gomega.Equal(expectedEnv.Value),
								"Env var %s should have value %s", expectedEnv.Name, expectedEnv.Value)
							g.Expect(actualEnv.ValueFrom).To(gomega.BeNil(),
								"Env var %s should not have ValueFrom when Value is set", expectedEnv.Name)
						} else if expectedEnv.ValueFrom != nil {
							g.Expect(actualEnv.ValueFrom).To(gomega.Equal(expectedEnv.ValueFrom),
								"Env var %s should have correct ValueFrom", expectedEnv.Name)
							g.Expect(actualEnv.Value).To(gomega.BeEmpty(),
								"Env var %s should not have Value when ValueFrom is set", expectedEnv.Name)
						}
						break
					}
				}
				g.Expect(found).To(gomega.BeTrue(), "Expected env var %s not found", expectedEnv.Name)
			}
		})
	}
}

func TestHasDefaultHuggingFaceEnvVar(t *testing.T) {
	userPerf := corev1.EnvVar{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"}

	scenarios := map[string]struct {
		container *corev1.Container
		ignore    []corev1.EnvVar
		expected  bool
	}{
		"NilContainer": {
			container: nil,
			expected:  false,
		},
		"NoEnvVars": {
			container: &corev1.Container{},
			expected:  false,
		},
		"DefaultVarWithUserValue": {
			container: &corev1.Container{Env: []corev1.EnvVar{{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"}}},
			expected:  true,
		},
		"AllDefaultVars": {
			container: &corev1.Container{Env: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
			}},
			expected: true,
		},
		"OnlyHFToken": {
			container: &corev1.Container{Env: []corev1.EnvVar{{
				Name:      "HF_TOKEN",
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{Key: "HF_TOKEN"}},
			}}},
			expected: false,
		},
		"OtherHFPrefixedVar": {
			container: &corev1.Container{Env: []corev1.EnvVar{{Name: "HF_HUB_OFFLINE", Value: "1"}}},
			expected:  false,
		},
		"DefaultVarIgnored": {
			container: &corev1.Container{Env: []corev1.EnvVar{userPerf}},
			ignore:    []corev1.EnvVar{userPerf},
			expected:  false,
		},
		"OtherDefaultVarNotIgnored": {
			container: &corev1.Container{Env: []corev1.EnvVar{userPerf, {Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"}}},
			ignore:    []corev1.EnvVar{userPerf},
			expected:  true,
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			g.Expect(HasDefaultHuggingFaceEnvVar(scenario.container, scenario.ignore)).To(gomega.Equal(scenario.expected))
		})
	}
}

func TestModelcarNames(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	t.Run("Index 0 returns original constants", func(t *testing.T) {
		sidecar, init, volume := ModelcarNames(0)
		g.Expect(sidecar).To(gomega.Equal(constants.ModelcarContainerName))
		g.Expect(init).To(gomega.Equal(constants.ModelcarInitContainerName))
		g.Expect(volume).To(gomega.Equal(constants.StorageInitializerVolumeName))
	})

	t.Run("Index 1 returns suffixed names", func(t *testing.T) {
		sidecar, init, volume := ModelcarNames(1)
		g.Expect(sidecar).To(gomega.Equal(constants.ModelcarContainerName + "-1"))
		g.Expect(init).To(gomega.Equal(constants.ModelcarInitContainerName + "-1"))
		g.Expect(volume).To(gomega.Equal(constants.StorageInitializerVolumeName + "-1"))
	})

	t.Run("Index 2 returns suffixed names", func(t *testing.T) {
		sidecar, init, volume := ModelcarNames(2)
		g.Expect(sidecar).To(gomega.Equal(constants.ModelcarContainerName + "-2"))
		g.Expect(init).To(gomega.Equal(constants.ModelcarInitContainerName + "-2"))
		g.Expect(volume).To(gomega.Equal(constants.StorageInitializerVolumeName + "-2"))
	})
}

func TestCreateModelcarContainersSecurityContext(t *testing.T) {
	assertRestrictedProfile := func(g *gomega.WithT, sc *corev1.SecurityContext) {
		g.Expect(sc).ToNot(gomega.BeNil())
		g.Expect(sc.AllowPrivilegeEscalation).ToNot(gomega.BeNil())
		g.Expect(*sc.AllowPrivilegeEscalation).To(gomega.BeFalse())
		g.Expect(sc.Capabilities).ToNot(gomega.BeNil())
		g.Expect(sc.Capabilities.Drop).To(gomega.Equal([]corev1.Capability{"ALL"}))
		g.Expect(sc.SeccompProfile).ToNot(gomega.BeNil())
		g.Expect(sc.SeccompProfile.Type).To(gomega.Equal(corev1.SeccompProfileTypeRuntimeDefault))
	}

	// Without a configured UID both user fields stay unset so pod-level
	// policy decides; a configured UID sets runAsUser and derives
	// runAsNonRoot from it (false for root).
	assertUser := func(g *gomega.WithT, sc *corev1.SecurityContext, uid *int64) {
		if uid == nil {
			g.Expect(sc.RunAsUser).To(gomega.BeNil())
			g.Expect(sc.RunAsNonRoot).To(gomega.BeNil())
			return
		}
		g.Expect(sc.RunAsUser).ToNot(gomega.BeNil())
		g.Expect(*sc.RunAsUser).To(gomega.Equal(*uid))
		g.Expect(sc.RunAsNonRoot).ToNot(gomega.BeNil())
		g.Expect(*sc.RunAsNonRoot).To(gomega.Equal(*uid != 0))
	}

	uid := int64(1000)
	rootUID := int64(0)

	t.Run("Sidecar container without UID", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		container := CreateModelcarContainer(
			constants.ModelcarContainerName,
			"registry.example.com/model:v1",
			constants.DefaultModelLocalMountPath,
			constants.StorageInitializerVolumeName,
			&types.StorageInitializerConfig{},
		)
		assertRestrictedProfile(g, container.SecurityContext)
		assertUser(g, container.SecurityContext, nil)
	})

	t.Run("Sidecar container with UID", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		container := CreateModelcarContainer(
			constants.ModelcarContainerName,
			"registry.example.com/model:v1",
			constants.DefaultModelLocalMountPath,
			constants.StorageInitializerVolumeName,
			&types.StorageInitializerConfig{UidModelcar: &uid},
		)
		assertRestrictedProfile(g, container.SecurityContext)
		assertUser(g, container.SecurityContext, &uid)
	})

	t.Run("Sidecar container with root UID", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		container := CreateModelcarContainer(
			constants.ModelcarContainerName,
			"registry.example.com/model:v1",
			constants.DefaultModelLocalMountPath,
			constants.StorageInitializerVolumeName,
			&types.StorageInitializerConfig{UidModelcar: &rootUID},
		)
		assertRestrictedProfile(g, container.SecurityContext)
		assertUser(g, container.SecurityContext, &rootUID)
	})

	t.Run("Init container without UID", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		container := CreateModelcarInitContainer(
			constants.ModelcarInitContainerName,
			"registry.example.com/model:v1",
			&types.StorageInitializerConfig{},
		)
		assertRestrictedProfile(g, container.SecurityContext)
		assertUser(g, container.SecurityContext, nil)
	})

	t.Run("Init container with UID", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		container := CreateModelcarInitContainer(
			constants.ModelcarInitContainerName,
			"registry.example.com/model:v1",
			&types.StorageInitializerConfig{UidModelcar: &uid},
		)
		assertRestrictedProfile(g, container.SecurityContext)
		assertUser(g, container.SecurityContext, &uid)
	})

	t.Run("Init container with root UID", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		container := CreateModelcarInitContainer(
			constants.ModelcarInitContainerName,
			"registry.example.com/model:v1",
			&types.StorageInitializerConfig{UidModelcar: &rootUID},
		)
		assertRestrictedProfile(g, container.SecurityContext)
		assertUser(g, container.SecurityContext, &rootUID)
	})
}

func TestConfigureModelcarToContainerMultipleOCI(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	storageConfig := &types.StorageInitializerConfig{}

	t.Run("Single OCI URI produces original container names", func(t *testing.T) {
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}

		err := ConfigureModelcarToContainer(
			"oci://registry.example.com/model-a:v1",
			podSpec,
			constants.InferenceServiceContainerName,
			constants.DefaultModelLocalMountPath,
			storageConfig,
			0,
		)
		g.Expect(err).ToNot(gomega.HaveOccurred())

		// Sidecar container should use the original constant name
		modelcar := GetContainerWithName(podSpec, constants.ModelcarContainerName)
		g.Expect(modelcar).ToNot(gomega.BeNil(), "modelcar sidecar should be present")
		g.Expect(modelcar.Image).To(gomega.Equal("registry.example.com/model-a:v1"))

		// Init container should use the original constant name
		g.Expect(podSpec.InitContainers).To(gomega.HaveLen(1))
		g.Expect(podSpec.InitContainers[0].Name).To(gomega.Equal(constants.ModelcarInitContainerName))

		// Volume should use the original constant name
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Volumes[0].Name).To(gomega.Equal(constants.StorageInitializerVolumeName))

		// ShareProcessNamespace should be enabled
		g.Expect(podSpec.ShareProcessNamespace).ToNot(gomega.BeNil())
		g.Expect(*podSpec.ShareProcessNamespace).To(gomega.BeTrue())
	})

	t.Run("Two OCI URIs produce uniquely named sidecars", func(t *testing.T) {
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}

		// First OCI URI (index 0) — uses original names
		err := ConfigureModelcarToContainer(
			"oci://registry.example.com/model-a:v1",
			podSpec,
			constants.InferenceServiceContainerName,
			"/mnt/models/model-a",
			storageConfig,
			0,
		)
		g.Expect(err).ToNot(gomega.HaveOccurred())

		// Second OCI URI (index 1) — uses suffixed names
		err = ConfigureModelcarToContainer(
			"oci://registry.example.com/model-b:v2",
			podSpec,
			constants.InferenceServiceContainerName,
			"/mnt/models/model-b",
			storageConfig,
			1,
		)
		g.Expect(err).ToNot(gomega.HaveOccurred())

		// Should have 3 containers: kserve-container + modelcar + modelcar-1
		g.Expect(podSpec.Containers).To(gomega.HaveLen(3), "should have kserve-container + 2 modelcar sidecars")

		modelcarA := GetContainerWithName(podSpec, constants.ModelcarContainerName)
		g.Expect(modelcarA).ToNot(gomega.BeNil(), "first modelcar sidecar should exist")
		g.Expect(modelcarA.Image).To(gomega.Equal("registry.example.com/model-a:v1"))

		modelcarB := GetContainerWithName(podSpec, constants.ModelcarContainerName+"-1")
		g.Expect(modelcarB).ToNot(gomega.BeNil(), "second modelcar sidecar should exist")
		g.Expect(modelcarB.Image).To(gomega.Equal("registry.example.com/model-b:v2"))

		// Should have 2 init containers: modelcar-init + modelcar-init-1
		g.Expect(podSpec.InitContainers).To(gomega.HaveLen(2), "should have 2 modelcar init containers")
		g.Expect(podSpec.InitContainers[0].Name).To(gomega.Equal(constants.ModelcarInitContainerName))
		g.Expect(podSpec.InitContainers[1].Name).To(gomega.Equal(constants.ModelcarInitContainerName + "-1"))

		// Should have 2 volumes with distinct names
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(2), "should have 2 emptyDir volumes")
		g.Expect(podSpec.Volumes[0].Name).To(gomega.Equal(constants.StorageInitializerVolumeName))
		g.Expect(podSpec.Volumes[1].Name).To(gomega.Equal(constants.StorageInitializerVolumeName + "-1"))

		// Verify the kserve-container has volume mounts for BOTH volumes
		kserveContainer := GetContainerWithName(podSpec, constants.InferenceServiceContainerName)
		g.Expect(kserveContainer).ToNot(gomega.BeNil())
		g.Expect(kserveContainer.VolumeMounts).To(gomega.HaveLen(2), "kserve-container should have mounts for both volumes")

		mountNames := make([]string, 0, 2)
		for _, m := range kserveContainer.VolumeMounts {
			mountNames = append(mountNames, m.Name)
		}
		g.Expect(mountNames).To(gomega.ContainElement(constants.StorageInitializerVolumeName))
		g.Expect(mountNames).To(gomega.ContainElement(constants.StorageInitializerVolumeName + "-1"))

		// Each modelcar sidecar should reference its own volume
		g.Expect(modelcarA.VolumeMounts[0].Name).To(gomega.Equal(constants.StorageInitializerVolumeName))
		g.Expect(modelcarB.VolumeMounts[0].Name).To(gomega.Equal(constants.StorageInitializerVolumeName + "-1"))
	})

	t.Run("Three OCI URIs produce three distinct sidecars", func(t *testing.T) {
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}

		uris := []string{
			"oci://registry.example.com/base-model:v1",
			"oci://registry.example.com/adapter-a:v1",
			"oci://registry.example.com/adapter-b:v1",
		}
		paths := []string{
			"/mnt/models/base",
			"/mnt/models/adapter-a",
			"/mnt/models/adapter-b",
		}

		for i, uri := range uris {
			err := ConfigureModelcarToContainer(uri, podSpec, constants.InferenceServiceContainerName, paths[i], storageConfig, i)
			g.Expect(err).ToNot(gomega.HaveOccurred())
		}

		// 1 user container + 3 modelcar sidecars
		g.Expect(podSpec.Containers).To(gomega.HaveLen(4))
		g.Expect(podSpec.InitContainers).To(gomega.HaveLen(3))
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(3))

		// Verify naming: modelcar, modelcar-1, modelcar-2
		g.Expect(GetContainerWithName(podSpec, "modelcar")).ToNot(gomega.BeNil())
		g.Expect(GetContainerWithName(podSpec, "modelcar-1")).ToNot(gomega.BeNil())
		g.Expect(GetContainerWithName(podSpec, "modelcar-2")).ToNot(gomega.BeNil())
	})

	t.Run("Error when target container not found", func(t *testing.T) {
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "some-other-container"},
			},
		}

		err := ConfigureModelcarToContainer(
			"oci://registry.example.com/model:v1",
			podSpec,
			constants.InferenceServiceContainerName,
			constants.DefaultModelLocalMountPath,
			storageConfig,
			0,
		)
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("no container found with name"))
	})

	t.Run("Idempotent - calling twice with same index does not duplicate", func(t *testing.T) {
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}

		for range 2 {
			err := ConfigureModelcarToContainer(
				"oci://registry.example.com/model:v1",
				podSpec,
				constants.InferenceServiceContainerName,
				constants.DefaultModelLocalMountPath,
				storageConfig,
				0,
			)
			g.Expect(err).ToNot(gomega.HaveOccurred())
		}

		// Should still only have 1 modelcar sidecar and 1 init container
		g.Expect(podSpec.Containers).To(gomega.HaveLen(2)) // kserve-container + 1 modelcar
		g.Expect(podSpec.InitContainers).To(gomega.HaveLen(1))
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
	})
}

func TestValidateOCIMountPaths(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	t.Run("Single path is always valid", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeModelcar, []string{"/mnt/models"}))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	})

	t.Run("Empty paths are valid", func(t *testing.T) {
		err := ValidateOCIMountPaths(nil)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	})

	t.Run("Distinct parent directories are valid", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeModelcar, []string{
			"/mnt/model-a/data",
			"/mnt/model-b/data",
		}))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	})

	t.Run("Shared parent directory is rejected", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeModelcar, []string{
			"/mnt/models/model-a",
			"/mnt/models/model-b",
		}))
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("volume mount shadowing"))
		g.Expect(err.Error()).To(gomega.ContainSubstring("/mnt/models"))
	})

	t.Run("Three paths with collision on second pair", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeModelcar, []string{
			"/mnt/alpha/data",
			"/mnt/beta/model-x",
			"/mnt/beta/model-y", // collides with previous
		}))
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("/mnt/beta"))
	})

	t.Run("Default mount path used twice is rejected", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeModelcar, []string{
			constants.DefaultModelLocalMountPath,
			constants.DefaultModelLocalMountPath,
		}))
		g.Expect(err).To(gomega.HaveOccurred())
	})

	// Native mode: siblings under the same parent are fine; only exact duplicates fail.
	t.Run("Native mode allows shared parent directory", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeNative, []string{
			"/mnt/models/adapter-a",
			"/mnt/models/adapter-b",
		}))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	})

	t.Run("Native mode rejects exact path duplicate", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeNative, []string{
			"/mnt/models/adapter-a",
			"/mnt/models/adapter-a",
		}))
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("unique mount path"))
	})

	t.Run("Fetch mode allows shared parent directory", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeFetch, []string{
			"/mnt/models/model-a",
			"/mnt/models/model-b",
		}))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	})

	t.Run("CSI mode allows shared parent directory", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeCsi, []string{
			"/mnt/models/model-a",
			"/mnt/models/model-b",
		}))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	})

	t.Run("CSI mode rejects exact path duplicate", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeCsi, []string{
			"/mnt/models/model-a",
			"/mnt/models/model-a",
		}))
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("unique mount path"))
	})

	t.Run("Native mode allows DefaultModelLocalMountPath used once with sibling", func(t *testing.T) {
		err := ValidateOCIMountPaths(ociSources(types.OciModelModeNative, []string{
			constants.DefaultModelLocalMountPath,
			constants.DefaultModelLocalMountPath + "/adapter",
		}))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	})

	// A modelcar mounts its parent directory, which a CSI source at that path already occupies.
	t.Run("Mixed modes: modelcar parent collides with CSI mount path", func(t *testing.T) {
		for _, sources := range [][]OCIMountSource{
			{{Mode: types.OciModelModeCsi, MountPath: "/mnt/models/base"}, {Mode: types.OciModelModeModelcar, MountPath: "/mnt/models/base/adapter"}},
			{{Mode: types.OciModelModeModelcar, MountPath: "/mnt/models/base/adapter"}, {Mode: types.OciModelModeCsi, MountPath: "/mnt/models/base"}},
		} {
			err := ValidateOCIMountPaths(sources)
			g.Expect(err).To(gomega.HaveOccurred())
			g.Expect(err.Error()).To(gomega.ContainSubstring("/mnt/models/base"))
		}
	})

	t.Run("Mixed modes: distinct mounted directories are valid", func(t *testing.T) {
		err := ValidateOCIMountPaths([]OCIMountSource{
			{Mode: types.OciModelModeCsi, MountPath: "/mnt/models/a"},
			{Mode: types.OciModelModeModelcar, MountPath: "/mnt/models/b/adapter"},
		})
		g.Expect(err).ToNot(gomega.HaveOccurred())
	})
}

func ociSources(mode string, paths []string) []OCIMountSource {
	sources := make([]OCIMountSource, len(paths))
	for i, p := range paths {
		sources[i] = OCIMountSource{Mode: mode, MountPath: p}
	}
	return sources
}

func TestMaxOCISourcesPerPod(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	// Ensure the constant is reasonable and matches documented limit
	g.Expect(MaxOCISourcesPerPod).To(gomega.Equal(10),
		"MaxOCISourcesPerPod should be 10 — each URI adds 2 containers + 1 volume")
}

func TestParseOciScheme(t *testing.T) {
	cases := []struct {
		uri       string
		wantMode  string
		wantNorm  string
		wantIsOci bool
	}{
		{
			uri:       "oci+native://registry.io/image:tag",
			wantMode:  "native",
			wantNorm:  "oci://registry.io/image:tag",
			wantIsOci: true,
		},
		{
			uri:       "oci+modelcar://registry.io/image:tag",
			wantMode:  "modelcar",
			wantNorm:  "oci://registry.io/image:tag",
			wantIsOci: true,
		},
		{
			uri:       "oci+fetch://registry.io/image:tag",
			wantMode:  "fetch",
			wantNorm:  "oci://registry.io/image:tag",
			wantIsOci: true,
		},
		{
			uri:       "oci+csi://registry.io/org/model:tag",
			wantMode:  "csi",
			wantNorm:  "oci://registry.io/org/model:tag",
			wantIsOci: true,
		},
		{
			uri:       "oci://registry.io/image:tag",
			wantMode:  "",
			wantNorm:  "oci://registry.io/image:tag",
			wantIsOci: true,
		},
		{
			uri:       "s3://bucket/path/to/model",
			wantMode:  "",
			wantNorm:  "s3://bucket/path/to/model",
			wantIsOci: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.uri, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			gotMode, gotNorm, gotIsOci := ParseOciScheme(tc.uri)
			g.Expect(gotMode).To(gomega.Equal(tc.wantMode), "mode")
			g.Expect(gotNorm).To(gomega.Equal(tc.wantNorm), "normalizedURI")
			g.Expect(gotIsOci).To(gomega.Equal(tc.wantIsOci), "isOci")
		})
	}
}

func TestConfigureOciNativeToContainer(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	cfg := &types.StorageInitializerConfig{}

	t.Run("happy path: ImageVolume and VolumeMount added", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "kserve-container"},
			},
		}
		err := ConfigureOciNativeToContainer(
			constants.OciURIPrefix+"registry.io/mymodel:v1",
			podSpec, "kserve-container",
			constants.DefaultModelLocalMountPath, cfg,
		)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Volumes[0].VolumeSource.Image).ToNot(gomega.BeNil())
		g.Expect(podSpec.Volumes[0].VolumeSource.Image.Reference).To(gomega.Equal("registry.io/mymodel:v1"))
		g.Expect(podSpec.Containers[0].VolumeMounts).To(gomega.HaveLen(1))
		g.Expect(podSpec.Containers[0].VolumeMounts[0].ReadOnly).To(gomega.BeTrue())
		g.Expect(podSpec.Containers[0].VolumeMounts[0].MountPath).To(gomega.Equal(constants.DefaultModelLocalMountPath))
		g.Expect(podSpec.Containers[0].VolumeMounts[0].SubPath).To(gomega.Equal("models"))
	})

	t.Run("idempotent: second call with same path is a no-op", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "kserve-container"},
			},
		}
		uri := constants.OciURIPrefix + "registry.io/mymodel:v1"
		_ = ConfigureOciNativeToContainer(uri, podSpec, "kserve-container", constants.DefaultModelLocalMountPath, cfg)
		err := ConfigureOciNativeToContainer(uri, podSpec, "kserve-container", constants.DefaultModelLocalMountPath, cfg)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1), "volume should not be duplicated")
	})

	t.Run("multi-adapter: two adapters at different paths coexist", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "kserve-container"},
			},
		}
		err1 := ConfigureOciNativeToContainer(
			constants.OciURIPrefix+"registry.io/adapter-a:v1",
			podSpec, "kserve-container", "/mnt/models/adapter-a", cfg,
		)
		err2 := ConfigureOciNativeToContainer(
			constants.OciURIPrefix+"registry.io/adapter-b:v1",
			podSpec, "kserve-container", "/mnt/models/adapter-b", cfg,
		)
		g.Expect(err1).ToNot(gomega.HaveOccurred())
		g.Expect(err2).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(2))
		g.Expect(podSpec.Containers[0].VolumeMounts).To(gomega.HaveLen(2))
		for _, vm := range podSpec.Containers[0].VolumeMounts {
			g.Expect(vm.SubPath).To(gomega.Equal("models"), "each ImageVolume mount should use subPath=models")
		}
	})

	t.Run("mountPath collision: different volume already claims modelPath", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "kserve-container",
					VolumeMounts: []corev1.VolumeMount{
						{Name: "other-volume", MountPath: constants.DefaultModelLocalMountPath},
					},
				},
			},
		}
		err := ConfigureOciNativeToContainer(
			constants.OciURIPrefix+"registry.io/mymodel:v1",
			podSpec, "kserve-container", constants.DefaultModelLocalMountPath, cfg,
		)
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("already used by volume"))
	})

	t.Run("missing container: returns error", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "some-other-container"},
			},
		}
		err := ConfigureOciNativeToContainer(
			constants.OciURIPrefix+"registry.io/mymodel:v1",
			podSpec, "kserve-container", constants.DefaultModelLocalMountPath, cfg,
		)
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("no container found"))
	})

	t.Run("multi-container: same image volume mounted on two target containers", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
				{Name: constants.TransformerContainerName},
			},
		}
		uri := constants.OciURIPrefix + "registry.io/mymodel:v1"
		err1 := ConfigureOciNativeToContainer(uri, podSpec, constants.InferenceServiceContainerName, constants.DefaultModelLocalMountPath, cfg)
		err2 := ConfigureOciNativeToContainer(uri, podSpec, constants.TransformerContainerName, constants.DefaultModelLocalMountPath, cfg)
		g.Expect(err1).ToNot(gomega.HaveOccurred())
		g.Expect(err2).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1), "shared volume should appear exactly once")
		g.Expect(podSpec.Containers[0].VolumeMounts).To(gomega.HaveLen(1), "kserve-container should have the mount")
		g.Expect(podSpec.Containers[1].VolumeMounts).To(gomega.HaveLen(1), "transformer should have the mount")
		g.Expect(podSpec.Containers[0].VolumeMounts[0].MountPath).To(gomega.Equal(constants.DefaultModelLocalMountPath))
		g.Expect(podSpec.Containers[1].VolumeMounts[0].MountPath).To(gomega.Equal(constants.DefaultModelLocalMountPath))
		g.Expect(podSpec.Containers[0].VolumeMounts[0].SubPath).To(gomega.Equal("models"))
		g.Expect(podSpec.Containers[1].VolumeMounts[0].SubPath).To(gomega.Equal("models"))
	})

	_ = g // suppress unused warning from outer scope
}

func TestConfigureOciCsiToContainer(t *testing.T) {
	cfg := &types.StorageInitializerConfig{}
	const reference = "registry.io/org/mymodel:v1"
	uri := constants.OciURIPrefix + reference

	csiVolumeWithDriver := func(name, driver string) corev1.Volume {
		return corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				CSI: &corev1.CSIVolumeSource{
					Driver:           driver,
					ReadOnly:         ptr.To(true),
					VolumeAttributes: map[string]string{"model.csi.modelpack.org/reference": reference},
				},
			},
		}
	}
	csiVolume := func(name string) corev1.Volume {
		return csiVolumeWithDriver(name, "model.csi.modelpack.org")
	}
	readOnlyMount := func(name, path string) corev1.VolumeMount {
		return corev1.VolumeMount{Name: name, MountPath: path, ReadOnly: true}
	}

	tests := []struct {
		name           string
		config         *types.StorageInitializerConfig
		nilConfig      bool
		podSpec        *corev1.PodSpec
		calls          [][2]string // {container, modelPath}
		wantErr        string
		wantVolumes    []corev1.Volume
		wantMounts     map[string][]corev1.VolumeMount
		wantNoSidecars bool
	}{
		{
			name:        "single container gets an inline CSI volume and a read-only mount without subPath",
			podSpec:     &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container"}}},
			calls:       [][2]string{{"kserve-container", constants.DefaultModelLocalMountPath}},
			wantVolumes: []corev1.Volume{csiVolume("mnt-models")},
			wantMounts: map[string][]corev1.VolumeMount{
				"kserve-container": {readOnlyMount("mnt-models", constants.DefaultModelLocalMountPath)},
			},
			wantNoSidecars: true,
		},
		{
			name:        "configured driver name is used and the reference attribute key is unchanged",
			config:      &types.StorageInitializerConfig{OciCsiDriverName: "model.csi.example.org"},
			podSpec:     &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container"}}},
			calls:       [][2]string{{"kserve-container", constants.DefaultModelLocalMountPath}},
			wantVolumes: []corev1.Volume{csiVolumeWithDriver("mnt-models", "model.csi.example.org")},
			wantMounts: map[string][]corev1.VolumeMount{
				"kserve-container": {readOnlyMount("mnt-models", constants.DefaultModelLocalMountPath)},
			},
			wantNoSidecars: true,
		},
		{
			name:        "nil config uses the default driver name",
			nilConfig:   true,
			podSpec:     &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container"}}},
			calls:       [][2]string{{"kserve-container", constants.DefaultModelLocalMountPath}},
			wantVolumes: []corev1.Volume{csiVolume("mnt-models")},
			wantMounts: map[string][]corev1.VolumeMount{
				"kserve-container": {readOnlyMount("mnt-models", constants.DefaultModelLocalMountPath)},
			},
			wantNoSidecars: true,
		},
		{
			name: "two containers share one pod volume",
			podSpec: &corev1.PodSpec{Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
				{Name: constants.TransformerContainerName},
			}},
			calls: [][2]string{
				{constants.InferenceServiceContainerName, constants.DefaultModelLocalMountPath},
				{constants.TransformerContainerName, constants.DefaultModelLocalMountPath},
			},
			wantVolumes: []corev1.Volume{csiVolume("mnt-models")},
			wantMounts: map[string][]corev1.VolumeMount{
				constants.InferenceServiceContainerName: {readOnlyMount("mnt-models", constants.DefaultModelLocalMountPath)},
				constants.TransformerContainerName:      {readOnlyMount("mnt-models", constants.DefaultModelLocalMountPath)},
			},
			wantNoSidecars: true,
		},
		{
			name:    "re-running is idempotent",
			podSpec: &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container"}}},
			calls: [][2]string{
				{"kserve-container", constants.DefaultModelLocalMountPath},
				{"kserve-container", constants.DefaultModelLocalMountPath},
			},
			wantVolumes: []corev1.Volume{csiVolume("mnt-models")},
			wantMounts: map[string][]corev1.VolumeMount{
				"kserve-container": {readOnlyMount("mnt-models", constants.DefaultModelLocalMountPath)},
			},
			wantNoSidecars: true,
		},
		{
			name: "a different mount on the same path is rejected",
			podSpec: &corev1.PodSpec{Containers: []corev1.Container{{
				Name:         "kserve-container",
				VolumeMounts: []corev1.VolumeMount{{Name: "other-volume", MountPath: constants.DefaultModelLocalMountPath}},
			}}},
			calls:   [][2]string{{"kserve-container", constants.DefaultModelLocalMountPath}},
			wantErr: "already used by volume",
		},
		{
			name:    "unknown container is rejected",
			podSpec: &corev1.PodSpec{Containers: []corev1.Container{{Name: "other"}}},
			calls:   [][2]string{{"kserve-container", constants.DefaultModelLocalMountPath}},
			wantErr: "no container found",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			config := cfg
			if tc.config != nil {
				config = tc.config
			} else if tc.nilConfig {
				config = nil
			}
			var err error
			for _, call := range tc.calls {
				if err = ConfigureOciCsiToContainer(uri, tc.podSpec, call[0], call[1], config); err != nil {
					break
				}
			}
			if tc.wantErr != "" {
				g.Expect(err).To(gomega.HaveOccurred())
				g.Expect(err.Error()).To(gomega.ContainSubstring(tc.wantErr))
				return
			}
			g.Expect(err).ToNot(gomega.HaveOccurred())
			g.Expect(tc.podSpec.Volumes).To(gomega.Equal(tc.wantVolumes))
			for _, c := range tc.podSpec.Containers {
				g.Expect(c.VolumeMounts).To(gomega.Equal(tc.wantMounts[c.Name]), c.Name)
			}
			if tc.wantNoSidecars {
				g.Expect(tc.podSpec.InitContainers).To(gomega.BeEmpty())
				g.Expect(tc.podSpec.Containers).To(gomega.HaveLen(len(tc.wantMounts)))
				g.Expect(tc.podSpec.ShareProcessNamespace).To(gomega.BeNil())
			}
		})
	}

	t.Run("models at different paths get separate volumes", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		podSpec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container"}}}
		g.Expect(ConfigureOciCsiToContainer(constants.OciURIPrefix+"registry.io/a:v1", podSpec, "kserve-container", "/mnt/models/a", cfg)).To(gomega.Succeed())
		g.Expect(ConfigureOciCsiToContainer(constants.OciURIPrefix+"registry.io/b:v1", podSpec, "kserve-container", "/mnt/models/b", cfg)).To(gomega.Succeed())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(2))
		g.Expect(podSpec.Containers[0].VolumeMounts).To(gomega.HaveLen(2))
	})

	t.Run("paths that map to one volume name still get separate volumes", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		podSpec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container"}}}
		g.Expect(ConfigureOciCsiToContainer(constants.OciURIPrefix+"registry.io/a:v1", podSpec, "kserve-container", "/mnt/models/a-b", cfg)).To(gomega.Succeed())
		g.Expect(ConfigureOciCsiToContainer(constants.OciURIPrefix+"registry.io/b:v1", podSpec, "kserve-container", "/mnt/models/a/b", cfg)).To(gomega.Succeed())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(2))
		g.Expect(podSpec.Volumes[0].Name).ToNot(gomega.Equal(podSpec.Volumes[1].Name))
		mounts := podSpec.Containers[0].VolumeMounts
		g.Expect(mounts).To(gomega.HaveLen(2))
		g.Expect(mounts[0].MountPath).To(gomega.Equal("/mnt/models/a-b"))
		g.Expect(mounts[1].MountPath).To(gomega.Equal("/mnt/models/a/b"))
	})
}

func TestValidateLocalModelSourceUri(t *testing.T) {
	tests := []struct {
		uri     string
		wantErr bool
	}{
		{uri: "oci+csi://registry.io/org/model:tag", wantErr: true},
		{uri: "oci://registry.io/org/model:tag"},
		{uri: "oci+native://registry.io/org/model:tag"},
		{uri: "s3://bucket/model"},
	}
	for _, tc := range tests {
		t.Run(tc.uri, func(t *testing.T) {
			err := ValidateLocalModelSourceUri(tc.uri)
			if tc.wantErr {
				require.ErrorContains(t, err, "oci+csi://")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestAddModelMount pins the mount identity AddModelMount dedupes on. By default an
// existing mount carrying the volume name suppresses the new one, which is how a workload
// overrides an injected volume by declaring its own. MountsPerPath widens the identity to
// the path, so one volume can carry a mount per path - how N LoRA adapters share one claim
// without fanning out into N pod Volumes.
func TestAddModelMount(t *testing.T) {
	t.Run("default: a mount with the volume name suppresses an injected one", func(t *testing.T) {
		g := gomega.NewWithT(t)
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "main",
				VolumeMounts: []corev1.VolumeMount{
					{Name: "shared", MountPath: "/workload/owns/this"},
				},
			}},
			Volumes: []corev1.Volume{{
				Name: "shared",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "workload-claim"},
				},
			}},
		}

		g.Expect(AddModelMount(StorageMountParams{
			MountPath:  "/mnt/models",
			VolumeName: "shared",
			PVCName:    "injected-claim",
			ReadOnly:   true,
		}, "main", podSpec)).To(gomega.Succeed())

		g.Expect(podSpec.Containers[0].VolumeMounts).To(gomega.ConsistOf(
			corev1.VolumeMount{Name: "shared", MountPath: "/workload/owns/this"},
		), "the workload's own mount must stand")
		g.Expect(podSpec.Volumes[0].PersistentVolumeClaim.ClaimName).To(gomega.Equal("workload-claim"))
	})

	t.Run("MountsPerPath: same volume, different paths, one mount each", func(t *testing.T) {
		g := gomega.NewWithT(t)
		podSpec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}

		for _, sub := range []string{"adapters/a", "adapters/b"} {
			g.Expect(AddModelMount(StorageMountParams{
				MountPath:     "/mnt/lora/" + sub,
				VolumeName:    "shared",
				SubPath:       sub,
				PVCName:       "claim",
				ReadOnly:      true,
				MountsPerPath: true,
			}, "main", podSpec)).To(gomega.Succeed())
		}

		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Volumes[0].PersistentVolumeClaim.ClaimName).To(gomega.Equal("claim"))
		g.Expect(podSpec.Containers[0].VolumeMounts).To(gomega.ConsistOf(
			corev1.VolumeMount{Name: "shared", MountPath: "/mnt/lora/adapters/a", SubPath: "adapters/a", ReadOnly: true},
			corev1.VolumeMount{Name: "shared", MountPath: "/mnt/lora/adapters/b", SubPath: "adapters/b", ReadOnly: true},
		))
	})

	t.Run("MountsPerPath: an identical mount is still deduped", func(t *testing.T) {
		g := gomega.NewWithT(t)
		podSpec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}
		params := StorageMountParams{
			MountPath:     "/mnt/models",
			VolumeName:    "shared",
			SubPath:       "base",
			PVCName:       "claim",
			ReadOnly:      true,
			MountsPerPath: true,
		}

		g.Expect(AddModelMount(params, "main", podSpec)).To(gomega.Succeed())
		g.Expect(AddModelMount(params, "main", podSpec)).To(gomega.Succeed())

		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Containers[0].VolumeMounts).To(gomega.HaveLen(1))
	})

	t.Run("init container target gets a writable mount", func(t *testing.T) {
		g := gomega.NewWithT(t)
		podSpec := &corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "storage-initializer"}},
			Containers:     []corev1.Container{{Name: "main"}},
		}

		g.Expect(AddModelMount(StorageMountParams{
			MountPath:  "/mnt/models",
			VolumeName: "shared",
			ReadOnly:   true,
		}, "storage-initializer", podSpec)).To(gomega.Succeed())

		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Containers[0].VolumeMounts).To(gomega.BeEmpty())
		g.Expect(podSpec.InitContainers[0].VolumeMounts).To(gomega.ConsistOf(
			corev1.VolumeMount{Name: "shared", MountPath: "/mnt/models", ReadOnly: false},
		))
	})

	t.Run("unknown container adds nothing", func(t *testing.T) {
		g := gomega.NewWithT(t)
		podSpec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}

		g.Expect(AddModelMount(StorageMountParams{
			MountPath:  "/mnt/models",
			VolumeName: "shared",
		}, "absent", podSpec)).To(gomega.Succeed())

		g.Expect(podSpec.Volumes).To(gomega.BeEmpty())
		g.Expect(podSpec.Containers[0].VolumeMounts).To(gomega.BeEmpty())
	})
}

func TestAddModelMount_VolumeSource(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	containerName := "kserve-container"
	mountPath := constants.DefaultModelLocalMountPath
	volumeName := constants.StorageInitializerVolumeName

	newPodSpec := func() *corev1.PodSpec {
		return &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: containerName},
			},
		}
	}

	t.Run("nil DefaultVolumeSource uses emptyDir", func(t *testing.T) {
		podSpec := newPodSpec()
		err := AddModelMount(StorageMountParams{
			MountPath:           mountPath,
			VolumeName:          volumeName,
			DefaultVolumeSource: nil,
		}, containerName, podSpec)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Volumes[0].EmptyDir).ToNot(gomega.BeNil(), "should default to emptyDir")
		g.Expect(podSpec.Volumes[0].PersistentVolumeClaim).To(gomega.BeNil())
		g.Expect(podSpec.Volumes[0].Ephemeral).To(gomega.BeNil())
	})

	t.Run("PVCName takes precedence over DefaultVolumeSource", func(t *testing.T) {
		podSpec := newPodSpec()
		ephemeral := &corev1.VolumeSource{
			Ephemeral: &corev1.EphemeralVolumeSource{
				VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					},
				},
			},
		}
		err := AddModelMount(StorageMountParams{
			MountPath:           mountPath,
			VolumeName:          volumeName,
			PVCName:             "my-pvc",
			DefaultVolumeSource: ephemeral,
		}, containerName, podSpec)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Volumes[0].PersistentVolumeClaim).ToNot(gomega.BeNil())
		g.Expect(podSpec.Volumes[0].PersistentVolumeClaim.ClaimName).To(gomega.Equal("my-pvc"))
		g.Expect(podSpec.Volumes[0].Ephemeral).To(gomega.BeNil())
	})

	t.Run("dedicated PVC via PVCName", func(t *testing.T) {
		podSpec := newPodSpec()
		err := AddModelMount(StorageMountParams{
			MountPath:  mountPath,
			VolumeName: volumeName,
			PVCName:    "model-cache-pvc",
		}, containerName, podSpec)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Volumes[0].PersistentVolumeClaim).ToNot(gomega.BeNil())
		g.Expect(podSpec.Volumes[0].PersistentVolumeClaim.ClaimName).To(gomega.Equal("model-cache-pvc"))
	})

	t.Run("ephemeral VolumeClaimTemplate via DefaultVolumeSource", func(t *testing.T) {
		podSpec := newPodSpec()
		storageClassName := "fast-nvme"
		ephemeral := &corev1.VolumeSource{
			Ephemeral: &corev1.EphemeralVolumeSource{
				VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
						StorageClassName: &storageClassName,
					},
				},
			},
		}
		err := AddModelMount(StorageMountParams{
			MountPath:           mountPath,
			VolumeName:          volumeName,
			DefaultVolumeSource: ephemeral,
		}, containerName, podSpec)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Volumes[0].Ephemeral).ToNot(gomega.BeNil())
		g.Expect(podSpec.Volumes[0].Ephemeral.VolumeClaimTemplate.Spec.StorageClassName).To(
			gomega.HaveValue(gomega.Equal("fast-nvme")),
		)
		g.Expect(podSpec.Volumes[0].EmptyDir).To(gomega.BeNil())
	})

	t.Run("existing volume with same name is not replaced (per-service override)", func(t *testing.T) {
		storageClassName := "user-sc"
		podSpec := &corev1.PodSpec{
			Containers: []corev1.Container{{Name: containerName}},
			Volumes: []corev1.Volume{
				{
					Name: volumeName,
					VolumeSource: corev1.VolumeSource{
						Ephemeral: &corev1.EphemeralVolumeSource{
							VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
								Spec: corev1.PersistentVolumeClaimSpec{
									StorageClassName: &storageClassName,
								},
							},
						},
					},
				},
			},
		}
		err := AddModelMount(StorageMountParams{
			MountPath:           mountPath,
			VolumeName:          volumeName,
			DefaultVolumeSource: nil,
		}, containerName, podSpec)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes).To(gomega.HaveLen(1))
		g.Expect(podSpec.Volumes[0].Ephemeral).ToNot(gomega.BeNil(), "user-supplied ephemeral volume must not be overwritten")
		g.Expect(podSpec.Volumes[0].Ephemeral.VolumeClaimTemplate.Spec.StorageClassName).To(
			gomega.HaveValue(gomega.Equal("user-sc")),
		)
	})

	t.Run("hostPath via DefaultVolumeSource", func(t *testing.T) {
		podSpec := newPodSpec()
		dirOrCreate := corev1.HostPathDirectoryOrCreate
		hostPath := &corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{
				Path: "/mnt/fast-nvme/models",
				Type: &dirOrCreate,
			},
		}
		err := AddModelMount(StorageMountParams{
			MountPath:           mountPath,
			VolumeName:          volumeName,
			DefaultVolumeSource: hostPath,
		}, containerName, podSpec)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(podSpec.Volumes[0].HostPath).ToNot(gomega.BeNil())
		g.Expect(podSpec.Volumes[0].HostPath.Path).To(gomega.Equal("/mnt/fast-nvme/models"))
	})
}
