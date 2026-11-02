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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
)

var _ = Describe("LLMInferenceService HTTPRoute faults", func() {
	It("should settle on one condition when a preset carries a rule only the HTTPRoute CRD rejects", func(ctx SpecContext) {
		// given a default cap service whose preset has a redirect next to a backend
		testNs := NewTestNamespace(ctx, envTest)
		spec := customRouteSpec(ctx, envTest.Client, testNs.Name, "gw", "backend")
		spec.Rules = pathRules(1, "backend")
		spec.Rules[0].Filters = []gwapiv1.HTTPRouteFilter{{
			Type:            gwapiv1.HTTPRouteFilterRequestRedirect,
			RequestRedirect: &gwapiv1.HTTPRequestRedirectFilter{Hostname: ptr.To(gwapiv1.PreciseHostname("x.example.com"))},
		}}
		preset := LLMInferenceServiceConfig("bad-preset", InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name))
		preset.Spec.Router = &v1alpha2.RouterSpec{Route: &v1alpha2.GatewayRoutesSpec{HTTP: &v1alpha2.HTTPRouteSpec{Spec: spec}}}
		Expect(envTest.Create(ctx, preset)).To(Succeed())

		llmSvc := LLMInferenceService("bad-preset-svc",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithManagedGateway(),
			WithManagedRoute(),
			WithBaseRefs(corev1.LocalObjectReference{Name: preset.Name}),
		)

		// when
		Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
		defer func() {
			testNs.DeleteAndWait(ctx, llmSvc)
		}()

		// then the rejection is reported without the throwaway object's generated name
		current := &v1alpha2.LLMInferenceService{}
		Eventually(func(g Gomega, ctx context.Context) {
			g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
			cond := current.Status.GetCondition(v1alpha2.PresetsCombined)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.IsFalse()).To(BeTrue())
			g.Expect(cond.Reason).To(Equal("InvalidRenderedConfig"))
		}).WithContext(ctx).Should(Succeed())
		Expect(current.Status.GetCondition(v1alpha2.PresetsCombined).Message).NotTo(ContainSubstring("-validation-"))

		// and the status write does not feed another reconcile
		Consistently(func(g Gomega, ctx context.Context) string {
			latest := &v1alpha2.LLMInferenceService{}
			g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), latest)).To(Succeed())
			return latest.ResourceVersion
		}).WithContext(ctx).Within(2 * time.Second).WithPolling(100 * time.Millisecond).Should(Equal(current.ResourceVersion))
	})
})
