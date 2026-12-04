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

package llmisvc_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

var _ = Describe("LLMInferenceService Controller", func() {
	Context("BYO gateway InferencePool readiness", func() {
		// Both specs stand in for the external controller by writing the pool
		// status. On a real cluster no route attaches the pool, so nothing would
		// accept it, and a real controller cannot be made to leave a stale parent.
		BeforeEach(func() {
			if envTest.UsingExistingCluster() {
				Skip("simulates the external gateway controller's InferencePool status")
			}
		})

		// Regression test: with a bring-your-own Gateway (spec.router.gateway.refs),
		// a managed scheduler, and no managed route, there are no kserve-managed
		// HTTPRoutes to resolve gateways from, so the pool-readiness gateway scope
		// must come from the spec gateway refs. An external controller (e.g. Envoy
		// AI Gateway) attaches the pool to the referenced gateway.
		It("should mark InferencePoolReady when the referenced gateway accepts the pool without a managed route", func(ctx SpecContext) {
			svcName := "test-byo-gw-pool-readiness"
			testNs := NewTestNamespace(ctx, envTest)

			gwName := "byo-gw"
			gw := Gateway(gwName,
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, gw)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, gw)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithGatewayRefs(LLMGatewayRef(gwName, testNs.Name)),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			poolName := svcName + "-inference-pool"
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Client.Get(ctx, client.ObjectKey{
					Name: poolName, Namespace: testNs.Name,
				}, &igwapi.InferencePool{})).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			// RouterReady also aggregates the scheduler workload - mark its
			// deployment ready so the assertions below isolate pool readiness.
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(ensureSchedulerDeploymentReady(ctx, envTest.Client, llmSvc)).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			// Simulate the external gateway controller accepting the pool from the
			// referenced gateway - this is what happens when an externally-managed
			// route references the pool as a backend.
			acceptPoolFromGateway(ctx, envTest.Client,
				client.ObjectKey{Name: poolName, Namespace: testNs.Name},
				igwapi.ParentReference{
					Group:     ptr.To(igwapi.Group("gateway.networking.k8s.io")),
					Kind:      igwapi.Kind("Gateway"),
					Name:      igwapi.ObjectName(gwName),
					Namespace: igwapi.Namespace(testNs.Name),
				},
			)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.InferencePoolReady), "True"),
					"InferencePool accepted by the spec-referenced gateway must satisfy readiness even without managed HTTPRoutes")
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.RouterReady), "True"))
			}).WithContext(ctx).Should(Succeed())
		})

		// Regression guard: spec-ref resolution must keep the stale-parent scoping
		// from #5691. A pool parent only counts when it matches a gateway the service
		// declares, so a parent left behind by a gateway the service has moved away
		// from must not keep InferencePoolReady at True. Accepting any parent would
		// also make the spec above pass, which is how v0.19 reached Ready by accident.
		It("should not count a pool parent from a gateway that is no longer referenced", func(ctx SpecContext) {
			svcName := "test-byo-gw-stale-parent"
			testNs := NewTestNamespace(ctx, envTest)

			oldGw := Gateway("byo-gw-old",
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			newGw := Gateway("byo-gw-new",
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, oldGw)).To(Succeed())
			Expect(envTest.Client.Create(ctx, newGw)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, oldGw)
			ensureGatewayReady(ctx, envTest.Client, newGw)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithGatewayRefs(LLMGatewayRef(oldGw.Name, testNs.Name)),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			poolKey := client.ObjectKey{Name: svcName + "-inference-pool", Namespace: testNs.Name}
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Client.Get(ctx, poolKey, &igwapi.InferencePool{})).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			parentFor := func(gw *gwapiv1.Gateway) igwapi.ParentReference {
				return igwapi.ParentReference{
					Group:     ptr.To(igwapi.Group("gateway.networking.k8s.io")),
					Kind:      igwapi.Kind("Gateway"),
					Name:      igwapi.ObjectName(gw.Name),
					Namespace: igwapi.Namespace(gw.Namespace),
				}
			}

			// given - the pool is accepted by the gateway the service references
			acceptPoolFromGateway(ctx, envTest.Client, poolKey, parentFor(oldGw))

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.InferencePoolReady), "True"))
			}).WithContext(ctx).Should(Succeed())

			// when - the service moves to another gateway, and the old gateway's parent
			// stays in the pool status because nothing has removed it yet
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, err := controllerutil.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
					llmSvc.Spec.Router.Gateway.Refs = []v1alpha2.GatewayObjectReference{
						LLMGatewayRef(newGw.Name, testNs.Name),
					}
					return nil
				})
				return err
			})).To(Succeed())

			// then - the stale parent does not satisfy readiness
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())

				cond := current.Status.GetCondition(v1alpha2.InferencePoolReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.IsFalse()).To(BeTrue(),
					"a pool parent from a gateway the service no longer references must not satisfy readiness")
				g.Expect(cond.Reason).To(Equal("WaitingForGateway"))
			}).WithContext(ctx).Should(Succeed())

			// when - the new gateway accepts the pool, with the stale parent still listed
			acceptPoolFromGateway(ctx, envTest.Client, poolKey, parentFor(oldGw), parentFor(newGw))

			// then
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.InferencePoolReady), "True"),
					"the parent from the newly referenced gateway must satisfy readiness despite the stale one")
			}).WithContext(ctx).Should(Succeed())
		})

		// The external route decides which of the referenced gateways attaches the
		// pool, and KServe cannot see that route. A ref it leaves out never shows up
		// in the pool's parents, so waiting for it would never end.
		It("should not wait for a referenced gateway that does not attach the pool", func(ctx SpecContext) {
			svcName := "test-byo-gw-unattached-ref"
			testNs := NewTestNamespace(ctx, envTest)

			attached := Gateway("byo-gw-attached",
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			unattached := Gateway("byo-gw-unattached",
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, attached)).To(Succeed())
			Expect(envTest.Client.Create(ctx, unattached)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, attached)
			ensureGatewayReady(ctx, envTest.Client, unattached)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithGatewayRefs(
					LLMGatewayRef(attached.Name, testNs.Name),
					LLMGatewayRef(unattached.Name, testNs.Name),
				),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(ensureSchedulerDeploymentReady(ctx, envTest.Client, llmSvc)).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			acceptPoolFromGateway(ctx, envTest.Client,
				client.ObjectKey{Name: svcName + "-inference-pool", Namespace: testNs.Name},
				igwapi.ParentReference{
					Group:     ptr.To(igwapi.Group("gateway.networking.k8s.io")),
					Kind:      igwapi.Kind("Gateway"),
					Name:      igwapi.ObjectName(attached.Name),
					Namespace: igwapi.Namespace(testNs.Name),
				},
			)

			Eventually(llmSvcStatus).WithContext(ctx).WithArguments(llmSvc).Should(SatisfyAll(
				HaveCondition(string(v1alpha2.InferencePoolReady), "True"),
				HaveCondition(string(v1alpha2.RouterReady), "True"),
			))
		})
	})

	Context("Managed scheduler with neither a route nor gateway refs", func() {
		// Nothing in the spec says which gateway would accept the pool, or whether one
		// exists at all: a standalone gateway can call the EPP directly. There is no
		// acceptance to wait for, so the pool must not gate readiness.
		It("should become ready without a gateway accepting the pool", func(ctx SpecContext) {
			svcName := "test-scheduler-only"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(ensureSchedulerDeploymentReady(ctx, envTest.Client, llmSvc)).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.SchedulerWorkloadReady), "True"))
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.RouterReady), "True"))
				g.Expect(current.Status.GetCondition(v1alpha2.InferencePoolReady)).To(BeNil(),
					"pool acceptance is not evaluated, so it must not be reported either way")
			}).WithContext(ctx).Should(Succeed())
		})
	})
})

// acceptPoolFromGateway sets an InferencePool's status to Accepted by the given
// gateway parents, replacing any existing parents, simulating an external gateway
// controller (e.g. Envoy AI Gateway) that attaches the pool to a bring-your-own
// gateway. Only runs in envtest (no-op against a real cluster where the gateway
// controller manages pool status).
func acceptPoolFromGateway(ctx context.Context, c client.Client, poolKey client.ObjectKey, parentRefs ...igwapi.ParentReference) {
	if envTest.UsingExistingCluster() {
		return
	}

	Eventually(func(g Gomega, ctx context.Context) {
		pool := &igwapi.InferencePool{}
		g.Expect(c.Get(ctx, poolKey, pool)).To(Succeed())
		WithInferencePoolReadyStatus(parentRefs...)(pool)
		g.Expect(c.Status().Update(ctx, pool)).To(Succeed())
	}).WithContext(ctx).Should(Succeed())
}

var _ = Describe("LLMInferenceService Controller", func() {
	Context("BYO gateway readiness and observed topology", func() {
		// Regression: with gateway.refs and no managed route, gateway readiness was
		// evaluated against the route-resolved gateway set, which is empty in this
		// shape - so an unprogrammed gateway was reported ready having been evaluated
		// against nothing.
		It("should not mark GatewaysReady when the referenced gateway is not programmed", func(ctx SpecContext) {
			svcName := "test-byo-gw-unprogrammed"
			testNs := NewTestNamespace(ctx, envTest)

			gwName := "byo-gw-unprogrammed"
			// Never programmed: the CRD defaults Accepted and Programmed to Unknown, and
			// nothing here moves them.
			gw := Gateway(gwName,
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, gw)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithGatewayRefs(LLMGatewayRef(gwName, testNs.Name)),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				cond := current.Status.GetCondition(v1alpha2.GatewaysReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.IsFalse()).To(BeTrue(), "an unprogrammed referenced Gateway must not report ready")
				// A Gateway the cache has not seen yet is also False, as RefsInvalid.
				g.Expect(cond.Reason).To(Equal("GatewaysNotReady"))
			}).WithContext(ctx).Should(Succeed())
		})

		// Regression: updateRoutingStatus nils status.router on the Route == nil path,
		// so the gateway the service is actually attached to, and the pool/EPP refs,
		// were never reported.
		It("should report the referenced gateway and scheduler refs in status.router", func(ctx SpecContext) {
			svcName := "test-byo-gw-observed"
			testNs := NewTestNamespace(ctx, envTest)

			gwName := "byo-gw-observed"
			gw := Gateway(gwName,
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, gw)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, gw)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithGatewayRefs(LLMGatewayRef(gwName, testNs.Name)),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())

				g.Expect(current.Status.Router).ToNot(BeNil(),
					"status.router must report topology even without a managed route")
				g.Expect(current.Status.Router.Gateways).To(HaveLen(1))
				g.Expect(string(current.Status.Router.Gateways[0].Name)).To(Equal(gwName))
				g.Expect(current.Status.Router.Gateways[0].Namespace).ToNot(BeNil())
				g.Expect(string(*current.Status.Router.Gateways[0].Namespace)).To(Equal(testNs.Name))
				g.Expect(current.Status.Router.Gateways[0].HTTPRoutes).To(BeEmpty(),
					"no KServe-managed HTTPRoute exists in this shape")

				g.Expect(current.Status.Router.Scheduler).ToNot(BeNil())
				g.Expect(current.Status.Router.Scheduler.InferencePool).ToNot(BeNil())
				g.Expect(string(current.Status.Router.Scheduler.InferencePool.Name)).To(Equal(svcName + "-inference-pool"))
			}).WithContext(ctx).Should(Succeed())
		})
	})
})

var _ = Describe("LLMInferenceService Controller", func() {
	Context("BYO gateway refs alongside referenced routes", func() {
		// Regression guard: pool readiness requires every gateway in scope to have an
		// accepted parent. A gateway that is declared in gateway.refs but not a parent
		// of any referenced route never has the pool attached, so widening the pool
		// readiness scope to include it would leave the service permanently at
		// WaitingForGateway for that gateway. Readiness scope must follow the route.
		It("should not block InferencePoolReady on a declared gateway that no referenced route uses", func(ctx SpecContext) {
			svcName := "test-byo-gw-extra-ref"
			testNs := NewTestNamespace(ctx, envTest)

			gwA := Gateway("routed-gw",
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			gwB := Gateway("declared-only-gw",
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, gwA)).To(Succeed())
			Expect(envTest.Client.Create(ctx, gwB)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, gwA)
			ensureGatewayReady(ctx, envTest.Client, gwB)

			poolName := svcName + "-inference-pool"
			customRoute := HTTPRoute("custom-route", []HTTPRouteOption{
				InNamespace[*gwapiv1.HTTPRoute](testNs.Name),
				WithParentRef(GatewayParentRef(gwA.Name, gwA.Namespace)),
				WithHTTPRouteRule(
					HTTPRouteRuleWithBackendAndTimeouts(poolName, 8000, "/", "0s", "0s"),
				),
			}...)
			Expect(envTest.Client.Create(ctx, customRoute)).To(Succeed())
			ensureHTTPRouteReady(ctx, envTest.Client, customRoute)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithHTTPRouteRefs(HTTPRouteRef(customRoute.Name)),
				WithGatewayRefs(
					LLMGatewayRef(gwA.Name, gwA.Namespace),
					LLMGatewayRef(gwB.Name, gwB.Namespace),
				),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Client.Get(ctx, client.ObjectKey{
					Name: poolName, Namespace: testNs.Name,
				}, &igwapi.InferencePool{})).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			// Only the routed gateway ever attaches the pool.
			acceptPoolFromGateway(ctx, envTest.Client,
				client.ObjectKey{Name: poolName, Namespace: testNs.Name},
				igwapi.ParentReference{
					Group:     ptr.To(igwapi.Group("gateway.networking.k8s.io")),
					Kind:      igwapi.Kind("Gateway"),
					Name:      igwapi.ObjectName(gwA.Name),
					Namespace: igwapi.Namespace(gwA.Namespace),
				},
			)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.InferencePoolReady), "True"),
					"a gateway declared in gateway.refs but not used by the referenced route must not gate pool readiness")
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("BYO gateway route removal", func() {
		// Regression guard: status.router used to be nilled wholesale on the
		// route-less path, which incidentally cleared group status. Now that the
		// referenced gateway keeps status.router alive, the group must be cleared
		// explicitly - a routing group cannot exist without a route.
		It("should clear stale group status when the route is removed from a member with gateway refs", func(ctx SpecContext) {
			groupName := "byo-group"
			svcNameA := "test-byo-group-a"
			svcNameB := "test-byo-group-b"
			testNs := NewTestNamespace(ctx, envTest)

			gw := Gateway("byo-group-gw",
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, gw)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, gw)

			member := func(name string, weight int32) *v1alpha2.LLMInferenceService {
				return LLMInferenceService(name,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithModelName("facebook/opt-125m"),
					WithGatewayRefs(LLMGatewayRef(gw.Name, gw.Namespace)),
					WithManagedScheduler(),
					WithGroup(groupName),
					WithWeight(weight),
				)
			}
			llmSvcA := member(svcNameA, 80)
			llmSvcB := member(svcNameB, 20)

			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
			}()

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), current)).To(Succeed())
				g.Expect(current.Status.Router).ToNot(BeNil())
				g.Expect(current.Status.Router.Group).ToNot(BeNil())
			}).WithContext(ctx).Should(Succeed())

			// when - member A leaves the group by dropping its managed route entirely
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, err := controllerutil.CreateOrUpdate(ctx, envTest.Client, llmSvcA, func() error {
					llmSvcA.Spec.Router.Route = nil
					delete(llmSvcA.Labels, constants.LLMRoutingGroupLabelKey)
					return nil
				})
				return err
			})).To(Succeed())

			// then - gateway refs keep status.router populated, but the group is gone
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), current)).To(Succeed())
				g.Expect(current.Status.Router).ToNot(BeNil(), "gateway refs should keep status.router reported")
				g.Expect(current.Status.Router.Gateways).To(HaveLen(1))
				g.Expect(current.Status.Router.Group).To(BeNil(), "group status must not outlive the route that defined it")
			}).WithContext(ctx).Should(Succeed())
		})
	})
})
