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

package kserveintegrations

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const (
	rootModule = "github.com/kserve/kserve"
	thisModule = rootModule + "/kserve-integrations"
)

// allowedPrefix is the root-module package tree this module may import.
const allowedPrefix = rootModule + "/pkg/apis/"

// allowedPackages are the root-module packages outside allowedPrefix this module may import.
var allowedPackages = []string{
	rootModule + "/pkg/metrics",
	rootModule + "/pkg/oteljson",
	rootModule + "/pkg/tls",
}

// TestImportGate fails when a package of this module imports a root-module package outside
// allowedPrefix and allowedPackages.
func TestImportGate(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps=false", "-test", "-f", `{{.ImportPath}}{{range .Imports}} {{.}}{{end}}`, "./...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		pkg := fields[0]
		for _, imp := range fields[1:] {
			if !strings.HasPrefix(imp, rootModule+"/") || imp == thisModule || strings.HasPrefix(imp, thisModule+"/") {
				continue
			}
			if !strings.HasPrefix(imp, allowedPrefix) && !slices.Contains(allowedPackages, imp) {
				t.Errorf("%s imports %s; only %s... and %v may be imported from the root module", pkg, imp, allowedPrefix, allowedPackages)
			}
		}
	}
}
