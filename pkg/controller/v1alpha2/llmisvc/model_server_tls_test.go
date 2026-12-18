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

package llmisvc

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	pkgtesting "github.com/kserve/kserve/pkg/testing"
)

func TestModelServerTLSEnabled(t *testing.T) {
	tests := []struct {
		name        string
		clusterTLS  bool
		annotations map[string]string
		want        bool
	}{
		{name: "cluster on, unset", clusterTLS: true, want: true},
		{name: "cluster on, service off", clusterTLS: true, annotations: map[string]string{AnnotationLLMInferenceServiceTLS: "false"}, want: false},
		{name: "cluster on, service off in another case", clusterTLS: true, annotations: map[string]string{AnnotationLLMInferenceServiceTLS: " False "}, want: false},
		{name: "cluster on, service on", clusterTLS: true, annotations: map[string]string{AnnotationLLMInferenceServiceTLS: "true"}, want: true},
		{name: "cluster on, unknown value keeps TLS", clusterTLS: true, annotations: map[string]string{AnnotationLLMInferenceServiceTLS: "off"}, want: true},
		{name: "cluster off, unset", clusterTLS: false, want: false},
		{name: "cluster off, service on does not turn it on", clusterTLS: false, annotations: map[string]string{AnnotationLLMInferenceServiceTLS: "true"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			g.Expect(modelServerTLSEnabled(tt.annotations, &Config{EnableTLS: tt.clusterTLS})).To(Equal(tt.want))
		})
	}
	t.Run("no config", func(t *testing.T) {
		NewGomegaWithT(t).Expect(modelServerTLSEnabled(nil, nil)).To(BeFalse())
	})
}

// With the cluster-wide toggle on and TLS off for the service, every shipped
// preset must render its model-pod parts as on a cluster without TLS and its
// scheduler parts as on a cluster with TLS, apart from the scrape scheme.
func TestRenderConfigSplitsTLSByHop(t *testing.T) {
	presetsDir := filepath.Join(pkgtesting.ProjectRoot(), "config", "llmisvcconfig")
	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("read presets dir: %v", err)
	}

	modelPodPresets, schedulerPresets := 0, 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "config-llm-") {
			continue
		}
		data, err := os.ReadFile(filepath.Clean(filepath.Join(presetsDir, entry.Name())))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		if !strings.Contains(string(data), ".GlobalConfig.EnableTLS") {
			continue
		}

		t.Run(entry.Name(), func(t *testing.T) {
			g := NewGomegaWithT(t)
			load := func() *v1alpha2.LLMInferenceServiceConfig {
				cfg := &v1alpha2.LLMInferenceServiceConfig{}
				g.Expect(yaml.Unmarshal(data, cfg)).To(Succeed())
				return cfg
			}
			// The merged spec carries the service's value next to the preset's own annotations.
			loadWithTLS := func(value string) *v1alpha2.LLMInferenceServiceConfig {
				cfg := load()
				if cfg.Spec.Annotations == nil {
					cfg.Spec.Annotations = map[string]string{}
				}
				cfg.Spec.Annotations[AnnotationLLMInferenceServiceTLS] = value
				return cfg
			}
			svc := LLMInferenceServiceSample()

			plain, err := ReplaceVariables(svc, load(), &Config{EnableTLS: false})
			g.Expect(err).NotTo(HaveOccurred())
			withTLS, err := ReplaceVariables(svc, load(), &Config{EnableTLS: true})
			g.Expect(err).NotTo(HaveOccurred())

			// Unset, the service follows the cluster-wide toggle.
			unset, err := renderConfig(svc, load(), &Config{EnableTLS: true})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(unset.Spec).To(Equal(withTLS.Spec))

			// Asking for TLS where the toggle is off changes nothing.
			wantsTLS, err := renderConfig(svc, loadWithTLS("true"), &Config{EnableTLS: false})
			g.Expect(err).NotTo(HaveOccurred())
			wantsTLS.Spec.Annotations = plain.Spec.Annotations
			g.Expect(wantsTLS.Spec).To(Equal(plain.Spec))

			got, err := renderConfig(svc, loadWithTLS("false"), &Config{EnableTLS: true})
			g.Expect(err).NotTo(HaveOccurred())

			// Model-pod parts: as on a cluster without TLS.
			g.Expect(got.Spec.Template).To(Equal(plain.Spec.Template))
			g.Expect(got.Spec.Worker).To(Equal(plain.Spec.Worker))
			g.Expect(got.Spec.Prefill).To(Equal(plain.Spec.Prefill))
			if !equalJSON(g, plain.Spec.WorkloadSpec, withTLS.Spec.WorkloadSpec) || !equalJSON(g, plain.Spec.Prefill, withTLS.Spec.Prefill) {
				modelPodPresets++
			}

			if withTLS.Spec.Router == nil || withTLS.Spec.Router.Scheduler == nil {
				return
			}
			// Scheduler parts: as on a cluster with TLS, minus the scrape scheme.
			want := withTLS.Spec.Router.Scheduler.DeepCopy()
			if want.Template != nil {
				for i := range want.Template.Containers {
					c := &want.Template.Containers[i]
					c.Command = slices.DeleteFunc(c.Command, func(arg string) bool {
						return strings.HasPrefix(arg, "--model-server-metrics-scheme")
					})
				}
			}
			g.Expect(got.Spec.Router.Scheduler).To(Equal(want))
			if !equalJSON(g, plain.Spec.Router.Scheduler, withTLS.Spec.Router.Scheduler) {
				schedulerPresets++
			}
			if got.Spec.Router.Scheduler.Template != nil {
				for _, c := range got.Spec.Router.Scheduler.Template.Containers {
					g.Expect(strings.Join(slices.Concat(c.Command, c.Args), " ")).NotTo(ContainSubstring("model-server-metrics-scheme"))
				}
			}
		})
	}

	// Guards against the test passing because no preset depends on TLS any more.
	if modelPodPresets < 8 || schedulerPresets < 2 {
		t.Fatalf("expected at least 8 model-pod presets and 2 scheduler presets to depend on TLS, got %d and %d", modelPodPresets, schedulerPresets)
	}
}

func equalJSON(g Gomega, a, b interface{}) bool {
	aj, err := yaml.Marshal(a)
	g.Expect(err).NotTo(HaveOccurred())
	bj, err := yaml.Marshal(b)
	g.Expect(err).NotTo(HaveOccurred())
	return string(aj) == string(bj)
}
