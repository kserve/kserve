/*
Copyright 2025 The KServe Authors.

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
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

const headerName = "X-Gateway-Model-Name"

func exactPathWithHeaderMatch(path, headerValue string) gwapiv1.HTTPRouteMatch {
	return gwapiv1.HTTPRouteMatch{
		Path: &gwapiv1.HTTPPathMatch{
			Type:  ptr.To(gwapiv1.PathMatchExact),
			Value: ptr.To(path),
		},
		Headers: []gwapiv1.HTTPHeaderMatch{
			{
				Type:  ptr.To(gwapiv1.HeaderMatchExact),
				Name:  gwapiv1.HTTPHeaderName(headerName),
				Value: headerValue,
			},
		},
	}
}

func headerOnlyMatch(headerValue string) gwapiv1.HTTPRouteMatch {
	return gwapiv1.HTTPRouteMatch{
		Headers: []gwapiv1.HTTPHeaderMatch{
			{
				Type:  ptr.To(gwapiv1.HeaderMatchExact),
				Name:  gwapiv1.HTTPHeaderName(headerName),
				Value: headerValue,
			},
		},
	}
}

func pathPrefixMatch(path string) gwapiv1.HTTPRouteMatch {
	return gwapiv1.HTTPRouteMatch{
		Path: &gwapiv1.HTTPPathMatch{
			Type:  ptr.To(gwapiv1.PathMatchPathPrefix),
			Value: ptr.To(path),
		},
	}
}

func ruleWithMatches(matches ...gwapiv1.HTTPRouteMatch) gwapiv1.HTTPRouteRule {
	return gwapiv1.HTTPRouteRule{Matches: matches}
}

func namedRuleWithMatches(name string, matches ...gwapiv1.HTTPRouteMatch) gwapiv1.HTTPRouteRule {
	return gwapiv1.HTTPRouteRule{
		Name:    ptr.To(gwapiv1.SectionName(name)),
		Matches: matches,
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

// TestSplitAudioModelRoutingPreservesSevenAdapterBudget guards the
// whole-route match cap: expanding audio matches for a seven-adapter
// non-omni service would render 132 matches against the 128 cap. The audio
// expansion yields when the projection does not fit; adapter-named audio
// requests then fall to the catch-all Service route, which still serves
// them.
func TestSplitAudioModelRoutingPreservesSevenAdapterBudget(t *testing.T) {
	const base = "publishers/ns/models/base-model"
	textMatches := []gwapiv1.HTTPRouteMatch{
		exactPathWithHeaderMatch("/v1/completions", base),
		exactPathWithHeaderMatch("/v1/completions/", base),
		exactPathWithHeaderMatch("/v1/chat/completions", base),
		exactPathWithHeaderMatch("/v1/chat/completions/", base),
		exactPathWithHeaderMatch("/v1/responses", base),
		exactPathWithHeaderMatch("/v1/responses/", base),
		exactPathWithHeaderMatch("/v1/messages", base),
		exactPathWithHeaderMatch("/v1/messages/", base),
	}
	audioMatches := []gwapiv1.HTTPRouteMatch{
		exactPathWithHeaderMatch("/v1/audio/speech", base),
		exactPathWithHeaderMatch("/v1/audio/speech/", base),
		exactPathWithHeaderMatch("/v1/audio/transcriptions", base),
		exactPathWithHeaderMatch("/v1/audio/transcriptions/", base),
		exactPathWithHeaderMatch("/v1/audio/translations", base),
		exactPathWithHeaderMatch("/v1/audio/translations/", base),
	}

	render := func(adapters int) []gwapiv1.HTTPRouteRule {
		rules := []gwapiv1.HTTPRouteRule{
			namedRuleWithMatches("v1-completions-path", pathPrefixMatch("/ns/svc/v1/completions")),
			namedRuleWithMatches("v1-chat-completions-path", pathPrefixMatch("/ns/svc/v1/chat/completions")),
			namedRuleWithMatches("v1-responses-path", pathPrefixMatch("/ns/svc/v1/responses")),
			namedRuleWithMatches("v1-messages-path", pathPrefixMatch("/ns/svc/v1/messages")),
			namedRuleWithMatches("v1-audio-path", pathPrefixMatch("/ns/svc/v1/audio")),
			namedRuleWithMatches("v1-completions-publisher-path", pathPrefixMatch("/publishers/ns/models/m/v1/completions")),
			namedRuleWithMatches("v1-chat-completions-publisher-path", pathPrefixMatch("/publishers/ns/models/m/v1/chat/completions")),
			namedRuleWithMatches("v1-responses-publisher-path", pathPrefixMatch("/publishers/ns/models/m/v1/responses")),
			namedRuleWithMatches("v1-messages-publisher-path", pathPrefixMatch("/publishers/ns/models/m/v1/messages")),
			namedRuleWithMatches("v1-audio-publisher-path", pathPrefixMatch("/publishers/ns/models/m/v1/audio")),
			namedRuleWithMatches("v1-publisher-path-catch-all", pathPrefixMatch("/publishers/ns/models/m")),
			namedRuleWithMatches("v1-catch-all-path", pathPrefixMatch("/ns/svc")),
			namedRuleWithMatches("v1-catch-all-model-routing", headerOnlyMatch(base)),
			namedRuleWithMatches("v1-model-routing", append(slices.Clone(textMatches), audioMatches...)...),
		}
		rules = splitAudioModelRouting(rules)
		lora := make([]v1alpha2.LLMModelSpec, adapters)
		for i := range lora {
			lora[i] = v1alpha2.LLMModelSpec{Name: ptr.To(fmt.Sprintf("adapter-%d", i))}
		}
		expandLoRAAdapterMatches(rules, "ns", lora, headerName, false)
		return rules
	}

	ruleMatches := func(rules []gwapiv1.HTTPRouteRule, name string) int {
		for i := range rules {
			if ptr.Deref(rules[i].Name, "") == gwapiv1.SectionName(name) {
				return len(rules[i].Matches)
			}
		}
		return -1
	}
	totalMatches := func(rules []gwapiv1.HTTPRouteRule) int {
		total := 0
		for i := range rules {
			total += len(rules[i].Matches)
		}
		return total
	}

	t.Run("split shape", func(t *testing.T) {
		rules := splitAudioModelRouting([]gwapiv1.HTTPRouteRule{
			namedRuleWithMatches("v1-model-routing", append(slices.Clone(textMatches), audioMatches...)...),
		})
		require.Len(t, rules, 2, "the audio rule is appended after the consolidated rule")
		assert.Equal(t, "v1-model-routing", string(ptr.Deref(rules[0].Name, "")))
		assert.Equal(t, "v1-audio-model-routing", string(ptr.Deref(rules[1].Name, "")))
		assert.Equal(t, textMatches, rules[0].Matches)
		assert.Equal(t, audioMatches, rules[1].Matches)
		assert.Equal(t, rules[0].BackendRefs, rules[1].BackendRefs, "the audio rule targets the same pool")
	})

	t.Run("six adapters expand the audio rule within the cap", func(t *testing.T) {
		rules := render(6)
		assert.Equal(t, 56, ruleMatches(rules, "v1-model-routing"), "8 base + 8 x 6")
		assert.Equal(t, 42, ruleMatches(rules, "v1-audio-model-routing"), "6 base + 6 x 6")
		assert.LessOrEqual(t, totalMatches(rules), 128, "whole-route match cap")
	})

	t.Run("seven adapters skip the audio expansion to fit the cap", func(t *testing.T) {
		rules := render(7)
		assert.Equal(t, 64, ruleMatches(rules, "v1-model-routing"), "8 base + 8 x 7, exactly at the per-rule cap")
		assert.Equal(t, 6, ruleMatches(rules, "v1-audio-model-routing"), "audio stays base-only")
		total := totalMatches(rules)
		assert.LessOrEqual(t, total, 128, "whole-route match cap")
		assert.Equal(t, 90, total, "27 base + (8 + 1) x 7 expanded matches")
	})
}

func TestSplitAudioModelRoutingNoops(t *testing.T) {
	t.Run("no consolidated rule", func(t *testing.T) {
		rules := []gwapiv1.HTTPRouteRule{namedRuleWithMatches("custom", exactPathWithHeaderMatch("/v1/audio/speech", "publishers/ns/models/base-model"))}
		got := splitAudioModelRouting(rules)
		require.Len(t, got, 1)
		assert.Equal(t, rules, got)
	})

	t.Run("no audio matches", func(t *testing.T) {
		rules := []gwapiv1.HTTPRouteRule{
			namedRuleWithMatches("v1-model-routing", exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model")),
		}
		got := splitAudioModelRouting(rules)
		require.Len(t, got, 1)
		assert.Equal(t, rules, got)
	})

	t.Run("audio-only consolidated rule keeps its matches", func(t *testing.T) {
		// Splitting would leave the consolidated rule matchless, and a rule
		// with no matches catches every request.
		audioOnly := []gwapiv1.HTTPRouteMatch{
			exactPathWithHeaderMatch("/v1/audio/speech", "publishers/ns/models/base-model"),
			exactPathWithHeaderMatch("/v1/audio/transcriptions", "publishers/ns/models/base-model"),
		}
		rules := []gwapiv1.HTTPRouteRule{namedRuleWithMatches("v1-model-routing", audioOnly...)}
		got := splitAudioModelRouting(rules)
		require.Len(t, got, 1)
		assert.Equal(t, rules, got)
	})

	t.Run("no room for the extra rule", func(t *testing.T) {
		// The split adds a rule; a 17th fails the Gateway API rule cap.
		var rules []gwapiv1.HTTPRouteRule //nolint:prealloc // grows to 16 alongside named entries
		for i := range 15 {
			rules = append(rules, namedRuleWithMatches(fmt.Sprintf("filler-%d", i), pathPrefixMatch(fmt.Sprintf("/ns/svc/%d", i))))
		}
		rules = append(rules, namedRuleWithMatches("v1-model-routing",
			exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
			exactPathWithHeaderMatch("/v1/audio/speech", "publishers/ns/models/base-model"),
		))
		require.Len(t, rules, 16)
		got := splitAudioModelRouting(rules)
		assert.Equal(t, rules, got)
	})
}

func TestExpandLoRAAdapterMatches(t *testing.T) {
	adapters := []v1alpha2.LLMModelSpec{
		{Name: ptr.To("adapter-a")},
		{Name: ptr.To("adapter-b")},
	}

	tests := []struct {
		name       string
		rules      []gwapiv1.HTTPRouteRule
		namespace  string
		adapters   []v1alpha2.LLMModelSpec
		headerName string
		omni       bool
		wantFn     func(t *testing.T, rules []gwapiv1.HTTPRouteRule)
	}{
		{
			name: "expands model-routing matches for each adapter",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/completions/", "publishers/ns/models/base-model"),
				),
			},
			namespace:  "ns",
			adapters:   adapters,
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				// 2 base matches + 2 matches × 2 adapters = 6 total
				// Order: base matches first, then for each base match: adapter-a, adapter-b
				assert.Len(t, rules[0].Matches, 6)
				// match[0] /v1/completions adapter-a (from base match 0)
				assert.Equal(t, "publishers/ns/models/adapter-a", rules[0].Matches[2].Headers[0].Value)
				assert.Equal(t, "/v1/completions", *rules[0].Matches[2].Path.Value)
				// match[1] /v1/completions adapter-b (from base match 0)
				assert.Equal(t, "publishers/ns/models/adapter-b", rules[0].Matches[3].Headers[0].Value)
				assert.Equal(t, "/v1/completions", *rules[0].Matches[3].Path.Value)
				// match[2] /v1/completions/ adapter-a (from base match 1)
				assert.Equal(t, "publishers/ns/models/adapter-a", rules[0].Matches[4].Headers[0].Value)
				assert.Equal(t, "/v1/completions/", *rules[0].Matches[4].Path.Value)
				// match[3] /v1/completions/ adapter-b (from base match 1)
				assert.Equal(t, "publishers/ns/models/adapter-b", rules[0].Matches[5].Headers[0].Value)
				assert.Equal(t, "/v1/completions/", *rules[0].Matches[5].Path.Value)
			},
		},
		{
			name: "no adapters - rules unchanged",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
				),
			},
			namespace:  "ns",
			adapters:   nil,
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				assert.Len(t, rules[0].Matches, 1)
			},
		},
		{
			name: "empty header name - rules unchanged",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
				),
			},
			namespace:  "ns",
			adapters:   adapters,
			headerName: "",
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				assert.Len(t, rules[0].Matches, 1)
			},
		},
		{
			name: "path-only rules are untouched",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(pathPrefixMatch("/ns/name/v1/completions")),
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
				),
			},
			namespace:  "ns",
			adapters:   adapters,
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				assert.Len(t, rules[0].Matches, 1, "path-only rule should be untouched")
				assert.Len(t, rules[1].Matches, 3, "model-routing rule should be expanded")
			},
		},
		{
			name: "catch-all header-only match gets adapter copies",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					headerOnlyMatch("publishers/ns/models/base-model"),
				),
			},
			namespace:  "ns",
			adapters:   adapters,
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				// 1 base + 2 adapters = 3
				assert.Len(t, rules[0].Matches, 3)
				assert.Equal(t, "publishers/ns/models/adapter-a", rules[0].Matches[1].Headers[0].Value)
				assert.Equal(t, "publishers/ns/models/adapter-b", rules[0].Matches[2].Headers[0].Value)
			},
		},
		{
			name: "adapter with nil name is skipped",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
				),
			},
			namespace: "ns",
			adapters: []v1alpha2.LLMModelSpec{
				{Name: nil},
				{Name: ptr.To("valid-adapter")},
			},
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				// 1 base + 1 valid adapter = 2
				assert.Len(t, rules[0].Matches, 2)
				assert.Equal(t, "publishers/ns/models/valid-adapter", rules[0].Matches[1].Headers[0].Value)
			},
		},
		{
			name: "expands consolidated model-routing rule with all endpoints",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/completions/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/chat/completions", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/chat/completions/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/responses", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/responses/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/messages", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/messages/", "publishers/ns/models/base-model"),
				),
			},
			namespace:  "ns",
			adapters:   adapters,
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				// 8 base matches + 8 matches x 2 adapters = 24 total
				assert.Len(t, rules[0].Matches, 24)
				for i, adapter := range []string{"adapter-a", "adapter-b"} {
					for j, path := range []string{
						"/v1/completions", "/v1/completions/",
						"/v1/chat/completions", "/v1/chat/completions/",
						"/v1/responses", "/v1/responses/",
						"/v1/messages", "/v1/messages/",
					} {
						idx := 8 + i + j*2
						m := rules[0].Matches[idx]
						assert.Equal(t, "publishers/ns/models/"+adapter, m.Headers[0].Value,
							"match[%d] adapter header", idx)
						assert.Equal(t, path, *m.Path.Value,
							"match[%d] path", idx)
					}
				}
			},
		},
		{
			name: "uses correct namespace in header value",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/prod/models/base-model"),
				),
			},
			namespace:  "prod",
			adapters:   []v1alpha2.LLMModelSpec{{Name: ptr.To("lora-1")}},
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				assert.Equal(t, "publishers/prod/models/lora-1", rules[0].Matches[1].Headers[0].Value)
			},
		},
		{
			name: "adapter order is stable regardless of input order",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
				),
			},
			namespace: "ns",
			adapters: []v1alpha2.LLMModelSpec{
				{Name: ptr.To("zebra")},
				{Name: ptr.To("alpha")},
			},
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				assert.Len(t, rules[0].Matches, 3)
				assert.Equal(t, "publishers/ns/models/alpha", rules[0].Matches[1].Headers[0].Value)
				assert.Equal(t, "publishers/ns/models/zebra", rules[0].Matches[2].Headers[0].Value)
			},
		},
		{
			// Regression for the per-rule match cap (64): duplicating the ten
			// modality matches per adapter pushed a three-adapter omni rule
			// to 72. The omni runtime never applies an adapter by model name,
			// so only text matches expand: 18 base + 8 x 3 adapters = 42.
			name: "three adapters keep omni modality matches out of the expansion",
			omni: true,
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/completions/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/chat/completions", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/chat/completions/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/responses", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/responses/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/messages", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/messages/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/audio/speech", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/audio/speech/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/audio/transcriptions", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/audio/transcriptions/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/audio/translations", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/audio/translations/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/images/generations", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/images/generations/", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/images/edits", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/images/edits/", "publishers/ns/models/base-model"),
				),
			},
			namespace: "ns",
			adapters: []v1alpha2.LLMModelSpec{
				{Name: ptr.To("adapter-1")},
				{Name: ptr.To("adapter-2")},
				{Name: ptr.To("adapter-3")},
			},
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				assert.Len(t, rules[0].Matches, 42,
					"18 base + 8 text matches x 3 adapters; modality must not expand")
				baseModality, adapterModality := 0, 0
				for _, m := range rules[0].Matches {
					if !isModalityRoutingMatchPath(*m.Path.Value) {
						continue
					}
					if m.Headers[0].Value == "publishers/ns/models/base-model" {
						baseModality++
					} else {
						adapterModality++
					}
				}
				assert.Equal(t, 10, baseModality, "base modality matches stay")
				assert.Zero(t, adapterModality, "modality must stay base-model only")
			},
		},
		{
			// Mainline vLLM resolves Whisper adapters on the transcriptions and
			// translations endpoints, so non-omni audio matches expand like
			// text; images stay out everywhere.
			name: "audio matches expand for non-omni runtimes",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/v1/completions", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/audio/speech", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/images/generations", "publishers/ns/models/base-model"),
				),
			},
			namespace:  "ns",
			adapters:   adapters,
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				// text + audio expand (2 x 2 adapters), images stay base-only.
				assert.Len(t, rules[0].Matches, 7)
				baseImages, adapterAudio := 0, 0
				for _, m := range rules[0].Matches {
					path := ptr.Deref(m.Path.Value, "")
					value := m.Headers[0].Value
					if strings.HasPrefix(path, "/v1/images/") && value == "publishers/ns/models/base-model" {
						baseImages++
					}
					if strings.HasPrefix(path, "/v1/audio/") && value != "publishers/ns/models/base-model" {
						adapterAudio++
					}
				}
				assert.Equal(t, 1, baseImages, "images must stay base-model only")
				assert.Equal(t, 2, adapterAudio, "audio gains per-adapter copies")
			},
		},
		{
			// isModalityRoutingMatchPath must not catch paths that merely end
			// in a modality prefix: only the canonical /v1/audio/... and
			// /v1/images/... forms skip expansion.
			name: "suffix-lookalike path with a routing header still expands",
			rules: []gwapiv1.HTTPRouteRule{
				ruleWithMatches(
					exactPathWithHeaderMatch("/custom/v1/images", "publishers/ns/models/base-model"),
					exactPathWithHeaderMatch("/v1/images/edits", "publishers/ns/models/base-model"),
				),
			},
			namespace:  "ns",
			adapters:   adapters,
			headerName: headerName,
			wantFn: func(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
				// Custom path: 1 base + 2 adapter copies. Modality: base only.
				assert.Len(t, rules[0].Matches, 4)
				assert.Equal(t, "/custom/v1/images", *rules[0].Matches[2].Path.Value)
				assert.Equal(t, "publishers/ns/models/adapter-a", rules[0].Matches[2].Headers[0].Value)
				assert.Equal(t, "/custom/v1/images", *rules[0].Matches[3].Path.Value)
				assert.Equal(t, "publishers/ns/models/adapter-b", rules[0].Matches[3].Headers[0].Value)
				assert.Equal(t, "publishers/ns/models/base-model", rules[0].Matches[1].Headers[0].Value,
					"the modality match must stay base-model only")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expandLoRAAdapterMatches(tt.rules, tt.namespace, tt.adapters, tt.headerName, tt.omni)
			tt.wantFn(t, tt.rules)
		})
	}
}
