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

package llmisvc_test

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
	kservetesting "github.com/kserve/kserve/pkg/testing"
)

// TestPDPresetsKeepTransferWithOffloading executes the connector selection of every
// disaggregated vLLM preset, as the pod would with vLLM 0.34.0 and NIXL installed.
// kvCacheOffloading adds a tier: it must not remove the transfer from prefill to decode.
func TestPDPresetsKeepTransferWithOffloading(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "python3"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil { //nolint:gosec // G306: stub must be executable
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig", "config-llm-*.yaml"))
	for _, file := range files {
		name := filepath.Base(file)
		if !strings.Contains(name, "decode") && !strings.Contains(name, "prefill") {
			continue
		}
		nixlRole := "kv_consumer"
		if strings.Contains(name, "prefill") {
			nixlRole = "kv_producer"
		}
		data, err := os.ReadFile(filepath.Clean(file))
		if err != nil {
			t.Fatal(err)
		}
		for _, offload := range []bool{false, true} {
			cfg := loadConfig(t, data, file)
			if offload {
				kv := &v1alpha2.KVCacheOffloadingSpec{CPU: resource.MustParse("10Gi")}
				cfg.Spec.KVCacheOffloading = kv
				if cfg.Spec.Prefill != nil {
					cfg.Spec.Prefill.KVCacheOffloading = kv
				}
			}
			got, err := llmisvc.ReplaceVariables(llmisvc.LLMInferenceServiceSample(), cfg, &llmisvc.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if err := llmisvc.ApplyKVCacheCarriersForTest(got); err != nil {
				t.Fatal(err)
			}
			for role, c := range vllmLaunchContainers(got) {
				label := name + "/" + role + "/offloading=" + map[bool]string{false: "off", true: "on"}[offload]
				t.Run(label, func(t *testing.T) {
					roles, raw := connectorsOf(t, bash, bin, c)
					want := map[string]string{"NixlConnector": nixlRole}
					if offload {
						want = map[string]string{
							"MultiConnector":                     "kv_both",
							"MultiConnector/NixlConnector":       nixlRole,
							"MultiConnector/OffloadingConnector": "kv_both",
						}
					}
					if !maps.Equal(roles, want) {
						t.Errorf("connector roles = %v, want %v. Got %s", roles, want, raw)
					}
					if _, raw := connectorsOf(t, bash, bin, c, `VLLM_ADDITIONAL_ARGS=--kv-transfer-config '{"kv_connector":"Mine"}'`); raw != "" {
						t.Errorf("a user-supplied --kv-transfer-config is overridden with %s", raw)
					}
				})
			}
		}
	}
}

// connectorsOf returns the kv_role of every connector the preset selects. A child is keyed as parent/child.
func connectorsOf(t *testing.T, bash, bin string, c *corev1.Container, env ...string) (map[string]string, string) {
	t.Helper()
	script := c.Command[2]
	from, to := strings.Index(script, `KV_TRANSFER_ARGS=""`), strings.Index(script, vllmLaunch)
	if from < 0 || to < from {
		t.Fatal("connector selection not found in the preset")
	}
	cmd := exec.CommandContext(t.Context(), bash, "-c", script[from:to]+"\n"+`eval "set -- ${KV_TRANSFER_ARGS}"; printf '\nRESULT%s' "$2"`) // #nosec G204 -- repository preset
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "VLLM_VERSION=0.34.0"}
	for _, e := range c.Env {
		if e.ValueFrom == nil {
			cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	raw := string(out)[strings.LastIndex(string(out), "RESULT")+len("RESULT"):]
	type kv struct {
		kvChild
		Extra struct {
			Connectors []kvChild `json:"connectors"`
		} `json:"kv_connector_extra_config"`
	}
	var p kv
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatalf("vllm would reject %q: %v", raw, err)
		}
	}
	found := map[string]string{p.Connector: p.Role}
	for _, k := range p.Extra.Connectors {
		found[p.Connector+"/"+k.Connector] = k.Role
	}
	return found, raw
}

type kvChild struct {
	Connector string `json:"kv_connector"`
	Role      string `json:"kv_role"`
}
