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
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/credentials"
	kserveTypes "github.com/kserve/kserve/pkg/types"
)

func TestAttachModelArtifactsOciCsi(t *testing.T) {
	for _, tc := range []struct {
		name    string
		uri     string
		mode    string
		wantCsi bool
	}{
		{name: "oci+csi:// without a configured mode", uri: "oci+csi://registry.io/org/model:v1", mode: kserveTypes.OciModelModeModelcar, wantCsi: true},
		{name: "bare oci:// with ociModelMode csi", uri: "oci://registry.io/org/model:v1", mode: kserveTypes.OciModelModeCsi, wantCsi: true},
		{name: "bare oci:// with ociModelMode modelcar stays a modelcar", uri: "oci://registry.io/org/model:v1", mode: kserveTypes.OciModelModeModelcar},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, err := apis.ParseURL(tc.uri)
			require.NoError(t, err)
			svc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "test"},
				Spec:       v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{URI: *u}},
			}
			cfg := &Config{
				StorageConfig: &kserveTypes.StorageInitializerConfig{
					OciModelMode:   tc.mode,
					CpuModelcar:    "10m",
					MemoryModelcar: "15Mi",
				},
				CredentialConfig: &credentials.CredentialConfig{},
			}
			pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: mainContainerName}}}
			r := &LLMISVCReconciler{}

			require.NoError(t, r.attachModelArtifacts(t.Context(), nil, svc, corev1.PodSpec{}, pod, cfg, mainContainerName, constants.DefaultModelLocalMountPath, false))

			if !tc.wantCsi {
				require.NotEmpty(t, pod.InitContainers, "modelcar adds its init container")
				return
			}
			require.Equal(t, []corev1.Volume{{
				Name: "mnt-models",
				VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{
					Driver:           constants.OciCsiDriverName,
					ReadOnly:         ptr.To(true),
					VolumeAttributes: map[string]string{constants.OciCsiReferenceAttribute: "registry.io/org/model:v1"},
				}},
			}}, pod.Volumes)
			require.Equal(t,
				[]corev1.VolumeMount{{Name: "mnt-models", MountPath: constants.DefaultModelLocalMountPath, ReadOnly: true}},
				pod.Containers[0].VolumeMounts)
			require.Len(t, pod.Containers, 1)
			require.Empty(t, pod.InitContainers)
			require.Nil(t, pod.ShareProcessNamespace)
		})
	}
}
