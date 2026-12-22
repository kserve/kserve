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
	"testing"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/constants"
)

func TestSemanticHTTPRouteIsEqual_Labels(t *testing.T) {
	baseLabels := map[string]string{
		constants.KubernetesComponentLabelKey: constants.LLMComponentRouter,
		constants.KubernetesAppNameLabelKey:   "my-llm",
		constants.KubernetesPartOfLabelKey:    constants.LLMInferenceServicePartOfValue,
	}

	withGroup := func(labels map[string]string, group string) map[string]string {
		out := make(map[string]string, len(labels)+1)
		for k, v := range labels {
			out[k] = v
		}
		out[constants.LLMRoutingGroupLabelKey] = group
		return out
	}

	withExtra := func(labels map[string]string, key, val string) map[string]string {
		out := make(map[string]string, len(labels)+1)
		for k, v := range labels {
			out[k] = v
		}
		out[key] = val
		return out
	}

	route := func(labels map[string]string) *gwapiv1.HTTPRoute {
		return &gwapiv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{Labels: labels},
		}
	}

	tests := []struct {
		name     string
		expected *gwapiv1.HTTPRoute
		current  *gwapiv1.HTTPRoute
		wantEq   bool
	}{
		{
			name:     "extra non-controller label on current - no update",
			expected: route(baseLabels),
			current:  route(withExtra(baseLabels, "app.kubernetes.io/managed-by", "argocd")),
			wantEq:   true,
		},
		{
			name:     "stale routing-group on current, absent in expected - update",
			expected: route(baseLabels),
			current:  route(withGroup(baseLabels, "old-group")),
			wantEq:   false,
		},
		{
			name:     "routing-group value changed - update",
			expected: route(withGroup(baseLabels, "new-group")),
			current:  route(withGroup(baseLabels, "old-group")),
			wantEq:   false,
		},
		{
			name:     "expected has routing-group, current missing - update",
			expected: route(withGroup(baseLabels, "llama-70b")),
			current:  route(baseLabels),
			wantEq:   false,
		},
		{
			name:     "identical labels - no update",
			expected: route(withGroup(baseLabels, "llama-70b")),
			current:  route(withGroup(baseLabels, "llama-70b")),
			wantEq:   true,
		},
		{
			name:     "no labels on either - no update",
			expected: route(nil),
			current:  route(nil),
			wantEq:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantEq, semanticHTTPRouteIsEqual(tt.expected, tt.current))
		})
	}
}

func TestSemanticHTTPRouteIsEqual_GroupedRouteRules(t *testing.T) {
	groupLabels := map[string]string{
		constants.LLMRoutingGroupLabelKey: "llama-70b",
	}

	makeRule := func(path string, weight int32) gwapiv1.HTTPRouteRule {
		return gwapiv1.HTTPRouteRule{
			Matches: []gwapiv1.HTTPRouteMatch{
				{Path: &gwapiv1.HTTPPathMatch{Value: &path}},
			},
			BackendRefs: []gwapiv1.HTTPBackendRef{
				{BackendRef: gwapiv1.BackendRef{Weight: &weight}},
			},
		}
	}

	tests := []struct {
		name     string
		expected *gwapiv1.HTTPRoute
		current  *gwapiv1.HTTPRoute
		wantEq   bool
	}{
		{
			name: "grouped route - identical rules - no update",
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Labels: groupLabels},
				Spec:       gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{makeRule("/v1/chat", 9)}},
			},
			current: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Labels: groupLabels},
				Spec:       gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{makeRule("/v1/chat", 9)}},
			},
			wantEq: true,
		},
		{
			name: "grouped route - stale backendRef in current (extra rule) - update",
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Labels: groupLabels},
				Spec:       gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{makeRule("/v1/chat", 9)}},
			},
			current: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Labels: groupLabels},
				Spec: gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{
					makeRule("/v1/chat", 9),
					makeRule("/v1/chat", 1),
				}},
			},
			wantEq: false,
		},
		{
			name: "grouped route - weight changed - update",
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Labels: groupLabels},
				Spec:       gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{makeRule("/v1/chat", 5)}},
			},
			current: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Labels: groupLabels},
				Spec:       gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{makeRule("/v1/chat", 9)}},
			},
			wantEq: false,
		},
		{
			name: "non-grouped route - stale rule in current - update",
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{}},
				Spec:       gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{makeRule("/v1/chat", 9)}},
			},
			current: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{}},
				Spec: gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{
					makeRule("/v1/chat", 9),
					makeRule("/v1/chat", 1),
				}},
			},
			wantEq: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantEq, semanticHTTPRouteIsEqual(tt.expected, tt.current))
		})
	}
}

// TestSemanticHTTPRouteIsEqual_StaleAdapterMatches verifies that removing LoRA
// adapters makes routes with stale header matches unequal.
func TestSemanticHTTPRouteIsEqual_StaleAdapterMatches(t *testing.T) {
	const headerName = "X-Gateway-Model-Name"

	modelMatch := func(model string) gwapiv1.HTTPRouteMatch {
		return gwapiv1.HTTPRouteMatch{
			Headers: []gwapiv1.HTTPHeaderMatch{
				{Name: gwapiv1.HTTPHeaderName(headerName), Value: model},
			},
		}
	}

	route := func(matches ...gwapiv1.HTTPRouteMatch) *gwapiv1.HTTPRoute {
		return &gwapiv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{}},
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{{Matches: matches}},
			},
		}
	}

	base := modelMatch("publishers/default/models/base-model")
	adapterA := modelMatch("publishers/default/models/adapter-a")
	adapterB := modelMatch("publishers/default/models/adapter-b")

	tests := []struct {
		name     string
		expected *gwapiv1.HTTPRoute
		current  *gwapiv1.HTTPRoute
		wantEq   bool
	}{
		{
			name:     "all adapters removed - stale adapter matches - update",
			expected: route(base),
			current:  route(base, adapterA, adapterB),
			wantEq:   false,
		},
		{
			name:     "some adapters removed, desired list is a prefix - update",
			expected: route(base, adapterA),
			current:  route(base, adapterA, adapterB),
			wantEq:   false,
		},
		{
			name:     "adapters unchanged - no update",
			expected: route(base, adapterA, adapterB),
			current:  route(base, adapterA, adapterB),
			wantEq:   true,
		},
		{
			name:     "adapter added - update",
			expected: route(base, adapterA, adapterB),
			current:  route(base, adapterA),
			wantEq:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantEq, semanticHTTPRouteIsEqual(tt.expected, tt.current))
		})
	}
}

func TestSemanticHTTPRouteIsEqual_SpecRemovals(t *testing.T) {
	plain := gwapiv1.ParentReference{Name: "gw-a", Namespace: ptr.To(gwapiv1.Namespace("infra"))}
	sectioned := *plain.DeepCopy()
	sectioned.SectionName = ptr.To(gwapiv1.SectionName("https"))
	other := gwapiv1.ParentReference{Name: "gw-b"}

	route := func(hostnames []gwapiv1.Hostname, parents ...gwapiv1.ParentReference) *gwapiv1.HTTPRoute {
		return &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				CommonRouteSpec: gwapiv1.CommonRouteSpec{ParentRefs: parents},
				Hostnames:       hostnames,
			},
		}
	}

	withDefaultGateways := route(nil, plain)
	withDefaultGateways.Spec.UseDefaultGateways = gwapiv1.GatewayDefaultScopeAll

	tests := []struct {
		name     string
		expected *gwapiv1.HTTPRoute
		current  *gwapiv1.HTTPRoute
		wantEq   bool
	}{
		{
			name:     "useDefaultGateways removed - update",
			expected: route(nil, plain),
			current:  withDefaultGateways,
			wantEq:   false,
		},
		{
			name:     "last parent removed - update",
			expected: route(nil, plain),
			current:  route(nil, plain, other),
			wantEq:   false,
		},
		{
			name:     "every parent removed - update",
			expected: route(nil),
			current:  route(nil, plain),
			wantEq:   false,
		},
		{
			name:     "sectionName removed - update",
			expected: route(nil, plain),
			current:  route(nil, sectioned),
			wantEq:   false,
		},
		{
			name:     "last hostname removed - update",
			expected: route([]gwapiv1.Hostname{"a.example.com"}, plain),
			current:  route([]gwapiv1.Hostname{"a.example.com", "b.example.com"}, plain),
			wantEq:   false,
		},
		{
			name:     "every hostname removed - update",
			expected: route(nil, plain),
			current:  route([]gwapiv1.Hostname{"a.example.com"}, plain),
			wantEq:   false,
		},
		{
			name:     "unchanged - no update",
			expected: route([]gwapiv1.Hostname{"a.example.com"}, sectioned, other),
			current:  route([]gwapiv1.Hostname{"a.example.com"}, sectioned, other),
			wantEq:   true,
		},
		{
			name:     "empty and nil lists - no update",
			expected: route([]gwapiv1.Hostname{}, []gwapiv1.ParentReference{}...),
			current:  route(nil),
			wantEq:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantEq, semanticHTTPRouteIsEqual(tt.expected, tt.current))
		})
	}
}
