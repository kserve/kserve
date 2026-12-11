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

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	igwapiv1alpha2 "github.com/kserve/kserve/pkg/apis/gie/v1alpha2pool"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

func TestManagedInferencePoolAPIBeforeGatewayAcceptance(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ports []igwapi.Port
		group string
	}{
		{"single port retains legacy routing", []igwapi.Port{{Number: 8000}}, "inference.networking.x-k8s.io"},
		{"multiple ports require v1 routing", []igwapi.Port{{Number: 8000}, {Number: 8001}}, constants.InferencePoolV1APIGroupName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, gwapiv1.Install(scheme))
			require.NoError(t, igwapi.Install(scheme))
			r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).Build()}
			svc := invalidRouteService()
			svc.Status.Router = &v1alpha2.RouterStatus{}
			svc.Spec.Router.Scheduler = &v1alpha2.SchedulerSpec{Pool: &v1alpha2.InferencePoolSpec{Spec: &igwapi.InferencePoolSpec{TargetPorts: tc.ports}}}
			svc.Spec.Router.Route.HTTP.Spec.Rules[0].BackendRefs = []gwapiv1.HTTPBackendRef{{
				BackendRef: gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{
					Group: ptr.To(gwapiv1.Group(constants.InferencePoolV1APIGroupName)), Kind: ptr.To(gwapiv1.Kind("InferencePool")), Name: "test-llm-inference-pool",
				}},
			}}
			route, err := r.expectedHTTPRoute(t.Context(), svc, &Config{})
			require.NoError(t, err)
			require.Equal(t, gwapiv1.Group(tc.group), *route.Spec.Rules[0].BackendRefs[0].Group)
			if len(tc.ports) > 1 {
				// v1-only discovery must work for multi-port pools, before and after pool creation.
				for _, exists := range []bool{false, true} {
					if exists {
						require.NoError(t, r.Create(t.Context(), &igwapi.InferencePool{ObjectMeta: metav1.ObjectMeta{Name: "test-llm-inference-pool", Namespace: svc.Namespace}}))
					}
					require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, nil, nil))
					require.Equal(t, gwapiv1.Group(constants.InferencePoolV1APIGroupName), svc.Status.Router.Scheduler.InferencePool.Group)
				}
			}
		})
	}
}

func TestMultiPortPoolCannotUseLegacyReadiness(t *testing.T) {
	for _, multiPort := range []bool{false, true} {
		t.Run(map[bool]string{false: "single port", true: "multiple ports"}[multiPort], func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, igwapi.Install(scheme))
			require.NoError(t, igwapiv1alpha2.Install(scheme))
			svc := invalidRouteService()
			svc.Status.Router = &v1alpha2.RouterStatus{}
			ports := []igwapi.Port{{Number: 8000}}
			if multiPort {
				ports = append(ports, igwapi.Port{Number: 8001})
			}
			svc.Spec.Router.Scheduler = &v1alpha2.SchedulerSpec{Pool: &v1alpha2.InferencePoolSpec{Spec: &igwapi.InferencePoolSpec{TargetPorts: ports}}}
			meta := metav1.ObjectMeta{Name: "test-llm-inference-pool", Namespace: svc.Namespace, Generation: 1}
			legacy := &igwapiv1alpha2.InferencePool{ObjectMeta: meta, Status: igwapiv1alpha2.InferencePoolStatus{
				Parents: []igwapiv1alpha2.PoolStatus{{
					GatewayRef: igwapiv1alpha2.ParentGatewayReference{Name: "gateway"},
					Conditions: []metav1.Condition{{Type: "Accepted", Status: metav1.ConditionTrue, ObservedGeneration: 1}},
				}},
			}}
			current := &igwapi.InferencePool{ObjectMeta: meta, Status: igwapi.InferencePoolStatus{
				Parents: []igwapi.ParentStatus{{
					ParentRef:  igwapi.ParentReference{Name: "gateway"},
					Conditions: []metav1.Condition{{Type: "Accepted", Status: metav1.ConditionFalse, Reason: "NotSupportedByGateway", ObservedGeneration: 1}},
				}},
			}}
			r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(current, legacy).Build()}
			gateways := []ResolvedGateway{{Gateway: &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: svc.Namespace}}, ParentRef: gwapiv1.ParentReference{Name: "gateway"}}}
			features := &v1alpha2.SchedulerFeatures{FlowControl: v1alpha2.FlowControlEnabled}
			require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, gateways, features))
			condition := svc.Status.GetCondition(v1alpha2.InferencePoolReady)
			require.NotNil(t, condition)
			require.Equal(t, !multiPort, condition.IsTrue(), "a legacy gateway can only make the single-port service ready")
			group := constants.InferencePoolV1Alpha2APIGroupName
			if multiPort {
				group = constants.InferencePoolV1APIGroupName
			}
			require.Equal(t, gwapiv1.Group(group), svc.Status.Router.Scheduler.InferencePool.Group)
			require.Equal(t, features, svc.Status.Router.Scheduler.Features)
		})
	}
}

// Without a route KServe cannot see what attaches the pool, so a gateway ref only counts
// once it appears in the pool's status.parents, and a service with no gateway refs has no
// gateway to wait for. Every kind of pool has to follow the same rule.
func TestInferencePoolReadinessWithoutRoute(t *testing.T) {
	const ns = "test-ns"
	accepted := func(gateway string) parentVerdict {
		return parentVerdict{gateway: gateway, accepted: metav1.ConditionTrue}
	}
	rejected := func(gateway string) parentVerdict {
		return parentVerdict{gateway: gateway, accepted: metav1.ConditionFalse}
	}

	tests := []struct {
		name    string
		route   bool
		refs    []string
		parents []parentVerdict
		// wantReason is checked only when wantStatus is False. An empty wantStatus
		// means the condition must be absent.
		wantStatus corev1.ConditionStatus
		wantReason string
		// wantMessage lists substrings of the condition message; the pool's API group
		// is checked with them.
		wantMessage []string
	}{
		{
			name:       "ready when only one of two refs attaches the pool",
			refs:       []string{"a", "b"},
			parents:    []parentVerdict{accepted("a")},
			wantStatus: corev1.ConditionTrue,
		},
		{
			name:       "ready when every ref attaches the pool",
			refs:       []string{"a", "b"},
			parents:    []parentVerdict{accepted("a"), accepted("b")},
			wantStatus: corev1.ConditionTrue,
		},
		{
			name:        "not ready when an attached ref rejects the pool",
			refs:        []string{"a", "b"},
			parents:     []parentVerdict{accepted("a"), rejected("b")},
			wantStatus:  corev1.ConditionFalse,
			wantReason:  "InferencePoolNotReady",
			wantMessage: []string{"Gateway test-ns/b on", `Accepted="False"`},
		},
		{
			name:        "not ready while an attached ref has not set Accepted",
			refs:        []string{"a", "b"},
			parents:     []parentVerdict{accepted("a"), {gateway: "b"}},
			wantStatus:  corev1.ConditionFalse,
			wantReason:  "InferencePoolNotReady",
			wantMessage: []string{"Gateway test-ns/b has not set Accepted"},
		},
		{
			name:        "not ready when an attached ref accepted an older pool generation",
			refs:        []string{"a", "b"},
			parents:     []parentVerdict{accepted("a"), {gateway: "b", accepted: metav1.ConditionTrue, stale: true}},
			wantStatus:  corev1.ConditionFalse,
			wantReason:  "InferencePoolNotReady",
			wantMessage: []string{"Gateway test-ns/b last accepted", "at generation 1,"},
		},
		{
			name:        "reports a rejection over a stale entry",
			refs:        []string{"a", "b"},
			parents:     []parentVerdict{{gateway: "a", accepted: metav1.ConditionTrue, stale: true}, rejected("b")},
			wantStatus:  corev1.ConditionFalse,
			wantReason:  "InferencePoolNotReady",
			wantMessage: []string{"Gateway test-ns/b on", `Accepted="False"`},
		},
		{
			name:        "reports a rejection over an entry without Accepted",
			refs:        []string{"a", "b"},
			parents:     []parentVerdict{{gateway: "a"}, rejected("b")},
			wantStatus:  corev1.ConditionFalse,
			wantReason:  "InferencePoolNotReady",
			wantMessage: []string{"Gateway test-ns/b on", `Accepted="False"`},
		},
		{
			name:       "waits when no ref attaches the pool",
			refs:       []string{"a", "b"},
			wantStatus: corev1.ConditionFalse,
			wantReason: "WaitingForGateway",
		},
		{
			name:       "waits when only an unreferenced gateway accepts the pool",
			refs:       []string{"a", "b"},
			parents:    []parentVerdict{accepted("old")},
			wantStatus: corev1.ConditionFalse,
			wantReason: "WaitingForGateway",
		},
		{
			name:       "ignores a rejection from an unreferenced gateway",
			refs:       []string{"a", "b"},
			parents:    []parentVerdict{accepted("a"), rejected("old")},
			wantStatus: corev1.ConditionTrue,
		},
		{
			name: "not evaluated without refs when nothing attaches the pool",
		},
		{
			name:    "not evaluated without refs when a gateway accepts the pool",
			parents: []parentVerdict{accepted("a")},
		},
		{
			name:    "not evaluated without refs when a gateway rejects the pool",
			parents: []parentVerdict{rejected("a")},
		},
		{
			name:       "with a route every resolved gateway still has to accept the pool",
			route:      true,
			refs:       []string{"a", "b"},
			parents:    []parentVerdict{accepted("a")},
			wantStatus: corev1.ConditionFalse,
			wantReason: "WaitingForGateway",
		},
		{
			name:       "with a route that resolves no gateway the service still waits",
			route:      true,
			parents:    []parentVerdict{accepted("a")},
			wantStatus: corev1.ConditionFalse,
			wantReason: "WaitingForGateway",
		},
	}

	pools := []struct {
		name  string
		pool  func(parents []parentVerdict) client.Object
		sched *v1alpha2.SchedulerSpec
		group string
	}{
		{"managed v1", v1Pool("test-llm-inference-pool"), managedPoolScheduler(8000), constants.InferencePoolV1APIGroupName},
		{"managed v1alpha2", v1alpha2Pool("test-llm-inference-pool"), managedPoolScheduler(8000), constants.InferencePoolV1Alpha2APIGroupName},
		{"managed multi-port", v1Pool("test-llm-inference-pool"), managedPoolScheduler(8000, 8001), constants.InferencePoolV1APIGroupName},
		{"referenced", v1Pool("external-pool"), &v1alpha2.SchedulerSpec{
			Pool: &v1alpha2.InferencePoolSpec{Ref: &corev1.LocalObjectReference{Name: "external-pool"}},
		}, constants.InferencePoolV1APIGroupName},
	}

	for _, pool := range pools {
		for _, tt := range tests {
			t.Run(pool.name+"/"+tt.name, func(t *testing.T) {
				scheme := runtime.NewScheme()
				require.NoError(t, igwapi.Install(scheme))
				require.NoError(t, igwapiv1alpha2.Install(scheme))
				obj := pool.pool(tt.parents)
				obj.SetNamespace(ns)
				r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()}

				svc := invalidRouteService()
				svc.Spec.Router.Scheduler = pool.sched
				if !tt.route {
					svc.Spec.Router.Route = nil
				}
				resolved := addGatewayRefs(svc, ns, tt.refs...)

				require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, resolved, nil))
				if pool.sched.Pool.Ref != nil {
					// The referenced pool has no endpointPickerRef, so no picker is reported.
					require.Nil(t, svc.Status.Router.Scheduler.Service)
				}

				cond := svc.Status.GetCondition(v1alpha2.InferencePoolReady)
				if tt.wantStatus == "" {
					require.Nil(t, cond)
				} else {
					require.NotNil(t, cond)
					require.Equal(t, tt.wantStatus, cond.Status, cond.Message)
					if tt.wantStatus == corev1.ConditionFalse {
						require.Equal(t, tt.wantReason, cond.Reason)
					}
					for _, want := range tt.wantMessage {
						require.Contains(t, cond.Message, want)
					}
					if len(tt.wantMessage) > 0 {
						require.Contains(t, cond.Message, "("+pool.group+")")
					}
				}
			})
		}
	}
}

// Without a route, a managed single-port pool has a v1 and a v1alpha2 copy, and KServe cannot
// tell which copy each gateway serves. A referenced gateway counts by the copy it accepts, so an
// entry it left on the other copy does not block, and another gateway's rejection still does.
func TestInferencePoolReadinessWithoutRouteAcrossPoolVersions(t *testing.T) {
	const ns = "test-ns"
	accepted := func(gateway string) parentVerdict {
		return parentVerdict{gateway: gateway, accepted: metav1.ConditionTrue}
	}
	rejected := func(gateway string) parentVerdict {
		return parentVerdict{gateway: gateway, accepted: metav1.ConditionFalse}
	}

	tests := []struct {
		name         string
		v1, v1alpha2 []parentVerdict
		wantStatus   corev1.ConditionStatus
		wantReason   string
		wantMessage  []string
	}{
		{
			name:       "ready when each ref accepts the copy it attaches",
			v1:         []parentVerdict{accepted("a")},
			v1alpha2:   []parentVerdict{accepted("b")},
			wantStatus: corev1.ConditionTrue,
		},
		{
			name:        "not ready when a ref rejects the v1alpha2 copy",
			v1:          []parentVerdict{accepted("a")},
			v1alpha2:    []parentVerdict{rejected("b")},
			wantStatus:  corev1.ConditionFalse,
			wantReason:  "InferencePoolNotReady",
			wantMessage: []string{"Gateway test-ns/b on", "(" + constants.InferencePoolV1Alpha2APIGroupName + ")", `Accepted="False"`},
		},
		{
			name:        "not ready when a ref rejects the v1 copy",
			v1:          []parentVerdict{rejected("a")},
			v1alpha2:    []parentVerdict{accepted("b")},
			wantStatus:  corev1.ConditionFalse,
			wantReason:  "InferencePoolNotReady",
			wantMessage: []string{"Gateway test-ns/a on", "(" + constants.InferencePoolV1APIGroupName + ")", `Accepted="False"`},
		},
		{
			name:       "ready when a gateway rejects the copy it does not serve",
			v1:         []parentVerdict{accepted("a")},
			v1alpha2:   []parentVerdict{rejected("a")},
			wantStatus: corev1.ConditionTrue,
		},
		{
			name:       "ready when a gateway accepted the copy it does not serve at an older generation",
			v1:         []parentVerdict{accepted("a")},
			v1alpha2:   []parentVerdict{{gateway: "a", accepted: metav1.ConditionTrue, stale: true}},
			wantStatus: corev1.ConditionTrue,
		},
		{
			name:        "not ready when a gateway rejects the only copy it lists, whatever another gateway does",
			v1:          []parentVerdict{accepted("a"), rejected("b")},
			v1alpha2:    []parentVerdict{accepted("a")},
			wantStatus:  corev1.ConditionFalse,
			wantReason:  "InferencePoolNotReady",
			wantMessage: []string{"Gateway test-ns/b on", "(" + constants.InferencePoolV1APIGroupName + ")", `Accepted="False"`},
		},
		{
			name:       "ready when one gateway accepts both copies",
			v1:         []parentVerdict{accepted("a")},
			v1alpha2:   []parentVerdict{accepted("a")},
			wantStatus: corev1.ConditionTrue,
		},
		{
			name:       "ignores a rejection from an unreferenced gateway",
			v1:         []parentVerdict{accepted("a")},
			v1alpha2:   []parentVerdict{rejected("old")},
			wantStatus: corev1.ConditionTrue,
		},
		{
			name:       "waits when neither copy lists a ref",
			v1:         []parentVerdict{accepted("old")},
			wantStatus: corev1.ConditionFalse,
			wantReason: "WaitingForGateway",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, igwapi.Install(scheme))
			require.NoError(t, igwapiv1alpha2.Install(scheme))
			v1Copy := v1Pool("test-llm-inference-pool")(tt.v1)
			v1Copy.SetNamespace(ns)
			v1alpha2Copy := v1alpha2Pool("test-llm-inference-pool")(tt.v1alpha2)
			v1alpha2Copy.SetNamespace(ns)
			r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(v1Copy, v1alpha2Copy).Build()}

			svc := invalidRouteService()
			svc.Spec.Router.Scheduler = managedPoolScheduler(8000)
			svc.Spec.Router.Route = nil
			resolved := addGatewayRefs(svc, ns, "a", "b")

			require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, resolved, nil))

			cond := svc.Status.GetCondition(v1alpha2.InferencePoolReady)
			require.NotNil(t, cond)
			require.Equal(t, tt.wantStatus, cond.Status, cond.Message)
			if tt.wantStatus == corev1.ConditionFalse {
				require.Equal(t, tt.wantReason, cond.Reason)
			}
			for _, want := range tt.wantMessage {
				require.Contains(t, cond.Message, want)
			}
		})
	}
}

// Without a route, status.router.scheduler.inferencePool.group tells a consumer which copy to
// use. A gateway ref that accepted only the v1alpha2 copy decides it, otherwise v1 is reported.
func TestInferencePoolGroupWithoutRoute(t *testing.T) {
	const ns = "test-ns"
	for _, tt := range []struct {
		name      string
		refs      []string
		v1alpha2  []parentVerdict
		wantGroup string
	}{
		{"v1 without refs", nil, nil, constants.InferencePoolV1APIGroupName},
		{"v1 before a ref accepts either copy", []string{"a"}, nil, constants.InferencePoolV1APIGroupName},
		{"v1alpha2 when a ref accepts only that copy", []string{"a"}, []parentVerdict{{gateway: "a", accepted: metav1.ConditionTrue}}, constants.InferencePoolV1Alpha2APIGroupName},
	} {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, igwapi.Install(scheme))
			require.NoError(t, igwapiv1alpha2.Install(scheme))
			v1Copy := v1Pool("test-llm-inference-pool")(nil)
			v1Copy.SetNamespace(ns)
			v1alpha2Copy := v1alpha2Pool("test-llm-inference-pool")(tt.v1alpha2)
			v1alpha2Copy.SetNamespace(ns)
			r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(v1Copy, v1alpha2Copy).Build()}

			svc := invalidRouteService()
			svc.Spec.Router.Scheduler = managedPoolScheduler(8000)
			svc.Spec.Router.Route = nil
			resolved := addGatewayRefs(svc, ns, tt.refs...)

			require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, resolved, nil))
			require.Equal(t, gwapiv1.Group(tt.wantGroup), svc.Status.Router.Scheduler.InferencePool.Group)
		})
	}
}

// addGatewayRefs adds a spec.router.gateway.refs entry per name and returns the gateways
// the resolver would produce for them.
func addGatewayRefs(svc *v1alpha2.LLMInferenceService, ns string, names ...string) []ResolvedGateway {
	resolved := make([]ResolvedGateway, 0, len(names))
	for _, name := range names {
		if svc.Spec.Router.Gateway == nil {
			svc.Spec.Router.Gateway = &v1alpha2.GatewaySpec{}
		}
		svc.Spec.Router.Gateway.Refs = append(svc.Spec.Router.Gateway.Refs, v1alpha2.GatewayObjectReference{
			UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: gwapiv1.ObjectName(name), Namespace: gwapiv1.Namespace(ns)},
		})
		resolved = append(resolved, ResolvedGateway{
			Gateway:   &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}},
			ParentRef: gwapiv1.ParentReference{Name: gwapiv1.ObjectName(name)},
		})
	}
	return resolved
}

// A service that waits for no gateway must still report a pool it cannot find.
func TestInferencePoolFetchErrorWithoutRouteOrRefs(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, igwapi.Install(scheme))
	require.NoError(t, igwapiv1alpha2.Install(scheme))

	for _, ports := range [][]int32{{8000}, {8000, 8001}} {
		svc := invalidRouteService()
		svc.Spec.Router.Route = nil
		svc.Spec.Router.Scheduler = managedPoolScheduler(ports...)
		r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).Build()}

		require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, nil, nil))
		cond := svc.Status.GetCondition(v1alpha2.InferencePoolReady)
		require.NotNil(t, cond)
		require.True(t, cond.IsFalse())
		require.Equal(t, "InferencePoolFetchError", cond.Reason)
	}
}

// testPoolGeneration is the generation of every pool these tests build.
const testPoolGeneration = 2

// parentVerdict is a gateway's Accepted status on a pool.
type parentVerdict struct {
	gateway string
	// accepted is empty when the gateway has listed the pool but not set Accepted yet.
	accepted metav1.ConditionStatus
	// stale marks an Accepted condition observed for an older pool generation.
	stale bool
}

func (p parentVerdict) conditions() []metav1.Condition {
	if p.accepted == "" {
		return nil
	}
	observed := int64(testPoolGeneration)
	if p.stale {
		observed--
	}
	return []metav1.Condition{{Type: string(igwapi.InferencePoolConditionAccepted), Status: p.accepted, Reason: "Test", ObservedGeneration: observed}}
}

func v1Pool(name string) func([]parentVerdict) client.Object {
	return func(parents []parentVerdict) client.Object {
		pool := &igwapi.InferencePool{ObjectMeta: metav1.ObjectMeta{Name: name, Generation: testPoolGeneration}}
		for _, p := range parents {
			pool.Status.Parents = append(pool.Status.Parents, igwapi.ParentStatus{
				ParentRef: igwapi.ParentReference{Name: igwapi.ObjectName(p.gateway)}, Conditions: p.conditions(),
			})
		}
		return pool
	}
}

func v1alpha2Pool(name string) func([]parentVerdict) client.Object {
	return func(parents []parentVerdict) client.Object {
		pool := &igwapiv1alpha2.InferencePool{ObjectMeta: metav1.ObjectMeta{Name: name, Generation: testPoolGeneration}}
		for _, p := range parents {
			pool.Status.Parents = append(pool.Status.Parents, igwapiv1alpha2.PoolStatus{
				GatewayRef: igwapiv1alpha2.ParentGatewayReference{Name: igwapiv1alpha2.ObjectName(p.gateway)}, Conditions: p.conditions(),
			})
		}
		return pool
	}
}

func managedPoolScheduler(ports ...int32) *v1alpha2.SchedulerSpec {
	spec := &igwapi.InferencePoolSpec{}
	for _, port := range ports {
		spec.TargetPorts = append(spec.TargetPorts, igwapi.Port{Number: igwapi.PortNumber(port)})
	}
	return &v1alpha2.SchedulerSpec{Pool: &v1alpha2.InferencePoolSpec{Spec: spec}}
}
