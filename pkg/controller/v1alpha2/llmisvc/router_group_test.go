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
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	v1alpha2 "github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

func TestRouterSpecHasGroup(t *testing.T) {
	tests := []struct {
		name   string
		llmSvc *v1alpha2.LLMInferenceService
		want   bool
	}{
		{
			name:   "nil router",
			llmSvc: &v1alpha2.LLMInferenceService{},
			want:   false,
		},
		{
			name: "nil route",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{},
				},
			},
			want: false,
		},
		{
			name: "no group",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Route: &v1alpha2.GatewayRoutesSpec{
							Weight: ptr.To(int32(1)),
						},
					},
				},
			},
			want: false,
		},
		{
			name: "group set",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Route: &v1alpha2.GatewayRoutesSpec{
							Group:  ptr.To("llama-70b"),
							Weight: ptr.To(int32(9)),
						},
					},
				},
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.llmSvc.Spec.Router.HasGroup())
		})
	}
}

func TestFilterEligibleMembers(t *testing.T) {
	now := metav1.Now()

	t.Run("excludes terminating members", func(t *testing.T) {
		m := routableMember("v1", "llama-70b", 9, now)
		m.DeletionTimestamp = &now
		members := []v1alpha2.LLMInferenceService{
			m,
			routableMember("v2", "llama-70b", 1, now),
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 1)
		assert.Equal(t, "v2", eligible[0].Name)
	})

	t.Run("excludes peer without any status", func(t *testing.T) {
		peer := memberSvc("v2", "llama-70b", 1, false, now)
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 1)
		assert.Equal(t, "v1", eligible[0].Name)
	})

	// A route write leaves the writer's HTTPRoutesReady (and so RouterReady) False
	// until the gateway re-accepts the new generation. Peers route to the member's
	// backend, not through its route, so that must not evict it: evicting rewrites
	// the peers' routes, un-accepts them in turn, and the group never settles.
	t.Run("includes peer whose own route is not yet accepted", func(t *testing.T) {
		peer := routableMember("v2", "llama-70b", 1, now)
		setRouteNotAccepted(&peer)
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 2)
	})

	t.Run("excludes scheduler peer with InferencePoolReady False", func(t *testing.T) {
		peer := routableMember("v2", "llama-70b", 1, now)
		peer.Status.SetConditions(apis.Conditions{
			{Type: v1alpha2.InferencePoolReady, Status: corev1.ConditionFalse},
			{Type: v1alpha2.SchedulerWorkloadReady, Status: corev1.ConditionTrue},
		})
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 1)
		assert.Equal(t, "v1", eligible[0].Name)
	})

	t.Run("excludes scheduler peer without InferencePoolReady", func(t *testing.T) {
		peer := routableMember("v2", "llama-70b", 1, now)
		peer.Status.SetConditions(apis.Conditions{
			{Type: v1alpha2.SchedulerWorkloadReady, Status: corev1.ConditionTrue},
		})
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 1)
		assert.Equal(t, "v1", eligible[0].Name)
	})

	t.Run("includes service-backed peer without pool conditions", func(t *testing.T) {
		peer := routableMember("v2", "llama-70b", 1, now)
		peer.Spec.Router.Scheduler = nil
		peer.Status.SetConditions(apis.Conditions{
			{Type: v1alpha2.HTTPRoutesReady, Status: corev1.ConditionFalse},
			{Type: v1alpha2.RouterReady, Status: corev1.ConditionFalse},
		})
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 2)
	})

	t.Run("excludes peer with SchedulerWorkloadReady False", func(t *testing.T) {
		peer := routableMember("v2", "llama-70b", 1, now)
		peer.Status.SetConditions(apis.Conditions{
			{Type: v1alpha2.InferencePoolReady, Status: corev1.ConditionTrue},
			{Type: v1alpha2.SchedulerWorkloadReady, Status: corev1.ConditionFalse},
		})
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 1)
		assert.Equal(t, "v1", eligible[0].Name)
	})

	t.Run("excludes peer with zero available replicas", func(t *testing.T) {
		peer := routableMember("v2", "llama-70b", 1, now)
		peer.Status.Workloads.Primary.ReadyReplicas = ptr.To(int32(0))
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 1)
		assert.Equal(t, "v1", eligible[0].Name)
	})

	t.Run("self always included regardless of status", func(t *testing.T) {
		self := memberSvc("self", "llama-70b", 9, false, now)
		members := []v1alpha2.LLMInferenceService{self}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 1)
		assert.Equal(t, "self", eligible[0].Name)
	})

	t.Run("excludes peer with zero prefill replicas", func(t *testing.T) {
		peer := routableMember("v2", "llama-70b", 1, now)
		peer.Status.Workloads.Prefill = &v1alpha2.ObservedWorkloadStatus{
			TypedLocalObjectReference: corev1.TypedLocalObjectReference{
				APIGroup: ptr.To("apps"), Kind: "Deployment", Name: "v2-prefill",
			},
			ReadyReplicas: ptr.To(int32(0)),
		}
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 1)
		assert.Equal(t, "v1", eligible[0].Name)
	})

	t.Run("excludes peer with nil scheduler replicas", func(t *testing.T) {
		peer := routableMember("v2", "llama-70b", 1, now)
		peer.Status.Workloads.Scheduler = &v1alpha2.ObservedWorkloadStatus{
			TypedLocalObjectReference: corev1.TypedLocalObjectReference{
				APIGroup: ptr.To("apps"), Kind: "Deployment", Name: "v2-scheduler",
			},
		}
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 1)
		assert.Equal(t, "v1", eligible[0].Name)
	})

	t.Run("includes force-stopped peer for group status visibility", func(t *testing.T) {
		peer := memberSvc("v2", "llama-70b", 1, true, now)
		peer.Status.Workloads = nil
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			peer,
		}
		eligible := filterEligibleMembers(members, "self")
		require.Len(t, eligible, 2)
	})

	t.Run("includes routable peers", func(t *testing.T) {
		members := []v1alpha2.LLMInferenceService{
			routableMember("v1", "llama-70b", 9, now),
			routableMember("v2", "llama-70b", 1, now),
		}
		eligible := filterEligibleMembers(members, "v1")
		assert.Len(t, eligible, 2)
	})
}

func TestUpdateGroupStatus(t *testing.T) {
	t.Run("populates group status from resolved members", func(t *testing.T) {
		llmSvc := &v1alpha2.LLMInferenceService{
			Spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Route: &v1alpha2.GatewayRoutesSpec{
						Group: ptr.To("llama-70b"),
					},
				},
			},
		}

		resolved := []resolvedMember{
			{name: "v1", weight: 9, backendRef: gwapiv1.BackendObjectReference{Name: "v1-pool"}},
			{name: "v2", weight: 1, backendRef: gwapiv1.BackendObjectReference{Name: "v2-pool"}},
		}

		updateGroupStatus(llmSvc, resolved)

		require.NotNil(t, llmSvc.Status.Router)
		require.NotNil(t, llmSvc.Status.Router.Group)
		assert.Equal(t, "llama-70b", llmSvc.Status.Router.Group.Name)
		require.Len(t, llmSvc.Status.Router.Group.Members, 2)
		assert.Equal(t, "v1", llmSvc.Status.Router.Group.Members[0].Name)
		assert.Equal(t, int32(9), llmSvc.Status.Router.Group.Members[0].Weight)
		assert.Equal(t, "v2", llmSvc.Status.Router.Group.Members[1].Name)
		assert.Equal(t, int32(1), llmSvc.Status.Router.Group.Members[1].Weight)
	})

	t.Run("creates RouterStatus if nil", func(t *testing.T) {
		llmSvc := &v1alpha2.LLMInferenceService{
			Spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Route: &v1alpha2.GatewayRoutesSpec{
						Group: ptr.To("g"),
					},
				},
			},
		}

		updateGroupStatus(llmSvc, []resolvedMember{{name: "v1", weight: 1}})

		require.NotNil(t, llmSvc.Status.Router)
		assert.Equal(t, "g", llmSvc.Status.Router.Group.Name)
	})
}

func TestRewriteRulesForGroup(t *testing.T) {
	t.Run("replaces controller-managed backendRefs with group members", func(t *testing.T) {
		llmSvc := &v1alpha2.LLMInferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-svc"},
		}
		route := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{
						BackendRefs: []gwapiv1.HTTPBackendRef{
							{BackendRef: gwapiv1.BackendRef{
								BackendObjectReference: gwapiv1.BackendObjectReference{
									Kind: ptr.To(gwapiv1.Kind("InferencePool")),
									Name: "my-svc-inference-pool",
								},
							}},
						},
					},
				},
			},
		}

		members := []resolvedMember{
			{name: "v1", weight: 9, backendRef: gwapiv1.BackendObjectReference{Name: "v1-pool"}},
			{name: "v2", weight: 1, backendRef: gwapiv1.BackendObjectReference{Name: "v2-pool"}},
		}

		rewriteRulesForGroup(route, llmSvc, members)

		require.Len(t, route.Spec.Rules[0].BackendRefs, 2)
		assert.Equal(t, gwapiv1.ObjectName("v1-pool"), route.Spec.Rules[0].BackendRefs[0].Name)
		assert.Equal(t, int32(9), *route.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, gwapiv1.ObjectName("v2-pool"), route.Spec.Rules[0].BackendRefs[1].Name)
		assert.Equal(t, int32(1), *route.Spec.Rules[0].BackendRefs[1].Weight)
	})

	t.Run("skips rules with only custom backendRefs", func(t *testing.T) {
		llmSvc := &v1alpha2.LLMInferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-svc"},
		}
		route := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{
						BackendObjectReference: gwapiv1.BackendObjectReference{
							Kind: ptr.To(gwapiv1.Kind("InferencePool")),
							Name: "my-svc-inference-pool",
						},
					}}}},
					{BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{
						BackendObjectReference: gwapiv1.BackendObjectReference{
							Kind: ptr.To(gwapiv1.Kind("Service")),
							Name: "user-custom-svc",
						},
					}}}},
				},
			},
		}

		members := []resolvedMember{
			{name: "v1", weight: 5, backendRef: gwapiv1.BackendObjectReference{Name: "v1-pool"}},
		}

		rewriteRulesForGroup(route, llmSvc, members)

		require.Len(t, route.Spec.Rules[0].BackendRefs, 1, "controller-managed rule should be rewritten")
		assert.Equal(t, gwapiv1.ObjectName("v1-pool"), route.Spec.Rules[0].BackendRefs[0].Name)

		require.Len(t, route.Spec.Rules[1].BackendRefs, 1, "custom rule should be untouched")
		assert.Equal(t, gwapiv1.ObjectName("user-custom-svc"), route.Spec.Rules[1].BackendRefs[0].Name)
	})
}

func TestIsExpectedBackendRef(t *testing.T) {
	svc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "my-svc"},
	}
	svcWithScheduler := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "my-svc"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Pool: &v1alpha2.InferencePoolSpec{
						Ref: &corev1.LocalObjectReference{Name: "custom-pool"},
					},
				},
			},
		},
	}

	tests := []struct {
		name string
		svc  *v1alpha2.LLMInferenceService
		ref  gwapiv1.BackendRef
		want bool
	}{
		{
			name: "default InferencePool matches",
			svc:  svc,
			ref:  gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{Kind: ptr.To(gwapiv1.Kind("InferencePool")), Name: "my-svc-inference-pool"}},
			want: true,
		},
		{
			name: "workload Service matches",
			svc:  svc,
			ref:  gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{Kind: ptr.To(gwapiv1.Kind("Service")), Name: gwapiv1.ObjectName(workloadServiceName(svc))}},
			want: true,
		},
		{
			name: "custom pool ref matches",
			svc:  svcWithScheduler,
			ref:  gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{Kind: ptr.To(gwapiv1.Kind("InferencePool")), Name: "custom-pool"}},
			want: true,
		},
		{
			name: "user InferencePool does not match",
			svc:  svc,
			ref:  gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{Kind: ptr.To(gwapiv1.Kind("InferencePool")), Name: "user-custom-pool"}},
			want: false,
		},
		{
			name: "user Service does not match",
			svc:  svc,
			ref:  gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{Kind: ptr.To(gwapiv1.Kind("Service")), Name: "user-custom-svc"}},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isExpectedBackendRef(tt.svc, tt.ref))
		})
	}
}

func TestTrafficFieldsChanged(t *testing.T) {
	now := metav1.Now()
	stoppedWithBaseRef := func(statusAnnotations map[string]string) *v1alpha2.LLMInferenceService {
		s := memberSvc("v1", "g", 9, true, now)
		s.Spec.BaseRefs = []corev1.LocalObjectReference{{Name: "config"}}
		s.Status.Annotations = statusAnnotations
		return &s
	}
	tests := []struct {
		name string
		old  *v1alpha2.LLMInferenceService
		new  *v1alpha2.LLMInferenceService
		want bool
	}{
		{
			name: "no traffic fields on either",
			old:  &v1alpha2.LLMInferenceService{},
			new:  &v1alpha2.LLMInferenceService{},
			want: false,
		},
		{
			name: "group added",
			old:  &v1alpha2.LLMInferenceService{},
			new:  &v1alpha2.LLMInferenceService{Spec: v1alpha2.LLMInferenceServiceSpec{Router: &v1alpha2.RouterSpec{Route: &v1alpha2.GatewayRoutesSpec{Group: ptr.To("g")}}}},
			want: true,
		},
		{
			name: "group removed",
			old:  &v1alpha2.LLMInferenceService{Spec: v1alpha2.LLMInferenceServiceSpec{Router: &v1alpha2.RouterSpec{Route: &v1alpha2.GatewayRoutesSpec{Group: ptr.To("g")}}}},
			new:  &v1alpha2.LLMInferenceService{},
			want: true,
		},
		{
			name: "weight changed",
			old:  &v1alpha2.LLMInferenceService{Spec: v1alpha2.LLMInferenceServiceSpec{Router: &v1alpha2.RouterSpec{Route: &v1alpha2.GatewayRoutesSpec{Group: ptr.To("g"), Weight: ptr.To(int32(9))}}}},
			new:  &v1alpha2.LLMInferenceService{Spec: v1alpha2.LLMInferenceServiceSpec{Router: &v1alpha2.RouterSpec{Route: &v1alpha2.GatewayRoutesSpec{Group: ptr.To("g"), Weight: ptr.To(int32(5))}}}},
			want: true,
		},
		{
			name: "force-stop changed",
			old:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			new:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, true, now); return &s }(),
			want: true,
		},
		{
			name: "model name changed on grouped member",
			old:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			new: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Spec.Model.Name = ptr.To("different")
				return &s
			}(),
			want: true,
		},
		{
			name: "LoRA adapters changed on grouped member",
			old:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			new: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Spec.Model.LoRA = &v1alpha2.LoRASpec{
					Adapters: []v1alpha2.LLMModelSpec{{Name: ptr.To("new-adapter")}},
				}
				return &s
			}(),
			want: true,
		},
		{
			name: "baseRefs changed on grouped member",
			old:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			new: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Spec.BaseRefs = []corev1.LocalObjectReference{{Name: "new-config"}}
				return &s
			}(),
			want: true,
		},
		{
			name: "scheduler added on grouped member",
			old: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Spec.Router.Scheduler = nil
				return &s
			}(),
			new:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			want: true,
		},
		{
			name: "scheduler removed on grouped member",
			old:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			new: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Spec.Router.Scheduler = nil
				return &s
			}(),
			want: true,
		},
		{
			name: "scheduler pool ref changed on grouped member",
			old: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Spec.Router.Scheduler.Pool = &v1alpha2.InferencePoolSpec{
					Ref: &corev1.LocalObjectReference{Name: "old-pool"},
				}
				return &s
			}(),
			new: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Spec.Router.Scheduler.Pool = &v1alpha2.InferencePoolSpec{
					Ref: &corev1.LocalObjectReference{Name: "new-pool"},
				}
				return &s
			}(),
			want: true,
		},
		{
			name: "scheduler pool ref added on grouped member",
			old:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			new: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Spec.Router.Scheduler.Pool = &v1alpha2.InferencePoolSpec{
					Ref: &corev1.LocalObjectReference{Name: "custom-pool"},
				}
				return &s
			}(),
			want: true,
		},
		{
			name: "peer becomes routable",
			old:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			new:  func() *v1alpha2.LLMInferenceService { s := routableMember("v1", "g", 9, now); return &s }(),
			want: true,
		},
		{
			name: "peer becomes unroutable (replicas drop to 0)",
			old:  func() *v1alpha2.LLMInferenceService { s := routableMember("v1", "g", 9, now); return &s }(),
			new: func() *v1alpha2.LLMInferenceService {
				s := routableMember("v1", "g", 9, now)
				s.Status.Workloads.Primary.ReadyReplicas = ptr.To(int32(0))
				return &s
			}(),
			want: true,
		},
		{
			name: "own route re-acceptance flap does not fan out",
			old:  func() *v1alpha2.LLMInferenceService { s := routableMember("v1", "g", 9, now); return &s }(),
			new: func() *v1alpha2.LLMInferenceService {
				s := routableMember("v1", "g", 9, now)
				setRouteNotAccepted(&s)
				return &s
			}(),
			want: false,
		},
		{
			name: "replica count change without routable transition",
			old:  func() *v1alpha2.LLMInferenceService { s := routableMember("v1", "g", 9, now); return &s }(),
			new: func() *v1alpha2.LLMInferenceService {
				s := routableMember("v1", "g", 9, now)
				s.Status.Workloads.Primary.ReadyReplicas = ptr.To(int32(3))
				return &s
			}(),
			want: false,
		},
		{
			name: "status addresses model names changed",
			old: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Status.Addresses = []v1alpha2.SourcedAddress{{
					Addressable: duckv1.Addressable{URL: apis.HTTP("gateway.example.com")},
					Models:      []v1alpha2.ModelSourcedAddressStatus{{Name: "publishers/default/models/model-beta"}},
				}}
				return &s
			}(),
			new: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Status.Addresses = []v1alpha2.SourcedAddress{{
					Addressable: duckv1.Addressable{URL: apis.HTTP("gateway.example.com")},
					Models:      []v1alpha2.ModelSourcedAddressStatus{{Name: "publishers/default/models/model-alpha"}},
				}}
				return &s
			}(),
			want: true,
		},
		{
			name: "status addresses model names unchanged",
			old: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Status.Addresses = []v1alpha2.SourcedAddress{{
					Addressable: duckv1.Addressable{URL: apis.HTTP("gateway.example.com")},
					Models:      []v1alpha2.ModelSourcedAddressStatus{{Name: "publishers/default/models/model-alpha"}},
				}}
				return &s
			}(),
			new: func() *v1alpha2.LLMInferenceService {
				s := memberSvc("v1", "g", 9, false, now)
				s.Status.Addresses = []v1alpha2.SourcedAddress{{
					Addressable: duckv1.Addressable{URL: apis.HTTP("gateway.example.com")},
					Models:      []v1alpha2.ModelSourcedAddressStatus{{Name: "publishers/default/models/model-alpha"}},
				}}
				return &s
			}(),
			want: false,
		},
		{
			name: "recorded model name of a stopped member changed",
			old:  stoppedWithBaseRef(recordedModelName("opt")),
			new:  stoppedWithBaseRef(recordedModelName("bert")),
			want: true,
		},
		{
			name: "model name of a stopped member recorded, same as in its spec",
			old:  stoppedWithBaseRef(nil),
			new:  stoppedWithBaseRef(recordedModelName("llama-70b")),
			want: true,
		},
		{
			name: "non-traffic change on grouped member",
			old:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			new:  func() *v1alpha2.LLMInferenceService { s := memberSvc("v1", "g", 9, false, now); return &s }(),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, trafficFieldsChanged(tt.old, tt.new))
		})
	}
}

func TestGroupBackendAfterPoolChange(t *testing.T) {
	for _, group := range []gwapiv1.Group{constants.InferencePoolV1Alpha2APIGroupName, constants.InferencePoolV1APIGroupName} {
		t.Run(string(group), func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha2.AddToScheme(scheme))
			self := memberSvc("canary", "g", 20, false, metav1.Now())
			self.Status.Router = &v1alpha2.RouterStatus{Scheduler: &v1alpha2.ObservedSchedulerStatus{
				InferencePool: &gwapiv1.ObjectReference{Group: constants.InferencePoolV1APIGroupName, Kind: "InferencePool", Name: "old-external"},
			}}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&self).
				WithIndex(&v1alpha2.LLMInferenceService{}, groupFieldIndex, groupIndexValue).Build()
			r := &LLMISVCReconciler{Client: c}

			// Group injection runs before the pool check refreshes scheduler status.
			want := gwapiv1.BackendObjectReference{
				Group: ptr.To(group), Kind: ptr.To(gwapiv1.Kind("InferencePool")),
				Name: "canary-inference-pool", Port: ptr.To(gwapiv1.PortNumber(8000)),
			}
			route := &gwapiv1.HTTPRoute{}
			route.Spec.Rules = []gwapiv1.HTTPRouteRule{
				{
					Matches: []gwapiv1.HTTPRouteMatch{{Path: &gwapiv1.HTTPPathMatch{Value: ptr.To("/default/canary/v1")}}},
					BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{
						BackendObjectReference: gwapiv1.BackendObjectReference{Name: "canary-kserve-workload-svc"},
					}}},
				},
				{BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{BackendObjectReference: *want.DeepCopy()}}}},
			}

			matching, _, err := r.injectGroupBackendRefs(t.Context(), &self, route)
			require.NoError(t, err)
			require.Len(t, matching, 1)
			assert.Equal(t, want, matching[0].backendRef)
			refs := route.Spec.Rules[1].BackendRefs
			require.Len(t, refs, 1)
			assert.Equal(t, want, refs[0].BackendObjectReference)
			assert.Equal(t, ptr.To(int32(20)), refs[0].Weight)
		})
	}
}

func TestStoppedGroupMembersCompareMergedModelName(t *testing.T) {
	const model = "llama-70b"
	member := func(m v1alpha2.LLMInferenceService, storedModel string, statusAnnotations map[string]string) *v1alpha2.LLMInferenceService {
		m.Spec.BaseRefs = []corev1.LocalObjectReference{{Name: "config"}}
		m.Spec.Model.Name = ptr.To(storedModel)
		m.Status.Annotations = statusAnnotations
		return &m
	}
	now := metav1.Now()
	self := memberSvc("self", "g", 20, false, now)
	withoutBaseRefs := memberSvc("without-baserefs", "g", 10, true, now)

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).
		WithIndex(&v1alpha2.LLMInferenceService{}, groupFieldIndex, groupIndexValue).
		WithObjects(
			&self,
			&withoutBaseRefs,
			member(memberSvc("same", "g", 10, true, now), "same", recordedModelName(model)),
			member(memberSvc("other", "g", 10, true, now), model, recordedModelName("bert")),
			member(memberSvc("not-recorded", "g", 10, true, now), "not-recorded", nil),
			member(routableMember("running", "g", 10, now), model, recordedModelName("bert")),
		).Build()}

	matching, divergent, err := r.injectGroupBackendRefs(t.Context(), &self, &gwapiv1.HTTPRoute{})
	require.NoError(t, err)

	names := func(members []resolvedMember) []string {
		got := make([]string, 0, len(members))
		for _, m := range members {
			got = append(got, m.name)
		}
		return got
	}
	assert.Equal(t, []string{"running", "same", "self", "without-baserefs"}, names(matching))
	assert.Equal(t, []string{"other"}, names(divergent))
}

func TestGroupMemberMatchesItself(t *testing.T) {
	const model = "opt"
	serving := func(m v1alpha2.LLMInferenceService, names ...string) v1alpha2.LLMInferenceService {
		address := v1alpha2.SourcedAddress{Addressable: duckv1.Addressable{URL: apis.HTTP("gateway.example.com")}}
		for _, name := range names {
			address.Models = append(address.Models, v1alpha2.ModelSourcedAddressStatus{Name: fullyQualifiedModelName(m.Namespace, name)})
		}
		m.Status.Addresses = []v1alpha2.SourcedAddress{address}
		return m
	}
	now := metav1.Now()
	self, peer := memberSvc("member", "g", 20, false, now), routableMember("peer", "g", 80, now)

	tests := []struct {
		name                     string
		listed, reconciled, peer v1alpha2.LLMInferenceService
		want                     []gwapiv1.ObjectName
	}{
		{
			name:   "service has no address",
			listed: self, reconciled: self, peer: serving(peer, *self.Spec.Model.Name),
			want: []gwapiv1.ObjectName{"member-inference-pool"},
		},
		{
			name:   "service had no route, so its address lists no models",
			listed: serving(self), reconciled: serving(self), peer: serving(peer, model),
			want: []gwapiv1.ObjectName{"member-inference-pool", "peer-kserve-workload-svc"},
		},
		{
			name:   "service was read before its last status write",
			listed: serving(self, model), reconciled: serving(self, "renamed"), peer: serving(peer, model),
			want: []gwapiv1.ObjectName{"member-inference-pool", "peer-kserve-workload-svc"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha2.AddToScheme(scheme))
			r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).
				WithIndex(&v1alpha2.LLMInferenceService{}, groupFieldIndex, groupIndexValue).
				WithObjects(&tt.listed, &tt.peer).Build()}
			// The reconciled spec has the model name of a baseRef.
			tt.reconciled.Spec.Model.Name = ptr.To(model)
			route := &gwapiv1.HTTPRoute{Spec: gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{{
				BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{
					Kind: ptr.To(gwapiv1.Kind("InferencePool")), Name: "member-inference-pool",
				}}}},
			}}}}

			_, _, err := r.injectGroupBackendRefs(t.Context(), &tt.reconciled, route)
			require.NoError(t, err)

			refs := route.Spec.Rules[0].BackendRefs
			backends := make([]gwapiv1.ObjectName, 0, len(refs))
			for _, ref := range refs {
				backends = append(backends, ref.Name)
			}
			assert.Equal(t, tt.want, backends)
		})
	}
}

func TestMemberDivergenceWarnsOnce(t *testing.T) {
	recorder := record.NewFakeRecorder(6)
	r := &LLMISVCReconciler{
		Client:        fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithObjects(testInferenceServiceConfigMap()).Build(),
		EventRecorder: recorder,
	}
	self := memberSvc("self", "g", 20, false, metav1.Now())
	divergent := []resolvedMember{{name: "other", modelNames: []string{"bert"}}}

	r.applyGroupStatus(&self, nil, divergent)
	r.applyGroupStatus(&self, nil, divergent)
	assert.Len(t, recorder.Events, 1, "divergence unchanged")

	r.applyGroupStatus(&self, nil, nil)
	r.applyGroupStatus(&self, nil, divergent)
	assert.Len(t, recorder.Events, 2, "divergence is back")

	stopped := memberSvc("self", "g", 20, true, metav1.Now())
	_, err := r.reconcileHTTPRoutes(t.Context(), &stopped, &Config{})
	require.NoError(t, err)
	r.applyGroupStatus(&self, nil, divergent)
	assert.Len(t, recorder.Events, 3, "service was stopped")

	notInGroup := self.DeepCopy()
	notInGroup.Spec.Router.Route = &v1alpha2.GatewayRoutesSpec{}
	_, err = r.reconcileHTTPRoutes(t.Context(), notInGroup, &Config{})
	require.NoError(t, err)
	r.applyGroupStatus(&self, nil, divergent)
	assert.Len(t, recorder.Events, 4, "service left the group and came back")
}

func TestReconcileBaseRefsRecordsStoppedModelName(t *testing.T) {
	config := func(namespace, name string) *v1alpha2.LLMInferenceServiceConfig {
		return &v1alpha2.LLMInferenceServiceConfig{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	}
	shared := config("default", "shared")
	shared.Spec.Model.Name = ptr.To("opt")

	tests := []struct {
		name   string
		mutate func(*v1alpha2.LLMInferenceService)
		want   string
	}{
		{name: "name from a baseRef", mutate: func(*v1alpha2.LLMInferenceService) {}, want: "opt"},
		{
			name: "a preset is missing",
			mutate: func(m *v1alpha2.LLMInferenceService) {
				m.Spec.Router.Scheduler = &v1alpha2.SchedulerSpec{}
			},
			want: "opt",
		},
		{
			name: "the baseRef is missing",
			mutate: func(m *v1alpha2.LLMInferenceService) {
				m.Spec.BaseRefs[0].Name = "missing"
			},
			want: "previous",
		},
		{
			name: "the baseRef is missing and no name is recorded yet",
			mutate: func(m *v1alpha2.LLMInferenceService) {
				m.Spec.BaseRefs[0].Name = "missing"
				m.Status.Annotations = nil
			},
			want: "llama-70b",
		},
		{name: "running", mutate: func(m *v1alpha2.LLMInferenceService) { m.Annotations = nil }},
		{name: "not in a group", mutate: func(m *v1alpha2.LLMInferenceService) { m.Spec.Router.Route.Group = nil }},
		{name: "no baseRefs", mutate: func(m *v1alpha2.LLMInferenceService) { m.Spec.BaseRefs = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha2.AddToScheme(scheme))
			r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				shared, config(constants.KServeNamespace, configTemplateName), config(constants.KServeNamespace, configRouterRouteName),
			).Build()}
			m := memberSvc("svc", "g", 10, true, metav1.Now())
			m.Spec.Router.Scheduler = nil
			m.Spec.BaseRefs = []corev1.LocalObjectReference{{Name: "shared"}}
			m.Status.Annotations = recordedModelName("previous")
			tt.mutate(&m)

			_, err := r.reconcileBaseRefs(t.Context(), &m, &Config{})
			require.NoError(t, err)
			got, recorded := m.Status.Annotations[constants.LLMStoppedModelNameAnnotationKey]
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.want != "", recorded)
		})
	}
}

func TestResolveMemberBackendRef(t *testing.T) {
	tests := []struct {
		name    string
		member  *v1alpha2.LLMInferenceService
		want    gwapiv1.BackendObjectReference
		wantErr bool
	}{
		{
			name: "custom pool ref from spec uses well-known API group",
			member: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "v1", Namespace: "default"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{
								Ref: &corev1.LocalObjectReference{Name: "my-custom-pool"},
							},
						},
					},
				},
			},
			want: gwapiv1.BackendObjectReference{
				Group: ptr.To(gwapiv1.Group(constants.InferencePoolV1APIGroupName)),
				Kind:  ptr.To(gwapiv1.Kind("InferencePool")),
				Name:  "my-custom-pool",
				Port:  ptr.To(gwapiv1.PortNumber(8000)),
			},
		},
		{
			name: "managed pool from status uses pool's own API group",
			member: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "v1", Namespace: "default"},
				Status: v1alpha2.LLMInferenceServiceStatus{
					Router: &v1alpha2.RouterStatus{
						Scheduler: &v1alpha2.ObservedSchedulerStatus{
							InferencePool: &gwapiv1.ObjectReference{
								Group: gwapiv1.Group(constants.InferencePoolV1APIGroupName),
								Kind:  "InferencePool",
								Name:  "v1-inference-pool",
							},
						},
					},
				},
			},
			want: gwapiv1.BackendObjectReference{
				Group: ptr.To(gwapiv1.Group(constants.InferencePoolV1APIGroupName)),
				Kind:  ptr.To(gwapiv1.Kind("InferencePool")),
				Name:  "v1-inference-pool",
				Port:  ptr.To(gwapiv1.PortNumber(8000)),
			},
		},
		{
			name: "workload service fallback",
			member: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "my-svc", Namespace: "default"},
			},
			want: gwapiv1.BackendObjectReference{
				Kind: ptr.To(gwapiv1.Kind("Service")),
				Name: gwapiv1.ObjectName(workloadServiceName(&v1alpha2.LLMInferenceService{
					ObjectMeta: metav1.ObjectMeta{Name: "my-svc"},
				})),
				Port: ptr.To(gwapiv1.PortNumber(8000)),
			},
		},
		{
			// The error branch in resolveMemberBackendRef is defensive: kmeta.ChildName
			// always returns non-empty for the "-kserve-workload-svc" suffix, so it
			// falls through to the workload service path even with an empty name.
			name: "empty name still resolves via workload service",
			member: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "", Namespace: "default"},
			},
			want: gwapiv1.BackendObjectReference{
				Kind: ptr.To(gwapiv1.Kind("Service")),
				Name: gwapiv1.ObjectName(workloadServiceName(&v1alpha2.LLMInferenceService{})),
				Port: ptr.To(gwapiv1.PortNumber(8000)),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveMemberBackendRef(tt.member)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func routableMember(name, group string, weight int32, ts metav1.Time) v1alpha2.LLMInferenceService {
	svc := memberSvc(name, group, weight, false, ts)
	svc.Status.SetConditions(apis.Conditions{
		{Type: v1alpha2.RouterReady, Status: corev1.ConditionTrue},
		{Type: v1alpha2.HTTPRoutesReady, Status: corev1.ConditionTrue},
		{Type: v1alpha2.InferencePoolReady, Status: corev1.ConditionTrue},
		{Type: v1alpha2.SchedulerWorkloadReady, Status: corev1.ConditionTrue},
	})
	svc.Status.Workloads = &v1alpha2.WorkloadStatus{
		Primary: &v1alpha2.ObservedWorkloadStatus{
			TypedLocalObjectReference: corev1.TypedLocalObjectReference{
				APIGroup: ptr.To("apps"), Kind: "Deployment", Name: name + "-kserve",
			},
			ReadyReplicas: ptr.To(int32(1)),
		},
	}
	return svc
}

func recordedModelName(name string) map[string]string {
	return map[string]string{constants.LLMStoppedModelNameAnnotationKey: name}
}

// setRouteNotAccepted puts a member in the state its own reconcile leaves it in
// right after writing its HTTPRoute: the route's new generation is not yet
// accepted, so HTTPRoutesReady and the RouterReady rollup are False while the
// backend-side conditions stay True.
func setRouteNotAccepted(svc *v1alpha2.LLMInferenceService) {
	svc.Status.SetConditions(apis.Conditions{
		{Type: v1alpha2.RouterReady, Status: corev1.ConditionFalse},
		{Type: v1alpha2.HTTPRoutesReady, Status: corev1.ConditionFalse},
		{Type: v1alpha2.InferencePoolReady, Status: corev1.ConditionTrue},
		{Type: v1alpha2.SchedulerWorkloadReady, Status: corev1.ConditionTrue},
	})
}

func memberSvc(name, group string, weight int32, stopped bool, ts metav1.Time) v1alpha2.LLMInferenceService {
	svc := v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         "default",
			CreationTimestamp: ts,
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{
				Name: ptr.To("llama-70b"),
			},
			Router: &v1alpha2.RouterSpec{
				Route: &v1alpha2.GatewayRoutesSpec{
					Group:  ptr.To(group),
					Weight: ptr.To(weight),
				},
				Scheduler: &v1alpha2.SchedulerSpec{},
			},
		},
	}
	if stopped {
		svc.Annotations = map[string]string{
			constants.StopAnnotationKey: "true",
		}
	}
	return svc
}

// httpRouteGVK builds the HTTPRoute GroupVersionKind from the non-deprecated
// GroupVersion declaration.
func httpRouteGVK() schema.GroupVersionKind {
	return schema.GroupVersion(gwapiv1.GroupVersion).WithKind("HTTPRoute")
}

func TestFinalizeGroupMembership(t *testing.T) {
	const group = "group"
	deleting := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name: "leaving", Namespace: "ns", DeletionTimestamp: ptr.To(metav1.Now()),
			Finalizers: []string{"test-finalizer"},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{Route: &v1alpha2.GatewayRoutesSpec{Group: ptr.To(group)}},
		},
	}
	peer := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "peer", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{Route: &v1alpha2.GatewayRoutesSpec{Group: ptr.To(group)}},
		},
	}
	peerPoolRoute := func(poolName string) *gwapiv1.HTTPRoute {
		return &gwapiv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{Name: kmeta.ChildName(peer.Name, "-kserve-route"), Namespace: peer.Namespace},
			Spec: gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{{BackendRefs: []gwapiv1.HTTPBackendRef{{
				BackendRef: gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{
					Group: ptr.To(gwapiv1.Group(constants.InferencePoolV1Alpha2APIGroupName)),
					Kind:  ptr.To(gwapiv1.Kind("InferencePool")),
					Name:  gwapiv1.ObjectName(poolName),
				}},
			}}}}},
		}
	}
	peerRoute := func(backends ...string) *gwapiv1.HTTPRoute {
		refs := make([]gwapiv1.HTTPBackendRef, 0, len(backends))
		for _, name := range backends {
			refs = append(refs, gwapiv1.HTTPBackendRef{BackendRef: gwapiv1.BackendRef{
				BackendObjectReference: gwapiv1.BackendObjectReference{Name: gwapiv1.ObjectName(name)},
			}})
		}
		return &gwapiv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{Name: kmeta.ChildName(peer.Name, "-kserve-route"), Namespace: peer.Namespace},
			Spec:       gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{{BackendRefs: refs}}},
		}
	}

	peerRouteInNamespace := func(backend, namespace string) *gwapiv1.HTTPRoute {
		route := peerRoute(backend)
		route.Spec.Rules[0].BackendRefs[0].Namespace = ptr.To(gwapiv1.Namespace(namespace))
		return route
	}

	for _, tt := range []struct {
		name      string
		route     *gwapiv1.HTTPRoute
		poolRef   string
		getErr    error
		mapper    meta.RESTMapper
		converged bool
		wantErr   bool
	}{
		{name: "peer released the backend", route: peerRoute("peer-kserve-workload-svc"), converged: true},
		{name: "peer references the backend with an empty namespace", route: peerRouteInNamespace(workloadServiceName(deleting), "")},
		{name: "peer references the backend in another namespace", route: peerRouteInNamespace(workloadServiceName(deleting), "elsewhere"), converged: true},
		{name: "peer still references the backend", route: peerRoute(workloadServiceName(deleting))},
		// The injected backendRef carries the referenced pool name, not the
		// default one, so matching on the default alone would wrongly converge.
		{name: "peer still references an explicitly referenced pool", route: peerPoolRoute("user-pool"), poolRef: "user-pool"},
		{name: "peer released an explicitly referenced pool", route: peerRoute("peer-kserve-workload-svc"), poolRef: "user-pool", converged: true},
		{name: "peer has no route yet", converged: true},
		{
			name:      "HTTPRoute CRD is not installed",
			getErr:    &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: gwapiv1.GroupName, Kind: "HTTPRoute"}},
			converged: true,
		},
		{
			// The strict cache rejects the read before discovery because the
			// Gateway API watch is CRD-gated and never started an informer.
			name:      "HTTPRoute API is not installed and its informer is missing",
			getErr:    &cache.ErrResourceNotCached{GVK: httpRouteGVK()},
			mapper:    restMapperFor(),
			converged: true,
		},
		{
			name:    "HTTPRoute informer is missing for an installed API",
			getErr:  &cache.ErrResourceNotCached{GVK: httpRouteGVK()},
			mapper:  restMapperFor(httpRouteGVK()),
			wantErr: true,
		},
		{
			name: "peer route read denied",
			getErr: apierrors.NewForbidden(
				schema.GroupResource{Group: gwapiv1.GroupName, Resource: "httproutes"}, "route", errors.New("denied")),
			wantErr: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha2.AddToScheme(scheme))
			require.NoError(t, gwapiv1.Install(scheme))

			builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(deleting, peer).
				WithIndex(&v1alpha2.LLMInferenceService{}, groupFieldIndex, groupIndexValue)
			if tt.mapper != nil {
				builder = builder.WithRESTMapper(tt.mapper)
			}
			if tt.route != nil {
				builder = builder.WithObjects(tt.route)
			}
			if tt.getErr != nil {
				builder = builder.WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if _, ok := obj.(*gwapiv1.HTTPRoute); ok {
							return tt.getErr
						}
						return c.Get(ctx, key, obj, opts...)
					},
				})
			}

			leaving := deleting.DeepCopy()
			if tt.poolRef != "" {
				leaving.Spec.Router.Scheduler = &v1alpha2.SchedulerSpec{
					Pool: &v1alpha2.InferencePoolSpec{Ref: &corev1.LocalObjectReference{Name: tt.poolRef}},
				}
			}

			r := &LLMISVCReconciler{Client: builder.Build()}
			done, err := r.finalizeGroupMembership(t.Context(), leaving)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.converged, done)
		})
	}
}

func TestResolvedModelNames(t *testing.T) {
	pathURL := apis.HTTP("gateway.example.com")
	pathURL.Path = "/ns/svc"
	modelRoutingURL := apis.HTTP("gateway.example.com")
	address := func(url *apis.URL, models ...string) v1alpha2.SourcedAddress {
		addr := v1alpha2.SourcedAddress{Addressable: duckv1.Addressable{URL: url}}
		for _, m := range models {
			addr.Models = append(addr.Models, v1alpha2.ModelSourcedAddressStatus{Name: m})
		}
		return addr
	}
	member := func(namespace, specModel string, addresses ...v1alpha2.SourcedAddress) *v1alpha2.LLMInferenceService {
		m := &v1alpha2.LLMInferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: namespace},
			Spec:       v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{Name: ptr.To(specModel)}},
		}
		m.Status.Addresses = addresses
		return m
	}
	// A path-based address lists the plain and the publisher-qualified name, a
	// model-routing address only the qualified one.
	pathAddress := address(pathURL, "publishers/ns/models/org/m", "org/m", "publishers/ns/models/a1", "a1")
	modelRoutingAddress := address(modelRoutingURL, "publishers/ns/models/org/m", "publishers/ns/models/a1")

	tests := []struct {
		name   string
		member *v1alpha2.LLMInferenceService
		want   []string
	}{
		{
			name:   "path and model-routing addresses",
			member: member("ns", "org/m", pathAddress, modelRoutingAddress),
			want:   []string{"a1", "org/m"},
		},
		{
			name:   "model-routing addresses only, as with model-based-routing-only",
			member: member("ns", "org/m", modelRoutingAddress),
			want:   []string{"a1", "org/m"},
		},
		{
			name:   "a qualified name from another namespace is kept as is",
			member: member("ns", "org/m", address(modelRoutingURL, "publishers/other/models/org/m")),
			want:   []string{"publishers/other/models/org/m"},
		},
		{
			name:   "no addresses falls back to the spec",
			member: member("ns", "org/m"),
			want:   []string{"org/m"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, resolvedModelNames(tt.member))
		})
	}
}

// Real SourcedAddress output: a member with path URLs and one with only the
// model-routing URL, as with model-based-routing-only, serve the same models.
func TestResolvedModelNamesAcrossAddressTypes(t *testing.T) {
	pathURL := apis.HTTP("gateway.example.com")
	pathURL.Path = "/ns/svc"
	modelRoutingURL := apis.HTTP("gateway.example.com")

	tests := []struct {
		name     string
		model    string
		adapters []string
		want     []string
	}{
		{
			name:     "plain names",
			model:    "org/m",
			adapters: []string{"a1"},
			want:     []string{"a1", "org/m"},
		},
		{
			name:     "names already starting with the member's publisher prefix",
			model:    "publishers/ns/models/m",
			adapters: []string{"publishers/ns/models/a1"},
			want:     []string{"publishers/ns/models/a1", "publishers/ns/models/m"},
		},
		{
			name:  "name starting with another namespace's publisher prefix",
			model: "publishers/other/models/m",
			want:  []string{"publishers/other/models/m"},
		},
		{
			name:     "adapter named after the base model's qualified name",
			model:    "m",
			adapters: []string{"publishers/ns/models/m"},
			want:     []string{"m", "publishers/ns/models/m"},
		},
		{
			name:     "adapter name with a repeated publisher prefix",
			model:    "m",
			adapters: []string{"publishers/ns/models/publishers/ns/models/m"},
			want:     []string{"m", "publishers/ns/models/publishers/ns/models/m"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			member := func(urls ...*apis.URL) *v1alpha2.LLMInferenceService {
				m := &v1alpha2.LLMInferenceService{
					ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
					Spec:       v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{Name: ptr.To(tt.model)}},
				}
				if len(tt.adapters) > 0 {
					m.Spec.Model.LoRA = &v1alpha2.LoRASpec{}
					for _, a := range tt.adapters {
						m.Spec.Model.LoRA.Adapters = append(m.Spec.Model.LoRA.Adapters, v1alpha2.LLMModelSpec{Name: ptr.To(a)})
					}
				}
				for _, u := range urls {
					m.Status.Addresses = append(m.Status.Addresses, SourcedAddress(t.Context(), DiscoveredURL{URL: u}, m))
				}
				return m
			}
			assert.Equal(t, tt.want, resolvedModelNames(member(pathURL, modelRoutingURL)), "path and model-routing URLs")
			assert.Equal(t, tt.want, resolvedModelNames(member(modelRoutingURL)), "model-routing URL only")

			// Model declarations supplied by presets need not be in the stored spec.
			pathMember := member(pathURL)
			pathMember.Spec.Model.Name = ptr.To("unresolved-model")
			pathMember.Spec.Model.LoRA = nil
			assert.Equal(t, tt.want, resolvedModelNames(pathMember), "path URL only")
			slices.Reverse(pathMember.Status.Addresses[0].Models)
			assert.Equal(t, tt.want, resolvedModelNames(pathMember), "reversed address models")
			slices.SortFunc(pathMember.Status.Addresses[0].Models, func(a, b v1alpha2.ModelSourcedAddressStatus) int {
				return strings.Compare(a.Name, b.Name)
			})
			assert.Equal(t, tt.want, resolvedModelNames(pathMember), "sorted address models")
		})
	}
}

// Group members are weighted peers only when their resolved model names are
// equal, whether or not one of them serves through the model-routing URL only.
func TestResolvedModelNamesGroupPeers(t *testing.T) {
	pathURL := apis.HTTP("gateway.example.com")
	pathURL.Path = "/ns/svc"
	modelRoutingURL := apis.HTTP("gateway.example.com")

	type member struct {
		model    string
		adapters []string
		urls     []*apis.URL
	}
	resolve := func(t *testing.T, mb member) []string {
		t.Helper()
		m := &v1alpha2.LLMInferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
			Spec:       v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{Name: ptr.To(mb.model)}},
		}
		if len(mb.adapters) > 0 {
			m.Spec.Model.LoRA = &v1alpha2.LoRASpec{}
			for _, a := range mb.adapters {
				m.Spec.Model.LoRA.Adapters = append(m.Spec.Model.LoRA.Adapters, v1alpha2.LLMModelSpec{Name: ptr.To(a)})
			}
		}
		for _, u := range mb.urls {
			m.Status.Addresses = append(m.Status.Addresses, SourcedAddress(t.Context(), DiscoveredURL{URL: u}, m))
		}
		return resolvedModelNames(m)
	}

	tests := []struct {
		name  string
		a, b  member
		peers bool
	}{
		{
			name:  "same model, one member with the model-routing URL only",
			a:     member{model: "org/m", urls: []*apis.URL{pathURL, modelRoutingURL}},
			b:     member{model: "org/m", urls: []*apis.URL{modelRoutingURL}},
			peers: true,
		},
		{
			name:  "same prefixed model, one member with the model-routing URL only",
			a:     member{model: "publishers/ns/models/m", urls: []*apis.URL{pathURL, modelRoutingURL}},
			b:     member{model: "publishers/ns/models/m", urls: []*apis.URL{modelRoutingURL}},
			peers: true,
		},
		{
			name:  "same base and adapter named after its qualified name, one member with the model-routing URL only",
			a:     member{model: "m", adapters: []string{"publishers/ns/models/m"}, urls: []*apis.URL{pathURL, modelRoutingURL}},
			b:     member{model: "m", adapters: []string{"publishers/ns/models/m"}, urls: []*apis.URL{modelRoutingURL}},
			peers: true,
		},
		{
			name:  "same base and repeatedly prefixed adapter, one member with the model-routing URL only",
			a:     member{model: "m", adapters: []string{"publishers/ns/models/publishers/ns/models/m"}, urls: []*apis.URL{pathURL, modelRoutingURL}},
			b:     member{model: "m", adapters: []string{"publishers/ns/models/publishers/ns/models/m"}, urls: []*apis.URL{modelRoutingURL}},
			peers: true,
		},
		{
			name:  "peer with an additional adapter is not a peer",
			a:     member{model: "m", adapters: []string{"publishers/ns/models/publishers/ns/models/m"}, urls: []*apis.URL{pathURL, modelRoutingURL}},
			b:     member{model: "m", adapters: []string{"publishers/ns/models/m", "publishers/ns/models/publishers/ns/models/m"}, urls: []*apis.URL{modelRoutingURL}},
			peers: false,
		},
		{
			name:  "peer serving only the adapter's name is not a peer",
			a:     member{model: "m", adapters: []string{"publishers/ns/models/m"}, urls: []*apis.URL{pathURL, modelRoutingURL}},
			b:     member{model: "publishers/ns/models/m", urls: []*apis.URL{modelRoutingURL}},
			peers: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, b := resolve(t, tt.a), resolve(t, tt.b)
			if tt.peers {
				assert.Equal(t, a, b)
			} else {
				assert.NotEqual(t, a, b)
			}
		})
	}
}
