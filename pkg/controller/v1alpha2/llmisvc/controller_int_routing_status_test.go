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

	"k8s.io/client-go/util/retry"
	"knative.dev/pkg/kmeta"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
)

var _ = Describe("Routing Status", func() {
	Context("Managed HTTPRoute with default gateway", func() {
		It("populates status.router.gateways after reconcile", func(ctx SpecContext) {
			// given
			svcName := "test-llm-routing-status"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

			// then - status.router should be populated
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())

				g.Expect(current.Status.Router).ToNot(BeNil(), "status.router should be populated")
				g.Expect(current.Status.Router.Gateways).To(HaveLen(1))

				gw := current.Status.Router.Gateways[0]
				g.Expect(string(gw.Group)).To(Equal("gateway.networking.k8s.io"))
				g.Expect(string(gw.Kind)).To(Equal("Gateway"))
				g.Expect(string(gw.Name)).To(Equal(constants.GatewayName))
				g.Expect(gw.Namespace).ToNot(BeNil())
				g.Expect(string(*gw.Namespace)).To(Equal(constants.KServeNamespace))

				g.Expect(gw.HTTPRoutes).To(HaveLen(1))
				g.Expect(string(gw.HTTPRoutes[0].Kind)).To(Equal("HTTPRoute"))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Force-stop clears routing status", func() {
		It("sets status.router to nil when force-stop annotation is applied", func(ctx SpecContext) {
			// given
			svcName := "test-llm-routing-stop"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

			// Verify routing status is populated before stopping
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Router).ToNot(BeNil(), "status.router should be populated before stop")
			}).WithContext(ctx).Should(Succeed())

			// when - apply force-stop annotation
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
					if llmSvc.Annotations == nil {
						llmSvc.Annotations = make(map[string]string)
					}
					llmSvc.Annotations[constants.StopAnnotationKey] = "true"
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// then - status.router should be cleared
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Router).To(BeNil(), "status.router should be nil when service is stopped")
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("No router configuration", func() {
		It("leaves status.router nil when spec.router is nil", func(ctx SpecContext) {
			// given
			svcName := "test-llm-routing-nil"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				// No WithManagedRoute, no WithGatewayRefs, no WithHTTPRouteRefs
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - status.router should remain nil
			Consistently(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Router).To(BeNil(), "status.router should stay nil without router config")
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("DeepEqual stability", func() {
		It("does not change status.router on consecutive reconciles with no spec change", func(ctx SpecContext) {
			// given
			svcName := "test-llm-routing-stable"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

			// Wait for status.router to be populated and capture the initial content
			var initialGateways []v1alpha2.ObservedGateway
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Router).ToNot(BeNil())
				g.Expect(current.Status.Router.Gateways).To(HaveLen(1))
				initialGateways = append([]v1alpha2.ObservedGateway(nil), current.Status.Router.Gateways...)
			}).WithContext(ctx).Should(Succeed())

			// when - touch a label to trigger re-reconcile
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
					if llmSvc.Labels == nil {
						llmSvc.Labels = make(map[string]string)
					}
					llmSvc.Labels["trigger-reconcile"] = "yes"
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// then - status.router content should remain the same
			Consistently(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Router).ToNot(BeNil())
				g.Expect(current.Status.Router.Gateways).To(Equal(initialGateways))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Status addresses contain model names", func() {
		It("populates status.addresses[].models with the base model name", func(ctx SpecContext) {
			svcName := "test-llm-addr-models"
			testNs := NewTestNamespace(ctx, envTest)

			gwName := "addr-models-gw"
			gw := Gateway(gwName,
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, gw)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, gw)
			setGatewayStatusAddresses(ctx, envTest.Client, gw, "203.0.113.50")

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithGatewayRefs(LLMGatewayRef(gwName, testNs.Name)),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Addresses).ToNot(BeEmpty(), "status.addresses should be populated")

				for _, addr := range current.Status.Addresses {
					g.Expect(addr.Models).ToNot(BeEmpty(), "each address should have models")

					modelNames := make([]string, 0, len(addr.Models))
					for _, m := range addr.Models {
						modelNames = append(modelNames, m.Name)
					}

					if addr.Name != nil && strings.HasSuffix(*addr.Name, "-model-routing") {
						g.Expect(modelNames).To(ContainElement("publishers/"+testNs.Name+"/models/facebook/opt-125m"),
							"model-routing address should use publishers format")
					} else {
						g.Expect(modelNames).To(ContainElement("facebook/opt-125m"),
							"path-based address should use plain model name")
					}
				}
			}).WithContext(ctx).Should(Succeed())
		})

		It("includes LoRA adapter model names in status.addresses", func(ctx SpecContext) {
			svcName := "test-llm-addr-lora"
			testNs := NewTestNamespace(ctx, envTest)

			gwName := "addr-lora-gw"
			gw := Gateway(gwName,
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
			)
			Expect(envTest.Client.Create(ctx, gw)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, gw)
			setGatewayStatusAddresses(ctx, envTest.Client, gw, "203.0.113.51")

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithLoRAAdapters("adapter-1"),
				WithManagedRoute(),
				WithGatewayRefs(LLMGatewayRef(gwName, testNs.Name)),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Addresses).ToNot(BeEmpty(), "status.addresses should be populated")

				for _, addr := range current.Status.Addresses {
					g.Expect(addr.Models).ToNot(BeEmpty(), "each address should have models")

					modelNames := make([]string, 0, len(addr.Models))
					for _, m := range addr.Models {
						modelNames = append(modelNames, m.Name)
					}

					if addr.Name != nil && strings.HasSuffix(*addr.Name, "-model-routing") {
						g.Expect(modelNames).To(ContainElement("publishers/" + testNs.Name + "/models/facebook/opt-125m"))
						g.Expect(modelNames).To(ContainElement("publishers/" + testNs.Name + "/models/adapter-1"))
					} else {
						g.Expect(modelNames).To(ContainElement("facebook/opt-125m"))
						g.Expect(modelNames).To(ContainElement("adapter-1"))
					}
				}
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Status addresses from referenced HTTPRoutes", func() {
		It("lists an address once for each referenced HTTPRoute that exposes it", func(ctx SpecContext) {
			// given - two referenced HTTPRoutes on one Gateway, both matching "/"
			testNs := NewTestNamespace(ctx, envTest)
			customRouteSpec(ctx, envTest.Client, testNs.Name, "shared-gw", "shared-backend")
			gw := &gwapiv1.Gateway{}
			Expect(envTest.Get(ctx, client.ObjectKey{Namespace: testNs.Name, Name: "shared-gw"}, gw)).To(Succeed())
			setGatewayStatusAddresses(ctx, envTest.Client, gw, "203.0.113.78")
			second := HTTPRoute("custom-route-2",
				InNamespace[*gwapiv1.HTTPRoute](testNs.Name),
				WithParentRef(GatewayParentRef("shared-gw", testNs.Name)),
				WithHTTPRouteRule(HTTPRouteRuleWithBackendAndTimeouts("shared-backend", 8000, "/", "0s", "0s")),
			)
			Expect(envTest.Client.Create(ctx, second)).To(Succeed())
			ensureHTTPRouteReady(ctx, envTest.Client, second)

			llmSvc := LLMInferenceService("test-llm-addr-refs",
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithGatewayRefs(LLMGatewayRef("shared-gw", testNs.Name)),
				WithHTTPRouteRefs(HTTPRouteRef("custom-route"), HTTPRouteRef("custom-route-2")),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - each route contributes its own entry, as it does without sharding
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				urls := make([]string, 0, len(current.Status.Addresses))
				for _, addr := range current.Status.Addresses {
					urls = append(urls, addr.URL.String())
				}
				g.Expect(urls).To(Equal([]string{"http://203.0.113.78:9991/", "http://203.0.113.78:9991/"}))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("HTTPRoute readiness before a Gateway observes the route", func() {
		It("does not report HTTPRoutesReady until a Gateway controller accepts the managed route", func(ctx SpecContext) {
			// given - a service with a managed route, and deliberately nothing simulating
			// a Gateway controller writing route status. This is what a real cluster looks
			// like between the route being created and a gateway reconciling it.
			svcName := "test-llm-route-unobserved"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// The managed route reaches the cluster...
			Eventually(func(g Gomega, ctx context.Context) {
				routes, errList := managedRoutes(ctx, llmSvc)
				g.Expect(errList).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
			}).WithContext(ctx).Should(Succeed(), "the managed HTTPRoute should be created")

			// then - ...but readiness must not follow from its mere existence. No
			// ensureRouterManagedResourcesAreReady here on purpose: that helper is what
			// makes every other HTTPRoutesReady=True assertion in this suite pass, so
			// calling it would defeat this test.
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				cond := current.Status.GetCondition(v1alpha2.HTTPRoutesReady)
				g.Expect(cond).ToNot(BeNil(), "HTTPRoutesReady should be set")
				g.Expect(cond.IsFalse()).To(BeTrue(), "HTTPRoutesReady should be False while unobserved")
				g.Expect(cond.Reason).To(Equal("WaitingForGateway"))
			}).WithContext(ctx).Should(Succeed())

			// and it stays that way - a cache miss on a re-read must not be mistaken for
			// "no routes to evaluate" and flip the condition to True.
			Consistently(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				cond := current.Status.GetCondition(v1alpha2.HTTPRoutesReady)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.IsTrue()).To(BeFalse(), "HTTPRoutesReady must never read True before a Gateway accepts the route")
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Managed scheduler without route or gateway refs", func() {
		It("publishes status.router.scheduler without a managed HTTPRoute", func(ctx SpecContext) {
			svcName := "test-status-probe"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithReplicas(1),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			poolName := kmeta.ChildName(svcName, "-inference-pool")
			eppName := kmeta.ChildName(svcName, "-epp-service")

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Spec.Router).ToNot(BeNil())
				g.Expect(current.Spec.Router.Scheduler).ToNot(BeNil(), "admission must keep scheduler: {}")
				g.Expect(current.Spec.Router.Route).To(BeNil(), "admission must not inject spec.router.route")
				g.Expect(current.Spec.Router.Gateway).To(BeNil(), "admission must not inject spec.router.gateway")

				// Reconcile merges presets onto an in-memory spec. Stored Route/Gateway nil
				// does not prove routing stayed absent during reconciliation.
				routes, err := managedRoutes(ctx, current)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(routes).To(BeEmpty(), "controller must not create a managed HTTPRoute")

				g.Expect(current.Status.Router).ToNot(BeNil())
				g.Expect(current.Status.Router.Gateways).To(BeEmpty())
				g.Expect(current.Status.Router.Group).To(BeNil())
				g.Expect(current.Status.Router.Scheduler).ToNot(BeNil())
				g.Expect(current.Status.Router.Scheduler.InferencePool).ToNot(BeNil())
				g.Expect(string(current.Status.Router.Scheduler.InferencePool.Name)).To(Equal(poolName))
				g.Expect(string(current.Status.Router.Scheduler.InferencePool.Group)).To(Equal(constants.InferencePoolV1APIGroupName))
				g.Expect(current.Status.Router.Scheduler.Service).ToNot(BeNil())
				g.Expect(string(current.Status.Router.Scheduler.Service.Name)).To(Equal(eppName))
			}).WithContext(ctx).Should(Succeed())
		})

		It("keeps the last observed scheduler through a failed pass and drops it once the router is removed", func(ctx SpecContext) {
			testNs := NewTestNamespace(ctx, envTest)
			llmSvc := LLMInferenceService("test-status-failed-pass",
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithReplicas(1),
				WithManagedScheduler(),
			)
			updateSpec := func(mutate func(*v1alpha2.LLMInferenceServiceSpec)) {
				GinkgoHelper()
				Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
					_, err := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
						mutate(&llmSvc.Spec)
						return nil
					})
					return err
				})).To(Succeed())
			}

			// given a service whose scheduler has been observed
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			var observed *v1alpha2.ObservedSchedulerStatus
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Router).ToNot(BeNil())
				g.Expect(current.Status.Router.Scheduler).To(HaveField("InferencePool.Group", gwapiv1.Group(constants.InferencePoolV1APIGroupName)))
				observed = current.Status.Router.Scheduler
			}).WithContext(ctx).Should(Succeed())

			// when the managed route name is taken by a route the service does not own,
			// so the pass fails on its deletion before it reaches the pool
			foreignRoute := HTTPRoute(kmeta.ChildName(llmSvc.Name, "-kserve-route"), InNamespace[*gwapiv1.HTTPRoute](testNs.Name))
			Expect(envTest.Create(ctx, foreignRoute)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, foreignRoute)
			}()
			updateSpec(func(spec *v1alpha2.LLMInferenceServiceSpec) { spec.Replicas = new(int32(2)) })

			// then
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.ObservedGeneration).To(Equal(llmSvc.Generation))
				g.Expect(current.Status.GetCondition(v1alpha2.HTTPRoutesReady)).To(HaveField("Reason", "HTTPRouteReconcileError"))
				g.Expect(current.Status.Router).To(Equal(&v1alpha2.RouterStatus{Scheduler: observed}))
			}).WithContext(ctx).Should(Succeed())

			// when a pass without a router succeeds
			testNs.DeleteAndWait(ctx, foreignRoute)
			updateSpec(func(spec *v1alpha2.LLMInferenceServiceSpec) { spec.Router = nil })

			// then
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.ObservedGeneration).To(Equal(llmSvc.Generation))
				g.Expect(current.Status.GetCondition(v1alpha2.HTTPRoutesReady)).To(BeNil())
				g.Expect(current.Status.Router).To(BeNil())
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("External scheduler without route or gateway refs", func() {
		It("publishes the external pool endpoint picker reference", func(ctx SpecContext) {
			testNs := NewTestNamespace(ctx, envTest)
			pool := InferencePool("external-pool",
				WithSelector("app", "workload"),
				WithEndpointPickerRef("example.com", "Picker", "custom-endpoint-picker", 9002),
			)
			pool.Namespace = testNs.Name
			Expect(envTest.Create(ctx, pool)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, pool)
			}()

			llmSvc := LLMInferenceService("test-external-scheduler-status",
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithReplicas(1),
				WithInferencePoolRef(pool.Name),
			)
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Router).ToNot(BeNil())
				g.Expect(current.Status.Router.Scheduler).ToNot(BeNil())
				g.Expect(current.Status.Router.Scheduler.Service).To(Equal(&gwapiv1.ObjectReference{
					Group: "example.com",
					Kind:  "Picker",
					Name:  "custom-endpoint-picker",
				}))
				g.Expect(current.Status.Router.Scheduler.Features).To(BeNil(), "the controller does not deploy the picker of a referenced pool")
			}).WithContext(ctx).Should(Succeed())
		})
	})
})

func setGatewayStatusAddresses(ctx context.Context, c client.Client, gw *gwapiv1.Gateway, addresses ...string) {
	current := &gwapiv1.Gateway{}
	Expect(c.Get(ctx, client.ObjectKeyFromObject(gw), current)).To(Succeed())

	current.Status.Addresses = make([]gwapiv1.GatewayStatusAddress, len(addresses))
	for i, addr := range addresses {
		current.Status.Addresses[i] = gwapiv1.GatewayStatusAddress{Value: addr}
	}
	Expect(c.Status().Update(ctx, current)).To(Succeed())
}
