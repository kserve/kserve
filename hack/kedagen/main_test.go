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

package main

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerate(t *testing.T) {
	const header = "/*\nCopyright 2021 The KEDA Authors\n*/\n\npackage v1alpha1\n\n"

	tests := []struct {
		name      string
		source    string
		otherFile string
		want      []string
		wantErr   string
	}{
		{
			name: "copies the root and the types it refers to",
			source: `import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// Root is documented
type Root struct {
	// +optional
	Items []Item
	When  metav1.Time
}

type (
	// Item is part of a group
	Item struct{ Of Kind }
	Kind string
)

type Unused struct{}
`,
			want: []string{
				"Copyright 2021 The KEDA Authors",
				"from github.com/kedacore/keda/v2 v1.2.3. DO NOT EDIT.",
				`metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"`,
				"// Root is documented\ntype Root struct {\n\t// +optional",
				"// Item is part of a group\ntype Item struct",
				"type Kind string",
			},
		},
		{
			name: "keeps markers that a blank line separates from the doc comment",
			source: "type Other struct{}\n\n// a remark\n\n// +kubebuilder:validation:XValidation:rule=\"true\"\n\n" +
				"// Root is documented\ntype Root struct{}\n",
			want: []string{"// +kubebuilder:validation:XValidation:rule=\"true\"\n\n// Root is documented\ntype Root struct{}"},
		},
		{
			name:    "rejects a missing root",
			source:  "type Other struct{}\n",
			wantErr: "has no type Root",
		},
		{
			name:    "rejects a reference it cannot resolve",
			source:  "type Root struct{ Item Missing }\n",
			wantErr: "has no type Missing",
		},
		{
			name:    "rejects an import that is not a plain Kubernetes API package",
			source:  "import \"sigs.k8s.io/controller-runtime/pkg/client\"\n\ntype Root struct{ Client client.Client }\n",
			wantErr: "sigs.k8s.io/controller-runtime/pkg/client",
		},
		{
			name:      "rejects one import name for two packages",
			source:    "import v1 \"k8s.io/api/core/v1\"\n\ntype Root struct {\n\tPod v1.Pod\n\tSide Other\n}\n",
			otherFile: "import v1 \"k8s.io/api/apps/v1\"\n\ntype Other struct{ Deployment v1.Deployment }\n",
			wantErr:   "import name v1 stands for both",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keda := fstest.MapFS{"types.go": {Data: []byte(header + tt.source)}}
			if tt.otherFile != "" {
				keda["other.go"] = &fstest.MapFile{Data: []byte(header + tt.otherFile)}
			}
			got, err := generate(keda, "v1.2.3", []string{"Root"})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			for _, want := range tt.want {
				assert.Contains(t, string(got), want)
			}
			assert.NotContains(t, string(got), "Unused")
		})
	}
}
