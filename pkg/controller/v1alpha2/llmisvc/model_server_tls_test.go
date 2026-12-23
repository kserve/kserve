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
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
		{name: "cluster on, service off", clusterTLS: true, annotations: map[string]string{AnnotationDisableModelServerTLS: "true"}, want: false},
		{name: "cluster on, service off in another case", clusterTLS: true, annotations: map[string]string{AnnotationDisableModelServerTLS: " True "}, want: false},
		{name: "cluster on, service leaves it on", clusterTLS: true, annotations: map[string]string{AnnotationDisableModelServerTLS: "false"}, want: true},
		{name: "cluster on, unknown value keeps TLS", clusterTLS: true, annotations: map[string]string{AnnotationDisableModelServerTLS: "yes"}, want: true},
		{name: "cluster off, unset", clusterTLS: false, want: false},
		{name: "cluster off, the annotation does not turn it on", clusterTLS: false, annotations: map[string]string{AnnotationDisableModelServerTLS: "false"}, want: false},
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
	g := NewGomegaWithT(t)
	presetsDir := filepath.Join(pkgtesting.ProjectRoot(), "config", "llmisvcconfig")
	entries, err := os.ReadDir(presetsDir)
	g.Expect(err).NotTo(HaveOccurred())

	svc := LLMInferenceServiceSample()
	load := func(g Gomega, data []byte) *v1alpha2.LLMInferenceServiceConfig {
		cfg := &v1alpha2.LLMInferenceServiceConfig{}
		g.Expect(yaml.Unmarshal(data, cfg)).To(Succeed())
		return cfg
	}
	render := func(g Gomega, data []byte, enableTLS bool) *v1alpha2.LLMInferenceServiceConfig {
		rendered, err := ReplaceVariables(svc, load(g, data), &Config{EnableTLS: enableTLS})
		g.Expect(err).NotTo(HaveOccurred())
		return rendered
	}

	type preset struct {
		name string
		data []byte
	}
	var presets []preset
	modelPodPresets, schedulerPresets := 0, 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "config-llm-") {
			continue
		}
		data, err := os.ReadFile(filepath.Clean(filepath.Join(presetsDir, entry.Name())))
		g.Expect(err).NotTo(HaveOccurred())
		if !strings.Contains(string(data), ".GlobalConfig.EnableTLS") {
			continue
		}
		presets = append(presets, preset{name: entry.Name(), data: data})

		plain, withTLS := render(g, data, false), render(g, data, true)
		if !equalJSON(g, plain.Spec.WorkloadSpec, withTLS.Spec.WorkloadSpec) || !equalJSON(g, plain.Spec.Prefill, withTLS.Spec.Prefill) {
			modelPodPresets++
		}
		if withTLS.Spec.Router != nil && withTLS.Spec.Router.Scheduler != nil &&
			!equalJSON(g, plain.Spec.Router.Scheduler, withTLS.Spec.Router.Scheduler) {
			schedulerPresets++
		}
	}
	// Guards against the subtests passing because no preset depends on TLS any more.
	// Counted here so that selecting one subtest with -run does not trip it.
	g.Expect(modelPodPresets).To(BeNumerically(">=", 8), "model-pod presets that depend on TLS")
	g.Expect(schedulerPresets).To(BeNumerically(">=", 2), "scheduler presets that depend on TLS")

	for _, preset := range presets {
		t.Run(preset.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			data := preset.data
			// The merged spec carries the service's value next to the preset's own annotations.
			loadWithDisable := func(value string) *v1alpha2.LLMInferenceServiceConfig {
				cfg := load(g, data)
				if cfg.Spec.Annotations == nil {
					cfg.Spec.Annotations = map[string]string{}
				}
				cfg.Spec.Annotations[AnnotationDisableModelServerTLS] = value
				return cfg
			}
			plain, withTLS := render(g, data, false), render(g, data, true)

			// Unset, the service follows the cluster-wide toggle.
			unset, err := renderConfig(svc, load(g, data), &Config{EnableTLS: true})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(unset.Spec).To(Equal(withTLS.Spec))

			// Where the toggle is off the annotation changes nothing.
			wantsTLS, err := renderConfig(svc, loadWithDisable("false"), &Config{EnableTLS: false})
			g.Expect(err).NotTo(HaveOccurred())
			wantsTLS.Spec.Annotations = plain.Spec.Annotations
			g.Expect(wantsTLS.Spec).To(Equal(plain.Spec))

			got, err := renderConfig(svc, loadWithDisable("true"), &Config{EnableTLS: true})
			g.Expect(err).NotTo(HaveOccurred())

			// Model-pod parts: as on a cluster without TLS.
			g.Expect(got.Spec.Template).To(Equal(plain.Spec.Template))
			g.Expect(got.Spec.Worker).To(Equal(plain.Spec.Worker))
			g.Expect(got.Spec.Prefill).To(Equal(plain.Spec.Prefill))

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
			if got.Spec.Router.Scheduler.Template != nil {
				for _, c := range got.Spec.Router.Scheduler.Template.Containers {
					g.Expect(strings.Join(slices.Concat(c.Command, c.Args), " ")).NotTo(ContainSubstring("model-server-metrics-scheme"))
				}
			}
		})
	}
}

func TestDropSchedulerMetricsScheme(t *testing.T) {
	tests := []struct {
		name        string
		command     []string
		args        []string
		wantCommand []string
		wantArgs    []string
	}{
		{
			name:        "on the command",
			command:     []string{"/app/epp", "--secure-serving=true", "--model-server-metrics-scheme=https"},
			args:        []string{"--v=4"},
			wantCommand: []string{"/app/epp", "--secure-serving=true"},
			wantArgs:    []string{"--v=4"},
		},
		{
			name:        "on the args",
			command:     []string{"/app/epp"},
			args:        []string{"--model-server-metrics-scheme=https", "--secure-serving=true"},
			wantCommand: []string{"/app/epp"},
			wantArgs:    []string{"--secure-serving=true"},
		},
		{
			name:        "on the args with its value in the next one",
			command:     []string{"/app/epp"},
			args:        []string{"--secure-serving=true", "--model-server-metrics-scheme", "https", "--v=4"},
			wantCommand: []string{"/app/epp"},
			wantArgs:    []string{"--secure-serving=true", "--v=4"},
		},
		{
			name:        "absent",
			command:     []string{"/app/epp", "--secure-serving=true"},
			args:        []string{"--model-server-metrics-path=/stats"},
			wantCommand: []string{"/app/epp", "--secure-serving=true"},
			wantArgs:    []string{"--model-server-metrics-path=/stats"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			scheduler := &v1alpha2.SchedulerSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{
				{Name: "tokenizer", Args: []string{"--model-server-metrics-scheme=https"}},
				{Name: "main", Command: tt.command, Args: tt.args},
			}}}

			dropSchedulerMetricsScheme(scheduler)

			g.Expect(scheduler.Template.Containers[1].Command).To(Equal(tt.wantCommand))
			g.Expect(scheduler.Template.Containers[1].Args).To(Equal(tt.wantArgs))
			g.Expect(scheduler.Template.Containers[0].Args).To(Equal([]string{"--model-server-metrics-scheme=https"}))
		})
	}

	t.Run("without a template", func(t *testing.T) {
		dropSchedulerMetricsScheme(nil)
		dropSchedulerMetricsScheme(&v1alpha2.SchedulerSpec{})
		dropSchedulerMetricsScheme(&v1alpha2.SchedulerSpec{Template: &corev1.PodSpec{}})
	})
}

func TestSchedulerTransformScrapesHTTPWhenModelPodTLSIsOff(t *testing.T) {
	const declaredConfig = `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: queue-scorer
- type: metrics-data-source
  parameters:
    scheme: %s
    path: /stats
`
	off := map[string]string{AnnotationDisableModelServerTLS: "true"}

	tests := []struct {
		name        string
		version     string
		clusterTLS  bool
		annotations map[string]string
		scheme      string
		want        map[string]interface{}
	}{
		{name: "0.9.0 removes the https scheme a service declares", version: "0.9.0", clusterTLS: true, annotations: off, scheme: "https", want: map[string]interface{}{"path": "/stats"}},
		{name: "0.10.0 removes the https scheme a service declares", version: "0.10.0", clusterTLS: true, annotations: off, scheme: "https", want: map[string]interface{}{"path": "/stats"}},
		{name: "1.1.0 removes the https scheme a service declares", version: "1.1.0", clusterTLS: true, annotations: off, scheme: "HTTPS", want: map[string]interface{}{"path": "/stats"}},
		{name: "keeps a declared http scheme", version: "1.1.0", clusterTLS: true, annotations: off, scheme: "http", want: map[string]interface{}{"scheme": "http", "path": "/stats"}},
		{name: "keeps the scheme of a service that set nothing", version: "1.1.0", clusterTLS: true, scheme: "https", want: map[string]interface{}{"scheme": "https", "path": "/stats"}},
		{name: "keeps the scheme where the cluster-wide toggle is off", version: "1.1.0", clusterTLS: false, annotations: off, scheme: "https", want: map[string]interface{}{"scheme": "https", "path": "/stats"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			configText := fmt.Sprintf(declaredConfig, tt.scheme)
			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"app.kubernetes.io/version": tt.version}},
						Spec: corev1.PodSpec{Containers: []corev1.Container{{
							Name: "main",
							Args: []string{"--config-text", configText},
						}}},
					},
				},
			}
			llmSvc := &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
						Config: &v1alpha2.SchedulerConfigSpec{Inline: &runtime.RawExtension{Raw: []byte(configText)}},
					}},
				},
			}
			llmSvc.Spec.Annotations = tt.annotations

			g.Expect(schedulerTransform(context.Background(), d, llmSvc, tt.clusterTLS)).To(Succeed())

			var cfg struct {
				Plugins []struct {
					Type       string                 `json:"type"`
					Parameters map[string]interface{} `json:"parameters"`
				} `json:"plugins"`
			}
			g.Expect(yaml.Unmarshal([]byte(d.Spec.Template.Spec.Containers[0].Args[1]), &cfg)).To(Succeed())
			for _, plugin := range cfg.Plugins {
				if plugin.Type == metricsDataSourcePlugin {
					g.Expect(plugin.Parameters).To(Equal(tt.want))
					return
				}
			}
			t.Fatal("no metrics-data-source plugin in the scheduler config")
		})
	}
}

func equalJSON(g Gomega, a, b interface{}) bool {
	aj, err := yaml.Marshal(a)
	g.Expect(err).NotTo(HaveOccurred())
	bj, err := yaml.Marshal(b)
	g.Expect(err).NotTo(HaveOccurred())
	return string(aj) == string(bj)
}
