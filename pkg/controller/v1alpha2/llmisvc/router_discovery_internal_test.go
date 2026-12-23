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
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func TestResolvedGatewayKeys(t *testing.T) {
	tests := []struct {
		name     string
		input    []ResolvedGateway
		expected []types.NamespacedName
	}{
		{
			name:     "empty input",
			input:    nil,
			expected: nil,
		},
		{
			name: "nil parentRef namespace inferred from gateway object",
			input: []ResolvedGateway{{
				Gateway:   &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Namespace: "gw-ns"}},
				ParentRef: gwapiv1.ParentReference{Name: "my-gw"},
			}},
			expected: []types.NamespacedName{{Name: "my-gw", Namespace: "gw-ns"}},
		},
		{
			name: "explicit namespace preserved",
			input: []ResolvedGateway{{
				Gateway:   &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Namespace: "gw-ns"}},
				ParentRef: gwapiv1.ParentReference{Name: "my-gw", Namespace: ptr.To(gwapiv1.Namespace("explicit-ns"))},
			}},
			expected: []types.NamespacedName{{Name: "my-gw", Namespace: "explicit-ns"}},
		},
		{
			name: "mixed nil and explicit namespaces",
			input: []ResolvedGateway{
				{
					Gateway:   &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Namespace: "ns-a"}},
					ParentRef: gwapiv1.ParentReference{Name: "gw-a"},
				},
				{
					Gateway:   &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Namespace: "ns-b"}},
					ParentRef: gwapiv1.ParentReference{Name: "gw-b", Namespace: ptr.To(gwapiv1.Namespace("custom-ns"))},
				},
			},
			expected: []types.NamespacedName{
				{Name: "gw-a", Namespace: "ns-a"},
				{Name: "gw-b", Namespace: "custom-ns"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolvedGatewayKeys(tt.input)
			if len(got) != len(tt.expected) {
				t.Fatalf("got %d keys, want %d", len(got), len(tt.expected))
			}
			for i, key := range got {
				if key != tt.expected[i] {
					t.Errorf("key[%d] = %v, want %v", i, key, tt.expected[i])
				}
			}
		})
	}
}

// TestModelRoutingHeaderRecognitionIsShared pins that every model-routing path
// agrees on which header is the routing header. HTTP header names are
// case-insensitive and the API server keeps whatever spelling the author wrote,
// so recognizing a case variant in one place but not another would make the same
// rule visible to LoRA expansion but invisible to stripping and URL discovery.
func TestModelRoutingHeaderRecognitionIsShared(t *testing.T) {
	const configured = "X-Gateway-Model-Name"

	for _, name := range []string{"X-Gateway-Model-Name", "x-gateway-model-name", "X-GATEWAY-MODEL-NAME"} {
		match := gwapiv1.HTTPRouteMatch{
			Headers: []gwapiv1.HTTPHeaderMatch{{Name: gwapiv1.HTTPHeaderName(name), Value: "v"}},
		}
		assert.True(t, isModelRoutingHeader(gwapiv1.HTTPHeaderName(name), configured), "header %q", name)
		assert.True(t, isModelBasedRoutingMatch(match, configured),
			"match on %q must be recognized by every model-routing path", name)
	}

	assert.False(t, isModelRoutingHeader("X-Other", configured))
	// An unconfigured header disables the feature rather than matching everything.
	assert.False(t, isModelRoutingHeader("X-Gateway-Model-Name", ""))
	assert.False(t, isModelBasedRoutingMatch(gwapiv1.HTTPRouteMatch{
		Headers: []gwapiv1.HTTPHeaderMatch{{Name: "X-Gateway-Model-Name"}},
	}, ""))
}

func TestResolveSpecRefGateways(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := gwapiv1.Install(scheme); err != nil {
		t.Fatalf("install gwapi scheme: %v", err)
	}

	gateway := func(ns, name string) *gwapiv1.Gateway {
		return &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
	}
	svc := func(refs ...v1alpha2.GatewayObjectReference) *v1alpha2.LLMInferenceService {
		return &v1alpha2.LLMInferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "svc-ns"},
			Spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{Gateway: &v1alpha2.GatewaySpec{Refs: refs}},
			},
		}
	}
	ref := func(name, ns string) v1alpha2.GatewayObjectReference {
		return v1alpha2.GatewayObjectReference{
			UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: gwapiv1.ObjectName(name), Namespace: gwapiv1.Namespace(ns)},
		}
	}

	t.Run("resolves nothing without a router, a gateway or refs", func(t *testing.T) {
		r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).Build()}
		for _, spec := range []v1alpha2.LLMInferenceServiceSpec{{}, {Router: &v1alpha2.RouterSpec{}}, svc().Spec} {
			got, err := r.resolveSpecRefGateways(t.Context(), &v1alpha2.LLMInferenceService{Spec: spec})
			if err != nil || len(got) != 0 {
				t.Fatalf("got %v, %v; want empty, nil", got, err)
			}
		}
	})

	t.Run("synthesizes a parentRef carrying the ref's identity and sectionName", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(gateway("gw-ns", "byo-gw")).Build()
		r := &LLMISVCReconciler{Client: c}

		pinned := ref("byo-gw", "gw-ns")
		pinned.SectionName = ptr.To(gwapiv1.SectionName("https"))

		got, err := r.resolveSpecRefGateways(t.Context(), svc(pinned))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("got %d gateways, want 1", len(got))
		}
		pr := got[0].ParentRef
		if string(pr.Name) != "byo-gw" || ptr.Deref(pr.Namespace, "") != "gw-ns" {
			t.Errorf("parentRef identity = %s/%s, want gw-ns/byo-gw", ptr.Deref(pr.Namespace, ""), pr.Name)
		}
		if ptr.Deref(pr.SectionName, "") != "https" {
			t.Errorf("sectionName not carried through: %#v", pr.SectionName)
		}
		// The key must line up with how InferencePool parents are matched.
		if keys := resolvedGatewayKeys(got); keys[0] != (types.NamespacedName{Name: "byo-gw", Namespace: "gw-ns"}) {
			t.Errorf("resolved key = %v", keys[0])
		}
	})

	t.Run("ref namespace defaults to the service namespace", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(gateway("svc-ns", "local-gw")).Build()
		r := &LLMISVCReconciler{Client: c}

		got, err := r.resolveSpecRefGateways(t.Context(), svc(ref("local-gw", "")))
		if err != nil || len(got) != 1 {
			t.Fatalf("got %v, %v; want one gateway", got, err)
		}
		if ptr.Deref(got[0].ParentRef.Namespace, "") != "svc-ns" {
			t.Errorf("namespace = %q, want svc-ns", ptr.Deref(got[0].ParentRef.Namespace, ""))
		}
	})

	t.Run("missing gateway is skipped, not an error", func(t *testing.T) {
		// validateRouterReferences already reports missing refs as RefsInvalid;
		// failing here would mask that clearer message.
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(gateway("gw-ns", "present")).Build()
		r := &LLMISVCReconciler{Client: c}

		got, err := r.resolveSpecRefGateways(t.Context(), svc(ref("present", "gw-ns"), ref("absent", "gw-ns")))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].Gateway.Name != "present" {
			t.Fatalf("got %v, want only the present gateway", got)
		}
	})
}

func TestHTTPRouteReadinessIgnoresRemovedParents(t *testing.T) {
	const generation = 2

	parent := func(name gwapiv1.ObjectName, accepted metav1.ConditionStatus, observedGeneration int64) gwapiv1.RouteParentStatus {
		return gwapiv1.RouteParentStatus{
			ParentRef: gwapiv1.ParentReference{Name: name},
			Conditions: []metav1.Condition{
				{Type: string(gwapiv1.RouteConditionAccepted), Status: accepted, Reason: string(name), ObservedGeneration: observedGeneration},
				{Type: string(gwapiv1.RouteConditionResolvedRefs), Status: metav1.ConditionTrue, Reason: string(name), ObservedGeneration: observedGeneration},
			},
		}
	}

	tests := []struct {
		name       string
		parents    []gwapiv1.RouteParentStatus
		wantReady  bool
		wantReason string
	}{
		{
			name:      "stale entry of a removed parent",
			parents:   []gwapiv1.RouteParentStatus{parent("removed", metav1.ConditionTrue, 1), parent("kept", metav1.ConditionTrue, generation)},
			wantReady: true,
		},
		{
			name:       "stale entry of a kept parent",
			parents:    []gwapiv1.RouteParentStatus{parent("kept", metav1.ConditionTrue, 1)},
			wantReason: "kept",
		},
		{
			name:       "rejection by a kept parent is the one reported",
			parents:    []gwapiv1.RouteParentStatus{parent("removed", metav1.ConditionFalse, 1), parent("kept", metav1.ConditionFalse, generation)},
			wantReason: "kept",
		},
		{
			name:    "only a removed parent has reported",
			parents: []gwapiv1.RouteParentStatus{parent("removed", metav1.ConditionTrue, 1)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			route := &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Generation: generation}}
			route.Spec.ParentRefs = []gwapiv1.ParentReference{{Name: "kept"}}
			route.Status.Parents = tt.parents

			assert.Equal(t, tt.wantReady, IsHTTPRouteReady(route))

			cond := findNonReadyGatewayCondition(route)
			if tt.wantReason == "" {
				assert.Nil(t, cond)
				return
			}
			if assert.NotNil(t, cond) {
				assert.Equal(t, tt.wantReason, cond.Reason)
			}
		})
	}
}
