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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	kservetesting "github.com/kserve/kserve/pkg/testing"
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
