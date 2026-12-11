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

package validation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func TestValidateConfidentialSpecOciWarnings(t *testing.T) {
	tests := []struct {
		name        string
		enabled     bool
		uri         string
		wantWarning string
	}{
		{name: "oci", enabled: true, uri: "oci://registry.io/m:v1", wantWarning: "OCI image decryption is handled by the container runtime"},
		{name: "oci+csi", enabled: true, uri: "oci+csi://registry.io/m:v1", wantWarning: "pulled by the CSI driver"},
		{name: "s3", enabled: true, uri: "s3://bucket/m"},
		{name: "oci+csi with confidential disabled", enabled: false, uri: "oci+csi://registry.io/m:v1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			warnings, errs := ValidateConfidentialSpec(tc.enabled, nil, tc.uri, field.NewPath("spec"))
			assert.Empty(t, errs)
			if tc.wantWarning == "" {
				assert.Empty(t, warnings)
				return
			}
			assert.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], tc.wantWarning)
		})
	}
}
