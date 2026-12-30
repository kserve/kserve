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
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

var _ = Describe("Stopped routing group member", func() {
	var (
		ns *TestNamespace
		gw *gwapiv1.Gateway
	)

	BeforeEach(func(ctx SpecContext) {
		ns = NewTestNamespace(ctx, envTest)
		// A running member lists its model names in status.addresses, which needs a gateway with an address.
		gw = Gateway("group", InNamespace[*gwapiv1.Gateway](ns.Name), WithListener(gwapiv1.HTTPProtocolType))
		Expect(envTest.Create(ctx, gw)).To(Succeed())
		ensureGatewayReady(ctx, envTest.Client, gw)
		setGatewayStatusAddresses(ctx, envTest.Client, gw, "203.0.113.81")
	})

	createConfig := func(ctx context.Context, name, model string) *v1alpha2.LLMInferenceServiceConfig {
		GinkgoHelper()
		config := LLMInferenceServiceConfig(name, InNamespace[*v1alpha2.LLMInferenceServiceConfig](ns.Name),
			WithConfigModelName(model), WithConfigModelURI("hf://facebook/opt-125m"))
		Expect(envTest.Create(ctx, config)).To(Succeed())
		return config
	}
	createMember := func(ctx context.Context, name string, weight int32, config string, opts ...LLMInferenceServiceOption) *v1alpha2.LLMInferenceService {
		GinkgoHelper()
		svc := LLMInferenceService(name, append([]LLMInferenceServiceOption{
			InNamespace[*v1alpha2.LLMInferenceService](ns.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithBaseRefs(corev1.LocalObjectReference{Name: config}),
			WithManagedRoute(), WithGatewayRefs(LLMGatewayRef(gw.Name, ns.Name)), WithManagedScheduler(),
			WithGroup("stop"), WithWeight(weight),
		}, opts...)...)
		Expect(envTest.Create(ctx, svc)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) { ns.DeleteAndWait(ctx, svc) })
		return svc
	}
	stop := WithAnnotations(map[string]string{constants.StopAnnotationKey: "true"})
	resume := func(svc *v1alpha2.LLMInferenceService) { delete(svc.Annotations, constants.StopAnnotationKey) }
	expectStopped := func(ctx context.Context, svc *v1alpha2.LLMInferenceService) {
		GinkgoHelper()
		expectGenerationObserved(ctx, svc, HaveField("Addresses", BeEmpty()), HaveCondition("Ready", "False"))
	}
	// Both services come from one watch, so a pass for this new generation sees all their earlier writes.
	passes := 0
	expectNextPass := func(ctx context.Context, svc *v1alpha2.LLMInferenceService, matchers ...types.GomegaMatcher) {
		GinkgoHelper()
		passes++
		updateGroupMember(ctx, svc, WithSpecAnnotations(map[string]string{"test/pass": strconv.Itoa(passes)}))
		expectGenerationObserved(ctx, svc, matchers...)
	}
	groupMember := func(name string, weight int32, stopped bool) types.GomegaMatcher {
		return SatisfyAll(HaveField("Name", name), HaveField("Weight", weight), HaveField("Stopped", stopped))
	}
	members := func(matchers ...any) types.GomegaMatcher {
		return HaveField("Router.Group.Members", ConsistOf(matchers...))
	}
	degraded := HaveCondition(string(v1alpha2.GroupDegraded), "True")
	divergenceEvents := func(ctx context.Context) ([]corev1.Event, error) {
		events := &corev1.EventList{}
		err := envTest.List(ctx, events, client.InNamespace(ns.Name), client.MatchingFields{"reason": "MemberDivergence"})
		return events.Items, err
	}

	It("stays in the peer's group status when its model name comes from a baseRef", func(ctx SpecContext) {
		// given
		config := createConfig(ctx, "shared-model", "opt")
		a := createMember(ctx, "model-a", 80, config.Name)
		b := createMember(ctx, "model-b", 20, config.Name)
		ensureRouterManagedResourcesAreReady(ctx, envTest.Client, a)
		ensureRouterManagedResourcesAreReady(ctx, envTest.Client, b)
		peerRoute := func(g Gomega, ctx context.Context) *gwapiv1.HTTPRoute {
			routes, err := managedRoutes(ctx, b)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(routes).To(HaveLen(1))
			return &routes[0]
		}
		both := ConsistOf(inferencePoolBackendRef(a.Name, 80), inferencePoolBackendRef(b.Name, 20))
		var before *gwapiv1.HTTPRoute
		Eventually(func(g Gomega, ctx context.Context) {
			before = peerRoute(g, ctx)
			g.Expect(groupRoutingBackendRefs(before, b)).To(both)
			g.Expect(allBackendRefs(before)).NotTo(ContainElement(
				HaveField("Group", HaveValue(Equal(gwapiv1.Group(constants.InferencePoolV1Alpha2APIGroupName))))))
		}).WithContext(ctx).Should(Succeed())
		Eventually(llmSvcStatus).WithContext(ctx).WithArguments(b).Should(
			members(groupMember(a.Name, 80, false), groupMember(b.Name, 20, false)))

		// when
		updateGroupMember(ctx, a, stop)
		expectStopped(ctx, a)

		// then
		expectNextPass(ctx, b, members(groupMember(a.Name, 80, true), groupMember(b.Name, 20, false)), Not(degraded))
		Consistently(func(g Gomega, ctx context.Context) {
			route := peerRoute(g, ctx)
			g.Expect(groupRoutingBackendRefs(route, b)).To(ConsistOf(inferencePoolBackendRef(b.Name, 20)))
			g.Expect(route.Generation).To(Equal(before.Generation+1), "the stop should take one route write")
			g.Expect(divergenceEvents(ctx)).To(BeEmpty())
		}).WithContext(ctx).WithTimeout(time.Second).Should(Succeed())

		// when
		updateGroupMember(ctx, a, resume)
		ensureRouterManagedResourcesAreReady(ctx, envTest.Client, a)

		// then
		Eventually(llmSvcStatus).WithContext(ctx).WithArguments(b).Should(SatisfyAll(
			members(groupMember(a.Name, 80, false), groupMember(b.Name, 20, false)), Not(degraded)))
		Expect(groupRoutingBackendRefs(peerRoute(Default, ctx), b)).To(both)
		expectNextPass(ctx, a, members(groupMember(a.Name, 80, false), groupMember(b.Name, 20, false)), Not(degraded))
		Expect(divergenceEvents(ctx)).To(BeEmpty())
	})

	It("is not reported as divergent when it was created stopped", func(ctx SpecContext) {
		// given
		config := createConfig(ctx, "shared-model", "opt")
		a := createMember(ctx, "model-a", 80, config.Name, stop)
		expectStopped(ctx, a)

		// when
		b := createMember(ctx, "model-b", 20, config.Name)
		ensureRouterManagedResourcesAreReady(ctx, envTest.Client, b)
		c := createMember(ctx, "model-c", 10, config.Name, stop)
		expectStopped(ctx, c)

		// then
		expectNextPass(ctx, b, members(groupMember(a.Name, 80, true), groupMember(b.Name, 20, false), groupMember(c.Name, 10, true)), Not(degraded))
		Expect(divergenceEvents(ctx)).To(BeEmpty())
	})

	It("follows the model name of its config while stopped", func(ctx SpecContext) {
		// given
		shared, own := createConfig(ctx, "shared-model", "opt"), createConfig(ctx, "own-model", "bert")
		b := createMember(ctx, "model-b", 20, shared.Name)
		ensureRouterManagedResourcesAreReady(ctx, envTest.Client, b)
		// The service has the peer's model name as its own name, but serves the model from its config.
		a := createMember(ctx, "opt", 80, own.Name, stop)
		expectStopped(ctx, a)

		// then
		expectNextPass(ctx, b, members(groupMember(b.Name, 20, false)), degraded,
			HaveField("Conditions", ContainElement(HaveField("Message", "group has members with different model sets: bert"))))

		// when
		setModelName := func(name string) {
			GinkgoHelper()
			current := &v1alpha2.LLMInferenceServiceConfig{}
			Expect(envTest.Get(ctx, client.ObjectKeyFromObject(own), current)).To(Succeed())
			patch := client.MergeFrom(current.DeepCopy())
			current.Spec.Model.Name = &name
			Expect(envTest.Patch(ctx, current, patch)).To(Succeed())
		}
		setModelName("opt")

		// then
		Eventually(llmSvcStatus).WithContext(ctx).WithArguments(b).Should(SatisfyAll(
			members(groupMember(a.Name, 80, true), groupMember(b.Name, 20, false)), Not(degraded)))

		// when
		setModelName("bert")

		// then
		Eventually(llmSvcStatus).WithContext(ctx).WithArguments(b).Should(SatisfyAll(
			members(groupMember(b.Name, 20, false)), degraded))
	})
})
