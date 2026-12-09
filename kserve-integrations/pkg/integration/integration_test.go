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

package integration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
)

type fakeIntegration struct {
	name string
}

func (f fakeIntegration) Name() string { return f.name }

func (f fakeIntegration) AddToScheme(*runtime.Scheme) error { return nil }

func (f fakeIntegration) SetupWithManager(context.Context, ctrl.Manager) error { return nil }

func TestRegister(t *testing.T) {
	tests := []struct {
		name    string
		names   []string
		wantErr string
		want    []string
	}{
		{name: "empty registry", names: nil, want: []string{}},
		{name: "names are sorted", names: []string{"b", "a"}, want: []string{"a", "b"}},
		{name: "empty name", names: []string{""}, wantErr: "integration name is empty"},
		{name: "duplicate name", names: []string{"a", "a"}, wantErr: `integration "a" is already registered`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRegistry()
			var err error
			for _, n := range tt.names {
				if err = r.Register(fakeIntegration{name: n}); err != nil {
					break
				}
			}
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, r.Names())
		})
	}
}

func TestSelect(t *testing.T) {
	r := NewRegistry()
	for _, n := range []string{"a", "b", "c"} {
		require.NoError(t, r.Register(fakeIntegration{name: n}))
	}

	tests := []struct {
		name    string
		names   []string
		want    []string
		wantErr string
	}{
		{name: "none", names: nil, want: []string{}},
		{name: "keeps the given order", names: []string{"c", "a"}, want: []string{"c", "a"}},
		{name: "drops duplicates", names: []string{"b", "b", "a"}, want: []string{"b", "a"}},
		{name: "unknown name", names: []string{"a", "x"}, wantErr: `unknown integration "x"; registered integrations: [a b c]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := r.Select(tt.names)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			gotNames := make([]string, 0, len(got))
			for _, i := range got {
				gotNames = append(gotNames, i.Name())
			}
			assert.Equal(t, tt.want, gotNames)
		})
	}
}
