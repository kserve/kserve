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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

var _ = Describe("LLMInferenceService Group Routing", func() {
	Context("Group formation", func() {
		It("should form a group with weighted backendRefs when two members share the same group", func(ctx SpecContext) {
			// given
			groupName := "my-group"
			svcNameA := "test-group-a"
			svcNameB := "test-group-b"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(80),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(20),
			)

			// when
			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)

			// then - both members should have the routing-group label
			Eventually(func(g Gomega, ctx context.Context) {
				currentA := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), currentA)).To(Succeed())
				g.Expect(currentA.Labels).To(HaveKeyWithValue(constants.LLMRoutingGroupLabelKey, groupName))

				currentB := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcB), currentB)).To(Succeed())
				g.Expect(currentB.Labels).To(HaveKeyWithValue(constants.LLMRoutingGroupLabelKey, groupName))
			}).WithContext(ctx).Should(Succeed())

			// then - HTTPRoute for member A should have weighted backendRefs for both members
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcA)
				g.Expect(backendRefs).To(HaveLen(2), "should have backendRefs for both group members")

				g.Expect(backendRefs).To(ContainElement(
					SatisfyAll(
						HaveBackendName(svcNameA),
						HaveBackendWeight(int32(80)),
					),
				))
				g.Expect(backendRefs).To(ContainElement(
					SatisfyAll(
						HaveBackendName(svcNameB),
						HaveBackendWeight(int32(20)),
					),
				))
			}).WithContext(ctx).Should(Succeed())

			// then - group status should be populated on both members
			Eventually(func(g Gomega, ctx context.Context) {
				currentA := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), currentA)).To(Succeed())

				g.Expect(currentA.Status.Router).ToNot(BeNil())
				g.Expect(currentA.Status.Router.Group).ToNot(BeNil())
				g.Expect(currentA.Status.Router.Group.Name).To(Equal(groupName))
				g.Expect(currentA.Status.Router.Group.Members).To(HaveLen(2))

				cond := currentA.Status.GetCondition(v1alpha2.GroupReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.IsTrue()).To(BeTrue())
			}).WithContext(ctx).Should(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				currentB := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcB), currentB)).To(Succeed())

				g.Expect(currentB.Status.Router).ToNot(BeNil())
				g.Expect(currentB.Status.Router.Group).ToNot(BeNil())
				g.Expect(currentB.Status.Router.Group.Name).To(Equal(groupName))
				g.Expect(currentB.Status.Router.Group.Members).To(HaveLen(2))

				cond := currentB.Status.GetCondition(v1alpha2.GroupReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.IsTrue()).To(BeTrue())
			}).WithContext(ctx).Should(Succeed())
		})
	})

	It("uses the managed pool on the first route after rejoining with retained scheduler status", func(ctx SpecContext) {
		ns := NewTestNamespace(ctx, envTest)
		pool := InferencePool("old-external",
			WithSelector("app.kubernetes.io/name", "canary"),
			WithEndpointPickerRef("example.com", "Picker", "custom-endpoint-picker", 9002),
		)
		pool.Namespace = ns.Name
		Expect(envTest.Create(ctx, pool)).To(Succeed())
		defer ns.DeleteAndWait(ctx, pool)

		member := func(name string, weight int32, scheduler LLMInferenceServiceOption) *v1alpha2.LLMInferenceService {
			return LLMInferenceService(name,
				InNamespace[*v1alpha2.LLMInferenceService](ns.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithReplicas(1),
				WithManagedGateway(), WithGroup("blue"), WithWeight(weight), scheduler,
			)
		}
		svc := member("canary", 20, WithInferencePoolRef(pool.Name))
		Expect(envTest.Create(ctx, svc)).To(Succeed())
		defer ns.DeleteAndWait(ctx, svc)
		oldPool := HaveField("Router.Scheduler.InferencePool.Name", gwapiv1.ObjectName(pool.Name))
		expectGenerationObserved(ctx, svc, oldPool, HaveField("Router.Group.Name", "blue"))

		updateGroupMember(ctx, svc, func(s *v1alpha2.LLMInferenceService) {
			s.Spec.Router.Route = nil
			s.Spec.Router.Gateway = nil
			delete(s.Labels, constants.LLMRoutingGroupLabelKey)
		})
		expectGenerationObserved(ctx, svc, oldPool, HaveField("Router.Group", BeNil()))
		Eventually(func() ([]gwapiv1.HTTPRoute, error) { return managedRoutes(ctx, svc) }).WithContext(ctx).Should(BeEmpty())

		// An unowned route blocks reconciliation before the pool check, even with routing disabled.
		foreign := HTTPRoute("canary-kserve-route", InNamespace[*gwapiv1.HTTPRoute](ns.Name))
		Expect(envTest.Create(ctx, foreign)).To(Succeed())
		defer func() {
			if foreign != nil {
				ns.DeleteAndWait(ctx, foreign)
			}
		}()
		forceObservedPass(ctx, svc, oldPool, HaveCondition(string(v1alpha2.HTTPRoutesReady), "False"))

		stable := member("stable", 80, WithManagedScheduler())
		Expect(envTest.Create(ctx, stable)).To(Succeed())
		defer ns.DeleteAndWait(ctx, stable)
		ensureRouterManagedResourcesAreReady(ctx, envTest.Client, stable)
		expectGenerationObserved(ctx, stable,
			HaveCondition(string(v1alpha2.InferencePoolReady), "True"),
			HaveCondition(string(v1alpha2.SchedulerWorkloadReady), "True"),
			HaveField("Workloads.Primary.ReadyReplicas", HaveValue(Equal(int32(1)))),
			HaveField("Workloads.Scheduler.ReadyReplicas", HaveValue(Equal(int32(1)))),
		)

		updateGroupMember(ctx, svc, WithManagedGateway(), WithGroup("blue"), WithWeight(20), WithManagedScheduler())
		expectGenerationObserved(ctx, svc, oldPool, HaveCondition(string(v1alpha2.HTTPRoutesReady), "False"))

		// A later pass can repair a wrong backend before a polling assertion sees it.
		watcher, err := client.NewWithWatch(envTest.Config, client.Options{Scheme: envTest.Client.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		events, err := watcher.Watch(ctx, &gwapiv1.HTTPRouteList{}, client.InNamespace(ns.Name))
		Expect(err).NotTo(HaveOccurred())
		defer events.Stop()
		Expect(envTest.Delete(ctx, foreign)).To(Succeed())
		foreign = nil

		var event watch.Event
		Eventually(events.ResultChan()).WithContext(ctx).Should(Receive(&event, SatisfyAll(
			HaveField("Type", watch.Added), HaveField("Object", BeOwnedBy(svc)),
		)))
		first, ok := event.Object.(*gwapiv1.HTTPRoute)
		Expect(ok).To(BeTrue())
		Expect(first.Generation).To(Equal(int64(1)))
		refs := groupRoutingBackendRefs(first, svc)
		Expect(refs).To(ConsistOf(
			SatisfyAll(HaveField("Name", gwapiv1.ObjectName("canary-inference-pool")), HaveBackendWeight(20)),
			inferencePoolBackendRef(stable.Name, 80),
		))
	})

	It("keeps the peer route unchanged after a label edit through v1alpha1", func(ctx SpecContext) {
		ns := NewTestNamespace(ctx, envTest)
		// Peers compare model names. Names that come from a baseRef are in a member's
		// status.addresses, not in its stored spec, and only for a gateway with an address.
		config := LLMInferenceServiceConfig("shared-model", InNamespace[*v1alpha2.LLMInferenceServiceConfig](ns.Name))
		config.Spec.Model = LLMInferenceService("", WithModelName("opt"), WithLoRAAdapters("sql")).Spec.Model
		Expect(envTest.Create(ctx, config)).To(Succeed())
		gw := Gateway("conversion", InNamespace[*gwapiv1.Gateway](ns.Name), WithListener(gwapiv1.HTTPProtocolType))
		Expect(envTest.Create(ctx, gw)).To(Succeed())
		ensureGatewayReady(ctx, envTest.Client, gw)
		setGatewayStatusAddresses(ctx, envTest.Client, gw, "203.0.113.77")
		member := func(name string, weight int32) *v1alpha2.LLMInferenceService {
			return LLMInferenceService(name,
				InNamespace[*v1alpha2.LLMInferenceService](ns.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithBaseRefs(corev1.LocalObjectReference{Name: config.Name}),
				WithManagedRoute(), WithGatewayRefs(LLMGatewayRef(gw.Name, ns.Name)), WithManagedScheduler(),
				WithGroup("conversion"), WithWeight(weight))
		}
		a, b := member("model-a", 80), member("model-b", 20)
		for _, svc := range []*v1alpha2.LLMInferenceService{a, b} {
			Expect(envTest.Create(ctx, svc)).To(Succeed())
			defer ns.DeleteAndWait(ctx, svc)
		}
		ensureRouterManagedResourcesAreReady(ctx, envTest.Client, a)
		ensureRouterManagedResourcesAreReady(ctx, envTest.Client, b)

		var before *gwapiv1.HTTPRoute
		Eventually(func(g Gomega, ctx context.Context) {
			routes, err := managedRoutes(ctx, b)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes).To(HaveLen(1))
			g.Expect(groupRoutingBackendRefs(&routes[0], b)).To(ConsistOf(
				inferencePoolBackendRef(a.Name, 80), inferencePoolBackendRef(b.Name, 20)))
			g.Expect(allBackendRefs(&routes[0])).NotTo(ContainElement(
				HaveField("Group", HaveValue(Equal(gwapiv1.Group(constants.InferencePoolV1Alpha2APIGroupName))))))
			before = routes[0].DeepCopy()
		}).WithContext(ctx).Should(Succeed())

		old := &v1alpha1.LLMInferenceService{}
		Expect(envTest.Get(ctx, client.ObjectKeyFromObject(a), old)).To(Succeed())
		patch := client.MergeFrom(old.DeepCopy())
		old.Labels["edited-through"] = "v1alpha1"
		Expect(envTest.Patch(ctx, old, patch)).To(Succeed())

		// A peer can remove and restore a backend between polls. Both writes advance generation.
		Consistently(func(g Gomega, ctx context.Context) {
			current := &gwapiv1.HTTPRoute{}
			g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(before), current)).To(Succeed())
			g.Expect(current.UID).To(Equal(before.UID))
			g.Expect(current.Generation).To(Equal(before.Generation))
		}).WithContext(ctx).WithTimeout(2 * time.Second).Should(Succeed())
	})

	Context("Member route re-acceptance", func() {
		It("should keep a member in its peer's route while the member's own route is not yet accepted", func(ctx SpecContext) {
			// given
			groupName := "reaccept-group"
			svcNameA := "test-reaccept-a"
			svcNameB := "test-reaccept-b"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(80),
			)
			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(20),
			)

			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)

			// The controller moves each backendRef from the v1alpha2 to the v1 InferencePool
			// group as the pools become ready. Once none is left on v1alpha2, any later
			// rewrite of B's route comes from the trigger.
			routeBefore := &gwapiv1.HTTPRoute{}
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcB)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				g.Expect(groupRoutingBackendRefs(&routes[0], llmSvcB)).To(ConsistOf(
					inferencePoolBackendRef(svcNameA, 80),
					inferencePoolBackendRef(svcNameB, 20),
				))
				g.Expect(allBackendRefs(&routes[0])).NotTo(ContainElement(
					HaveField("Group", HaveValue(Equal(gwapiv1.Group(constants.InferencePoolV1Alpha2APIGroupName))))))
				routeBefore = routes[0].DeepCopy()
			}).WithContext(ctx).Should(Succeed())

			// when - the gateway has not yet accepted A's current route generation,
			// as happens right after every route write.
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				route := routes[0].DeepCopy()
				g.Expect(route.Generation).To(BeNumerically(">", 1), "group injection must have rewritten A's route at least once")
				withStaleRouteAcceptance(route)
				g.Expect(envTest.Status().Update(ctx, route)).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				currentA := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), currentA)).To(Succeed())
				g.Expect(currentA.Status).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "False"))
				g.Expect(currentA.Status).To(HaveCondition(string(v1alpha2.RouterReady), "False"))
			}).WithContext(ctx).Should(Succeed())

			expectRouteB := func(weightA, weightB int32) {
				GinkgoHelper()
				Eventually(func(g Gomega, ctx context.Context) {
					routes, err := managedRoutes(ctx, llmSvcB)
					g.Expect(err).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					g.Expect(groupRoutingBackendRefs(&routes[0], llmSvcB)).To(ConsistOf(
						inferencePoolBackendRef(svcNameA, weightA),
						inferencePoolBackendRef(svcNameB, weightB),
					))
					g.Expect(specWithoutWeights(routes[0].Spec)).To(Equal(specWithoutWeights(routeBefore.Spec)),
						"B's route must not be rewritten beyond the weights")
				}).WithContext(ctx).Should(Succeed())
			}

			// then - B keeps routing to A's backend on a pass of its own. A's status and
			// B's spec reach the cache over one LLMInferenceService watch, in
			// resourceVersion order, so a route with B's new weight was rendered from a
			// cache that already held A as not ready.
			setGroupWeight(ctx, llmSvcB, 30)
			expectRouteB(80, 30)

			// and - on a pass a peer change triggers. B's status is written last in a pass and
			// reaches the cache before A's change, so that pass starts from B's own generation
			// observed.
			expectGenerationObserved(ctx, llmSvcB)
			setGroupWeight(ctx, llmSvcA, 70)
			expectRouteB(70, 30)

			Expect(llmSvcStatus(ctx, llmSvcA)).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "False"),
				"neither weight change may hide that A's route is not accepted")
		})
	})

	Context("Weight change", func() {
		It("should update HTTPRoute backendRefs when a member's weight changes", func(ctx SpecContext) {
			// given
			groupName := "weight-group"
			svcNameA := "test-weight-a"
			svcNameB := "test-weight-b"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(50),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(50),
			)

			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)

			// Verify initial equal weights
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcA)
				g.Expect(backendRefs).To(HaveLen(2))
				g.Expect(backendRefs).To(ContainElement(HaveBackendWeight(int32(50))))
			}).WithContext(ctx).Should(Succeed())

			// when - change weight on member A
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvcA, func() error {
					llmSvcA.Spec.Router.Route.Weight = ptr.To[int32](90)
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// then - backendRefs should reflect the updated weights
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcA)
				g.Expect(backendRefs).To(HaveLen(2))
				g.Expect(backendRefs).To(ContainElement(
					SatisfyAll(
						HaveBackendName(svcNameA),
						HaveBackendWeight(int32(90)),
					),
				))
				g.Expect(backendRefs).To(ContainElement(
					SatisfyAll(
						HaveBackendName(svcNameB),
						HaveBackendWeight(int32(50)),
					),
				))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Model name divergence", func() {
		It("should form independent sub-groups and mark GroupDegraded when members have different model names", func(ctx SpecContext) {
			// given
			groupName := "diverge-group"
			svcNameA := "test-div-a"
			svcNameB := "test-div-b"
			svcNameC := "test-div-c"
			testNs := NewTestNamespace(ctx, envTest)

			// A and B share model name
			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(50),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(30),
			)

			// C has a different model name - forms its own sub-group
			llmSvcC := LLMInferenceService(svcNameC,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://meta-llama/llama-2-7b"),
				WithModelName("meta-llama/llama-2-7b"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(20),
			)

			// when
			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcC)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
				testNs.DeleteAndWait(ctx, llmSvcC)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcC)

			// then - all members should be GroupReady=True (each sub-group works)
			for _, svc := range []*v1alpha2.LLMInferenceService{llmSvcA, llmSvcB, llmSvcC} {
				Eventually(func(g Gomega, ctx context.Context) {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(svc), current)).To(Succeed())

					cond := current.Status.GetCondition(v1alpha2.GroupReady)
					g.Expect(cond).ToNot(BeNil())
					g.Expect(cond.IsTrue()).To(BeTrue())

					degraded := current.Status.GetCondition(v1alpha2.GroupDegraded)
					g.Expect(degraded).ToNot(BeNil())
					g.Expect(degraded.IsTrue()).To(BeTrue())
					g.Expect(degraded.Reason).To(Equal("MemberDivergence"))
				}).WithContext(ctx).Should(Succeed())
			}

			// then - backendRefs on member A should contain only A and B (same model name)
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcA)
				g.Expect(backendRefs).To(HaveLen(2), "A's sub-group should have A and B")

				backendNames := backendRefNames(backendRefs)
				g.Expect(backendNames).To(ContainElements(
					ContainSubstring(svcNameA),
					ContainSubstring(svcNameB),
				))
				g.Expect(backendNames).ToNot(ContainElement(ContainSubstring(svcNameC)))
			}).WithContext(ctx).Should(Succeed())

			// then - backendRefs on member C should contain only C
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcC)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcC)
				g.Expect(backendRefs).To(HaveLen(1), "C's sub-group should have only C")
				g.Expect(backendRefs[0]).To(HaveBackendName(svcNameC))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Even split divergence (no majority needed)", func() {
		It("should form independent sub-groups with GroupReady=True and GroupDegraded without blocking Ready", func(ctx SpecContext) {
			// given - two members with different model names (1-1 split)
			groupName := "even-split-group"
			svcNameA := "test-even-a"
			svcNameB := "test-even-b"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("model-alpha"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(50),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("model-beta"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(50),
			)

			// when
			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)

			// then - both members should be GroupReady=True (each forms its own sub-group)
			// and GroupDegraded=True/MemberDivergence
			for _, svc := range []*v1alpha2.LLMInferenceService{llmSvcA, llmSvcB} {
				Eventually(func(g Gomega, ctx context.Context) {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(svc), current)).To(Succeed())

					cond := current.Status.GetCondition(v1alpha2.GroupReady)
					g.Expect(cond).ToNot(BeNil())
					g.Expect(cond.IsTrue()).To(BeTrue(), "each sub-group should be ready")

					degraded := current.Status.GetCondition(v1alpha2.GroupDegraded)
					g.Expect(degraded).ToNot(BeNil())
					g.Expect(degraded.IsTrue()).To(BeTrue())
					g.Expect(degraded.Reason).To(Equal("MemberDivergence"))

					routerCond := current.Status.GetCondition(v1alpha2.RouterReady)
					g.Expect(routerCond).ToNot(BeNil())
					g.Expect(routerCond.IsTrue()).To(BeTrue(), "RouterReady should stay True - group divergence does not block readiness")
				}).WithContext(ctx).Should(Succeed())
			}

			// then - each member's route should have only its own backendRef
			for _, svc := range []*v1alpha2.LLMInferenceService{llmSvcA, llmSvcB} {
				Eventually(func(g Gomega, ctx context.Context) {
					routes, err := managedRoutes(ctx, svc)
					g.Expect(err).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))

					backendRefs := groupRoutingBackendRefs(&routes[0], svc)
					g.Expect(backendRefs).To(HaveLen(1), "each sub-group should have only its own backendRef")
					g.Expect(backendRefs[0]).To(HaveBackendName(svc.Name))
				}).WithContext(ctx).Should(Succeed())
			}
		})
	})

	Context("Member deletion", func() {
		It("should update remaining member's HTTPRoute when a group member is deleted", func(ctx SpecContext) {
			// given
			groupName := "del-group"
			svcNameA := "test-del-a"
			svcNameB := "test-del-b"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(60),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(40),
			)

			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)

			// Wait for group to be formed with both members
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				g.Expect(groupRoutingBackendRefs(&routes[0], llmSvcA)).To(HaveLen(2))
			}).WithContext(ctx).Should(Succeed())

			// when - delete member B
			testNs.DeleteAndWait(ctx, llmSvcB)

			// then - remaining member A should have only its own backendRef
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcA)
				g.Expect(backendRefs).To(HaveLen(1), "should have only one backendRef after member deletion")
				g.Expect(backendRefs[0]).To(HaveBackendName(svcNameA))
			}).WithContext(ctx).Should(Succeed())

			// then - group status should show only one member
			Eventually(func(g Gomega, ctx context.Context) {
				currentA := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), currentA)).To(Succeed())
				g.Expect(currentA.Status.Router).ToNot(BeNil())
				g.Expect(currentA.Status.Router.Group).ToNot(BeNil())
				g.Expect(currentA.Status.Router.Group.Members).To(HaveLen(1))
				g.Expect(currentA.Status.Router.Group.Members[0].Name).To(Equal(svcNameA))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Member deletion with an unreconcilable peer", func() {
		It("should complete deletion when a surviving peer cannot render its desired route", func(ctx SpecContext) {
			// given - two healthy members of one group
			groupName := "stuck-group"
			svcNameA := "test-stuck-a"
			svcNameB := "test-stuck-b"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(60),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(40),
			)

			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				// A is deliberately left unreconcilable, so tear it down first:
				// once both members terminate neither finalizer waits on the other.
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)

			routeBefore := &gwapiv1.HTTPRoute{}
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				g.Expect(groupRoutingBackendRefs(&routes[0], llmSvcA)).To(HaveLen(2))
				routeBefore = routes[0].DeepCopy()
			}).WithContext(ctx).Should(Succeed())

			// when - A can no longer resolve its configuration
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), current); err != nil {
					return err
				}
				current.Spec.BaseRefs = []corev1.LocalObjectReference{{Name: "does-not-exist"}}
				return envTest.Update(ctx, current)
			})).To(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.PresetsCombined), "False"))
				g.Expect(current.Status.GetCondition(v1alpha2.PresetsCombined).Reason).To(Equal("ConfigNotFound"))
			}).WithContext(ctx).Should(Succeed())

			// A's stored route is frozen with B's backendRef still in it. ConfigNotFound is
			// terminal, so B's weight change forces the next pass, and each failing pass
			// reports this event after its route cleanup ran.
			failedPasses := func(ctx context.Context) int32 {
				return eventCount(ctx, envTest.Client, llmSvcA, "Error", "does-not-exist")
			}
			Eventually(failedPasses).WithContext(ctx).Should(BeNumerically(">=", 1))
			before := failedPasses(ctx)
			setGroupWeight(ctx, llmSvcB, 50)
			Eventually(failedPasses).WithContext(ctx).Should(BeNumerically(">", before))

			routes, err := managedRoutes(ctx, llmSvcA)
			Expect(err).ToNot(HaveOccurred())
			Expect(routes).To(HaveLen(1))
			Expect(backendRefNames(groupRoutingBackendRefs(&routes[0], llmSvcA))).
				To(ContainElement(HavePrefix(svcNameB)))

			// when - B is deleted while A stays broken
			Expect(envTest.Delete(ctx, llmSvcB)).To(Succeed())

			// then - deletion finishes without anyone repairing A
			Eventually(func(g Gomega, ctx context.Context) {
				err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcB), &v1alpha2.LLMInferenceService{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(),
					"deletion must not depend on repairing peer %s, got: %v", svcNameA, err)
			}).WithContext(ctx).Should(Succeed())

			// and - A survives with B pruned from its route and nothing else touched
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				refs := groupRoutingBackendRefs(&routes[0], llmSvcA)
				g.Expect(refs).To(HaveLen(1))
				g.Expect(refs[0]).To(HaveBackendName(svcNameA))
				g.Expect(refs[0].Weight).To(Equal(new(int32(60))), "surviving weights must be preserved")
				g.Expect(routes[0].Spec.Hostnames).To(Equal(routeBefore.Spec.Hostnames))
				g.Expect(routeRuleMatches(&routes[0])).To(Equal(routeRuleMatches(routeBefore)),
					"pruning must not regenerate the route")
			}).WithContext(ctx).Should(Succeed())

			currentA := &v1alpha2.LLMInferenceService{}
			Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), currentA)).To(Succeed())
			Expect(currentA.DeletionTimestamp.IsZero()).To(BeTrue())
			Expect(currentA.Status).To(HaveCondition(string(v1alpha2.PresetsCombined), "False"),
				"cleanup must not paper over the unresolved configuration")
		})
	})

	Context("Leave group", func() {
		It("should remove routing-group label and update peer when a member leaves the group", func(ctx SpecContext) {
			// given
			groupName := "leave-group"
			svcNameA := "test-leave-a"
			svcNameB := "test-leave-b"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(70),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(30),
			)

			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)

			// Wait for group to be formed
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				g.Expect(groupRoutingBackendRefs(&routes[0], llmSvcA)).To(HaveLen(2))
			}).WithContext(ctx).Should(Succeed())

			// when - remove group/weight from member B (leaving the group)
			// Also remove the routing-group label since the defaulting webhook
			// is not installed in envtest (in a real cluster the webhook does this).
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvcB, func() error {
					llmSvcB.Spec.Router.Route.Group = nil
					llmSvcB.Spec.Router.Route.Weight = nil
					delete(llmSvcB.Labels, constants.LLMRoutingGroupLabelKey)
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// then - remaining member A should have only its own backendRef
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcA)
				g.Expect(backendRefs).To(HaveLen(1))
				g.Expect(backendRefs[0]).To(HaveBackendName(svcNameA))
			}).WithContext(ctx).Should(Succeed())

			// then - remaining member A's group status should show only itself
			Eventually(func(g Gomega, ctx context.Context) {
				currentA := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), currentA)).To(Succeed())
				g.Expect(currentA.Status.Router).ToNot(BeNil())
				g.Expect(currentA.Status.Router.Group).ToNot(BeNil())
				g.Expect(currentA.Status.Router.Group.Members).To(HaveLen(1))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Force-stop grouped member", func() {
		It("should set weight to 0 for a force-stopped member in peer group status", func(ctx SpecContext) {
			// given
			groupName := "stop-group"
			svcNameA := "test-stop-grp-a"
			svcNameB := "test-stop-grp-b"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(60),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(40),
			)

			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)

			// Wait for group to be formed
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				g.Expect(groupRoutingBackendRefs(&routes[0], llmSvcA)).To(HaveLen(2))
			}).WithContext(ctx).Should(Succeed())

			// when - force-stop member A
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvcA, func() error {
					if llmSvcA.Annotations == nil {
						llmSvcA.Annotations = make(map[string]string)
					}
					llmSvcA.Annotations[constants.StopAnnotationKey] = "true"
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// then - on the remaining member B's HTTPRoute, stopped member A
			// should be omitted entirely (no weight:0 backendRef that gateways may leak traffic to)
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcB)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcB)
				g.Expect(backendRefs).To(HaveLen(1), "stopped member should be omitted from backendRefs")
				g.Expect(backendRefs).To(ContainElement(
					SatisfyAll(
						HaveBackendName(svcNameB),
						HaveBackendWeight(int32(40)),
					),
				))
			}).WithContext(ctx).Should(Succeed())

			// then - group status on member B should show member A with weight 0
			Eventually(func(g Gomega, ctx context.Context) {
				currentB := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcB), currentB)).To(Succeed())
				g.Expect(currentB.Status.Router).ToNot(BeNil())
				g.Expect(currentB.Status.Router.Group).ToNot(BeNil(), "group status should be preserved")
				g.Expect(currentB.Status.Router.Group.Name).To(Equal(groupName))
				g.Expect(currentB.Status.Router.Group.Members).To(HaveLen(2))

				for _, member := range currentB.Status.Router.Group.Members {
					if member.Name == svcNameA {
						g.Expect(member.Weight).To(Equal(int32(60)), "stopped member should show declared weight in group status")
						g.Expect(member.Stopped).To(BeTrue(), "stopped member should be marked as stopped")
					}
					if member.Name == svcNameB {
						g.Expect(member.Weight).To(Equal(int32(40)), "non-stopped member weight should be preserved")
					}
				}
			}).WithContext(ctx).Should(Succeed())
		})

		It("should preserve stopped member in group status when model names diverge from runtime", func(ctx SpecContext) {
			// When status.Addresses has model-routing URLs, resolvedModelNames
			// returns namespace-qualified names (publishers/ns/models/name).
			// A force-stopped member's addresses are cleared, so
			// resolvedModelNames falls back to the plain spec name. Without the
			// fix, slices.Equal fails and the stopped member is classified as
			// divergent, disappearing from group status.

			groupName := "stop-diverge"
			svcNameA := "test-stop-div-a"
			svcNameB := "test-stop-div-b"
			gwName := "stop-div-gw"
			testNs := NewTestNamespace(ctx, envTest)

			// Pre-created gateway with addresses so the controller discovers
			// model-routing URLs and populates Status.Addresses with
			// namespace-qualified model names (publishers/ns/models/name).
			gw := Gateway(gwName,
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, gw)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, gw)
			setGatewayStatusAddresses(ctx, envTest.Client, gw, "203.0.113.99")

			gwRef := LLMGatewayRef(gwName, testNs.Name)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithGatewayRefs(gwRef),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(60),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithGatewayRefs(gwRef),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(40),
			)

			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)

			// Wait for model-routing model names to appear in status.Addresses
			expectedModelName := "publishers/" + testNs.Name + "/models/facebook/opt-125m"
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcB), current)).To(Succeed())
				g.Expect(current.Status.Addresses).ToNot(BeEmpty())

				var modelNames []string
				for _, addr := range current.Status.Addresses {
					for _, m := range addr.Models {
						modelNames = append(modelNames, m.Name)
					}
				}
				g.Expect(modelNames).To(ContainElement(expectedModelName),
					"status.Addresses should contain namespace-qualified model name")
			}).WithContext(ctx).Should(Succeed())

			// Force-stop member A - clears its status.Addresses, making
			// resolvedModelNames fall back to plain spec name "facebook/opt-125m"
			// while peer B has "publishers/ns/models/facebook/opt-125m".
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvcA, func() error {
					if llmSvcA.Annotations == nil {
						llmSvcA.Annotations = make(map[string]string)
					}
					llmSvcA.Annotations[constants.StopAnnotationKey] = "true"
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// Verify stopped member A still appears in B's group status
			Eventually(func(g Gomega, ctx context.Context) {
				currentB := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcB), currentB)).To(Succeed())
				g.Expect(currentB.Status.Router).ToNot(BeNil())
				g.Expect(currentB.Status.Router.Group).ToNot(BeNil(), "group status should be preserved")
				g.Expect(currentB.Status.Router.Group.Members).To(HaveLen(2),
					"stopped member must not disappear from group status due to model name divergence")
				g.Expect(currentB.Status.Router.Group.Members).To(ContainElement(
					SatisfyAll(
						HaveField("Name", svcNameA),
						HaveField("Stopped", BeTrue()),
						HaveField("Weight", Equal(int32(60))),
					),
				))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Group switch", func() {
		It("should move a member from one group to another, updating both groups' routes", func(ctx SpecContext) {
			// given - A and B in group-a, C in group-b
			svcNameA := "test-switch-a"
			svcNameB := "test-switch-b"
			svcNameC := "test-switch-c"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup("group-a"),
				WithWeight(80),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup("group-a"),
				WithWeight(20),
			)

			llmSvcC := LLMInferenceService(svcNameC,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup("group-b"),
				WithWeight(100),
			)

			// when
			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcC)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcA)
				testNs.DeleteAndWait(ctx, llmSvcB)
				testNs.DeleteAndWait(ctx, llmSvcC)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcC)

			// Verify initial state: A's route has backendRefs for A and B
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				g.Expect(groupRoutingBackendRefs(&routes[0], llmSvcA)).To(HaveLen(2))
			}).WithContext(ctx).Should(Succeed())

			// Verify initial state: C's route has backendRef for C only
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcC)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				g.Expect(groupRoutingBackendRefs(&routes[0], llmSvcC)).To(HaveLen(1))
			}).WithContext(ctx).Should(Succeed())

			// when - move B from group-a to group-b
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvcB, func() error {
					llmSvcB.Spec.Router.Route.Group = ptr.To("group-b")
					llmSvcB.Labels[constants.LLMRoutingGroupLabelKey] = "group-b"
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// then - A's route should drop B (1 backendRef: only A)
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcA)
				g.Expect(backendRefs).To(HaveLen(1), "group-a should have only member A after B switched")
				g.Expect(backendRefs[0]).To(HaveBackendName(svcNameA))
			}).WithContext(ctx).Should(Succeed())

			// then - C's route should gain B (2 backendRefs: B and C)
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcC)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcC)
				g.Expect(backendRefs).To(HaveLen(2), "group-b should have members B and C after switch")
				g.Expect(backendRefs).To(ContainElement(HaveBackendName(svcNameB)))
				g.Expect(backendRefs).To(ContainElement(HaveBackendName(svcNameC)))
			}).WithContext(ctx).Should(Succeed())

			// then - A's group status should show 1 member
			Eventually(func(g Gomega, ctx context.Context) {
				currentA := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), currentA)).To(Succeed())
				g.Expect(currentA.Status.Router).ToNot(BeNil())
				g.Expect(currentA.Status.Router.Group).ToNot(BeNil())
				g.Expect(currentA.Status.Router.Group.Members).To(HaveLen(1))
			}).WithContext(ctx).Should(Succeed())

			// then - C's group status should show 2 members
			Eventually(func(g Gomega, ctx context.Context) {
				currentC := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcC), currentC)).To(Succeed())
				g.Expect(currentC.Status.Router).ToNot(BeNil())
				g.Expect(currentC.Status.Router.Group).ToNot(BeNil())
				g.Expect(currentC.Status.Router.Group.Members).To(HaveLen(2))
			}).WithContext(ctx).Should(Succeed())
		}, SpecTimeout(60*time.Second))
	})

	Context("Concurrent deletion", func() {
		It("should not deadlock when two group members are deleted simultaneously", func(ctx SpecContext) {
			// given - three members in a group; we will delete A and B at the same time
			groupName := "concurrent-group"
			svcNameA := "test-conc-a"
			svcNameB := "test-conc-b"
			svcNameC := "test-conc-c"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvcA := LLMInferenceService(svcNameA,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(50),
			)

			llmSvcB := LLMInferenceService(svcNameB,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(30),
			)

			llmSvcC := LLMInferenceService(svcNameC,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithGroup(groupName),
				WithWeight(20),
			)

			Expect(envTest.Create(ctx, llmSvcA)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcB)).To(Succeed())
			Expect(envTest.Create(ctx, llmSvcC)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvcC)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcA)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcB)
			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvcC)

			// Verify initial state: A's route has 3 backendRefs
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcA)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				g.Expect(groupRoutingBackendRefs(&routes[0], llmSvcA)).To(HaveLen(3))
			}).WithContext(ctx).Should(Succeed())

			// when - delete A and B simultaneously.
			// DeleteAndWait blocks until the object is fully gone (finalizer removed, GC complete).
			// If both complete without timeout, the finalizer deadlock is avoided.
			testNs.DeleteAndWait(ctx, llmSvcA)
			testNs.DeleteAndWait(ctx, llmSvcB)

			// then - C's route should have only its own backendRef
			Eventually(func(g Gomega, ctx context.Context) {
				routes, err := managedRoutes(ctx, llmSvcC)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				backendRefs := groupRoutingBackendRefs(&routes[0], llmSvcC)
				g.Expect(backendRefs).To(HaveLen(1), "should have only C's backendRef after A and B are deleted")
				g.Expect(backendRefs[0]).To(HaveBackendName(svcNameC))
			}).WithContext(ctx).Should(Succeed())

			// then - C's group status should show 1 member
			Eventually(func(g Gomega, ctx context.Context) {
				currentC := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcC), currentC)).To(Succeed())
				g.Expect(currentC.Status.Router).ToNot(BeNil())
				g.Expect(currentC.Status.Router.Group).ToNot(BeNil())
				g.Expect(currentC.Status.Router.Group.Members).To(HaveLen(1))
				g.Expect(currentC.Status.Router.Group.Members[0].Name).To(Equal(svcNameC))
			}).WithContext(ctx).Should(Succeed())

			// then - A and B should be fully gone
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcA), &v1alpha2.LLMInferenceService{})).
					To(MatchError(ContainSubstring("not found")))
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvcB), &v1alpha2.LLMInferenceService{})).
					To(MatchError(ContainSubstring("not found")))
			}).WithContext(ctx).Should(Succeed())
		}, SpecTimeout(60*time.Second))
	})
})

// groupRoutingBackendRefs returns backendRefs from the first group-rewritten rule
// in an HTTPRoute. Group routing (rewriteRulesForGroup) only rewrites rules that
// are NOT per-participant - per-participant rules (PathPrefix matching
// /{namespace}/{name}/...) retain their solo backendRef.
func groupRoutingBackendRefs(route *gwapiv1.HTTPRoute, owner *v1alpha2.LLMInferenceService) []gwapiv1.HTTPBackendRef {
	if len(route.Spec.Rules) == 0 {
		return nil
	}
	prefix := "/" + owner.Namespace + "/" + owner.Name
	for _, rule := range route.Spec.Rules {
		scoped := false
		for _, match := range rule.Matches {
			if match.Path != nil && match.Path.Value != nil {
				path := *match.Path.Value
				if path == prefix || strings.HasPrefix(path, prefix+"/") {
					scoped = true
					break
				}
			}
		}
		if !scoped {
			return rule.BackendRefs
		}
	}
	return nil
}

// routeRuleMatches returns the match rules of every rule, so a test can assert
// that pruning backendRefs left the routing decisions themselves alone.
func routeRuleMatches(route *gwapiv1.HTTPRoute) [][]gwapiv1.HTTPRouteMatch {
	matches := make([][]gwapiv1.HTTPRouteMatch, len(route.Spec.Rules))
	for i, rule := range route.Spec.Rules {
		matches[i] = rule.Matches
	}
	return matches
}

// backendRefNames extracts the backend names from a slice of HTTPBackendRef.
func backendRefNames(refs []gwapiv1.HTTPBackendRef) []string {
	names := make([]string, len(refs))
	for i, ref := range refs {
		names[i] = string(ref.Name)
	}
	return names
}

// HaveBackendName matches an HTTPBackendRef whose Name starts with the given prefix.
// Backend names include suffixes like "-inference-pool" or "-kserve-workload-svc".
func HaveBackendName(namePrefix string) OmegaMatcher {
	return WithTransform(func(ref gwapiv1.HTTPBackendRef) string {
		return string(ref.Name)
	}, HavePrefix(namePrefix))
}

// HaveBackendWeight matches an HTTPBackendRef with the given weight.
func HaveBackendWeight(weight int32) OmegaMatcher {
	return WithTransform(func(ref gwapiv1.HTTPBackendRef) *int32 {
		return ref.Weight
	}, Equal(ptr.To(weight)))
}

// withStaleRouteAcceptance leaves the route accepted for its previous generation
// only, which is what a gateway controller reports between a spec write and its
// re-acceptance of the new generation.
func withStaleRouteAcceptance(route *gwapiv1.HTTPRoute) {
	WithHTTPRouteReadyStatus(DefaultGatewayControllerName)(route)
	for i := range route.Status.Parents {
		for j := range route.Status.Parents[i].Conditions {
			route.Status.Parents[i].Conditions[j].ObservedGeneration = route.Generation - 1
		}
	}
}

// setGroupWeight changes a member's weight, which fans out to its group peers.
func setGroupWeight(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, weight int32) {
	GinkgoHelper()
	updateGroupMember(ctx, llmSvc, WithWeight(weight))
}

func updateGroupMember(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, changes ...LLMInferenceServiceOption) {
	GinkgoHelper()
	Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &v1alpha2.LLMInferenceService{}
		if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
			return err
		}
		for _, change := range changes {
			change(current)
		}
		return envTest.Update(ctx, current)
	})).To(Succeed())
}

// allBackendRefs lists the backendRefs of every rule in the route.
func allBackendRefs(route *gwapiv1.HTTPRoute) []gwapiv1.HTTPBackendRef {
	refs := make([]gwapiv1.HTTPBackendRef, 0, len(route.Spec.Rules))
	for _, rule := range route.Spec.Rules {
		refs = append(refs, rule.BackendRefs...)
	}
	return refs
}

// specWithoutWeights clears the backendRef weights, which a spec changes on purpose.
func specWithoutWeights(spec gwapiv1.HTTPRouteSpec) gwapiv1.HTTPRouteSpec {
	spec = *spec.DeepCopy()
	for i := range spec.Rules {
		for j := range spec.Rules[i].BackendRefs {
			spec.Rules[i].BackendRefs[j].Weight = nil
		}
	}
	return spec
}

// inferencePoolBackendRef is the full backendRef of a member running its managed
// InferencePool. HaveBackendName alone also matches the member's workload Service.
func inferencePoolBackendRef(svcName string, weight int32) gwapiv1.HTTPBackendRef {
	return gwapiv1.HTTPBackendRef{BackendRef: gwapiv1.BackendRef{
		BackendObjectReference: gwapiv1.BackendObjectReference{
			Group: new(gwapiv1.Group(constants.InferencePoolV1APIGroupName)),
			Kind:  new(gwapiv1.Kind("InferencePool")),
			Name:  gwapiv1.ObjectName(svcName + "-inference-pool"),
			Port:  new(gwapiv1.PortNumber(8000)),
		},
		Weight: new(weight),
	}}
}
