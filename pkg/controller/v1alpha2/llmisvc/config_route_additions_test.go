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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	kservetesting "github.com/kserve/kserve/pkg/testing"
	"github.com/kserve/kserve/pkg/utils"
)

func routeRuleForTest(name string, matches ...gwapiv1.HTTPRouteMatch) gwapiv1.HTTPRouteRule {
	return gwapiv1.HTTPRouteRule{
		Name:    ptr.To(gwapiv1.SectionName(name)),
		Matches: append([]gwapiv1.HTTPRouteMatch{}, matches...),
		BackendRefs: []gwapiv1.HTTPBackendRef{{
			BackendRef: gwapiv1.BackendRef{
				BackendObjectReference: gwapiv1.BackendObjectReference{
					Kind: ptr.To(gwapiv1.Kind("InferencePool")),
					Name: "svc-inference-pool",
				},
			},
		}},
	}
}

func pathMatchForTest(value string) gwapiv1.HTTPRouteMatch {
	return gwapiv1.HTTPRouteMatch{Path: &gwapiv1.HTTPPathMatch{
		Type:  ptr.To(gwapiv1.PathMatchPathPrefix),
		Value: ptr.To(value),
	}}
}

func exactMatchForTest(value string) gwapiv1.HTTPRouteMatch {
	return gwapiv1.HTTPRouteMatch{Path: &gwapiv1.HTTPPathMatch{
		Type:  ptr.To(gwapiv1.PathMatchExact),
		Value: ptr.To(value),
	}}
}

func routeSpecForTest(rules ...gwapiv1.HTTPRouteRule) *v1alpha2.LLMInferenceServiceSpec {
	return &v1alpha2.LLMInferenceServiceSpec{
		Router: &v1alpha2.RouterSpec{
			Route: &v1alpha2.GatewayRoutesSpec{
				HTTP: &v1alpha2.HTTPRouteSpec{
					Spec: &gwapiv1.HTTPRouteSpec{Rules: rules},
				},
			},
		},
	}
}

func ruleNamesForTest(rules []gwapiv1.HTTPRouteRule) []string {
	names := make([]string, 0, len(rules))
	for _, r := range rules {
		names = append(names, routeRuleName(r))
	}
	return names
}

func TestApplyRouteRuleAdditions(t *testing.T) {
	embeddingsRule := routeRuleForTest("v1-embeddings-path", pathMatchForTest("/ns/svc/v1/embeddings"))

	t.Run("new rules are inserted before the catch-alls", func(t *testing.T) {
		spec := routeSpecForTest(
			routeRuleForTest("v1-completions-path", pathMatchForTest("/ns/svc/v1/completions")),
			routeRuleForTest("v1-catch-all-path", pathMatchForTest("/ns/svc")),
		)

		applyRouteRuleAdditions(spec, []gwapiv1.HTTPRouteRule{embeddingsRule})

		require.Equal(t, []string{
			"v1-completions-path",
			"v1-embeddings-path",
			"v1-catch-all-path",
		}, ruleNamesForTest(spec.Router.Route.HTTP.Spec.Rules),
			"an addition ordered after a catch-all would be shadowed by first-match evaluation")
	})

	t.Run("matches are merged into the same-name rule", func(t *testing.T) {
		spec := routeSpecForTest(
			routeRuleForTest("v1-model-routing", exactMatchForTest("/v1/completions")),
		)
		addition := gwapiv1.HTTPRouteRule{
			Name:    ptr.To(gwapiv1.SectionName("v1-model-routing")),
			Matches: []gwapiv1.HTTPRouteMatch{exactMatchForTest("/v1/embeddings")},
		}

		applyRouteRuleAdditions(spec, []gwapiv1.HTTPRouteRule{addition})

		rules := spec.Router.Route.HTTP.Spec.Rules
		require.Len(t, rules, 1, "a match-only addition must not create a second rule")
		require.Len(t, rules[0].Matches, 2)
		assert.Equal(t, "/v1/embeddings", ptr.Deref(rules[0].Matches[1].Path.Value, ""))
	})

	t.Run("already-present matches are skipped", func(t *testing.T) {
		match := exactMatchForTest("/v1/embeddings")
		spec := routeSpecForTest(routeRuleForTest("v1-model-routing", match))

		applyRouteRuleAdditions(spec, []gwapiv1.HTTPRouteRule{{
			Name:    ptr.To(gwapiv1.SectionName("v1-model-routing")),
			Matches: []gwapiv1.HTTPRouteMatch{match, exactMatchForTest("/v1/embeddings/")},
		}})

		require.Len(t, spec.Router.Route.HTTP.Spec.Rules[0].Matches, 2,
			"re-applying an addition must be a no-op, not a duplicate")
	})

	t.Run("identical unnamed rules are not duplicated", func(t *testing.T) {
		rule := gwapiv1.HTTPRouteRule{Matches: []gwapiv1.HTTPRouteMatch{pathMatchForTest("/ns/svc/v1/embeddings")}}
		spec := routeSpecForTest(rule)

		applyRouteRuleAdditions(spec, []gwapiv1.HTTPRouteRule{rule})

		require.Len(t, spec.Router.Route.HTTP.Spec.Rules, 1)
	})

	t.Run("no route spec is a no-op", func(t *testing.T) {
		spec := &v1alpha2.LLMInferenceServiceSpec{}
		applyRouteRuleAdditions(spec, []gwapiv1.HTTPRouteRule{embeddingsRule})
		assert.Nil(t, spec.Router)
	})

	t.Run("a match-only addition without its target rule is not inserted", func(t *testing.T) {
		spec := routeSpecForTest(routeRuleForTest("v1-completions-path", pathMatchForTest("/ns/svc/v1/completions")))
		addition := gwapiv1.HTTPRouteRule{
			Name:    ptr.To(gwapiv1.SectionName("v1-model-routing")),
			Matches: []gwapiv1.HTTPRouteMatch{exactMatchForTest("/v1/embeddings")},
		}
		applyRouteRuleAdditions(spec, []gwapiv1.HTTPRouteRule{addition})
		require.Len(t, spec.Router.Route.HTTP.Spec.Rules, 1,
			"a match-only addition must not become a standalone rule with no backend")
	})
}

// A baseRef-selected config must extend the generated routes, not replace
// them: the Gateway API rules list merges atomically, so without the additive
// composition the text-generation rules the route preset generates would be
// wiped out by any config that carries route rules.
func TestCombineBaseRefsConfig_BaseRefRouteRulesAreAdditive(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	presetRules := []gwapiv1.HTTPRouteRule{
		routeRuleForTest("v1-completions-path", pathMatchForTest("/ns/svc/v1/completions")),
		routeRuleForTest("v1-model-routing", exactMatchForTest("/v1/completions")),
		routeRuleForTest("v1-catch-all-path", pathMatchForTest("/ns/svc")),
	}
	routePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterRouteName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(presetRules...),
	}
	templatePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configTemplateName,
			Namespace: constants.KServeNamespace,
		},
	}
	embeddingConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kserve-config-llm-embedding",
			Namespace: constants.KServeNamespace,
			Annotations: map[string]string{
				MergeAppendFieldsAnnotation: appendRouteRulesFieldPath,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					HTTP: &v1alpha2.HTTPRouteSpec{
						Spec: &gwapiv1.HTTPRouteSpec{
							Rules: []gwapiv1.HTTPRouteRule{
								routeRuleForTest("v1-embeddings-path", pathMatchForTest("/ns/svc/v1/embeddings")),
								{
									Name: ptr.To(gwapiv1.SectionName("v1-model-routing")),
									Matches: []gwapiv1.HTTPRouteMatch{
										exactMatchForTest("/v1/embeddings"),
									},
								},
							},
						},
					},
				},
			},
		},
	}

	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: embeddingConfig.Name}},
			Model:    v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client: fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(templatePreset, routePreset, embeddingConfig).
			Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}

	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
	require.NoError(t, err)
	require.NotNil(t, combined)

	rules := combined.Config.Spec.Router.Route.HTTP.Spec.Rules
	require.Equal(t, []string{
		"v1-completions-path",
		"v1-model-routing",
		"v1-embeddings-path",
		"v1-catch-all-path",
	}, ruleNamesForTest(rules),
		"the generated rules must survive and carry the addition before the catch-all")

	modelRouting := rules[1]
	require.Len(t, modelRouting.Matches, 2,
		"the match-only addition must land on the generated rule")
	assert.Equal(t, "/v1/embeddings", ptr.Deref(modelRouting.Matches[1].Path.Value, ""))
}

// Without MergeAppendFieldsAnnotation a baseRef config's route rules keep the
// default merge behavior: they replace the generated rules. Existing configs
// rely on that, so the annotation gates the additive path above.
func TestCombineBaseRefsConfig_RouteRulesReplaceWithoutAnnotation(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	presetRules := []gwapiv1.HTTPRouteRule{
		routeRuleForTest("v1-completions-path", pathMatchForTest("/ns/svc/v1/completions")),
		routeRuleForTest("v1-catch-all-path", pathMatchForTest("/ns/svc")),
	}
	routePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterRouteName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(presetRules...),
	}
	templatePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configTemplateName,
			Namespace: constants.KServeNamespace,
		},
	}
	replaceConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "custom-route-config",
			Namespace: constants.KServeNamespace,
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					HTTP: &v1alpha2.HTTPRouteSpec{
						Spec: &gwapiv1.HTTPRouteSpec{
							Rules: []gwapiv1.HTTPRouteRule{
								routeRuleForTest("custom-path", pathMatchForTest("/custom")),
							},
						},
					},
				},
			},
		},
	}
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: replaceConfig.Name}},
			Model:    v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
		},
	}

	run := func(t *testing.T, cfg *v1alpha2.LLMInferenceServiceConfig) []string {
		t.Helper()
		reconciler := &LLMISVCReconciler{
			Client: fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(templatePreset, routePreset, cfg).
				Build(),
			EventRecorder: record.NewFakeRecorder(10),
		}
		combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
		require.NoError(t, err)
		require.NotNil(t, combined)
		return ruleNamesForTest(combined.Config.Spec.Router.Route.HTTP.Spec.Rules)
	}

	t.Run("no annotation keeps replacement", func(t *testing.T) {
		names := run(t, replaceConfig)
		require.Equal(t, []string{"custom-path"}, names,
			"without the annotation the config's rules replace the generated rules")
	})

	t.Run("unsupported annotation entries keep replacement", func(t *testing.T) {
		unsupported := replaceConfig.DeepCopy()
		unsupported.Annotations = map[string]string{
			MergeAppendFieldsAnnotation: "template.containers.[name=main].args",
		}
		names := run(t, unsupported)
		require.Equal(t, []string{"custom-path"}, names,
			"entries other than the route-rules path are ignored, not implemented")
	})
}

// The last baseRef wins: a config replacing route rules discards the
// additions collected from earlier baseRefs.
func TestCombineBaseRefsConfig_LaterReplacingBaseRefDiscardsAdditions(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	routePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterRouteName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(
			routeRuleForTest("v1-completions-path", pathMatchForTest("/ns/svc/v1/completions")),
			routeRuleForTest("v1-catch-all-path", pathMatchForTest("/ns/svc")),
		),
	}
	templatePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configTemplateName,
			Namespace: constants.KServeNamespace,
		},
	}
	embeddingConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kserve-config-llm-embedding",
			Namespace: constants.KServeNamespace,
			Annotations: map[string]string{
				MergeAppendFieldsAnnotation: appendRouteRulesFieldPath,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					HTTP: &v1alpha2.HTTPRouteSpec{
						Spec: &gwapiv1.HTTPRouteSpec{
							Rules: []gwapiv1.HTTPRouteRule{
								routeRuleForTest("v1-embeddings-path", pathMatchForTest("/ns/svc/v1/embeddings")),
								{
									Name:    ptr.To(gwapiv1.SectionName("v1-model-routing")),
									Matches: []gwapiv1.HTTPRouteMatch{exactMatchForTest("/v1/embeddings")},
								},
							},
						},
					},
				},
			},
		},
	}
	customConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "custom-routes",
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(routeRuleForTest("custom-path", pathMatchForTest("/custom"))),
	}
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{
				{Name: embeddingConfig.Name},
				{Name: customConfig.Name},
			},
			Model: v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client: fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(templatePreset, routePreset, embeddingConfig, customConfig).
			Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}
	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
	require.NoError(t, err)
	require.NotNil(t, combined)

	names := ruleNamesForTest(combined.Config.Spec.Router.Route.HTTP.Spec.Rules)
	require.Equal(t, []string{"custom-path"}, names,
		"the later replacing baseRef wins; earlier additions are discarded")
}

// The controller selects the embedding EPPConfig through the version-aware
// default flow: a service pinning an llm-d-router older than the v1 config API
// gets no eppconfig ref at all and falls back to the built-in scheduler
// config, instead of receiving an EPPConfig it cannot parse.
func TestCombineBaseRefsConfig_LegacyRouterSkipsEmbeddingEPPConfig(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	templatePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configTemplateName,
			Namespace: constants.KServeNamespace,
		},
	}
	schedulerPreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterSchedulerName,
			Namespace: constants.KServeNamespace,
		},
	}
	routePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterRouteName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(routeRuleForTest("v1-catch-all-path", pathMatchForTest("/ns/svc"))),
	}
	eppConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterSchedulerEmbeddingEPPConfigName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *schedulerInlineSpecForTest(),
	}
	embeddingConfig := embeddingConfigForTest()
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: embeddingConfig.Name}},
			Model:    v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
			Router: &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Annotations: map[string]string{"app.kubernetes.io/version": "0.11.0"},
				},
			},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client: fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(templatePreset, schedulerPreset, routePreset, eppConfig, embeddingConfig).
			Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}
	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
	require.NoError(t, err, "a legacy router must fall back, not fail")
	require.NotNil(t, combined)
	require.Nil(t, combined.Config.Spec.Router.Scheduler.Config,
		"the embedding EPPConfig must not reach a router that cannot parse it")
}

// Embedding services with LoRA adapters receive the lora-affinity-scorer
// through the same default injection as every other LoRA service: the
// embedding EPPConfig is selected by the controller, so a user-supplied
// scheduler config still wins and suppresses the injection.
func TestCombineBaseRefsConfig_InjectsLoRAAffinityScorerIntoEmbeddingEPPConfig(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	templatePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configTemplateName,
			Namespace: constants.KServeNamespace,
		},
	}
	schedulerPreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterSchedulerName,
			Namespace: constants.KServeNamespace,
		},
	}
	routePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterRouteName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(routeRuleForTest("v1-catch-all-path", pathMatchForTest("/ns/svc"))),
	}
	eppConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterSchedulerEmbeddingEPPConfigName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *schedulerInlineSpecForTest(),
	}
	embeddingConfig := embeddingConfigForTest()
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: embeddingConfig.Name}},
			Model: v1alpha2.LLMModelSpec{
				Name: ptr.To("test-model"),
				LoRA: &v1alpha2.LoRASpec{
					Adapters: []v1alpha2.LLMModelSpec{{Name: ptr.To("adapter-a"), URI: apis.URL{Scheme: "hf", Host: "example", Path: "/adapter-a"}}},
				},
			},
			Router: &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Annotations: map[string]string{"app.kubernetes.io/version": "1.1.0"},
				},
			},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client: fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(templatePreset, schedulerPreset, routePreset, eppConfig, embeddingConfig).
			Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}
	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
	require.NoError(t, err)
	require.NotNil(t, combined)

	inline := combined.Config.Spec.Router.Scheduler.Config.Inline
	require.NotNil(t, inline)
	assert.Contains(t, string(inline.Raw), loraAffinityScorerPlugin)
}

// embeddingConfigForTest mirrors the shipped embedding preset: append-annotated
// route rules, no scheduler config (the controller selects the EPPConfig).
func embeddingConfigForTest() *v1alpha2.LLMInferenceServiceConfig {
	return &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kserve-config-llm-embedding",
			Namespace: constants.KServeNamespace,
			Annotations: map[string]string{
				MergeAppendFieldsAnnotation: appendRouteRulesFieldPath,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					HTTP: &v1alpha2.HTTPRouteSpec{
						Spec: &gwapiv1.HTTPRouteSpec{
							Rules: []gwapiv1.HTTPRouteRule{
								routeRuleForTest("v1-embeddings-path", pathMatchForTest("/ns/svc/v1/embeddings")),
							},
						},
					},
				},
			},
		},
	}
}

// schedulerInlineSpecForTest mirrors the embedding EPPConfig preset.
func schedulerInlineSpecForTest() *v1alpha2.LLMInferenceServiceSpec {
	schedulerInline := `{
		"apiVersion": "llm-d.ai/v1",
		"kind": "EndpointPickerConfig",
		"plugins": [
			{"type": "active-request-scorer"},
			{"type": "max-score-picker"}
		],
		"schedulingProfiles": [
			{"name": "default", "plugins": [{"pluginRef": "active-request-scorer"}, {"pluginRef": "max-score-picker"}]}
		]
	}`
	return &v1alpha2.LLMInferenceServiceSpec{
		Router: &v1alpha2.RouterSpec{
			Scheduler: &v1alpha2.SchedulerSpec{
				Config: &v1alpha2.SchedulerConfigSpec{
					Inline: &runtime.RawExtension{Raw: []byte(schedulerInline)},
				},
			},
		},
	}
}

// The service spec is the top merge layer: when it sets route rules it owns
// the route, and baseRef rules must not be added back on top of it.
func TestCombineBaseRefsConfig_ServiceRouteRulesWinOverBaseRefAdditions(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	routePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterRouteName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(routeRuleForTest("v1-completions-path", pathMatchForTest("/ns/svc/v1/completions"))),
	}
	templatePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configTemplateName,
			Namespace: constants.KServeNamespace,
		},
	}
	embeddingConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kserve-config-llm-embedding",
			Namespace: constants.KServeNamespace,
			Annotations: map[string]string{
				MergeAppendFieldsAnnotation: appendRouteRulesFieldPath,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					HTTP: &v1alpha2.HTTPRouteSpec{
						Spec: &gwapiv1.HTTPRouteSpec{
							Rules: []gwapiv1.HTTPRouteRule{
								routeRuleForTest("v1-embeddings-path", pathMatchForTest("/ns/svc/v1/embeddings")),
								{
									Name: ptr.To(gwapiv1.SectionName("v1-model-routing")),
									Matches: []gwapiv1.HTTPRouteMatch{
										exactMatchForTest("/v1/embeddings"),
									},
								},
							},
						},
					},
				},
			},
		},
	}
	serviceRules := []gwapiv1.HTTPRouteRule{
		routeRuleForTest("my-own-rule", pathMatchForTest("/ns/svc/custom")),
	}

	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: embeddingConfig.Name}},
			Model:    v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					HTTP: &v1alpha2.HTTPRouteSpec{
						Spec: &gwapiv1.HTTPRouteSpec{Rules: serviceRules},
					},
				},
			},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client: fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(templatePreset, routePreset, embeddingConfig).
			Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}

	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
	require.NoError(t, err)
	require.NotNil(t, combined)

	rules := combined.Config.Spec.Router.Route.HTTP.Spec.Rules
	require.Equal(t, []string{"my-own-rule"}, ruleNamesForTest(rules),
		"the service's own rules must fully own the route; baseRef rules stay out")
}

// reconcileBaseRefs dry-runs the merged spec against the CRD, which caps route
// rules at 16, and the route preset uses all of them. The merged spec must
// already be the stripped set that gets rendered, or every embedding service
// fails validation with InvalidRenderedConfig before deploying.
func TestCombineBaseRefsConfig_StripsOmniRulesBeforeDryRunValidation(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	presetRules := []gwapiv1.HTTPRouteRule{
		routeRuleForTest("v1-completions-path", pathMatchForTest("/ns/svc/v1/completions")),
		routeRuleForTest("v1-audio-path", pathMatchForTest("/ns/svc/v1/audio")),
		routeRuleForTest("v1-images-path", pathMatchForTest("/ns/svc/v1/images")),
		routeRuleForTest("v1-model-routing", exactMatchForTest("/v1/completions"), exactMatchForTest("/v1/audio/speech")),
		routeRuleForTest("v1-audio-publisher-path", pathMatchForTest("/publishers/ns/models/m/v1/audio")),
		routeRuleForTest("v1-images-publisher-path", pathMatchForTest("/publishers/ns/models/m/v1/images")),
		routeRuleForTest("v1-publisher-path-catch-all", pathMatchForTest("/publishers/ns/models/m")),
		routeRuleForTest("v1-catch-all-path", pathMatchForTest("/ns/svc")),
		routeRuleForTest("v1-catch-all-model-routing"),
	}
	routePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterRouteName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(presetRules...),
	}
	templatePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configTemplateName,
			Namespace: constants.KServeNamespace,
		},
	}
	embeddingConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kserve-config-llm-embedding",
			Namespace: constants.KServeNamespace,
			Annotations: map[string]string{
				MergeAppendFieldsAnnotation: appendRouteRulesFieldPath,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					HTTP: &v1alpha2.HTTPRouteSpec{
						Spec: &gwapiv1.HTTPRouteSpec{
							Rules: []gwapiv1.HTTPRouteRule{
								routeRuleForTest("v1-embeddings-path", pathMatchForTest("/ns/svc/v1/embeddings")),
							},
						},
					},
				},
			},
		},
	}

	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: embeddingConfig.Name}},
			Model:    v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client: fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(templatePreset, routePreset, embeddingConfig).
			Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}

	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
	require.NoError(t, err)
	require.NotNil(t, combined)

	rules := combined.Config.Spec.Router.Route.HTTP.Spec.Rules
	require.LessOrEqual(t, len(rules), 16, "the merged spec must pass CRD validation")
	names := ruleNamesForTest(rules)
	require.NotContains(t, names, "v1-audio-path", "omni rules must be stripped before validation")
	require.NotContains(t, names, "v1-images-path", "omni rules must be stripped before validation")
	require.Contains(t, names, "v1-embeddings-path")
	require.Contains(t, names, "v1-catch-all-path")
	require.Len(t, rules[1].Matches, 1,
		"the modality match must be pruned from the consolidated model-routing rule")
}

// The embedding preset and the route preset must compose into a route the
// HTTPRoute CRD accepts. Mirror the controller: append the additions, then
// strip the omni rules, and stay within the Gateway API caps (16 rules, 128
// matches). combineBaseRefsConfig applies the same strip, because the CRD
// validates the merged spec before the route is rendered.
func TestEmbeddingPresetComposesWithinGatewayAPICaps(t *testing.T) {
	readPreset := func(file string) *v1alpha2.LLMInferenceServiceConfig {
		path := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig", file)
		data, err := os.ReadFile(filepath.Clean(path))
		require.NoError(t, err)
		preset := &v1alpha2.LLMInferenceServiceConfig{}
		require.NoError(t, yaml.Unmarshal(data, preset))
		return preset
	}
	routePreset := readPreset("config-llm-router-route.yaml")
	embeddingPreset := readPreset("config-llm-embedding.yaml")

	spec := routeSpecForTest(routePreset.Spec.Router.Route.HTTP.Spec.Rules...)
	applyRouteRuleAdditions(spec, embeddingPreset.Spec.Router.Route.HTTP.Spec.Rules)
	rules := stripModalityRouteRules(spec.Router.Route.HTTP.Spec.Rules)

	require.LessOrEqual(t, len(rules), 16, "HTTPRoute rules exceed Gateway API max")
	total := 0
	for _, r := range rules {
		require.LessOrEqual(t, len(r.Matches), 64, "rule %q matches exceed Gateway API max", routeRuleName(r))
		total += len(r.Matches)
	}
	require.LessOrEqual(t, total, 128, "HTTPRoute total matches exceed Gateway API max")

	names := ruleNamesForTest(rules)
	require.Contains(t, names, "v1-completions-path", "text-generation routes must be preserved")
	require.Contains(t, names, "v1-catch-all-path", "the shared catch-alls must be preserved")
	require.Contains(t, names, "v1-embeddings-path")
	require.Contains(t, names, "v1-embeddings-publisher-path")
	require.Less(t, indexOfForTest(names, "v1-embeddings-path"), indexOfForTest(names, "v1-catch-all-path"),
		"the embeddings path rule must precede the catch-all")
}

func indexOfForTest(names []string, want string) int {
	for i, n := range names {
		if n == want {
			return i
		}
	}
	return -1
}

// loadShippedPresetsForTest reads every preset shipped in config/llmisvcconfig.
// Tests that use it fail when the shipped files drift from what the controller
// does with them, which fixture-based tests cannot catch.
func loadShippedPresetsForTest(t *testing.T) []client.Object {
	t.Helper()
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	entries, err := os.ReadDir(presetsDir)
	require.NoError(t, err)
	objs := make([]client.Object, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		data, err := os.ReadFile(filepath.Clean(filepath.Join(presetsDir, e.Name())))
		require.NoError(t, err, e.Name())
		preset := &v1alpha2.LLMInferenceServiceConfig{}
		require.NoError(t, yaml.Unmarshal(data, preset), e.Name())
		preset.Namespace = constants.KServeNamespace
		objs = append(objs, preset)
	}
	require.NotEmpty(t, objs)
	return objs
}

// TestCombineBaseRefsConfig_EmbeddingPresetShippedFiles runs the real presets
// through combineBaseRefsConfig, so removing the merge-append annotation, the
// pooling-runner injection, or the embedding EPPConfig selection fails here.
func TestCombineBaseRefsConfig_EmbeddingPresetShippedFiles(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: "kserve-config-llm-embedding"}},
			Model:    v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
			Router: &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Annotations: map[string]string{"app.kubernetes.io/version": "1.1.0"},
				},
			},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client:        fake.NewClientBuilder().WithScheme(scheme).WithObjects(loadShippedPresetsForTest(t)...).Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}
	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
	require.NoError(t, err)
	require.NotNil(t, combined)

	rules := combined.Config.Spec.Router.Route.HTTP.Spec.Rules
	names := ruleNamesForTest(rules)
	require.Contains(t, names, "v1-completions-path", "the generated routes must survive")
	require.Contains(t, names, "v1-catch-all-path", "the shared catch-alls must survive")
	require.Contains(t, names, "v1-embeddings-path", "the embedding additions must compose in")
	require.Less(t, indexOfForTest(names, "v1-embeddings-path"), indexOfForTest(names, "v1-catch-all-path"),
		"the embeddings path rule must precede the catch-all")
	require.LessOrEqual(t, len(rules), 16, "HTTPRoute rules exceed Gateway API max")

	main := utils.GetContainerWithName(combined.Config.Spec.Template, "main")
	require.NotNil(t, main)
	require.Contains(t, main.Args, "--runner")
	require.Contains(t, main.Args, "pooling", "vLLM must run the pooling runner")

	require.NotNil(t, combined.Config.Spec.Router.Scheduler.Config)
	require.NotNil(t, combined.Config.Spec.Router.Scheduler.Config.Inline)
	assert.Contains(t, string(combined.Config.Spec.Router.Scheduler.Config.Inline.Raw), "active-request-scorer",
		"the embedding EPPConfig must be selected")
}

// The embedding preset requires the vLLM runtime: SGLang has no pooling runner
// and the omni runtime cannot fit the preset's route additions.
func TestCombineBaseRefsConfig_RejectsEmbeddingPresetOnNonVLLMRuntime(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	for _, runtimeName := range []string{SGLangServingRuntimeName, OmniServingRuntimeName} {
		t.Run(runtimeName, func(t *testing.T) {
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					BaseRefs: []corev1.LocalObjectReference{{Name: "kserve-config-llm-embedding"}},
					Model:    v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
					Runtime:  ptr.To(runtimeName),
				},
			}
			reconciler := &LLMISVCReconciler{
				Client:        fake.NewClientBuilder().WithScheme(scheme).WithObjects(loadShippedPresetsForTest(t)...).Build(),
				EventRecorder: record.NewFakeRecorder(10),
			}
			_, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "requires the vLLM runtime")
		})
	}
}

// An annotated config that carries no route at all must not panic when the
// service owns custom route refs; there is simply nothing to drop.
func TestCombineBaseRefsConfig_RouteRefsWithRoutelessAnnotatedConfig(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	templatePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configTemplateName,
			Namespace: constants.KServeNamespace,
		},
	}
	routePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterRouteName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(routeRuleForTest("v1-catch-all-path", pathMatchForTest("/ns/svc"))),
	}
	// Declares append semantics but ships only a workload template, no route.
	routelessConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "annotated-no-route",
			Namespace: constants.KServeNamespace,
			Annotations: map[string]string{
				MergeAppendFieldsAnnotation: appendRouteRulesFieldPath,
			},
		},
	}
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: routelessConfig.Name}},
			Model:    v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					HTTP: &v1alpha2.HTTPRouteSpec{
						Refs: []corev1.LocalObjectReference{{Name: "my-route"}},
					},
				},
			},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client: fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(templatePreset, routePreset, routelessConfig).
			Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}
	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
	require.NoError(t, err, "a routeless annotated config must reconcile cleanly")
	require.NotNil(t, combined)
}

// Route refs from any baseRef layer own the route like service-level refs do:
// the well-known route preset is skipped, and the embedding preset's inline
// spec must not survive beside them.
func TestCombineBaseRefsConfig_BaseRefRouteRefsOwnTheRoute(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	templatePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configTemplateName,
			Namespace: constants.KServeNamespace,
		},
	}
	routePreset := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      configRouterRouteName,
			Namespace: constants.KServeNamespace,
		},
		Spec: *routeSpecForTest(routeRuleForTest("v1-catch-all-path", pathMatchForTest("/ns/svc"))),
	}
	embeddingConfig := embeddingConfigForTest()
	refsConfig := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "external-routes",
			Namespace: constants.KServeNamespace,
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					HTTP: &v1alpha2.HTTPRouteSpec{
						Refs: []corev1.LocalObjectReference{{Name: "my-route"}},
					},
				},
			},
		},
	}
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{
				{Name: embeddingConfig.Name},
				{Name: refsConfig.Name},
			},
			Model: v1alpha2.LLMModelSpec{Name: ptr.To("test-model")},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client: fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(templatePreset, routePreset, embeddingConfig, refsConfig).
			Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}
	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{})
	require.NoError(t, err, "refs and an inline route spec must not both survive the merge")
	require.NotNil(t, combined)

	http := combined.Config.Spec.Router.Route.HTTP
	require.NotEmpty(t, http.Refs, "the inherited route refs must survive")
	require.False(t, http.HasSpec(),
		"the embedding preset's inline spec must not coexist with the refs")
}
