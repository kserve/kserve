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
					require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, nil))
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
			require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, gateways))
			condition := svc.Status.GetCondition(v1alpha2.InferencePoolReady)
			require.NotNil(t, condition)
			require.Equal(t, !multiPort, condition.IsTrue(), "a legacy gateway can only make the single-port service ready")
			group := constants.InferencePoolV1Alpha2APIGroupName
			if multiPort {
				group = constants.InferencePoolV1APIGroupName
			}
			require.Equal(t, gwapiv1.Group(group), svc.Status.Router.Scheduler.InferencePool.Group)
		})
	}
}

// Without a route KServe cannot see what attaches the pool, so a gateway ref only counts
// once it appears in the pool's status.parents, and a service with no gateway refs has no
// gateway to wait for. Every kind of pool has to follow the same rule.
func TestInferencePoolReadinessWithoutRoute(t *testing.T) {
	const ns = "test-ns"
	accepted := func(gateway string) parentVerdict { return parentVerdict{gateway, metav1.ConditionTrue} }
	rejected := func(gateway string) parentVerdict { return parentVerdict{gateway, metav1.ConditionFalse} }

	tests := []struct {
		name    string
		route   bool
		refs    []string
		parents []parentVerdict
		// wantReason is checked only when wantStatus is False. An empty wantStatus
		// means the condition must be absent.
		wantStatus corev1.ConditionStatus
		wantReason string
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
			name:       "not ready when an attached ref rejects the pool",
			refs:       []string{"a", "b"},
			parents:    []parentVerdict{accepted("a"), rejected("b")},
			wantStatus: corev1.ConditionFalse,
			wantReason: "InferencePoolNotReady",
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
	}{
		{"managed v1", v1Pool("test-llm-inference-pool"), managedPoolScheduler(8000)},
		{"managed v1alpha2", v1alpha2Pool("test-llm-inference-pool"), managedPoolScheduler(8000)},
		{"managed multi-port", v1Pool("test-llm-inference-pool"), managedPoolScheduler(8000, 8001)},
		{"referenced", v1Pool("external-pool"), &v1alpha2.SchedulerSpec{
			Pool: &v1alpha2.InferencePoolSpec{Ref: &corev1.LocalObjectReference{Name: "external-pool"}},
		}},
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
				var resolved []ResolvedGateway
				for _, name := range tt.refs {
					if svc.Spec.Router.Gateway == nil {
						svc.Spec.Router.Gateway = &v1alpha2.GatewaySpec{}
					}
					svc.Spec.Router.Gateway.Refs = append(svc.Spec.Router.Gateway.Refs, v1alpha2.GatewayObjectReference{
						UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: gwapiv1.ObjectName(name), Namespace: ns},
					})
					resolved = append(resolved, ResolvedGateway{
						Gateway:   &gwapiv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}},
						ParentRef: gwapiv1.ParentReference{Name: gwapiv1.ObjectName(name)},
					})
				}

				require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, resolved))

				cond := svc.Status.GetCondition(v1alpha2.InferencePoolReady)
				if tt.wantStatus == "" {
					require.Nil(t, cond)
				} else {
					require.NotNil(t, cond)
					require.Equal(t, tt.wantStatus, cond.Status, cond.Message)
					if tt.wantStatus == corev1.ConditionFalse {
						require.Equal(t, tt.wantReason, cond.Reason)
					}
				}
			})
		}
	}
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

		require.NoError(t, r.EvaluateInferencePoolConditions(t.Context(), svc, nil))
		cond := svc.Status.GetCondition(v1alpha2.InferencePoolReady)
		require.NotNil(t, cond)
		require.True(t, cond.IsFalse())
		require.Equal(t, "InferencePoolFetchError", cond.Reason)
	}
}

// parentVerdict is a gateway's Accepted status on a pool.
type parentVerdict struct {
	gateway  string
	accepted metav1.ConditionStatus
}

func (p parentVerdict) conditions() []metav1.Condition {
	return []metav1.Condition{{Type: string(igwapi.InferencePoolConditionAccepted), Status: p.accepted, Reason: "Test"}}
}

func v1Pool(name string) func([]parentVerdict) client.Object {
	return func(parents []parentVerdict) client.Object {
		pool := &igwapi.InferencePool{ObjectMeta: metav1.ObjectMeta{Name: name}}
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
		pool := &igwapiv1alpha2.InferencePool{ObjectMeta: metav1.ObjectMeta{Name: name}}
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
