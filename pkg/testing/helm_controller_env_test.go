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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

func TestControllerEnvironmentHelmRender(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not available")
	}

	root := ProjectRoot()

	t.Run("default keeps built-in environment", func(t *testing.T) {
		manager := renderChart(t, helm, root, "charts/kserve-resources")
		env := managerEnv(t, manager)
		require.Len(t, env, 2)
		require.Equal(t, "POD_NAMESPACE", env[0]["name"])
		require.Equal(t, map[string]any{
			"fieldRef": map[string]any{
				"fieldPath": "metadata.namespace",
			},
		}, env[0]["valueFrom"])
		require.Equal(t, "SECRET_NAME", env[1]["name"])
		require.Equal(t, "kserve-webhook-server-cert", env[1]["value"])
	})

	t.Run("additional environment merges with built-ins", func(t *testing.T) {
		manager := renderChart(
			t,
			helm,
			root,
			"charts/kserve-resources",
			"kserve.controller.env[0].name=KNATIVE_CONFIG_AUTOSCALER_NAMESPACE",
			"kserve.controller.env[0].value=devops",
		)
		env := managerEnv(t, manager)
		require.Len(t, env, 3)
		require.Equal(t, []any{
			"POD_NAMESPACE",
			"SECRET_NAME",
			"KNATIVE_CONFIG_AUTOSCALER_NAMESPACE",
		}, []any{env[0]["name"], env[1]["name"], env[2]["name"]})
		require.Equal(t, "devops", env[2]["value"])
	})
}

func managerEnv(t *testing.T, manifest []byte) []map[string]any {
	t.Helper()

	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(manifest), 4096)
	for {
		obj := map[string]any{}
		err := decoder.Decode(&obj)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if len(obj) == 0 {
			continue
		}

		u := unstructured.Unstructured{Object: obj}
		if u.GetKind() != "Deployment" || u.GetName() != "kserve-controller-manager" {
			continue
		}

		containers, found, err := unstructured.NestedSlice(
			u.Object,
			"spec",
			"template",
			"spec",
			"containers",
		)
		require.NoError(t, err)
		require.True(t, found, "controller Deployment has no containers")
		for _, container := range containers {
			cm, ok := container.(map[string]any)
			require.True(t, ok)
			if cm["name"] != "manager" {
				continue
			}
			env, found, err := unstructured.NestedSlice(cm, "env")
			require.NoError(t, err)
			require.True(t, found, "manager container has no environment")
			result := make([]map[string]any, 0, len(env))
			for _, item := range env {
				entry, ok := item.(map[string]any)
				require.True(t, ok)
				result = append(result, entry)
			}
			return result
		}
		t.Fatal("controller Deployment has no manager container")
	}

	t.Fatal("rendered manifests have no controller Deployment")
	return nil
}
