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
	"testing"

	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func TestIsTokenizerEnabled(t *testing.T) {
	tests := []struct {
		name string
		spec v1alpha2.LLMInferenceServiceSpec
		want bool
	}{
		{
			name: "tokenizer field explicitly set",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Tokenizer: &v1alpha2.TokenizerSpec{},
					},
				},
			},
			want: true,
		},
		{
			name: "tokenizer field with template",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Tokenizer: &v1alpha2.TokenizerSpec{
							Template: &corev1.PodSpec{},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "token-producer plugin present",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Config: &v1alpha2.SchedulerConfigSpec{
							Inline: &runtime.RawExtension{
								Raw: []byte(`{"plugins":[{"type":"token-producer"},{"type":"precise-prefix-cache-producer"}]}`),
							},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "token-producer uses vLLM endpoint discovery",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Config: &v1alpha2.SchedulerConfigSpec{
							Inline: &runtime.RawExtension{
								Raw: []byte(`{"plugins":[{"type":"token-producer","parameters":{"vllm":{"endpointDiscovery":{"portRules":[{"basePort":8000,"selector":{"matchLabels":{"llm-d.ai/role":"prefill"}}}]}}}}]}`),
							},
						},
					},
				},
			},
			want: false,
		},
		{
			name: "token-producer uses endpoint discovery from template args",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{
										"--config-text",
										`{"plugins":[{"type":"token-producer","parameters":{"vllm":{"endpointDiscovery":{"portRules":[{"basePort":8000}]}}}}]}`,
									},
								},
							},
						},
					},
				},
			},
			want: false,
		},
		{
			name: "empty endpoint discovery still requires managed tokenizer",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Config: &v1alpha2.SchedulerConfigSpec{
							Inline: &runtime.RawExtension{
								Raw: []byte(`{"plugins":[{"type":"token-producer","parameters":{"vllm":{"endpointDiscovery":{"portRules":[]}}}}]}`),
							},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "explicit tokenizer remains enabled with endpoint discovery",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Tokenizer: &v1alpha2.TokenizerSpec{},
						Config: &v1alpha2.SchedulerConfigSpec{
							Inline: &runtime.RawExtension{
								Raw: []byte(`{"plugins":[{"type":"token-producer","parameters":{"vllm":{"endpointDiscovery":{"portRules":[{"basePort":8000}]}}}}]}`),
							},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "legacy precise-prefix-cache-scorer present",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Config: &v1alpha2.SchedulerConfigSpec{
							Inline: &runtime.RawExtension{
								Raw: []byte(`{"plugins":[{"type":"precise-prefix-cache-scorer"}]}`),
							},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "no tokenizer, no precise-prefix-cache-scorer, no token-producer",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Config: &v1alpha2.SchedulerConfigSpec{
							Inline: &runtime.RawExtension{
								Raw: []byte(`{"plugins":[{"type":"prefix-cache-scorer"}]}`),
							},
						},
					},
				},
			},
			want: false,
		},
		{
			// Config supplied via spec.router.scheduler.template.containers[].args
			// (a literal "--config-text <yaml>" pair) rather than the dedicated
			// spec.router.scheduler.config.inline field. Both are valid ways to
			// configure the scheduler, and plugin detection must work for either.
			name: "token-producer plugin present via template args, no config.inline set",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{
										"--config-text",
										`{"plugins":[{"type":"token-producer"}]}`,
									},
								},
							},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "legacy precise-prefix-cache-scorer present via template args, no config.inline set",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{
										"--config-text",
										`{"plugins":[{"type":"precise-prefix-cache-scorer"}]}`,
									},
								},
							},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "config.inline takes priority over template args when both are present",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Config: &v1alpha2.SchedulerConfigSpec{
							Inline: &runtime.RawExtension{
								Raw: []byte(`{"plugins":[{"type":"prefix-cache-scorer"}]}`),
							},
						},
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{
										"--config-text",
										`{"plugins":[{"type":"token-producer"}]}`,
									},
								},
							},
						},
					},
				},
			},
			want: false,
		},
		{
			// --config-file points at a mounted file whose contents aren't
			// available at reconcile time, so it can't be inspected for
			// plugin detection. This is a known, documented limitation.
			name: "config-file flag in template args is not treated as inline plugin source",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{"--config-file", "/etc/epp/config.yaml"},
								},
							},
						},
					},
				},
			},
			want: false,
		},
		{
			name: "nil scheduler",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{},
			},
			want: false,
		},
		{
			name: "nil router",
			spec: v1alpha2.LLMInferenceServiceSpec{},
			want: false,
		},
		{
			name: "empty scheduler, no config",
			spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{},
				},
			},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := isTokenizerEnabled(tc.spec)
			if got != tc.want {
				t.Errorf("isTokenizerEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTokenizerServiceURL(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-llm",
			Namespace: "default",
		},
	}

	g := NewGomegaWithT(t)

	url := tokenizerServiceURL(llmSvc, false)
	g.Expect(url).To(ContainSubstring("my-llm-tokenizer"))
	g.Expect(url).To(ContainSubstring("default"))
	g.Expect(url).To(ContainSubstring(":8000"))
	g.Expect(url).To(HavePrefix("http://"))

	tlsURL := tokenizerServiceURL(llmSvc, true)
	g.Expect(tlsURL).To(HavePrefix("https://"))
	g.Expect(tlsURL).To(ContainSubstring("my-llm-tokenizer"))
}

func TestTokenizerLabels(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name: "my-llm",
		},
	}

	labels := TokenizerLabels(llmSvc)
	g := NewGomegaWithT(t)
	g.Expect(labels).To(HaveKeyWithValue("app.kubernetes.io/component", "tokenizer"))
	g.Expect(labels).To(HaveKeyWithValue("app.kubernetes.io/name", "my-llm"))
	g.Expect(labels).To(HaveKeyWithValue("app.kubernetes.io/part-of", "llminferenceservice"))
}

func TestExpectedTokenizerService(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-llm",
			Namespace: "default",
		},
	}

	r := &LLMISVCReconciler{}
	svc := r.expectedTokenizerService(llmSvc)

	g := NewGomegaWithT(t)
	g.Expect(svc.Name).To(Equal("my-llm-tokenizer"))
	g.Expect(svc.Namespace).To(Equal("default"))
	g.Expect(svc.Spec.Ports).To(HaveLen(1))
	g.Expect(svc.Spec.Ports[0].Port).To(Equal(int32(8000)))
	g.Expect(svc.Spec.Ports[0].Name).To(Equal("render-http"))
	g.Expect(svc.Spec.Selector).To(HaveKeyWithValue("app.kubernetes.io/component", "tokenizer"))
	g.Expect(svc.OwnerReferences).To(HaveLen(1))
}

func TestDecomposePluginPipeline(t *testing.T) {
	tests := []struct {
		name           string
		configYAML     string
		tokenizerURL   string
		validateConfig func(g Gomega, configText string)
	}{
		{ //nolint:gosec // G101: fake test credential
			name: "decomposes and strips tokenizersPoolConfig-only indexerConfig",
			configYAML: `apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: queue-scorer
- type: precise-prefix-cache-scorer
  parameters:
    indexerConfig:
      tokenizersPoolConfig:
        modelName: base
        uds:
          socketFile: /tmp/tokenizer/tokenizer-uds.socket
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: precise-prefix-cache-scorer
    weight: 3
  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: max-score-picker
`,
			tokenizerURL: "http://my-llm-tokenizer.default.svc.cluster.local:8000",
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).NotTo(ContainSubstring(precisePrefixCacheScorerPlugin))
				g.Expect(configText).To(ContainSubstring(tokenProducerPlugin))
				g.Expect(configText).To(ContainSubstring(precisePrefixCacheProducerPlugin))
				g.Expect(configText).To(ContainSubstring(prefixCacheScorerPlugin))
				g.Expect(configText).To(ContainSubstring("http://my-llm-tokenizer.default.svc.cluster.local:8000"))
				g.Expect(configText).To(ContainSubstring("prefixMatchInfoProducerName"))
				g.Expect(configText).To(ContainSubstring("modelName: /mnt/models/base"))

				// tokenizersPoolConfig should be gone, and since it was the only
				// entry in indexerConfig the producer should have no parameters.
				g.Expect(configText).NotTo(ContainSubstring("tokenizersPoolConfig"))
				g.Expect(configText).NotTo(ContainSubstring("socketFile"))

				u := unstructured.Unstructured{}
				g.Expect(yaml.Unmarshal([]byte(configText), &u)).To(Succeed())
				val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(found).To(BeTrue())
				plugins := val.([]interface{})
				g.Expect(plugins).To(HaveLen(5))

				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("queue-scorer"))
				g.Expect(plugins[1].(map[string]interface{})["type"]).To(Equal(tokenProducerPlugin))
				g.Expect(plugins[2].(map[string]interface{})["type"]).To(Equal(precisePrefixCacheProducerPlugin))
				g.Expect(plugins[3].(map[string]interface{})["type"]).To(Equal(prefixCacheScorerPlugin))
				g.Expect(plugins[4].(map[string]interface{})["type"]).To(Equal("max-score-picker"))

				// Verify schedulingProfiles pluginRef was renamed
				profiles, found, err := unstructured.NestedFieldNoCopy(u.Object, "schedulingProfiles")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(found).To(BeTrue())
				profileList := profiles.([]interface{})
				g.Expect(profileList).To(HaveLen(1))
				profileMap := profileList[0].(map[string]interface{})
				pluginRefs, found, _ := unstructured.NestedFieldNoCopy(profileMap, "plugins")
				g.Expect(found).To(BeTrue())
				refList := pluginRefs.([]interface{})
				refNames := make([]string, len(refList))
				for i, ref := range refList {
					refNames[i] = ref.(map[string]interface{})["pluginRef"].(string)
				}
				g.Expect(refNames).To(ContainElement(prefixCacheScorerPlugin))
				g.Expect(refNames).NotTo(ContainElement(precisePrefixCacheScorerPlugin))
			},
		},
		{ //nolint:gosec // G101: fake test credential
			name: "preserves tokenProcessorConfig, kvEventsConfig, and kvBlockIndexConfig on producer",
			configYAML: `apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: precise-prefix-cache-scorer
  parameters:
    tokenProcessorConfig:
      blockSize: 64
      hashSeed: "42"
    kvEventsConfig:
      topicFilter: "kv@"
      concurrency: 8
      discoverPods: true
      podDiscoveryConfig:
        socketPort: 5556
    indexerConfig:
      tokenizersPoolConfig:
        modelName: base
        uds:
          socketFile: /tmp/tokenizer/tokenizer-uds.socket
      kvBlockIndexConfig:
        enableMetrics: true
        metricsLoggingInterval: 60000000000
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: precise-prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`,
			tokenizerURL: "http://my-llm-tokenizer.default.svc.cluster.local:8000",
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).NotTo(ContainSubstring(precisePrefixCacheScorerPlugin))
				g.Expect(configText).To(ContainSubstring(tokenProducerPlugin))
				g.Expect(configText).To(ContainSubstring(precisePrefixCacheProducerPlugin))
				g.Expect(configText).To(ContainSubstring("modelName: /mnt/models/base"))

				// tokenizersPoolConfig must be stripped
				g.Expect(configText).NotTo(ContainSubstring("tokenizersPoolConfig"))
				g.Expect(configText).NotTo(ContainSubstring("socketFile"))

				// All other parameters must be preserved on the producer.
				// YAML marshaling may or may not quote simple strings, so
				// match the unquoted form.
				g.Expect(configText).To(ContainSubstring("blockSize: 64"))
				g.Expect(configText).To(ContainSubstring("hashSeed:"))
				g.Expect(configText).To(ContainSubstring("42"))
				g.Expect(configText).To(ContainSubstring("topicFilter:"))
				g.Expect(configText).To(ContainSubstring("kv@"))
				g.Expect(configText).To(ContainSubstring("concurrency: 8"))
				g.Expect(configText).To(ContainSubstring("discoverPods: true"))
				g.Expect(configText).To(ContainSubstring("socketPort: 5556"))
				g.Expect(configText).To(ContainSubstring("enableMetrics: true"))
				g.Expect(configText).To(ContainSubstring("metricsLoggingInterval: 60000000000"))

				u := unstructured.Unstructured{}
				g.Expect(yaml.Unmarshal([]byte(configText), &u)).To(Succeed())
				val, _, _ := unstructured.NestedFieldNoCopy(u.Object, "plugins")
				plugins := val.([]interface{})
				producerPlugin := plugins[2].(map[string]interface{})
				g.Expect(producerPlugin["type"]).To(Equal(precisePrefixCacheProducerPlugin))
				params := producerPlugin["parameters"].(map[string]interface{})
				g.Expect(params).To(HaveKey("tokenProcessorConfig"))
				g.Expect(params).To(HaveKey("kvEventsConfig"))
				g.Expect(params).To(HaveKey("indexerConfig"))

				indexerConfig := params["indexerConfig"].(map[string]interface{})
				g.Expect(indexerConfig).To(HaveKey("kvBlockIndexConfig"))
				g.Expect(indexerConfig).NotTo(HaveKey("tokenizersPoolConfig"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: []string{"--config-text", tt.configYAML}},
							},
						},
					},
				},
			}

			g.Expect(mutateSchedulerConfig(context.Background(), d, withDecomposePrecisePrefixCacheScorer(tt.tokenizerURL))).To(Succeed())

			configText := d.Spec.Template.Spec.Containers[0].Args[1]
			tt.validateConfig(g, configText)
		})
	}
}

func TestDecomposePluginPipeline_NoPrecisePrefix(t *testing.T) {
	configYAML := `apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: queue-scorer
- type: prefix-cache-scorer
- type: max-score-picker
`

	g := NewGomegaWithT(t)

	d := &appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "main", Args: []string{"--config-text", configYAML}},
					},
				},
			},
		},
	}

	g.Expect(mutateSchedulerConfig(context.Background(), d, withDecomposePrecisePrefixCacheScorer("http://tokenizer:8000"))).To(Succeed())

	configText := d.Spec.Template.Spec.Containers[0].Args[1]
	g.Expect(configText).NotTo(ContainSubstring(tokenProducerPlugin))
	g.Expect(configText).NotTo(ContainSubstring(precisePrefixCacheProducerPlugin))
	g.Expect(configText).To(ContainSubstring("prefix-cache-scorer"))
}

func TestDecomposePluginPipeline_DuplicatePrefixCacheScorer(t *testing.T) {
	configYAML := `apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: queue-scorer
- type: precise-prefix-cache-scorer
  parameters:
    tokenProcessorConfig:
      blockSize: 64
    indexerConfig:
      tokenizersPoolConfig:
        modelName: base
        uds:
          socketFile: /tmp/tokenizer/tokenizer-uds.socket
- type: prefix-cache-scorer
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: precise-prefix-cache-scorer
    weight: 3
  - pluginRef: prefix-cache-scorer
    weight: 2
  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: max-score-picker
`

	g := NewGomegaWithT(t)

	d := &appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "main", Args: []string{"--config-text", configYAML}},
					},
				},
			},
		},
	}

	g.Expect(mutateSchedulerConfig(context.Background(), d, withDecomposePrecisePrefixCacheScorer("http://tokenizer:8000"))).To(Succeed())

	configText := d.Spec.Template.Spec.Containers[0].Args[1]

	u := unstructured.Unstructured{}
	g.Expect(yaml.Unmarshal([]byte(configText), &u)).To(Succeed())

	// Verify no duplicate prefix-cache-scorer in plugins
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	plugins := val.([]interface{})

	prefixCacheScorerCount := 0
	for _, plugin := range plugins {
		pluginMap := plugin.(map[string]interface{})
		if pluginMap["type"] == prefixCacheScorerPlugin {
			prefixCacheScorerCount++
		}
	}
	g.Expect(prefixCacheScorerCount).To(Equal(1), "should have exactly one prefix-cache-scorer, got duplicates")

	// Verify no duplicate pluginRef in schedulingProfiles
	profiles, found, err := unstructured.NestedFieldNoCopy(u.Object, "schedulingProfiles")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	profileList := profiles.([]interface{})
	profileMap := profileList[0].(map[string]interface{})
	pluginRefs, found, _ := unstructured.NestedFieldNoCopy(profileMap, "plugins")
	g.Expect(found).To(BeTrue())
	refList := pluginRefs.([]interface{})

	prefixCacheRefCount := 0
	for _, ref := range refList {
		refMap := ref.(map[string]interface{})
		if refMap["pluginRef"] == prefixCacheScorerPlugin {
			prefixCacheRefCount++
		}
	}
	g.Expect(prefixCacheRefCount).To(Equal(1), "should have exactly one prefix-cache-scorer pluginRef, got duplicates")

	// Verify no precise-prefix-cache-scorer remains
	g.Expect(configText).NotTo(ContainSubstring(precisePrefixCacheScorerPlugin))

	// Verify modelName was set on the token-producer
	g.Expect(configText).To(ContainSubstring("modelName: /mnt/models/base"))
}

func TestInjectTokenProducerConfig(t *testing.T) {
	tests := []struct {
		name         string
		configYAML   string
		tokenizerURL string
		wantURL      bool
		wantModel    bool
	}{
		{ //nolint:gosec // G101: fake test credential
			name: "injects modelName and vllm.url when token-producer has no params",
			configYAML: `apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: token-producer
- type: queue-scorer
`,
			tokenizerURL: "http://my-llm-tokenizer.default.svc.cluster.local:8000",
			wantURL:      true,
			wantModel:    true,
		},
		{ //nolint:gosec // G101: fake test credential
			name: "does not overwrite existing modelName or vllm.url",
			configYAML: `apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: token-producer
  parameters:
    modelName: custom-model
    vllm:
      url: http://custom-url:9999
- type: queue-scorer
`,
			tokenizerURL: "http://my-llm-tokenizer.default.svc.cluster.local:8000",
			wantURL:      false,
			wantModel:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: []string{"--config-text", tt.configYAML}},
							},
						},
					},
				},
			}

			g.Expect(mutateSchedulerConfig(context.Background(), d, withInjectTokenProducerConfig(tt.tokenizerURL))).To(Succeed())

			configText := d.Spec.Template.Spec.Containers[0].Args[1]
			if tt.wantURL {
				g.Expect(configText).To(ContainSubstring(tt.tokenizerURL))
				g.Expect(configText).To(ContainSubstring("modelName: /mnt/models/base"))
			} else {
				g.Expect(configText).To(ContainSubstring("custom-model"))
				g.Expect(configText).To(ContainSubstring("http://custom-url:9999"))
				g.Expect(configText).NotTo(ContainSubstring(tt.tokenizerURL))
			}
		})
	}
}

func TestInjectTokenProducerConfigPreservesEndpointDiscovery(t *testing.T) {
	g := NewGomegaWithT(t)
	deployment := &appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "main",
							Args: []string{
								"--config-text",
								`apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: token-producer
  parameters:
    vllm:
      endpointDiscovery:
        portRules:
        - basePort: 8000
          selector:
            matchLabels:
              llm-d.ai/role: prefill
`,
							},
						},
					},
				},
			},
		},
	}

	g.Expect(mutateSchedulerConfig(context.Background(), deployment, withInjectTokenProducerConfig("http://managed-tokenizer:8000"))).To(Succeed())

	configText := deployment.Spec.Template.Spec.Containers[0].Args[1]
	g.Expect(configText).To(ContainSubstring("modelName: /mnt/models/base"))
	g.Expect(configText).To(ContainSubstring("endpointDiscovery:"))
	g.Expect(configText).To(ContainSubstring("basePort: 8000"))
	g.Expect(configText).NotTo(ContainSubstring("http://managed-tokenizer:8000"))
}

func TestExpectedTokenizerDeploymentTracing(t *testing.T) {
	tracingSpec := &v1alpha2.TracingSpec{
		ExporterEndpoint: ptr.To("http://collector:4317"), Sampler: ptr.To("always_on"),
	}
	for _, tt := range []struct {
		name    string
		spec    *v1alpha2.TracingSpec
		version string
		command []string
		args    []string
		want    []string
	}{
		{name: "disabled", version: "1"},
		{name: "no endpoint", spec: &v1alpha2.TracingSpec{}, version: "1"},
		{name: "legacy preset", spec: tracingSpec},
		{name: "unknown version", spec: tracingSpec, version: "2"},
		{name: "enabled", spec: tracingSpec, version: "1", want: []string{"--otlp-traces-endpoint", "http://collector:4317"}},
		{name: "override", spec: tracingSpec, version: "1", args: []string{"--otlp-traces-endpoint=http://custom:4317"}, want: []string{"--otlp-traces-endpoint=http://custom:4317"}},
		{name: "command override", spec: tracingSpec, version: "1", command: []string{"vllm", "launch", "render", "--otlp-traces-endpoint=http://custom:4317"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			r := disaggTestReconciler(t)
			g.Expect(r.Create(t.Context(), roleTestInferenceServiceConfigMap())).To(Succeed())
			svc := disaggTestService(t)
			sampler := corev1.EnvVar{Name: "OTEL_TRACES_SAMPLER", ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "tracing"}, Key: "sampler"},
			}}
			template := &corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Command: tt.command, Args: tt.args, Env: []corev1.EnvVar{sampler}}}}
			if tt.version != "" {
				template.Containers[0].Env = append(template.Containers[0].Env,
					corev1.EnvVar{Name: "KSERVE_TRACING_CONFIG_VERSION", Value: tt.version})
			}
			svc.Spec.Router = &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				Tokenizer: &v1alpha2.TokenizerSpec{Template: template},
			}}
			svc.Spec.Tracing = tt.spec
			before := template.DeepCopy()
			d, err := r.expectedTokenizerDeployment(t.Context(), svc)
			g.Expect(err).NotTo(HaveOccurred())
			container := d.Spec.Template.Spec.Containers[0]
			g.Expect(container.Args).To(Equal(tt.want))
			g.Expect(container.Command).To(Equal(tt.command))
			g.Expect(container.Args).NotTo(ContainElement("--collect-detailed-traces"))
			g.Expect(container.Env).To(ContainElement(sampler))
			if tt.spec == tracingSpec && tt.version == "1" {
				g.Expect(envToMap(container.Env)).To(HaveKeyWithValue("OTEL_SERVICE_NAME", "tokenizer"))
				g.Expect(envToMap(container.Env)).To(HaveKeyWithValue("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4317"))
			} else {
				g.Expect(envToMap(container.Env)).NotTo(HaveKey("OTEL_SERVICE_NAME"))
				withoutTracing := svc.DeepCopy()
				withoutTracing.Spec.Tracing = nil
				baseline, err := r.expectedTokenizerDeployment(t.Context(), withoutTracing)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(d.Spec.Template).To(Equal(baseline.Spec.Template), "old presets must not roll out on controller upgrade")
			}
			g.Expect(template).To(Equal(before))
			again, err := r.expectedTokenizerDeployment(t.Context(), svc)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(again.Spec.Template).To(Equal(d.Spec.Template))
		})
	}
}

func TestExpectedTokenizerDeploymentImagePullSecrets(t *testing.T) {
	pullSecrets := func(names ...string) []corev1.LocalObjectReference {
		refs := make([]corev1.LocalObjectReference, 0, len(names))
		for _, name := range names {
			refs = append(refs, corev1.LocalObjectReference{Name: name})
		}
		return refs
	}
	serviceAccount := func(name string, secrets ...string) *corev1.ServiceAccount {
		return &corev1.ServiceAccount{
			ObjectMeta:       metav1.ObjectMeta{Name: name, Namespace: disaggTestNamespace},
			ImagePullSecrets: pullSecrets(secrets...),
		}
	}

	for _, tt := range []struct {
		name            string
		tokenizer       []corev1.LocalObjectReference
		tokenizerSAName string
		scheduler       []corev1.LocalObjectReference
		main            []corev1.LocalObjectReference
		schedulerSAName string
		mainSAName      string
		serviceAccounts []*corev1.ServiceAccount
		// failServiceAccountGet makes the Get of this ServiceAccount fail with a non-NotFound error.
		failServiceAccountGet string
		// withoutOptIn leaves KSERVE_PULL_SECRETS_CONFIG_VERSION unset on the tokenizer container.
		withoutOptIn bool
		// optInVersion is the KSERVE_PULL_SECRETS_CONFIG_VERSION value; empty means "1".
		optInVersion string
		// wantServiceAccountName is the tokenizer Pod ServiceAccount; empty means tokenizerSAName.
		wantServiceAccountName string
		want                   []corev1.LocalObjectReference
		wantErr                string
	}{
		{
			name:            "tokenizer list is kept as is",
			tokenizer:       pullSecrets("tokenizer-pull"),
			scheduler:       pullSecrets("scheduler-pull"),
			main:            pullSecrets("main-pull"),
			serviceAccounts: []*corev1.ServiceAccount{serviceAccount("default", "default-pull")},
			want:            pullSecrets("tokenizer-pull"),
		},
		{
			name:      "scheduler and main template lists are merged without duplicates",
			scheduler: pullSecrets("scheduler-pull", "shared-pull"),
			main:      pullSecrets("main-pull", "shared-pull"),
			want:      pullSecrets("scheduler-pull", "shared-pull", "main-pull"),
		},
		{
			name:      "scheduler template list is used when main template has none",
			scheduler: pullSecrets("scheduler-pull"),
			want:      pullSecrets("scheduler-pull"),
		},
		{
			name: "main template list is used when scheduler template has none",
			main: pullSecrets("main-pull"),
			want: pullSecrets("main-pull"),
		},
		{
			name:            "default service account list is appended without duplicates",
			main:            pullSecrets("main-pull", "shared-pull"),
			serviceAccounts: []*corev1.ServiceAccount{serviceAccount("default", "shared-pull", "default-pull")},
			want:            pullSecrets("main-pull", "shared-pull", "default-pull"),
		},
		{ //nolint:gosec // G101: fake test credential
			name:            "tokenizer template service account list is appended instead of the default one",
			main:            pullSecrets("main-pull"),
			tokenizerSAName: "tokenizer-sa",
			serviceAccounts: []*corev1.ServiceAccount{serviceAccount("default", "default-pull"), serviceAccount("tokenizer-sa", "tokenizer-sa-pull")},
			want:            pullSecrets("main-pull", "tokenizer-sa-pull"),
		},
		{
			name:                   "main template service account list is appended when the tokenizer runs as it",
			main:                   pullSecrets("main-pull"),
			mainSAName:             "main-sa",
			serviceAccounts:        []*corev1.ServiceAccount{serviceAccount("default", "default-pull"), serviceAccount("main-sa", "main-sa-pull")},
			wantServiceAccountName: "main-sa",
			want:                   pullSecrets("main-pull", "main-sa-pull"),
		},
		{
			name: "missing default service account leaves the inherited list",
			main: pullSecrets("main-pull"),
			want: pullSecrets("main-pull"),
		},
		{
			name:                  "default service account Get error is returned",
			main:                  pullSecrets("main-pull"),
			serviceAccounts:       []*corev1.ServiceAccount{serviceAccount("default", "default-pull")},
			failServiceAccountGet: "default",
			wantErr:               "failed to fetch tokenizer service account",
		},
		{
			name:                  "default service account is not read without a template list",
			serviceAccounts:       []*corev1.ServiceAccount{serviceAccount("default", "default-pull")},
			failServiceAccountGet: "default",
		},
		{
			name:            "service account lists alone are not inherited",
			schedulerSAName: "scheduler-sa",
			mainSAName:      "main-sa",
			serviceAccounts: []*corev1.ServiceAccount{
				serviceAccount("default", "default-pull"),
				serviceAccount("scheduler-sa", "scheduler-sa-pull"),
				serviceAccount("main-sa", "main-sa-pull"),
			},
			wantServiceAccountName: "main-sa",
		},
		{
			name: "no list anywhere leaves the tokenizer list empty",
		},
		{
			name:            "tokenizer without the opt-in marker does not inherit",
			withoutOptIn:    true,
			scheduler:       pullSecrets("scheduler-pull"),
			main:            pullSecrets("main-pull"),
			serviceAccounts: []*corev1.ServiceAccount{serviceAccount("default", "default-pull")},
		},
		{
			name:            "tokenizer with an unknown opt-in version does not inherit",
			optInVersion:    "2",
			scheduler:       pullSecrets("scheduler-pull"),
			main:            pullSecrets("main-pull"),
			serviceAccounts: []*corev1.ServiceAccount{serviceAccount("default", "default-pull")},
		},
		{
			name:                  "default service account is not read without the opt-in marker",
			withoutOptIn:          true,
			main:                  pullSecrets("main-pull"),
			serviceAccounts:       []*corev1.ServiceAccount{serviceAccount("default", "default-pull")},
			failServiceAccountGet: "default",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			r := disaggTestReconciler(t)
			g.Expect(r.Create(t.Context(), roleTestInferenceServiceConfigMap())).To(Succeed())
			for _, sa := range tt.serviceAccounts {
				g.Expect(r.Create(t.Context(), sa)).To(Succeed())
			}
			if tt.failServiceAccountGet != "" {
				r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if _, ok := obj.(*corev1.ServiceAccount); ok && key.Name == tt.failServiceAccountGet {
							return apierrors.NewServiceUnavailable("api server unavailable")
						}
						return c.Get(ctx, key, obj, opts...)
					},
				})
			}

			tokenizerContainer := corev1.Container{Name: "main"}
			if !tt.withoutOptIn {
				version := tt.optInVersion
				if version == "" {
					version = "1"
				}
				tokenizerContainer.Env = []corev1.EnvVar{{Name: "KSERVE_PULL_SECRETS_CONFIG_VERSION", Value: version}}
			}

			svc := disaggTestService(t)
			svc.Spec.Template.ImagePullSecrets = tt.main
			svc.Spec.Template.ServiceAccountName = tt.mainSAName
			svc.Spec.Router = &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				Template: &corev1.PodSpec{
					ServiceAccountName: tt.schedulerSAName,
					ImagePullSecrets:   tt.scheduler,
				},
				Tokenizer: &v1alpha2.TokenizerSpec{Template: &corev1.PodSpec{
					ServiceAccountName: tt.tokenizerSAName,
					Containers:         []corev1.Container{tokenizerContainer},
					ImagePullSecrets:   tt.tokenizer,
				}},
			}}
			before := svc.DeepCopy()

			d, err := r.expectedTokenizerDeployment(t.Context(), svc)
			if tt.wantErr != "" {
				g.Expect(err).To(MatchError(ContainSubstring(tt.wantErr)))
				return
			}
			g.Expect(err).NotTo(HaveOccurred())
			wantServiceAccountName := tt.wantServiceAccountName
			if wantServiceAccountName == "" {
				wantServiceAccountName = tt.tokenizerSAName
			}
			g.Expect(d.Spec.Template.Spec.ServiceAccountName).To(Equal(wantServiceAccountName))
			if tt.want == nil {
				g.Expect(d.Spec.Template.Spec.ImagePullSecrets).To(BeEmpty())
			} else {
				g.Expect(d.Spec.Template.Spec.ImagePullSecrets).To(Equal(tt.want))
			}
			g.Expect(svc.Spec).To(Equal(before.Spec))

			again, err := r.expectedTokenizerDeployment(t.Context(), svc)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(again.Spec.Template).To(Equal(d.Spec.Template))

			for i := range d.Spec.Template.Spec.ImagePullSecrets {
				d.Spec.Template.Spec.ImagePullSecrets[i].Name = "mutated"
			}
			g.Expect(svc.Spec).To(Equal(before.Spec))
		})
	}
}

func TestShouldDeleteTokenizer(t *testing.T) {
	tests := []struct {
		name   string
		llmSvc *v1alpha2.LLMInferenceService
		want   bool
	}{
		{
			name: "tokenizer enabled",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Tokenizer: &v1alpha2.TokenizerSpec{},
						},
					},
				},
			},
			want: false,
		},
		{
			name: "no router",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{},
			},
			want: true,
		},
		{
			name: "no scheduler",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{},
				},
			},
			want: true,
		},
		{
			name: "external pool ref",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Tokenizer: &v1alpha2.TokenizerSpec{},
							Pool: &v1alpha2.InferencePoolSpec{
								Ref: &corev1.LocalObjectReference{Name: "external-pool"},
							},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "tokenizer not enabled",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
				},
			},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldDeleteTokenizer(tc.llmSvc)
			if got != tc.want {
				t.Errorf("shouldDeleteTokenizer() = %v, want %v", got, tc.want)
			}
		})
	}
}
