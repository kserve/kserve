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

package llmisvc_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	kservetesting "github.com/kserve/kserve/pkg/testing"
)

// TestVLLMPresetsGateSimpleCPUOnKVOffloadBackend pins the minimum vLLM version
// used for SimpleCPUOffloadConnector. The connector itself landed in v0.19.0,
// but KServe renders kv_offload_backend, which vLLM added in v0.28.0.
func TestVLLMPresetsGateSimpleCPUOnKVOffloadBackend(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	files, err := filepath.Glob(filepath.Join(presetsDir, "*.yaml"))
	if err != nil {
		t.Fatalf("listing vLLM presets: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no vLLM presets found")
	}

	var checked int
	const expectedGateCount = 13
	for _, file := range files {
		data, err := os.ReadFile(filepath.Clean(file))
		if err != nil {
			t.Fatalf("reading %s: %v", file, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(line, "*SimpleCPUOffloadConnector*) KV_TRANSFER_MIN_VERSION=") {
				continue
			}
			checked++
			if !strings.Contains(line, "KV_TRANSFER_MIN_VERSION=0.28.0") {
				t.Errorf("%s: SimpleCPUOffloadConnector gate must be vLLM 0.28.0, got %q", filepath.Base(file), strings.TrimSpace(line))
			}
		}
		if strings.Contains(string(data), "SimpleCPUOffloadConnector requires 0.34.0") {
			t.Errorf("%s: stale SimpleCPUOffloadConnector v0.34.0 comment", filepath.Base(file))
		}
	}
	if checked == 0 {
		t.Fatal("no SimpleCPUOffloadConnector version gates found")
	}
	if checked != expectedGateCount {
		t.Errorf("SimpleCPUOffloadConnector version gate count = %d, want %d", checked, expectedGateCount)
	}
}
