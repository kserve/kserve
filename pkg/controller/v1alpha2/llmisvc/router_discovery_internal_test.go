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
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	igwapiv1alpha2 "github.com/kserve/kserve/pkg/apis/gie/v1alpha2pool"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func noneListed(types.NamespacedName) bool { return false }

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
			got := resolvedGatewayKeys(tt.input, noneListed)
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

// Istio names the ListenerSet as the pool parent, agentgateway the Gateway behind it.
func TestPoolReadinessWithListenerSetParents(t *testing.T) {
	const (
		ns           = "ingress"
		istio        = "networking.istio.io"
		gatewayAPI   = gwapiv1.GroupName
		defaultGroup = ""
	)
	gateway := &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: "shared-gw", Namespace: ns}}
	viaGateway := ResolvedGateway{Gateway: gateway, ParentRef: gwapiv1.ParentReference{Name: "shared-gw"}}
	via := func(listenerSet string) ResolvedGateway {
		return ResolvedGateway{
			Gateway:     gateway,
			ListenerSet: &gwapiv1.ListenerSet{ObjectMeta: metav1.ObjectMeta{Name: listenerSet, Namespace: ns}},
			ParentRef:   gwapiv1.ParentReference{Kind: ptr.To(gwapiv1.Kind("ListenerSet")), Name: gwapiv1.ObjectName(listenerSet)},
		}
	}

	type poolParent struct {
		group    string
		name     string
		accepted metav1.ConditionStatus
	}
	tests := []struct {
		name     string
		resolved []ResolvedGateway
		parents  []poolParent
		want     bool
	}{
		{
			name:     "pool parent names the Gateway",
			resolved: []ResolvedGateway{via("tenant-a")},
			parents:  []poolParent{{gatewayAPI, "shared-gw", metav1.ConditionTrue}},
			want:     true,
		},
		{
			name:     "pool parent names the ListenerSet",
			resolved: []ResolvedGateway{via("tenant-a")},
			parents:  []poolParent{{istio, "tenant-a", metav1.ConditionTrue}},
			want:     true,
		},
		{
			name:     "pool rejected under the ListenerSet's name",
			resolved: []ResolvedGateway{via("tenant-a")},
			parents:  []poolParent{{istio, "shared-gw", metav1.ConditionTrue}, {istio, "tenant-a", metav1.ConditionFalse}},
		},
		{
			name:     "Gateway entry left from an earlier direct attachment is out of scope",
			resolved: []ResolvedGateway{via("tenant-a")},
			parents:  []poolParent{{istio, "shared-gw", metav1.ConditionFalse}, {istio, "tenant-a", metav1.ConditionTrue}},
			want:     true,
		},
		{
			name:     "pool parent names an unrelated ListenerSet",
			resolved: []ResolvedGateway{via("tenant-a")},
			parents:  []poolParent{{istio, "tenant-b", metav1.ConditionTrue}},
		},
		{
			name:     "a Gateway parent is not satisfied by a ListenerSet's name",
			resolved: []ResolvedGateway{viaGateway, via("tenant-a")},
			parents:  []poolParent{{istio, "tenant-a", metav1.ConditionTrue}},
		},
		{
			name:     "two ListenerSets on one Gateway, both named",
			resolved: []ResolvedGateway{via("tenant-a"), via("tenant-b")},
			parents:  []poolParent{{istio, "tenant-a", metav1.ConditionTrue}, {istio, "tenant-b", metav1.ConditionTrue}},
			want:     true,
		},
		{
			name:     "two ListenerSets on one Gateway, the second not named yet",
			resolved: []ResolvedGateway{via("tenant-a"), via("tenant-b")},
			parents:  []poolParent{{istio, "tenant-a", metav1.ConditionTrue}},
		},
		{
			name:     "two ListenerSets on one Gateway, the second rejected",
			resolved: []ResolvedGateway{via("tenant-a"), via("tenant-b")},
			parents:  []poolParent{{istio, "tenant-a", metav1.ConditionTrue}, {istio, "tenant-b", metav1.ConditionFalse}},
		},
		{
			name:     "two ListenerSets on one Gateway, the Gateway named",
			resolved: []ResolvedGateway{via("tenant-a"), via("tenant-b")},
			parents:  []poolParent{{gatewayAPI, "shared-gw", metav1.ConditionTrue}},
			want:     true,
		},
		{
			name:     "rejected Gateway sharing the ListenerSet's name is out of scope",
			resolved: []ResolvedGateway{via("tenant-a")},
			parents:  []poolParent{{gatewayAPI, "tenant-a", metav1.ConditionFalse}, {gatewayAPI, "shared-gw", metav1.ConditionTrue}},
			want:     true,
		},
		{
			name:     "accepted Gateway sharing the ListenerSet's name does not hide a rejection",
			resolved: []ResolvedGateway{via("tenant-a")},
			parents:  []poolParent{{gatewayAPI, "tenant-a", metav1.ConditionTrue}, {gatewayAPI, "shared-gw", metav1.ConditionFalse}},
		},
		{
			name:     "accepted Gateway sharing the ListenerSet's name does not stand in for its Gateway",
			resolved: []ResolvedGateway{via("tenant-a")},
			parents:  []poolParent{{defaultGroup, "tenant-a", metav1.ConditionTrue}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v1Pool := &igwapi.InferencePool{ObjectMeta: metav1.ObjectMeta{Name: "pool", Namespace: "tenant"}}
			v1alpha2Pool := &igwapiv1alpha2.InferencePool{ObjectMeta: metav1.ObjectMeta{Name: "pool", Namespace: "tenant"}}
			for _, p := range tt.parents {
				conditions := []metav1.Condition{{Type: string(igwapi.InferencePoolConditionAccepted), Status: p.accepted}}
				v1Pool.Status.Parents = append(v1Pool.Status.Parents, igwapi.ParentStatus{
					ParentRef: igwapi.ParentReference{
						Group: ptr.To(igwapi.Group(p.group)), Kind: "Gateway",
						Name: igwapi.ObjectName(p.name), Namespace: ns,
					},
					Conditions: conditions,
				})
				v1alpha2Pool.Status.Parents = append(v1alpha2Pool.Status.Parents, igwapiv1alpha2.PoolStatus{
					GatewayRef: igwapiv1alpha2.ParentGatewayReference{
						Group: ptr.To(igwapiv1alpha2.Group(p.group)), Kind: ptr.To(igwapiv1alpha2.Kind("Gateway")),
						Name: igwapiv1alpha2.ObjectName(p.name), Namespace: ptr.To(igwapiv1alpha2.Namespace(ns)),
					},
					Conditions: conditions,
				})
			}

			resolved := uniqueResolvedGateways(tt.resolved)
			assert.Equal(t, tt.want, IsInferencePoolReadyForGateways(v1Pool, v1GatewayKeys(v1Pool, resolved)), "v1")
			assert.Equal(t, tt.want, IsInferencePoolV1Alpha2ReadyForGateways(v1alpha2Pool, v1alpha2GatewayKeys(v1alpha2Pool, resolved)), "v1alpha2")
		})
	}
}

func TestGatewaysNotReadyNamesGatewayBehindTwoListenerSetsOnce(t *testing.T) {
	gateway := &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: "shared-gw", Namespace: "ingress"}}
	via := func(listenerSet string) ResolvedGateway {
		return ResolvedGateway{
			Gateway:     gateway,
			ListenerSet: &gwapiv1.ListenerSet{ObjectMeta: metav1.ObjectMeta{Name: listenerSet, Namespace: "ingress"}},
		}
	}
	llmSvc := &v1alpha2.LLMInferenceService{Spec: v1alpha2.LLMInferenceServiceSpec{
		Router: &v1alpha2.RouterSpec{Gateway: &v1alpha2.GatewaySpec{Refs: []v1alpha2.GatewayObjectReference{{}}}},
	}}

	resolved := uniqueResolvedGateways([]ResolvedGateway{via("tenant-a"), via("tenant-b")})
	(&LLMISVCReconciler{}).EvaluateGatewayConditions(t.Context(), llmSvc, resolved)

	cond := llmSvc.Status.GetCondition(v1alpha2.GatewaysReady)
	require.NotNil(t, cond)
	assert.Equal(t, "The following Gateways are not ready: [ingress/shared-gw]", cond.Message)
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
		if keys := resolvedGatewayKeys(got, noneListed); keys[0] != (types.NamespacedName{Name: "byo-gw", Namespace: "gw-ns"}) {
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
