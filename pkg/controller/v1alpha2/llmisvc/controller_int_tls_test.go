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
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/kmeta"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
)

var _ = Describe("LLMInferenceService TLS Toggle", func() {
	Context("When enableLLMInferenceServiceTLS is false in ConfigMap", func() {
		It("should keep cert secret and should use HTTP port name", func(ctx SpecContext) {
			svcName := "test-llm-tls-off"
			testNs := NewTestNamespace(ctx, envTest)

			// Patch the global ConfigMap to disable TLS. The fixture ConfigMap
			// enables it, so cleanup restores that rather than the raw JSON.
			PatchIngressConfigKey(ctx, envTest.Client, "enableLLMInferenceServiceTLS", false)
			DeferCleanup(func(ctx context.Context) {
				PatchIngressConfigKey(ctx, envTest.Client, "enableLLMInferenceServiceTLS", true)
			})

			// Create configs and LLMInferenceService
			modelConfig := LLMInferenceServiceConfig("model-fb-opt-125m",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigModelName("facebook/opt-125m"),
				WithConfigModelURI("hf://facebook/opt-125m"),
			)
			workloadConfig := LLMInferenceServiceConfig("workload-single-cpu",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigWorkloadTemplate(&corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "main",
						Image: "quay.io/test/vllm:latest",
					}},
				}),
			)
			Expect(envTest.Client.Create(ctx, modelConfig)).To(Succeed())
			Expect(envTest.Client.Create(ctx, workloadConfig)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
			)
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				Expect(envTest.Delete(ctx, llmSvc)).To(Succeed())
			}()

			// Verify: cert secret still created (kept for volume mount stability)
			Eventually(func(g Gomega, ctx context.Context) {
				secret := &corev1.Secret{}
				err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-self-signed-certs"),
					Namespace: testNs.Name,
				}, secret)
				g.Expect(err).ToNot(HaveOccurred(), "cert secret should exist even when TLS is disabled")
			}).WithContext(ctx).Should(Succeed())

			// Verify: workload service has HTTP port name
			Eventually(func(g Gomega, ctx context.Context) {
				svc := &corev1.Service{}
				err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-workload-svc"),
					Namespace: testNs.Name,
				}, svc)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(svc.Spec.Ports).To(HaveLen(1))
				g.Expect(svc.Spec.Ports[0].Name).To(Equal("http"))
				g.Expect(*svc.Spec.Ports[0].AppProtocol).To(Equal("http"))
			}).WithContext(ctx).Should(Succeed())

			// Verify: status URL uses http scheme
			Eventually(func(g Gomega, ctx context.Context) {
				err := envTest.Get(ctx, types.NamespacedName{
					Name:      svcName,
					Namespace: testNs.Name,
				}, llmSvc)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(llmSvc.Status.Addresses).ToNot(BeEmpty())
				g.Expect(llmSvc.Status.Addresses[0].URL.Scheme).To(Equal("http"))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("When enableLLMInferenceServiceTLS is turned off for a running service", func() {
		It("should stop a scheduler below 1.0.0 scraping model metrics over https", func(ctx SpecContext) {
			svcName := "test-llm-tls-flip"
			testNs := NewTestNamespace(ctx, envTest)

			// Below llm-d-router v1.0.0 the scheduler config is carried forward from
			// the Deployment. The command renders the scrape scheme the way the
			// shipped scheduler preset does.
			schedulerCfg := LLMInferenceServiceConfig("kserve-config-llm-scheduler",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigSchedulerTemplate("0.11.0"),
			)
			schedulerCfg.Spec.Router.Scheduler.Template.Containers[0].Command = []string{
				"/app/epp",
				"{{ if .GlobalConfig.EnableTLS }}--model-server-metrics-scheme=https{{- end }}",
			}
			Expect(envTest.Client.Create(ctx, schedulerCfg)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer testNs.DeleteAndWait(ctx, llmSvc)

			schedulerConfig := func(g Gomega, ctx context.Context) string {
				d := &appsv1.Deployment{}
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, d)).To(Succeed())
				configText, found := getSchedulerConfigText(d)
				g.Expect(found).To(BeTrue(), "expected a config in the scheduler deployment")
				return configText
			}

			// The fixture ConfigMap enables TLS.
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(schedulerConfig(g, ctx)).To(ContainSubstring("scheme: https"))
			}).WithContext(ctx).Should(Succeed())

			PatchIngressConfigKey(ctx, envTest.Client, "enableLLMInferenceServiceTLS", false)
			DeferCleanup(func(ctx context.Context) {
				PatchIngressConfigKey(ctx, envTest.Client, "enableLLMInferenceServiceTLS", true)
			})

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(schedulerConfig(g, ctx)).NotTo(ContainSubstring("scheme: https"))
			}).WithContext(ctx).Should(Succeed())
		})
	})
})
