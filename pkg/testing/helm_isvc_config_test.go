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

package testing

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

func TestInferenceServiceDisallowedListsHelmRender(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not available")
	}

	root := ProjectRoot()

	for _, chart := range []string{"charts/kserve-resources", "charts/kserve-llmisvc-resources"} {
		t.Run(chart+" default keeps the built-in lists", func(t *testing.T) {
			cfg := renderInferenceServicesConfig(t, renderChart(t, helm, root, chart))
			require.Equal(t, constants.ServiceAnnotationDisallowedList, cfg.ServiceAnnotationDisallowedList)
			require.Equal(t, constants.RevisionTemplateLabelDisallowedList, cfg.ServiceLabelDisallowedList)
		})

		t.Run(chart+" appends configured keys", func(t *testing.T) {
			manifest := renderChart(t, helm, root, chart,
				"kserve.inferenceservice.serviceAnnotationDisallowedList[0]=example.org/predictor-gpu-memory-target",
				"kserve.inferenceservice.serviceAnnotationDisallowedList[1]=example.org/other",
				"kserve.inferenceservice.serviceLabelDisallowedList[0]=example.org/label",
			)
			cfg := renderInferenceServicesConfig(t, manifest)
			require.Subset(t, cfg.ServiceAnnotationDisallowedList, constants.ServiceAnnotationDisallowedList)
			require.Subset(t, cfg.ServiceAnnotationDisallowedList,
				[]string{"example.org/predictor-gpu-memory-target", "example.org/other"})
			require.Subset(t, cfg.ServiceLabelDisallowedList, constants.RevisionTemplateLabelDisallowedList)
			require.Contains(t, cfg.ServiceLabelDisallowedList, "example.org/label")
			require.Equal(t, "1", cfg.Resource.CPULimit)
		})
	}
}

func renderInferenceServicesConfig(t *testing.T, manifest []byte) *v1beta1.InferenceServicesConfig {
	t.Helper()

	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(manifest), 4096)
	for {
		obj := map[string]any{}
		err := decoder.Decode(&obj)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if obj["kind"] != "ConfigMap" {
			continue
		}

		cm := &corev1.ConfigMap{}
		require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(obj, cm))
		if cm.Name != constants.InferenceServiceConfigMapName {
			continue
		}
		cfg, err := v1beta1.NewInferenceServicesConfig(cm)
		require.NoError(t, err)
		return cfg
	}

	t.Fatalf("rendered manifests have no %s ConfigMap", constants.InferenceServiceConfigMapName)
	return nil
}
