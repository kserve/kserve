package charts_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelmControllerResourceOverrides(t *testing.T) {
	helmPath, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm binary not found in PATH; skipping Helm render tests")
	}

	charts := []struct {
		name      string
		chartDir  string
		setNull   string
		checkName string
	}{
		{
			name:      "kserve-resources",
			chartDir:  filepath.Join(".", "kserve-resources"),
			setNull:   "kserve.controller.resources.limits.cpu=null",
			checkName: "kserve-controller-manager",
		},
		{
			name:      "kserve-llmisvc-resources",
			chartDir:  filepath.Join(".", "kserve-llmisvc-resources"),
			setNull:   "kserve.llmisvc.controller.resources.limits.cpu=null",
			checkName: "kserve-llmisvc-controller-manager",
		},
		{
			name:      "kserve-localmodel-resources",
			chartDir:  filepath.Join(".", "kserve-localmodel-resources"),
			setNull:   "kserve.localmodel.controller.resources.limits.cpu=null",
			checkName: "kserve-localmodel-controller-manager",
		},
	}

	for _, tc := range charts {
		t.Run(tc.name+"_default", func(t *testing.T) {
			cmd := exec.Command(helmPath, "template", "test-release", tc.chartDir)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("helm template failed: %v\n%s", err, string(out))
			}
			if !strings.Contains(string(out), tc.checkName) {
				t.Errorf("expected rendered manifest to contain %q", tc.checkName)
			}
		})

		t.Run(tc.name+"_null_cpu_limit", func(t *testing.T) {
			cmd := exec.Command(helmPath, "template", "test-release", tc.chartDir, "--set", tc.setNull)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("helm template --set %s failed: %v\n%s", tc.setNull, err, string(out))
			}
			if !strings.Contains(string(out), tc.checkName) {
				t.Errorf("expected rendered manifest to contain %q", tc.checkName)
			}
		})
	}
}
