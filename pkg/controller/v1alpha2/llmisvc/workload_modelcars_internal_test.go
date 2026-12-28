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

package llmisvc

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	kserveTypes "github.com/kserve/kserve/pkg/types"
	"github.com/kserve/kserve/pkg/utils"
)

func TestAttachModelStorageURIs(t *testing.T) {
	t.Parallel()

	const base = `{"uri":"oci://registry.example.com/base:v1","mountPath":"/mnt/models"}`

	for _, tc := range []struct {
		name          string
		spec          string
		mode          string
		wantError     string
		twoModels     bool
		cacheRequired bool
	}{
		{name: "legacy base", spec: `"model":{"uri":"oci://registry.example.com/base:v1"}`, mode: kserveTypes.OciModelModeModelcar},
		{name: "base and speculator", spec: `"storageUris":[{"uri":"oci://registry.example.com/draft:v1","mountPath":"/mnt/models-spec/draft"},` + base + `]`, mode: kserveTypes.OciModelModeModelcar, twoModels: true},
		{name: "shared parent", spec: `"storageUris":[` + base + `,{"uri":"oci://registry.example.com/draft:v1","mountPath":"/mnt/draft"}]`, mode: kserveTypes.OciModelModeModelcar, wantError: "share parent"},
		{name: "shadows base weights", spec: `"storageUris":[` + base + `,{"uri":"oci://registry.example.com/draft:v1","mountPath":"/mnt/models/draft"}]`, mode: kserveTypes.OciModelModeModelcar, wantError: "overlaps"},
		{name: "shadows draft image weights", spec: `"storageUris":[` + base + `,{"uri":"oci://registry.example.com/draft:v1","mountPath":"/models/draft"}]`, mode: kserveTypes.OciModelModeModelcar, wantError: "shadows the ModelCar image weights"},
		{name: "native cluster mode", spec: `"storageUris":[` + base + `,{"uri":"oci://registry.example.com/draft:v1","mountPath":"/mnt/models-spec/draft"}]`, mode: kserveTypes.OciModelModeNative, wantError: "requires OCI ModelCar mode"},
		{name: "cache required", spec: `"storageUris":[` + base + `,{"uri":"oci://registry.example.com/draft:v1","mountPath":"/mnt/models-spec/draft"}]`, mode: kserveTypes.OciModelModeModelcar, cacheRequired: true, wantError: "does not support CacheRequired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var svc v1alpha2.LLMInferenceService
			require.NoError(t, json.Unmarshal([]byte(`{"spec":{`+tc.spec+`}}`), &svc))
			if tc.cacheRequired {
				svc.Annotations = map[string]string{constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired}
			}
			pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: mainContainerName}}}
			cfg := &Config{StorageConfig: &kserveTypes.StorageInitializerConfig{OciModelMode: tc.mode}}

			err := (&LLMISVCReconciler{}).attachModelArtifacts(t.Context(), nil, &svc, corev1.PodSpec{}, pod, cfg, mainContainerName, constants.DefaultModelLocalMountPath, false)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				return
			}
			require.NoError(t, err)
			baseSidecar, _, baseVolume := utils.ModelcarNames(0)
			require.Equal(t, "registry.example.com/base:v1", utils.GetContainerWithName(pod, baseSidecar).Image)
			require.Contains(t, pod.Containers[0].VolumeMounts, corev1.VolumeMount{Name: baseVolume, MountPath: "/mnt"})
			if !tc.twoModels {
				require.Len(t, pod.Volumes, 1)
				return
			}

			draftSidecar, _, draftVolume := utils.ModelcarNames(1)
			draft := utils.GetInitContainerWithName(pod, draftSidecar)
			require.NotNil(t, draft)
			require.Equal(t, "registry.example.com/draft:v1", draft.Image)
			require.NotNil(t, draft.RestartPolicy)
			require.Equal(t, corev1.ContainerRestartPolicyAlways, *draft.RestartPolicy)
			require.NotNil(t, draft.StartupProbe)
			require.Contains(t, draft.StartupProbe.Exec.Command, "/mnt/models-spec/draft")
			require.Contains(t, pod.Containers[0].VolumeMounts, corev1.VolumeMount{Name: draftVolume, MountPath: "/mnt/models-spec"})
			require.Len(t, pod.Volumes, 2)
			for _, volume := range pod.Volumes {
				require.NotNil(t, volume.EmptyDir)
			}
		})
	}
}

func TestStorageURIBaseIsAvailableToConfigTemplates(t *testing.T) {
	t.Parallel()

	service := &v1alpha2.LLMInferenceService{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			StorageURIs: []v1alpha2.StorageURI{
				{URI: "oci://registry.example.com/draft:v1", MountPath: "/mnt/models-spec/draft"},
				{URI: "oci://registry.example.com/base:v1"},
			},
		},
	}
	preset := &v1alpha2.LLMInferenceServiceConfig{Spec: *service.Spec.DeepCopy()}
	preset.Spec.Template = &corev1.PodSpec{
		Containers: []corev1.Container{{Name: mainContainerName, Args: []string{"{{ .Spec.Model.URI.Host }}{{ .Spec.Model.URI.Path }}"}}},
	}

	rendered, err := ReplaceVariables(service, preset, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"registry.example.com/base:v1"}, rendered.Spec.Template.Containers[0].Args)
	require.True(t, service.Spec.Model.URI.IsEmpty())
	require.True(t, rendered.Spec.Model.URI.IsEmpty())
}
