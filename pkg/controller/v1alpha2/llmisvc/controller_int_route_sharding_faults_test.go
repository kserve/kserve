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
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

// denyHTTPRouteWrites makes every HTTPRoute create and update fail with a 403,
// real and dry-run alike, which is what revoked RBAC looks like to the webhook,
// until the spec ends. Its cleanup waits until the next spec cannot see it.
func denyHTTPRouteWrites(ctx context.Context, namespace string) {
	GinkgoHelper()
	admin, err := client.New(envTest.Config, client.Options{})
	Expect(err).NotTo(HaveOccurred())
	reason := metav1.StatusReasonForbidden
	policy := &admissionregistrationv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "deny-httproutes"},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{
			FailurePolicy: ptr.To(admissionregistrationv1.Fail),
			MatchConstraints: &admissionregistrationv1.MatchResources{
				ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{
					RuleWithOperations: admissionregistrationv1.RuleWithOperations{
						Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update},
						Rule: admissionregistrationv1.Rule{
							APIGroups:   []string{gwapiv1.GroupName},
							APIVersions: []string{"*"},
							Resources:   []string{"httproutes"},
						},
					},
				}},
			},
			Validations: []admissionregistrationv1.Validation{{Expression: "false", Message: "denied", Reason: &reason}},
		},
	}
	binding := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "deny-httproutes"},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName:        policy.Name,
			ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
		},
	}
	probe := func() *gwapiv1.HTTPRoute {
		return &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "deny-probe", Namespace: namespace}}
	}

	// Cleanups run last in, first out, each with a context of its own, so the
	// policy goes even when the spec fails or times out after a create.
	Expect(admin.Create(ctx, policy)).To(Succeed())
	DeferCleanup(func(ctx SpecContext) { //nolint:contextcheck // the spec context may be gone by cleanup
		Expect(client.IgnoreNotFound(admin.Delete(ctx, policy))).To(Succeed())
		Eventually(func(ctx context.Context) error {
			return envTest.Client.Create(ctx, probe(), client.DryRunAll)
		}).WithContext(ctx).Should(Succeed(), "the next spec must not see the policy")
	})
	Expect(admin.Create(ctx, binding)).To(Succeed())
	DeferCleanup(func(ctx SpecContext) { //nolint:contextcheck // the spec context may be gone by cleanup
		Expect(client.IgnoreNotFound(admin.Delete(ctx, binding))).To(Succeed())
	})

	Eventually(func(g Gomega, ctx context.Context) {
		err := envTest.Client.Create(ctx, probe(), client.DryRunAll)
		g.Expect(apierrors.IsForbidden(err)).To(BeTrue(), "got %v", err)
		g.Expect(err.Error()).To(ContainSubstring(binding.Name))
	}).WithContext(ctx).Should(Succeed(), "the policy has to be in force")
}

var _ = Describe("LLMInferenceService HTTPRoute faults", func() {
	It("should keep accepting writes and reconciling the workload while the HTTPRoute dry-run cannot run", func(ctx SpecContext) {
		// given a default cap service with its own rules and a service whose rules come from a preset
		testNs := NewTestNamespace(ctx, envTest)
		spec := customRouteSpec(ctx, envTest.Client, testNs.Name, "gw", "backend")
		spec.Rules = pathRules(3, "backend")
		preset := LLMInferenceServiceConfig("good-preset", InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name))
		preset.Spec.Router = &v1alpha2.RouterSpec{Route: &v1alpha2.GatewayRoutesSpec{HTTP: &v1alpha2.HTTPRouteSpec{Spec: spec.DeepCopy()}}}
		Expect(envTest.Create(ctx, preset)).To(Succeed())

		viaPreset := LLMInferenceService("via-preset",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithManagedGateway(),
			WithManagedRoute(),
			WithBaseRefs(corev1.LocalObjectReference{Name: preset.Name}),
		)
		Expect(envTest.Create(ctx, viaPreset)).To(Succeed())
		defer func() {
			testNs.DeleteAndWait(ctx, viaPreset)
		}()
		Eventually(func(g Gomega, ctx context.Context) {
			g.Expect(envTest.Client.Get(ctx, client.ObjectKey{Namespace: testNs.Name, Name: "via-preset-kserve-route"}, &gwapiv1.HTTPRoute{})).To(Succeed())
		}).WithContext(ctx).Should(Succeed())

		// when the API server refuses HTTPRoute writes
		denyHTTPRouteWrites(ctx, testNs.Name)

		// then a new service with its own rules is admitted
		inline := LLMInferenceService("inline",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithManagedGateway(),
			WithHTTPRouteSpec(spec.DeepCopy()),
		)
		Expect(envTest.Create(ctx, inline)).To(Succeed())
		defer func() {
			testNs.DeleteAndWait(ctx, inline)
		}()

		// and a scale edit of the preset service reaches the workload,
		// with only the route step reporting the fault
		Expect(envTest.Client.Patch(ctx, viaPreset.DeepCopy(), client.RawPatch("application/merge-patch+json", []byte(`{"spec":{"replicas":3}}`)))).To(Succeed())
		Eventually(func(g Gomega, ctx context.Context) {
			deployment := &appsv1.Deployment{}
			g.Expect(envTest.Client.Get(ctx, client.ObjectKey{Namespace: testNs.Name, Name: "via-preset-kserve"}, deployment)).To(Succeed())
			g.Expect(deployment.Spec.Replicas).To(Equal(ptr.To[int32](3)))

			current := &v1alpha2.LLMInferenceService{}
			g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(viaPreset), current)).To(Succeed())
			g.Expect(current.Status).To(HaveCondition(string(v1alpha2.PresetsCombined), "True"))
			cond := current.Status.GetCondition(v1alpha2.HTTPRoutesReady)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Reason).To(Equal("HTTPRouteReconcileError"))
		}).WithContext(ctx).Should(Succeed())
	})

	It("should reject rules the HTTPRoute CRD refuses when the stored shard changes during the dry-run", func(ctx SpecContext) {
		// given rules only the HTTPRoute CRD rejects, a redirect next to a backend
		testNs := NewTestNamespace(ctx, envTest)
		spec := &gwapiv1.HTTPRouteSpec{Rules: pathRules(1, "backend")}
		spec.Rules[0].Filters = []gwapiv1.HTTPRouteFilter{{
			Type:            gwapiv1.HTTPRouteFilterRequestRedirect,
			RequestRedirect: &gwapiv1.HTTPRequestRedirectFilter{Hostname: ptr.To(gwapiv1.PreciseHostname("x.example.com"))},
		}}
		var rejected *v1alpha2.InlineRouteRejectedError
		Expect(errors.As(llmisvc.NewInlineRouteDryRun(envTest.Client, envTest.Client)(ctx, testNs.Name, "svc", spec), &rejected)).
			To(BeTrue(), "without a concurrent write the rules are rejected")

		// when another writer updates the stored shard between the read and the dry-run
		err := llmisvc.NewInlineRouteDryRun(writeAfterRead{envTest.Client}, envTest.Client)(ctx, testNs.Name, "svc", spec)

		// then the rules are still rejected, not admitted with a warning
		Expect(errors.As(err, &rejected)).To(BeTrue(), "got %v", err)
	})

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

// writeAfterRead reads an HTTPRoute and then updates the stored one, as another
// writer could between the dry-run's read and its write. It stores the route
// first, so there is one to race on.
type writeAfterRead struct{ client.Client }

func (r writeAfterRead) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	route := &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	if err := client.IgnoreAlreadyExists(r.Create(ctx, route)); err != nil {
		return err
	}
	if err := r.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	stored := obj.DeepCopyObject().(client.Object)
	stored.SetLabels(map[string]string{"read-at": stored.GetResourceVersion()})
	return r.Update(ctx, stored)
}
