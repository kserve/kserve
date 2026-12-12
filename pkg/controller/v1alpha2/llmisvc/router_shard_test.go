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
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

func pathRule(name string, matches int) gwapiv1.HTTPRouteRule {
	rule := gwapiv1.HTTPRouteRule{
		BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{
			BackendObjectReference: gwapiv1.BackendObjectReference{Name: "backend"},
		}}},
	}
	if name != "" {
		rule.Name = ptr.To(gwapiv1.SectionName(name))
	}
	for i := range matches {
		rule.Matches = append(rule.Matches, gwapiv1.HTTPRouteMatch{
			Path: &gwapiv1.HTTPPathMatch{Value: ptr.To(fmt.Sprintf("/%s/%d", name, i))},
		})
	}
	return rule
}

func assertWithinGatewayLimits(t *testing.T, rules []gwapiv1.HTTPRouteRule) {
	t.Helper()
	if len(rules) > httpRouteMaxRules {
		t.Fatalf("shard has %d rules, limit is %d", len(rules), httpRouteMaxRules)
	}
	total := 0
	names := map[gwapiv1.SectionName]bool{}
	for i := range rules {
		if len(rules[i].Matches) > httpRouteMaxRuleMatches {
			t.Fatalf("rule %d has %d matches, limit is %d", i, len(rules[i].Matches), httpRouteMaxRuleMatches)
		}
		if rules[i].Name != nil {
			if names[*rules[i].Name] {
				t.Fatalf("duplicate rule name %q in shard", *rules[i].Name)
			}
			names[*rules[i].Name] = true
		}
		total += ruleMatchCount(&rules[i])
	}
	if total > httpRouteMaxTotalMatches {
		t.Fatalf("shard has %d matches, limit is %d", total, httpRouteMaxTotalMatches)
	}
}

func flatten(shards [][]gwapiv1.HTTPRouteRule) []gwapiv1.HTTPBackendRef {
	var out []gwapiv1.HTTPBackendRef
	for _, s := range shards {
		for _, r := range s {
			out = append(out, r.BackendRefs...)
		}
	}
	return out
}

func TestShardHTTPRouteRules(t *testing.T) {
	tests := []struct {
		name       string
		rules      []gwapiv1.HTTPRouteRule
		wantShards int
		wantRules  []int
	}{
		{name: "no rules yields one empty shard", rules: nil, wantShards: 1, wantRules: []int{0}},
		{name: "fits in one route", rules: repeatRules(16, 1), wantShards: 1, wantRules: []int{16}},
		{name: "rule cap splits", rules: repeatRules(17, 1), wantShards: 2, wantRules: []int{16, 1}},
		{name: "rule cap splits many", rules: repeatRules(64, 1), wantShards: 4, wantRules: []int{16, 16, 16, 16}},
		{name: "total match cap splits", rules: repeatRules(3, 60), wantShards: 2, wantRules: []int{2, 1}},
		{name: "chunks of a named rule go to separate shards", rules: []gwapiv1.HTTPRouteRule{pathRule("lora", 150)}, wantShards: 3, wantRules: []int{1, 1, 1}},
		{name: "chunks of an unnamed rule share a shard", rules: []gwapiv1.HTTPRouteRule{pathRule("", 150)}, wantShards: 2, wantRules: []int{2, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shards, err := shardHTTPRouteRules(tt.rules)
			if err != nil {
				t.Fatal(err)
			}
			if len(shards) != tt.wantShards {
				t.Fatalf("got %d shards, want %d", len(shards), tt.wantShards)
			}
			for i, s := range shards {
				assertWithinGatewayLimits(t, s)
				if len(s) != tt.wantRules[i] {
					t.Errorf("shard %d has %d rules, want %d", i, len(s), tt.wantRules[i])
				}
			}
		})
	}
}

// randomRules returns rules that often share a prefix with another backend,
// so order-dependent groups form and interleave, rules that fill shards, and
// rules past 64 matches that split. Every rule has exact matches of its own,
// so no two rules or chunks are equal.
func randomRules(r *rand.Rand) []gwapiv1.HTTPRouteRule {
	rules := make([]gwapiv1.HTTPRouteRule, 1+r.IntN(30))
	for i := range rules {
		rule := backendRule(fmt.Sprintf("/tie%d", r.IntN(4)), gwapiv1.PathMatchPathPrefix, fmt.Sprintf("b%d", r.IntN(3)))
		unique := 1 + r.IntN(4)
		switch r.IntN(10) {
		case 0, 1, 2, 3:
			rule.Matches, unique = nil, 1+r.IntN(64)
		case 4, 5:
			rule.Matches, unique = nil, 65+r.IntN(150)
		}
		for m := range unique {
			rule.Matches = append(rule.Matches, gwapiv1.HTTPRouteMatch{Path: &gwapiv1.HTTPPathMatch{
				Type: ptr.To(gwapiv1.PathMatchExact), Value: ptr.To(fmt.Sprintf("/r%d/%d", i, m)),
			}})
		}
		if r.IntN(2) == 0 {
			rule.Name = ptr.To(gwapiv1.SectionName(fmt.Sprintf("r%d", i)))
		}
		rules[i] = rule
	}
	return rules
}

// sequentialShardCount is the HTTPRoute count when each group goes to the
// last shard or a new one, which is how the packer placed groups before a
// named-chunk conflict left a shard open.
func sequentialShardCount(split []gwapiv1.HTTPRouteRule, origins []int, groups [][]int) int {
	count, ruleCount, matches, names := 1, 0, 0, map[int]bool{}
	for _, group := range groups {
		groupMatches, sharesName := 0, false
		for _, i := range group {
			groupMatches += ruleMatchCount(&split[i])
			sharesName = sharesName || split[i].Name != nil && names[origins[i]]
		}
		if ruleCount > 0 && (sharesName || ruleCount+len(group) > httpRouteMaxRules || matches+groupMatches > httpRouteMaxTotalMatches) {
			count, ruleCount, matches, names = count+1, 0, 0, map[int]bool{}
		}
		ruleCount, matches = ruleCount+len(group), matches+groupMatches
		for _, i := range group {
			names[origins[i]] = names[origins[i]] || split[i].Name != nil
		}
	}
	return count
}

func TestPackHTTPRouteRulesProperties(t *testing.T) {
	r := rand.New(rand.NewPCG(6391, 1)) //nolint:gosec // G404: a fixed seed keeps the cases reproducible
	for c := range 500 {
		rules := randomRules(r)
		shards, _, err := packHTTPRouteRules(rules)
		if err != nil {
			continue // group errors: TestShardHTTPRouteRulesPrecedenceGroups
		}
		split, origins := splitOversizedRules(rules)
		groups := orderDependentRuleGroups(split)
		index := make(map[string]int, len(split))
		shardOf := make([]int, len(split))
		for i := range split {
			b, _ := json.Marshal(split[i])
			index[string(b)], shardOf[i] = i, -1
		}
		for s, shard := range shards {
			assertWithinGatewayLimits(t, shard)
			last := -1
			for _, rule := range shard {
				b, _ := json.Marshal(rule)
				i := index[string(b)]
				require.Equal(t, -1, shardOf[i], "case %d: rule %d placed twice", c, i)
				require.Greater(t, i, last, "case %d: shard %d is out of list order", c, s)
				shardOf[i], last = s, i
			}
		}
		require.NotContains(t, shardOf, -1, "case %d: a rule was not placed", c)
		for _, group := range groups {
			for _, i := range group {
				require.Equal(t, shardOf[group[0]], shardOf[i], "case %d: order-dependent rules %v split", c, group)
			}
		}
		sequential := sequentialShardCount(split, origins, groups)
		require.LessOrEqual(t, len(shards), sequential, "case %d: more HTTPRoutes than sequential placement", c)
		if sequential == 1 {
			require.Equal(t, [][]gwapiv1.HTTPRouteRule{split}, shards, "case %d: one HTTPRoute must keep list order", c)
		}
	}
}

func TestPackHTTPRouteRulesPlacement(t *testing.T) {
	prefix := func(path string) gwapiv1.HTTPRouteMatch {
		return gwapiv1.HTTPRouteMatch{Path: &gwapiv1.HTTPPathMatch{Type: ptr.To(gwapiv1.PathMatchPathPrefix), Value: ptr.To(path)}}
	}
	c := backendRule("/t1", gwapiv1.PathMatchPathPrefix, "c")
	a, b := pathRule("a", 65), pathRule("b", 128)
	a.BackendRefs[0].Name, b.BackendRefs[0].Name = "a", "b"
	a.Matches[0], b.Matches[0], b.Matches[64] = prefix("/t2"), prefix("/t2"), prefix("/t1")
	unnamed := func(sizes ...int) []gwapiv1.HTTPRouteRule {
		rules := make([]gwapiv1.HTTPRouteRule, 0, len(sizes))
		for i, size := range sizes {
			rule := pathRule(fmt.Sprintf("r%d", i), size)
			rule.Name = nil
			rules = append(rules, rule)
		}
		return rules
	}

	for _, tt := range []struct {
		name  string
		rules []gwapiv1.HTTPRouteRule
		want  [][]int
	}{
		// Rule 3 would fit in shard 0, but then growing rule 1 by one match
		// would push it out again.
		{name: "a group that overflows a shard closes it", rules: unnamed(64, 60, 10, 4), want: [][]int{{0, 1}, {2, 3}}},
		// c ties with the second chunk of b, the first chunk of a with the
		// first chunk of b, so that group skips shard 0 and the second chunk
		// of a still goes there.
		{name: "a group skipped for a named chunk leaves the shard open", rules: []gwapiv1.HTTPRouteRule{c, a, b}, want: [][]int{{0, 1, 2}, {1, 2}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, sources, err := packHTTPRouteRules(tt.rules)
			require.NoError(t, err)
			require.Equal(t, tt.want, sources)
		})
	}
}

func TestPackHTTPRouteRulesLoRAChunkLeavesOtherRules(t *testing.T) {
	// Exact LoRA routing gives v1-model-routing 8 matches per model, so from
	// 8 adapters on it splits into chunks that cannot share an HTTPRoute. The
	// other rules keep their HTTPRoute and rule index until the catch-all's
	// matches no longer fit next to them, at 54 adapters.
	layout := func(adapters int) map[string][2]int {
		llmSvc := &v1alpha2.LLMInferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "granite", Namespace: "team-a"},
			Spec:       v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{Name: ptr.To("ibm/granite-3"), LoRA: &v1alpha2.LoRASpec{}}},
		}
		for i := range adapters {
			llmSvc.Spec.Model.LoRA.Adapters = append(llmSvc.Spec.Model.LoRA.Adapters, v1alpha2.LLMModelSpec{Name: ptr.To(fmt.Sprintf("adapter-%02d", i))})
		}
		rules := stripModalityRouteRules(renderShippedRouterRoute(t, llmSvc))
		require.NoError(t, applyLoRAModelRouting(rules, llmSvc, &Config{ModelBasedRoutingHeaderName: modelRoutingTestHeader}))
		shards, _, err := packHTTPRouteRules(rules)
		require.NoError(t, err)
		at := map[string][2]int{}
		for s, shard := range shards {
			for i, rule := range shard {
				if name := string(ptr.Deref(rule.Name, "")); name != "v1-model-routing" {
					at[name] = [2]int{s, i}
				}
			}
		}
		return at
	}
	want := layout(7)
	for adapters := 8; adapters <= 53; adapters++ {
		require.Equal(t, want, layout(adapters), "%d adapters", adapters)
	}
}

func repeatRules(n, matches int) []gwapiv1.HTTPRouteRule {
	rules := make([]gwapiv1.HTTPRouteRule, 0, n)
	for i := range n {
		rules = append(rules, pathRule(fmt.Sprintf("r%d", i), matches))
	}
	return rules
}

func TestSplitOversizedRulesKeepsMatchesAndOrder(t *testing.T) {
	rule := pathRule("lora", 130)
	rule.Filters = []gwapiv1.HTTPRouteFilter{{Type: gwapiv1.HTTPRouteFilterURLRewrite}}
	out, origins := splitOversizedRules([]gwapiv1.HTTPRouteRule{pathRule("first", 1), rule, pathRule("last", 1)})
	if !slices.Equal(origins, []int{0, 1, 1, 1, 2}) {
		t.Fatalf("origins %v", origins)
	}

	if len(out) != 5 {
		t.Fatalf("got %d rules, want 5", len(out))
	}
	wantNames := []string{"first", "lora", "lora", "lora", "last"}
	wantMatches := []int{1, 64, 64, 2, 1}
	next := 0
	for i := range out {
		if string(*out[i].Name) != wantNames[i] {
			t.Errorf("rule %d name %q, want %q", i, *out[i].Name, wantNames[i])
		}
		if len(out[i].Matches) != wantMatches[i] {
			t.Errorf("rule %d has %d matches, want %d", i, len(out[i].Matches), wantMatches[i])
		}
		if i >= 1 && i <= 3 {
			if len(out[i].Filters) != 1 || len(out[i].BackendRefs) != 1 {
				t.Errorf("chunk %d lost filters or backends", i)
			}
			for _, m := range out[i].Matches {
				if want := fmt.Sprintf("/lora/%d", next); *m.Path.Value != want {
					t.Fatalf("chunk %d match %q, want %q", i, *m.Path.Value, want)
				}
				next++
			}
		}
	}
	// The source rule must not be mutated.
	if len(rule.Matches) != 130 {
		t.Errorf("source rule mutated: %d matches", len(rule.Matches))
	}
}

func TestShardHTTPRoute(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"}}
	route := &gwapiv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:        managedHTTPRouteName("svc", 0),
			Namespace:   "ns",
			Labels:      map[string]string{constants.KubernetesAppNameLabelKey: "svc"},
			Annotations: map[string]string{AnnotationInferencePoolMigrated: "v1"},
		},
		Spec: gwapiv1.HTTPRouteSpec{
			CommonRouteSpec: gwapiv1.CommonRouteSpec{ParentRefs: []gwapiv1.ParentReference{{Name: "gw"}}},
			Hostnames:       []gwapiv1.Hostname{"example.com"},
			Rules:           repeatRules(40, 1),
		},
	}

	shards, err := shardHTTPRoute(llmSvc, route)
	if err != nil {
		t.Fatal(err)
	}
	if len(shards) != 3 {
		t.Fatalf("got %d shards, want 3", len(shards))
	}
	wantNames := []string{"svc-kserve-route", "svc-kserve-route-1", "svc-kserve-route-2"}
	for i, s := range shards {
		if s.Name != wantNames[i] {
			t.Errorf("shard %d name %q, want %q", i, s.Name, wantNames[i])
		}
		if len(s.Spec.ParentRefs) != 1 || len(s.Spec.Hostnames) != 1 {
			t.Errorf("shard %d did not inherit parentRefs or hostnames", i)
		}
		if s.Annotations[AnnotationInferencePoolMigrated] != "v1" {
			t.Errorf("shard %d lost annotations", i)
		}
		if s.Labels[constants.KubernetesAppNameLabelKey] != "svc" {
			t.Errorf("shard %d lost labels", i)
		}
		shardLabel, ok := s.Labels[constants.LLMHTTPRouteShardLabelKey]
		if i == 0 && ok {
			t.Errorf("first shard must not carry the shard label")
		}
		if i > 0 && shardLabel != strconv.Itoa(i) {
			t.Errorf("shard %d label %q", i, shardLabel)
		}
		assertWithinGatewayLimits(t, s.Spec.Rules)
	}
	if _, ok := route.Labels[constants.LLMHTTPRouteShardLabelKey]; ok {
		t.Errorf("input route labels mutated")
	}
	if got := len(flatten([][]gwapiv1.HTTPRouteRule{shards[0].Spec.Rules, shards[1].Spec.Rules, shards[2].Spec.Rules})); got != 40 {
		t.Errorf("rules lost while sharding: %d backends, want 40", got)
	}

	// Sharding is deterministic.
	again, err := shardHTTPRoute(llmSvc, route)
	if err != nil {
		t.Fatal(err)
	}
	for i := range shards {
		if again[i].Name != shards[i].Name || len(again[i].Spec.Rules) != len(shards[i].Spec.Rules) {
			t.Fatalf("sharding is not deterministic at shard %d", i)
		}
	}
}

func TestManagedHTTPRouteNameStaysWithinDNSLimit(t *testing.T) {
	long := "a-very-long-llm-inference-service-name-that-is-close-to-the-limit"
	for i := range 4 {
		if n := managedHTTPRouteName(long, i); len(n) > 63 {
			t.Errorf("name %q exceeds 63 characters", n)
		}
	}
	if managedHTTPRouteName(long, 1) == managedHTTPRouteName(long, 2) {
		t.Errorf("shard names collide")
	}
}

func TestHTTPRouteMaxShardsFor(t *testing.T) {
	svc := func(ann map[string]string) *v1alpha2.LLMInferenceService {
		s := &v1alpha2.LLMInferenceService{}
		s.Spec.Annotations = ann
		return s
	}
	for _, tt := range []struct {
		name string
		svc  *v1alpha2.LLMInferenceService
		cfg  *Config
		want int
		src  string
	}{
		{name: "default when unset", svc: svc(nil), cfg: &Config{}, want: 1, src: "ConfigMap"},
		{name: "nil config", svc: svc(nil), cfg: nil, want: 1, src: "ConfigMap"},
		{name: "config value", svc: svc(nil), cfg: &Config{HTTPRouteMaxShards: 4}, want: 4, src: "ConfigMap"},
		{name: "annotation wins", svc: svc(map[string]string{constants.HTTPRouteMaxShardsAnnotationKey: " 3 "}), cfg: &Config{HTTPRouteMaxShards: 4}, want: 3, src: "annotation"},
		{name: "bad annotation falls back", svc: svc(map[string]string{constants.HTTPRouteMaxShardsAnnotationKey: "x"}), cfg: &Config{HTTPRouteMaxShards: 2}, want: 2, src: "ConfigMap"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, src := httpRouteMaxShardsFor(tt.svc, tt.cfg)
			if got != tt.want || !strings.Contains(src, tt.src) {
				t.Fatalf("got %d from %q, want %d from %q", got, src, tt.want, tt.src)
			}
		})
	}
}

func backendRule(path string, pathType gwapiv1.PathMatchType, backend string) gwapiv1.HTTPRouteRule {
	return gwapiv1.HTTPRouteRule{
		Matches: []gwapiv1.HTTPRouteMatch{{Path: &gwapiv1.HTTPPathMatch{Type: ptr.To(pathType), Value: ptr.To(path)}}},
		BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{
			BackendObjectReference: gwapiv1.BackendObjectReference{Name: gwapiv1.ObjectName(backend)},
		}}},
	}
}

// shardOf returns the index of the shard holding the rule whose first match has path.
func shardOf(t *testing.T, shards [][]gwapiv1.HTTPRouteRule, path string, backend string) int {
	t.Helper()
	for s := range shards {
		for _, r := range shards[s] {
			if *r.Matches[0].Path.Value == path && string(r.BackendRefs[0].Name) == backend {
				return s
			}
		}
	}
	t.Fatalf("rule %s -> %s not found", path, backend)
	return -1
}

func TestShardHTTPRouteRulesPrecedenceGroups(t *testing.T) {
	filler := func(n int) []gwapiv1.HTTPRouteRule {
		rules := make([]gwapiv1.HTTPRouteRule, 0, n)
		for i := range n {
			rules = append(rules, backendRule(fmt.Sprintf("/fill-%02d", i), gwapiv1.PathMatchPathPrefix, "fill"))
		}
		return rules
	}

	t.Run("overlapping equal precedence rules with different actions stay together in order", func(t *testing.T) {
		rules := append(filler(15),
			backendRule("/v1/chat", gwapiv1.PathMatchPathPrefix, "first"),
			backendRule("/v1/chat", gwapiv1.PathMatchPathPrefix, "second"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		a, b := shardOf(t, shards, "/v1/chat", "first"), shardOf(t, shards, "/v1/chat", "second")
		if a != b {
			t.Fatalf("order-dependent rules split over shards %d and %d", a, b)
		}
		order := make([]string, 0, len(shards[a]))
		for _, r := range shards[a] {
			order = append(order, string(r.BackendRefs[0].Name))
		}
		if !slices.Equal(order[len(order)-2:], []string{"first", "second"}) {
			t.Fatalf("list order not kept within the shard: %v", order)
		}
	})

	t.Run("disjoint paths of equal length split freely", func(t *testing.T) {
		rules := append(filler(15),
			backendRule("/v1/aaaa", gwapiv1.PathMatchPathPrefix, "a"),
			backendRule("/v1/bbbb", gwapiv1.PathMatchPathPrefix, "b"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		if len(shards) != 2 || shardOf(t, shards, "/v1/bbbb", "b") != 1 {
			t.Fatalf("expected plain packing, got %d shards", len(shards))
		}
	})

	t.Run("different precedence keys are ordered by specificity and split freely", func(t *testing.T) {
		rules := append(filler(15),
			backendRule("/v1", gwapiv1.PathMatchPathPrefix, "short"),
			backendRule("/v1/completions", gwapiv1.PathMatchPathPrefix, "long"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		if shardOf(t, shards, "/v1", "short") == shardOf(t, shards, "/v1/completions", "long") {
			t.Fatalf("rules with different precedence keys should pack in order, not group")
		}
	})

	t.Run("regular expressions are treated as overlapping", func(t *testing.T) {
		rules := append(filler(15),
			backendRule("/v1/a.*", gwapiv1.PathMatchRegularExpression, "x"),
			backendRule("/v1/b.*", gwapiv1.PathMatchRegularExpression, "y"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		if shardOf(t, shards, "/v1/a.*", "x") != shardOf(t, shards, "/v1/b.*", "y") {
			t.Fatalf("regex rules of the same key must stay together")
		}
	})

	t.Run("overlapping regexes of different lengths are ordered by length, not grouped", func(t *testing.T) {
		// Relies on the gateway ranking the longer regex first; see precedenceKey.
		rules := append(filler(15),
			backendRule("/v1/.*", gwapiv1.PathMatchRegularExpression, "short"),
			backendRule("/v1/chat/.*", gwapiv1.PathMatchRegularExpression, "long"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		if shardOf(t, shards, "/v1/.*", "short") == shardOf(t, shards, "/v1/chat/.*", "long") {
			t.Fatalf("regexes of different lengths have a strict order on Istio and Envoy Gateway and may split")
		}
		if precedenceKey(rules[15].Matches[0]) == precedenceKey(rules[16].Matches[0]) {
			t.Fatalf("pattern length must be part of the key")
		}
	})

	t.Run("exact headers with different values are disjoint", func(t *testing.T) {
		withHeader := func(backend, model string) gwapiv1.HTTPRouteRule {
			r := backendRule("/v1/chat", gwapiv1.PathMatchPathPrefix, backend)
			r.Matches[0].Headers = []gwapiv1.HTTPHeaderMatch{{Name: "X-Gateway-Model-Name", Value: model}}
			return r
		}
		rules := append(filler(15), withHeader("m1", "model-1"), withHeader("m2", "model-2"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		if len(shards) != 2 {
			t.Fatalf("got %d shards, want 2", len(shards))
		}
	})

	t.Run("only the first of case-insensitively equal header names counts", func(t *testing.T) {
		// Gateway API ignores later entries with an equivalent header name, so
		// both rules match X-Model: a and their order decides the winner.
		withHeaders := func(backend, second string) gwapiv1.HTTPRouteRule {
			r := backendRule("/v1/chat", gwapiv1.PathMatchPathPrefix, backend)
			r.Matches[0].Headers = []gwapiv1.HTTPHeaderMatch{
				{Name: "X-Model", Value: "a"},
				{Name: "x-model", Value: second},
			}
			return r
		}
		rules := append(filler(15), withHeaders("first", "b"), withHeaders("second", "c"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		if shardOf(t, shards, "/v1/chat", "first") != shardOf(t, shards, "/v1/chat", "second") {
			t.Fatalf("rules that both match X-Model: a split over shards")
		}
	})

	t.Run("a first header entry that is not exact hides later exact entries", func(t *testing.T) {
		withHeaders := func(backend, value string) gwapiv1.HTTPRouteRule {
			r := backendRule("/v1/chat", gwapiv1.PathMatchPathPrefix, backend)
			r.Matches[0].Headers = []gwapiv1.HTTPHeaderMatch{
				{Name: "X-Model", Type: ptr.To(gwapiv1.HeaderMatchRegularExpression), Value: ".*"},
				{Name: "x-model", Value: value},
			}
			return r
		}
		rules := append(filler(15), withHeaders("first", "b"), withHeaders("second", "c"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		if shardOf(t, shards, "/v1/chat", "first") != shardOf(t, shards, "/v1/chat", "second") {
			t.Fatalf("ignored exact entries must not make the rules disjoint")
		}
	})

	t.Run("only the first query param entry of a name counts", func(t *testing.T) {
		got := queryExactValues([]gwapiv1.HTTPQueryParamMatch{
			{Name: "model", Value: "a"},
			{Name: "model", Value: "b"},
			{Name: "Model", Value: "c"},
		})
		if got["model"] != "a" || got["Model"] != "c" || len(got) != 2 {
			t.Fatalf("got %v, want first value per exact name", got)
		}
	})

	t.Run("same action rules never group, so lora chunks split", func(t *testing.T) {
		shards, err := shardHTTPRouteRules([]gwapiv1.HTTPRouteRule{pathRule("lora", 300)})
		if err != nil {
			t.Fatal(err)
		}
		if len(shards) != 5 {
			t.Fatalf("got %d shards, want 5", len(shards))
		}
		for i, s := range shards {
			if len(s) != 1 || ptr.Deref(s[0].Name, "") != "lora" {
				t.Fatalf("shard %d should hold one chunk that keeps the rule name", i)
			}
		}
	})

	t.Run("a prefix with and without the trailing slash ties", func(t *testing.T) {
		rules := append(filler(15),
			backendRule("/tie", gwapiv1.PathMatchPathPrefix, "bare"),
			backendRule("/tie/", gwapiv1.PathMatchPathPrefix, "slash"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		if shardOf(t, shards, "/tie", "bare") != shardOf(t, shards, "/tie/", "slash") {
			t.Fatalf("/tie and /tie/ must stay together")
		}
	})

	t.Run("an exact path keeps its trailing slash", func(t *testing.T) {
		rules := append(filler(15),
			backendRule("/tie", gwapiv1.PathMatchExact, "bare"),
			backendRule("/tie/", gwapiv1.PathMatchExact, "slash"))
		shards, err := shardHTTPRouteRules(rules)
		if err != nil {
			t.Fatal(err)
		}
		if shardOf(t, shards, "/tie", "bare") == shardOf(t, shards, "/tie/", "slash") {
			t.Fatalf("exact /tie and /tie/ are different keys and split freely")
		}
	})

	t.Run("a method ties one header", func(t *testing.T) {
		withMethod := backendRule("/tie", gwapiv1.PathMatchPathPrefix, "method")
		withMethod.Matches[0].Method = ptr.To(gwapiv1.HTTPMethodGet)
		withHeader := backendRule("/tie", gwapiv1.PathMatchPathPrefix, "header")
		withHeader.Matches[0].Headers = []gwapiv1.HTTPHeaderMatch{{Name: "X-A", Value: "a"}}
		shards, err := shardHTTPRouteRules(append(filler(15), withMethod, withHeader))
		if err != nil {
			t.Fatal(err)
		}
		if shardOf(t, shards, "/tie", "method") != shardOf(t, shards, "/tie", "header") {
			t.Fatalf("a method and one header tie on Envoy Gateway and must stay together")
		}
	})

	t.Run("different methods are disjoint", func(t *testing.T) {
		get := backendRule("/tie", gwapiv1.PathMatchPathPrefix, "get")
		get.Matches[0].Method = ptr.To(gwapiv1.HTTPMethodGet)
		post := backendRule("/tie", gwapiv1.PathMatchPathPrefix, "post")
		post.Matches[0].Method = ptr.To(gwapiv1.HTTPMethodPost)
		shards, err := shardHTTPRouteRules(append(filler(15), get, post))
		if err != nil {
			t.Fatal(err)
		}
		if len(shards) != 2 {
			t.Fatalf("got %d shards, want 2", len(shards))
		}
	})

	t.Run("same backend rules with different names stay together", func(t *testing.T) {
		named := func(name string) gwapiv1.HTTPRouteRule {
			r := backendRule("/v1/chat", gwapiv1.PathMatchPathPrefix, "same")
			r.Name = ptr.To(gwapiv1.SectionName(name))
			return r
		}
		shards, err := shardHTTPRouteRules(append(filler(15), named("first"), named("second")))
		if err != nil {
			t.Fatal(err)
		}
		at := map[string]int{}
		for s := range shards {
			for _, r := range shards[s] {
				if r.Name != nil {
					at[string(*r.Name)] = s
				}
			}
		}
		if at["first"] != at["second"] {
			t.Fatalf("rules named first and second split over shards %d and %d", at["first"], at["second"])
		}
	})

	t.Run("an order-dependent group larger than one route is rejected", func(t *testing.T) {
		rules := make([]gwapiv1.HTTPRouteRule, 0, 17)
		for i := range 17 {
			rules = append(rules, backendRule("/v1/chat", gwapiv1.PathMatchPathPrefix, fmt.Sprintf("b%d", i)))
		}
		_, err := shardHTTPRouteRules(rules)
		if !errors.Is(err, ErrPreconditionNotMet) {
			t.Fatalf("want ErrPreconditionNotMet, got %v", err)
		}
		if !strings.Contains(err.Error(), "17 rules") {
			t.Fatalf("message should give the group size: %v", err)
		}
	})
}

func TestCheckHTTPRouteShardCapacity(t *testing.T) {
	matches := func(n int) []gwapiv1.HTTPRouteMatch {
		out := make([]gwapiv1.HTTPRouteMatch, n)
		for i := range out {
			out[i] = gwapiv1.HTTPRouteMatch{Path: &gwapiv1.HTTPPathMatch{Value: ptr.To(fmt.Sprintf("/m%d", i))}}
		}
		return out
	}
	rules := func(n, each int) []gwapiv1.HTTPRouteRule {
		out := make([]gwapiv1.HTTPRouteRule, n)
		for i := range out {
			out[i] = gwapiv1.HTTPRouteRule{Matches: matches(each)}
		}
		return out
	}
	for _, tt := range []struct {
		name    string
		rules   []gwapiv1.HTTPRouteRule
		limit   int
		wantErr string
	}{
		{name: "fits one route", rules: rules(16, 8), limit: 1},
		{name: "too many rules for the cap", rules: rules(17, 1), limit: 1, wantErr: "17 rules"},
		{name: "an oversized rule that splits within the cap fits", rules: rules(1, 65), limit: 1},
		{name: "oversized rule splits into more rules than allowed", rules: rules(9, 65), limit: 1, wantErr: "18 rules"},
		{name: "too many matches for the cap", rules: rules(3, 50), limit: 1, wantErr: "150 matches"},
		{name: "a higher cap fits", rules: rules(3, 50), limit: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := checkHTTPRouteShardCapacity(tt.rules, tt.limit, "test")
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrPreconditionNotMet)
			require.ErrorContains(t, err, tt.wantErr)
			require.ErrorContains(t, err, AnnotationHTTPRouteMaxShards)
		})
	}
}

func TestDescribeSourceRules(t *testing.T) {
	rules := make([]gwapiv1.HTTPRouteRule, 0, 12)
	for i := range 12 {
		rules = append(rules, backendRule(fmt.Sprintf("/r%d", i), gwapiv1.PathMatchPathPrefix, "b"))
	}
	rules[2].Name = ptr.To(gwapiv1.SectionName("chat"))
	require.Equal(t, "rule 2 (chat)", describeSourceRules(rules, []int{2}))
	require.Equal(t, "rules 0, 2 (chat), 5", describeSourceRules(rules, []int{0, 2, 5}))
	require.Equal(t, "rules 0, 1, 2 (chat), 3, 4, and 7 more", describeSourceRules(rules, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}))

	require.Equal(t, "inline route rules 0-15", describeSourceRange([]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}))
	require.Equal(t, "inline route rules 3, 5-6, 9", describeSourceRange([]int{3, 5, 6, 9}))
}

func TestShardHTTPRouteRulesGroupErrorNamesSourceRules(t *testing.T) {
	// One named rule split into two chunks that overlap a rule with another
	// action, so the group holds both chunks and is rejected.
	big := pathRule("big", 70)
	other := backendRule("/big/0", gwapiv1.PathMatchPathPrefix, "other")
	other.Matches = append(other.Matches, gwapiv1.HTTPRouteMatch{Path: &gwapiv1.HTTPPathMatch{Value: ptr.To("/big/69")}})
	_, err := shardHTTPRouteRules([]gwapiv1.HTTPRouteRule{big, other})
	require.ErrorIs(t, err, ErrPreconditionNotMet)
	require.ErrorContains(t, err, "rules 0 (big), 1 must stay in one HTTPRoute")
	require.ErrorContains(t, err, "the stored routes keep serving")
}

func TestShardHTTPRouteWithSources(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"}}
	route := &gwapiv1.HTTPRoute{Spec: gwapiv1.HTTPRouteSpec{Rules: append(repeatRules(17, 1), pathRule("lora", 70))}}
	shards, sources, err := shardHTTPRouteWithSources(llmSvc, route)
	require.NoError(t, err)
	// The two chunks of the named lora rule go to different shards.
	require.Len(t, shards, 3)
	require.Equal(t, "inline route rules 0-15", describeSourceRange(sources[0]))
	require.Equal(t, "inline route rules 16-17", describeSourceRange(sources[1]))
	require.Equal(t, "inline route rule 17", describeSourceRange(sources[2]))
}

func TestInferencePoolMigrationStateFoldsShards(t *testing.T) {
	plain := &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "r"}}
	migrated := &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{
		Name: "r-1", Annotations: map[string]string{AnnotationInferencePoolMigrated: "v1"},
	}}
	isMigrated, v1Alpha2, v1 := inferencePoolMigrationState([]*gwapiv1.HTTPRoute{plain, migrated}, "v1")
	require.True(t, isMigrated, "a migrated later shard keeps the whole route migrated")
	require.Equal(t, metav1.ConditionUnknown, v1Alpha2)
	require.Equal(t, metav1.ConditionUnknown, v1)

	isMigrated, _, _ = inferencePoolMigrationState(nil, "v1")
	require.False(t, isMigrated)

	u, tr, f := metav1.ConditionUnknown, metav1.ConditionTrue, metav1.ConditionFalse
	require.Equal(t, f, foldConditionStatus([]metav1.ConditionStatus{tr, u, f}, f), "any shard rejecting v1alpha2 decides")
	require.Equal(t, tr, foldConditionStatus([]metav1.ConditionStatus{u, tr}, f))
	require.Equal(t, tr, foldConditionStatus([]metav1.ConditionStatus{f, tr, u}, tr), "any shard accepting v1 decides")
	require.Equal(t, u, foldConditionStatus([]metav1.ConditionStatus{u, u}, tr))
}

func TestMergeManagedHTTPRouteShards(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns", UID: "uid"}}
	owned := func(index int, paths ...string) *gwapiv1.HTTPRoute {
		r := routeWithRules(managedHTTPRouteName(llmSvc.Name, index), paths...)
		r.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK)}
		return r
	}
	external := routeWithRules("external", "/x")

	merged := mergeManagedHTTPRouteShards(llmSvc, []*gwapiv1.HTTPRoute{external, owned(1, "/c"), owned(0, "/a", "/b")})
	require.Len(t, merged, 2)
	require.Same(t, external, merged[0])
	require.Equal(t, managedHTTPRouteName(llmSvc.Name, 0), merged[1].Name)
	paths := make([]string, 0, len(merged[1].Spec.Rules))
	for _, r := range merged[1].Spec.Rules {
		paths = append(paths, *r.Matches[0].Path.Value)
	}
	require.Equal(t, []string{"/a", "/b", "/c"}, paths, "rules are read in shard order")

	single := owned(0, "/a")
	require.Equal(t, []*gwapiv1.HTTPRoute{single}, mergeManagedHTTPRouteShards(llmSvc, []*gwapiv1.HTTPRoute{single}))
}

func TestHTTPRouteShardHandoff(t *testing.T) {
	rule := func(path string) gwapiv1.HTTPRouteRule {
		return gwapiv1.HTTPRouteRule{Matches: []gwapiv1.HTTPRouteMatch{{Path: &gwapiv1.HTTPPathMatch{
			Type: ptr.To(gwapiv1.PathMatchPathPrefix), Value: ptr.To(path),
		}}}}
	}
	route := func(name string, gen int64, accepted int64, paths ...string) *gwapiv1.HTTPRoute {
		gw := gwapiv1.ParentReference{Name: "gw"}
		r := &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: name, Generation: gen}}
		r.Spec.ParentRefs = []gwapiv1.ParentReference{gw}
		for _, p := range paths {
			r.Spec.Rules = append(r.Spec.Rules, rule(p))
		}
		if accepted > 0 {
			conds := []metav1.Condition{
				{Type: string(gwapiv1.RouteConditionAccepted), Status: metav1.ConditionTrue, ObservedGeneration: accepted},
				{Type: string(gwapiv1.RouteConditionResolvedRefs), Status: metav1.ConditionTrue, ObservedGeneration: accepted},
			}
			r.Status.Parents = []gwapiv1.RouteParentStatus{{ParentRef: gw, Conditions: conds}}
		}
		return r
	}
	paths := func(r *gwapiv1.HTTPRoute) []string {
		out := make([]string, 0, len(r.Spec.Rules))
		for _, rule := range r.Spec.Rules {
			out = append(out, *rule.Matches[0].Path.Value)
		}
		return out
	}

	t.Run("served loser keeps a moved rule until the gainer is accepted", func(t *testing.T) {
		stored := []*gwapiv1.HTTPRoute{route("a", 1, 1, "/x", "/y"), route("b", 1, 1, "/z")}
		desired := []*gwapiv1.HTTPRoute{route("a", 0, 0, "/x"), route("b", 0, 0, "/y", "/z")}
		out, pending := httpRouteShardHandoff(stored, desired)
		require.True(t, pending)
		require.Equal(t, []string{"/x", "/y"}, paths(out[0]))
		require.Equal(t, []string{"/y", "/z"}, paths(out[1]))
		require.Equal(t, []string{"/x"}, paths(desired[0]), "desired shards are not mutated")

		// The gainer is written but not yet accepted at its new generation.
		stored = []*gwapiv1.HTTPRoute{route("a", 1, 1, "/x", "/y"), route("b", 2, 1, "/y", "/z")}
		_, pending = httpRouteShardHandoff(stored, desired)
		require.True(t, pending)

		stored = []*gwapiv1.HTTPRoute{route("a", 1, 1, "/x", "/y"), route("b", 2, 2, "/y", "/z")}
		out, pending = httpRouteShardHandoff(stored, desired)
		require.False(t, pending)
		require.Equal(t, []string{"/x"}, paths(out[0]))
	})

	t.Run("swapped rules hand off both ways", func(t *testing.T) {
		stored := []*gwapiv1.HTTPRoute{route("a", 1, 1, "/x"), route("b", 1, 1, "/y")}
		desired := []*gwapiv1.HTTPRoute{route("a", 0, 0, "/y"), route("b", 0, 0, "/x")}
		out, pending := httpRouteShardHandoff(stored, desired)
		require.True(t, pending)
		require.Equal(t, []string{"/y", "/x"}, paths(out[0]))
		require.Equal(t, []string{"/x", "/y"}, paths(out[1]))
	})

	t.Run("routes no gateway accepted are written as desired", func(t *testing.T) {
		stored := []*gwapiv1.HTTPRoute{route("a", 1, 0, "/x", "/y")}
		desired := []*gwapiv1.HTTPRoute{route("a", 0, 0, "/x"), route("b", 0, 0, "/y")}
		out, pending := httpRouteShardHandoff(stored, desired)
		require.False(t, pending)
		require.Equal(t, []string{"/x"}, paths(out[0]))
	})

	t.Run("moved rule is not kept when the merged route exceeds the total matches limit", func(t *testing.T) {
		wide := func(prefix string, n int) gwapiv1.HTTPRouteRule {
			var r gwapiv1.HTTPRouteRule
			for i := range n {
				r.Matches = append(r.Matches, gwapiv1.HTTPRouteMatch{Path: &gwapiv1.HTTPPathMatch{
					Type: ptr.To(gwapiv1.PathMatchPathPrefix), Value: ptr.To(fmt.Sprintf("%s/%d", prefix, i)),
				}})
			}
			return r
		}
		n := httpRouteMaxTotalMatches / 2
		a, b, c, d := wide("/a", n), wide("/b", n), wide("/c", n), wide("/d", n)
		stored := []*gwapiv1.HTTPRoute{route("s0", 1, 1), route("s1", 1, 1)}
		stored[0].Spec.Rules = []gwapiv1.HTTPRouteRule{a, b}
		stored[1].Spec.Rules = []gwapiv1.HTTPRouteRule{c}
		desired := []*gwapiv1.HTTPRoute{route("s0", 0, 0), route("s1", 0, 0)}
		desired[0].Spec.Rules = []gwapiv1.HTTPRouteRule{d, a}
		desired[1].Spec.Rules = []gwapiv1.HTTPRouteRule{b, c}
		out, _ := httpRouteShardHandoff(stored, desired)
		require.Len(t, out[0].Spec.Rules, 2, "keeping b would push s0 past the total matches limit")
	})

	named := func(name string, paths ...string) gwapiv1.HTTPRouteRule {
		r := gwapiv1.HTTPRouteRule{Name: ptr.To(gwapiv1.SectionName(name))}
		for _, p := range paths {
			r.Matches = append(r.Matches, rule(p).Matches...)
		}
		return r
	}
	matchPaths := func(r gwapiv1.HTTPRouteRule) []string {
		out := make([]string, 0, len(r.Matches))
		for _, m := range r.Matches {
			out = append(out, *m.Path.Value)
		}
		return out
	}
	seq := func(prefix string, from, to int) []string {
		out := make([]string, 0, to-from)
		for i := from; i < to; i++ {
			out = append(out, fmt.Sprintf("%s%d", prefix, i))
		}
		return out
	}

	t.Run("moved match of a split named rule merges into its new chunk", func(t *testing.T) {
		// Dropping the first match of a split named rule moves /c back to s0.
		// s1 keeps serving /c inside its own chunk of r, so no name repeats.
		stored := []*gwapiv1.HTTPRoute{route("s0", 1, 1), route("s1", 1, 1)}
		stored[0].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", "/a", "/b")}
		stored[1].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", "/c", "/d")}
		desired := []*gwapiv1.HTTPRoute{route("s0", 0, 0), route("s1", 0, 0)}
		desired[0].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", "/b", "/c")}
		desired[1].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", "/d")}
		out, pending := httpRouteShardHandoff(stored, desired)
		require.True(t, pending)
		require.Len(t, out[1].Spec.Rules, 1, "rule name r stays unique")
		require.Equal(t, []string{"/d", "/c"}, matchPaths(out[1].Spec.Rules[0]))
		require.Len(t, out[0].Spec.Rules, 1, "/a is dropped, so s0 keeps nothing")
		require.Equal(t, []string{"/d"}, matchPaths(desired[1].Spec.Rules[0]), "desired shards are not mutated")
	})

	t.Run("full chunk of a split named rule is not kept beside its new chunk", func(t *testing.T) {
		// A match inserted at the front of a split named rule pushes the last
		// match of the full first chunk into s1. Merging it back would give r 65
		// matches and keeping the old chunk would repeat the name, so s0 is
		// written as desired.
		old := seq("/m", 0, 70)
		stored := []*gwapiv1.HTTPRoute{route("s0", 1, 1), route("s1", 1, 1)}
		stored[0].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", old[:64]...)}
		stored[1].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", old[64:]...)}
		next := append([]string{"/new"}, old...)
		desired := []*gwapiv1.HTTPRoute{route("s0", 0, 0), route("s1", 0, 0)}
		desired[0].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", next[:64]...)}
		desired[1].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", next[64:]...)}
		out, _ := httpRouteShardHandoff(stored, desired)
		require.Len(t, out[0].Spec.Rules, 1)
		require.Equal(t, next[:64], matchPaths(out[0].Spec.Rules[0]))
	})

	t.Run("moved match served by another rule name is not merged", func(t *testing.T) {
		// /b moves from r to q, so r's chunk in s0 must not serve it.
		stored := []*gwapiv1.HTTPRoute{route("s0", 1, 1), route("s1", 1, 1)}
		stored[0].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", "/a", "/b")}
		stored[1].Spec.Rules = []gwapiv1.HTTPRouteRule{named("q", "/c")}
		desired := []*gwapiv1.HTTPRoute{route("s0", 0, 0), route("s1", 0, 0)}
		desired[0].Spec.Rules = []gwapiv1.HTTPRouteRule{named("r", "/a")}
		desired[1].Spec.Rules = []gwapiv1.HTTPRouteRule{named("q", "/b", "/c")}
		out, _ := httpRouteShardHandoff(stored, desired)
		require.Len(t, out[0].Spec.Rules, 1)
		require.Equal(t, []string{"/a"}, matchPaths(out[0].Spec.Rules[0]))
	})

	t.Run("stale shard stays while its rules are unsettled", func(t *testing.T) {
		stored := []*gwapiv1.HTTPRoute{route("a", 1, 1, "/x"), route("b", 1, 1, "/y")}
		desired := []*gwapiv1.HTTPRoute{route("a", 0, 0, "/x", "/y")}
		_, pending := httpRouteShardHandoff(stored, desired)
		require.True(t, pending)
		stored[0] = route("a", 2, 2, "/x", "/y")
		_, pending = httpRouteShardHandoff(stored, desired)
		require.False(t, pending)
	})
}
