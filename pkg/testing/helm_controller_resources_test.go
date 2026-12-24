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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

// controllerManager describes one manager container whose resource settings
// are exposed through chart values. defaults are the resources rendered
// with no overrides; see HELM_CHART_TESTS.md in this directory.
type controllerManager struct {
	name       string
	chart      string
	kind       string
	workload   string
	valuesPath []string
	defaults   map[string]interface{}
}

func resourceDefaults(limitCPU, requestCPU, requestMemory string) map[string]interface{} {
	return map[string]interface{}{
		"limits":   map[string]interface{}{"cpu": limitCPU, "memory": "300Mi"},
		"requests": map[string]interface{}{"cpu": requestCPU, "memory": requestMemory},
	}
}

var controllerManagers = []controllerManager{
	{
		name: "kserve controller", chart: "kserve-resources", kind: "Deployment",
		workload:   "kserve-controller-manager",
		valuesPath: []string{"kserve", "controller"},
		defaults:   resourceDefaults("100m", "100m", "300Mi"),
	},
	{
		name: "llmisvc controller", chart: "kserve-llmisvc-resources", kind: "Deployment",
		workload:   "llmisvc-controller-manager",
		valuesPath: []string{"kserve", "llmisvc", "controller"},
		defaults:   resourceDefaults("500m", "100m", "300Mi"),
	},
	{
		name: "localmodel controller", chart: "kserve-localmodel-resources", kind: "Deployment",
		workload:   "kserve-localmodel-controller-manager",
		valuesPath: []string{"kserve", "localmodel", "controller"},
		defaults:   resourceDefaults("100m", "100m", "200Mi"),
	},
	{
		name: "localmodelnode agent", chart: "kserve-localmodel-resources", kind: "DaemonSet",
		workload:   "kserve-localmodelnode-agent",
		valuesPath: []string{"kserve", "localmodelnode", "controller"},
		defaults:   resourceDefaults("100m", "100m", "200Mi"),
	},
	{
		name: "kernelcachenode agent", chart: "kserve-localmodel-resources", kind: "DaemonSet",
		workload:   "kserve-kernelcachenode-agent",
		valuesPath: []string{"kserve", "kernelcachenode", "controller"},
		defaults:   resourceDefaults("100m", "10m", "128Mi"),
	},
}

func TestHelmControllerResourcesDefaults(t *testing.T) {
	helm, root := requireHelm(t)
	for _, tc := range controllerManagers {
		t.Run(tc.name, func(t *testing.T) {
			manifest := renderChart(t, helm, root, "charts/"+tc.chart)
			require.Equal(t, tc.defaults, managerResources(t, manifest, tc))
		})
	}
}

func TestHelmControllerResourcesCPULimitNull(t *testing.T) {
	helm, root := requireHelm(t)
	for _, tc := range controllerManagers {
		t.Run(tc.name, func(t *testing.T) {
			manifest := renderChartWithValues(t, helm, root, "charts/"+tc.chart, nullCPULimitValues(tc.valuesPath))
			got := managerResources(t, manifest, tc)
			limits, found, err := unstructured.NestedMap(got, "limits")
			require.NoError(t, err)
			require.True(t, found, "limits must remain when only the CPU limit is removed")
			_, hasCPU := limits["cpu"]
			require.False(t, hasCPU, "resources.limits.cpu: null must omit the CPU limit, got %v", got)
			want := cloneResources(tc.defaults)
			delete(want["limits"].(map[string]interface{}), "cpu")
			require.Equal(t, want, got, "only the CPU limit may be removed")
		})
	}
}

func TestHelmControllerResourcesNull(t *testing.T) {
	helm, root := requireHelm(t)
	for _, tc := range controllerManagers {
		t.Run(tc.name, func(t *testing.T) {
			manifest := renderChartWithValues(t, helm, root, "charts/"+tc.chart, nullResourcesValues(tc.valuesPath))
			got := managerResources(t, manifest, tc)
			for _, section := range []string{"limits", "requests"} {
				values, found, err := unstructured.NestedMap(got, section)
				require.NoError(t, err)
				if found {
					require.Empty(t, values, "resources: null must remove all %s, got %v", section, got)
				}
			}
		})
	}
}

func cloneResources(in map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(in))
	for k, v := range in {
		if nested, ok := v.(map[string]interface{}); ok {
			copied := make(map[string]interface{}, len(nested))
			for nk, nv := range nested {
				copied[nk] = nv
			}
			out[k] = copied
			continue
		}
		out[k] = v
	}
	return out
}

// nullCPULimitValues renders a values file that sets
// <valuesPath>.resources.limits.cpu to null, the way a user removes a
// single resource field. A values file is used rather than --set so the
// null is a YAML null that Helm coalescing deletes from the defaults.
func nullCPULimitValues(valuesPath []string) string {
	var b strings.Builder
	path := append(append([]string{}, valuesPath...), "resources", "limits")
	for i, key := range path {
		b.WriteString(strings.Repeat("  ", i))
		b.WriteString(key + ":\n")
	}
	b.WriteString(strings.Repeat("  ", len(path)))
	b.WriteString("cpu: null\n")
	return b.String()
}

// nullResourcesValues renders a values file that sets
// <valuesPath>.resources to null, the way a user removes the whole
// resources map. Helm coalescing deletes the map from the defaults, so
// the overlay patches must not copy a nil map.
func nullResourcesValues(valuesPath []string) string {
	var b strings.Builder
	for i, key := range valuesPath {
		b.WriteString(strings.Repeat("  ", i))
		b.WriteString(key + ":\n")
	}
	b.WriteString(strings.Repeat("  ", len(valuesPath)))
	b.WriteString("resources: null\n")
	return b.String()
}

func requireHelm(t *testing.T) (string, string) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not available")
	}
	return helm, ProjectRoot()
}

func renderChartWithValues(t *testing.T, helm, root, chart, values string) []byte {
	t.Helper()
	valuesFile := filepath.Join(t.TempDir(), "values.yaml")
	require.NoError(t, os.WriteFile(valuesFile, []byte(values), 0o600))
	cmd := exec.Command(helm, "template", "test", filepath.Join(root, chart), "-f", valuesFile) // #nosec G204 -- helm from PATH, fixed chart paths and test-generated values file
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), "helm template %s with values:\n%s\nstderr: %s", chart, values, stderr.String())
	return stdout.Bytes()
}

func managerResources(t *testing.T, manifest []byte, tc controllerManager) map[string]interface{} {
	t.Helper()
	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(manifest), 4096)
	for {
		obj := &unstructured.Unstructured{}
		err := decoder.Decode(obj)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if obj.GetKind() != tc.kind || obj.GetName() != tc.workload {
			continue
		}
		containers, found, err := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", "containers")
		require.NoError(t, err)
		require.True(t, found, "%s/%s has no containers", tc.kind, tc.workload)
		for _, raw := range containers {
			container, ok := raw.(map[string]interface{})
			require.True(t, ok)
			if container["name"] != "manager" {
				continue
			}
			resources, found, err := unstructured.NestedMap(container, "resources")
			require.NoError(t, err)
			require.True(t, found, "manager container in %s/%s has no resources", tc.kind, tc.workload)
			return resources
		}
		t.Fatalf("manager container not found in %s/%s", tc.kind, tc.workload)
	}
	t.Fatalf("%s/%s not found in rendered chart %s", tc.kind, tc.workload, tc.chart)
	return nil
}
