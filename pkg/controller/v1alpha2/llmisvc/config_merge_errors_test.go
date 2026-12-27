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
	"context"
	"errors"
	"slices"
	"testing"

	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
)

func TestConfigNotFoundErrorMessage(t *testing.T) {
	tests := []struct {
		name      string
		available []string
		want      string
	}{
		{
			name:      "configs exist",
			available: []string{"team-a/my-llm-config", "kserve/kserve-config-llm-scheduler"},
			want:      `LLMInferenceServiceConfig "missing" not found in namespaces [team-a kserve]; available configs: [team-a/my-llm-config kserve/kserve-config-llm-scheduler]`,
		},
		{
			name:      "empty available slice renders as []",
			available: []string{},
			want:      `LLMInferenceServiceConfig "missing" not found in namespaces [team-a kserve]; available configs: []`,
		},
		{
			name: "nil available slice also renders as []",
			want: `LLMInferenceServiceConfig "missing" not found in namespaces [team-a kserve]; available configs: []`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			err := &llmisvc.ConfigNotFoundError{Name: "missing", Namespaces: []string{"team-a", "kserve"}, Available: tt.available}
			g.Expect(err.Error()).To(Equal(tt.want))
		})
	}
}

func TestListAvailableConfigs(t *testing.T) {
	tests := []struct {
		name       string
		namespaces []string
		want       []string
	}{
		{
			name:       "keeps the namespace order and sorts names within each",
			namespaces: []string{"team-a", "kserve"},
			want:       []string{"team-a/a", "team-a/b", "kserve/a", "kserve/b"},
		},
		{
			name:       "lists a repeated namespace once",
			namespaces: []string{"kserve", "kserve"},
			want:       []string{"kserve/a", "kserve/b"},
		},
		{
			name:       "skips a namespace that fails to list",
			namespaces: []string{"team-a", "forbidden", "kserve"},
			want:       []string{"team-a/a", "team-a/b", "kserve/a", "kserve/b"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			scheme := runtime.NewScheme()
			g.Expect(v1alpha2.AddToScheme(scheme)).To(Succeed())

			builder := fake.NewClientBuilder().WithScheme(scheme)
			for _, ns := range []string{"team-a", "kserve", "forbidden"} {
				for _, name := range []string{"a", "b"} {
					builder.WithObjects(LLMInferenceServiceConfig(name, InNamespace[*v1alpha2.LLMInferenceServiceConfig](ns)))
				}
			}
			fakeClient := builder.
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if (&client.ListOptions{}).ApplyOptions(opts).Namespace == "forbidden" {
							return errors.New("list failed")
						}
						if err := c.List(ctx, list, opts...); err != nil {
							return err
						}
						// The fake client lists in name order; the informer cache does not.
						slices.Reverse(list.(*v1alpha2.LLMInferenceServiceConfigList).Items)
						return nil
					},
				}).
				Build()

			r := &llmisvc.LLMISVCReconciler{Client: fakeClient}
			g.Expect(r.ListAvailableConfigsForTest(t.Context(), tt.namespaces)).To(Equal(tt.want))
		})
	}
}
