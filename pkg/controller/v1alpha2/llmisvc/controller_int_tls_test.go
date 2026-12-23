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
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"knative.dev/pkg/kmeta"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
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

	Context("When one service turns TLS to its model pods off", func() {
		// The fixture ConfigMap enables TLS cluster-wide.
		newSvc := func(namespace, name string, opts ...LLMInferenceServiceOption) *v1alpha2.LLMInferenceService {
			return LLMInferenceService(name, append([]LLMInferenceServiceOption{
				InNamespace[*v1alpha2.LLMInferenceService](namespace),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			}, opts...)...)
		}
		disableTLS := func(value string) LLMInferenceServiceOption {
			return WithSpecAnnotations(map[string]string{llmisvc.AnnotationDisableModelServerTLS: value})
		}

		// Pins the scheduler of a namespace to a version. The command renders the
		// TLS flags the way the shipped scheduler preset does.
		pinScheduler := func(ctx context.Context, namespace, version string) {
			GinkgoHelper()
			schedulerCfg := LLMInferenceServiceConfig("kserve-config-llm-scheduler",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](namespace),
				WithConfigSchedulerTemplate(version),
			)
			schedulerCfg.Spec.Router.Scheduler.Template.Containers[0].Command = []string{
				"/app/epp",
				"{{ if .GlobalConfig.EnableTLS }}--secure-serving=true{{- end }}",
				"{{ if .GlobalConfig.EnableTLS }}--model-server-metrics-scheme=https{{- end }}",
			}
			Expect(envTest.Client.Create(ctx, schedulerCfg)).To(Succeed())
		}

		workloadPort := func(g Gomega, ctx context.Context, namespace, svcName string) corev1.ServicePort {
			svc := &corev1.Service{}
			g.Expect(envTest.Get(ctx, types.NamespacedName{
				Name:      kmeta.ChildName(svcName, "-kserve-workload-svc"),
				Namespace: namespace,
			}, svc)).To(Succeed())
			g.Expect(svc.Spec.Ports).To(HaveLen(1))
			return svc.Spec.Ports[0]
		}
		mainContainer := func(g Gomega, ctx context.Context, namespace, name string) (corev1.Container, map[string]string) {
			d := &appsv1.Deployment{}
			g.Expect(envTest.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, d)).To(Succeed())
			for _, c := range d.Spec.Template.Spec.Containers {
				if c.Name == "main" {
					return c, d.Spec.Template.Annotations
				}
			}
			g.Expect(d.Spec.Template.Spec.Containers).To(ContainElement(HaveField("Name", "main")))
			return corev1.Container{}, nil
		}
		argv := func(c corev1.Container) string {
			return strings.Join(slices.Concat(c.Command, c.Args), " ")
		}
		// The args hold the inline scheduler config.
		schedulerArgv := func(g Gomega, ctx context.Context, namespace, svcName string) string {
			scheduler, _ := mainContainer(g, ctx, namespace, kmeta.ChildName(svcName, "-kserve-router-scheduler"))
			return argv(scheduler)
		}
		scrapesHTTPS := func() OmegaMatcher {
			return Or(ContainSubstring("--model-server-metrics-scheme=https"), ContainSubstring("scheme: https"))
		}
		scrapesHTTP := func() OmegaMatcher {
			return And(Not(ContainSubstring("model-server-metrics-scheme")), Not(ContainSubstring("scheme: https")))
		}
		const tlsDisabledEvent = "ModelServerTLSDisabled"

		It("should keep its scheduler on TLS and leave other services alone", func(ctx SpecContext) {
			testNs := NewTestNamespace(ctx, envTest)

			plain := newSvc(testNs.Name, "test-llm-pod-tls-off", disableTLS("true"))
			secure := newSvc(testNs.Name, "test-llm-pod-tls-on")
			for _, svc := range []*v1alpha2.LLMInferenceService{plain, secure} {
				Expect(envTest.Create(ctx, svc)).To(Succeed())
				defer testNs.DeleteAndWait(ctx, svc)
			}

			Eventually(func(g Gomega, ctx context.Context) {
				// The service without TLS: plain http to the model pods ...
				port := workloadPort(g, ctx, testNs.Name, plain.Name)
				g.Expect(port.Name).To(Equal("http"))
				g.Expect(port.AppProtocol).To(HaveValue(Equal("http")))

				model, podAnnotations := mainContainer(g, ctx, testNs.Name, kmeta.ChildName(plain.Name, "-kserve"))
				g.Expect(argv(model)).NotTo(ContainSubstring("--ssl-certfile"))
				g.Expect(model.ReadinessProbe.HTTPGet.Scheme).To(Equal(corev1.URISchemeHTTP))
				g.Expect(podAnnotations).NotTo(HaveKey(llmisvc.AnnotationDisableModelServerTLS))

				// ... while its scheduler still serves TLS and scrapes over http.
				scheduler := schedulerArgv(g, ctx, testNs.Name, plain.Name)
				g.Expect(scheduler).To(ContainSubstring("--secure-serving=true"))
				g.Expect(scheduler).To(scrapesHTTP())
			}).WithContext(ctx).Should(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				// The service that set nothing follows the cluster-wide toggle.
				port := workloadPort(g, ctx, testNs.Name, secure.Name)
				g.Expect(port.Name).To(Equal("https"))
				g.Expect(port.AppProtocol).To(HaveValue(Equal("https")))

				model, _ := mainContainer(g, ctx, testNs.Name, kmeta.ChildName(secure.Name, "-kserve"))
				g.Expect(argv(model)).To(ContainSubstring("--ssl-certfile"))
				g.Expect(model.ReadinessProbe.HTTPGet.Scheme).To(Equal(corev1.URISchemeHTTPS))

				scheduler := schedulerArgv(g, ctx, testNs.Name, secure.Name)
				g.Expect(scheduler).To(ContainSubstring("--secure-serving=true"))
				g.Expect(scheduler).To(ContainSubstring("scheme: https"))
			}).WithContext(ctx).Should(Succeed())

			expectEvent(ctx, plain, tlsDisabledEvent)
			Expect(findEvent(ctx, envTest.Client, secure, tlsDisabledEvent)).To(BeNil())
		})

		It("should read the annotation from a config the service refers to", func(ctx SpecContext) {
			testNs := NewTestNamespace(ctx, envTest)

			preset := LLMInferenceServiceConfig("pod-tls-off",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigSpecAnnotations(map[string]string{llmisvc.AnnotationDisableModelServerTLS: "true"}),
			)
			Expect(envTest.Client.Create(ctx, preset)).To(Succeed())
			baseRef := WithBaseRefs(corev1.LocalObjectReference{Name: preset.Name})

			inherits := newSvc(testNs.Name, "test-llm-pod-tls-preset", baseRef)
			overrides := newSvc(testNs.Name, "test-llm-pod-tls-own", baseRef, disableTLS("false"))
			for _, svc := range []*v1alpha2.LLMInferenceService{inherits, overrides} {
				Expect(envTest.Create(ctx, svc)).To(Succeed())
				defer testNs.DeleteAndWait(ctx, svc)
			}

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(workloadPort(g, ctx, testNs.Name, inherits.Name).Name).To(Equal("http"))
				g.Expect(schedulerArgv(g, ctx, testNs.Name, inherits.Name)).To(scrapesHTTP())

				// The service's own value wins.
				g.Expect(workloadPort(g, ctx, testNs.Name, overrides.Name).Name).To(Equal("https"))
				g.Expect(schedulerArgv(g, ctx, testNs.Name, overrides.Name)).To(scrapesHTTPS())

				event := findEvent(ctx, envTest.Client, inherits, tlsDisabledEvent)
				g.Expect(event).NotTo(BeNil())
				g.Expect(event.Message).To(ContainSubstring("a config the service is merged with"))
			}).WithContext(ctx).Should(Succeed())
			Expect(findEvent(ctx, envTest.Client, overrides, tlsDisabledEvent)).To(BeNil())
		})

		DescribeTable("should scrape its model pods over http when a scheduler config sets the scheme",
			func(ctx SpecContext, scheme string, declare func(ctx context.Context, namespace, eppConfig string) LLMInferenceServiceOption) {
				testNs := NewTestNamespace(ctx, envTest)
				withConfig := declare(ctx, testNs.Name, `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: queue-scorer
- type: max-score-picker
- type: metrics-data-source
  parameters:
    scheme: '`+scheme+`'
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
  - pluginRef: max-score-picker
`)

				plain := newSvc(testNs.Name, "test-llm-pod-tls-off", withConfig, disableTLS("true"))
				secure := newSvc(testNs.Name, "test-llm-pod-tls-on", withConfig)
				for _, svc := range []*v1alpha2.LLMInferenceService{plain, secure} {
					Expect(envTest.Create(ctx, svc)).To(Succeed())
					defer testNs.DeleteAndWait(ctx, svc)
				}

				Eventually(func(g Gomega, ctx context.Context) {
					g.Expect(schedulerArgv(g, ctx, testNs.Name, secure.Name)).To(ContainSubstring("scheme: https"))

					scheduler := schedulerArgv(g, ctx, testNs.Name, plain.Name)
					g.Expect(scheduler).To(ContainSubstring("--secure-serving=true"))
					g.Expect(scheduler).To(ContainSubstring("metrics-data-source"))
					g.Expect(scheduler).To(scrapesHTTP())
				}).WithContext(ctx).Should(Succeed())
			},
			Entry("from the cluster TLS value, in a config the service refers to",
				"{{ if .GlobalConfig.EnableTLS }}https{{ else }}http{{ end }}",
				func(ctx context.Context, namespace, eppConfig string) LLMInferenceServiceOption {
					GinkgoHelper()
					preset := LLMInferenceServiceConfig("scheduler-config",
						InNamespace[*v1alpha2.LLMInferenceServiceConfig](namespace),
						WithConfigSchedulerConfigInline(eppConfig),
					)
					Expect(envTest.Client.Create(ctx, preset)).To(Succeed())
					return WithBaseRefs(corev1.LocalObjectReference{Name: preset.Name})
				}),
			Entry("to https, in the service's own config", "https",
				func(_ context.Context, _, eppConfig string) LLMInferenceServiceOption {
					return WithSchedulerConfigInline(eppConfig)
				}),
		)

		DescribeTable("should scrape its model pods over http on an older scheduler",
			func(ctx SpecContext, version string, scrapesHTTPSWith string) {
				testNs := NewTestNamespace(ctx, envTest)
				pinScheduler(ctx, testNs.Name, version)

				plain := newSvc(testNs.Name, "test-llm-pod-tls-off", disableTLS("true"))
				secure := newSvc(testNs.Name, "test-llm-pod-tls-on")
				for _, svc := range []*v1alpha2.LLMInferenceService{plain, secure} {
					Expect(envTest.Create(ctx, svc)).To(Succeed())
					defer testNs.DeleteAndWait(ctx, svc)
				}

				Eventually(func(g Gomega, ctx context.Context) {
					scheduler := schedulerArgv(g, ctx, testNs.Name, plain.Name)
					g.Expect(scheduler).To(ContainSubstring("--secure-serving=true"))
					g.Expect(scheduler).To(scrapesHTTP())
				}).WithContext(ctx).Should(Succeed())

				Eventually(func(g Gomega, ctx context.Context) {
					scheduler := schedulerArgv(g, ctx, testNs.Name, secure.Name)
					g.Expect(scheduler).To(ContainSubstring("--secure-serving=true"))
					g.Expect(scheduler).To(ContainSubstring(scrapesHTTPSWith))
				}).WithContext(ctx).Should(Succeed())
			},
			Entry("v0.9.0, which still reads the flag", "0.9.0", "--model-server-metrics-scheme=https"),
			Entry("v0.10.0, where the scheme moves into the scheduler config", "0.10.0", "scheme: https"),
		)

		DescribeTable("should follow the annotation when a running service changes it",
			func(ctx SpecContext, version string) {
				testNs := NewTestNamespace(ctx, envTest)
				if version != "" {
					pinScheduler(ctx, testNs.Name, version)
				}

				svc := newSvc(testNs.Name, "test-llm-pod-tls-flip")
				Expect(envTest.Create(ctx, svc)).To(Succeed())
				defer testNs.DeleteAndWait(ctx, svc)

				setDisableTLS := func(value string) {
					GinkgoHelper()
					Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
						current := &v1alpha2.LLMInferenceService{}
						if err := envTest.Get(ctx, types.NamespacedName{Name: svc.Name, Namespace: testNs.Name}, current); err != nil {
							return err
						}
						disableTLS(value)(current)
						return envTest.Update(ctx, current)
					})).To(Succeed())
				}
				expectModelPodHop := func(scheme string, scrape OmegaMatcher) {
					GinkgoHelper()
					Eventually(func(g Gomega, ctx context.Context) {
						port := workloadPort(g, ctx, testNs.Name, svc.Name)
						g.Expect(port.Name).To(Equal(scheme))
						g.Expect(port.AppProtocol).To(HaveValue(Equal(scheme)))

						scheduler := schedulerArgv(g, ctx, testNs.Name, svc.Name)
						g.Expect(scheduler).To(ContainSubstring("--secure-serving=true"))
						g.Expect(scheduler).To(scrape)
					}).WithContext(ctx).Should(Succeed())
				}

				expectReconciled := func() {
					GinkgoHelper()
					Eventually(func(g Gomega, ctx context.Context) {
						current := &v1alpha2.LLMInferenceService{}
						g.Expect(envTest.Get(ctx, types.NamespacedName{Name: svc.Name, Namespace: testNs.Name}, current)).To(Succeed())
						g.Expect(current.Status.ObservedGeneration).To(Equal(current.Generation))
					}).WithContext(ctx).Should(Succeed())
				}
				deploymentGenerations := func() []int64 {
					GinkgoHelper()
					suffixes := []string{"-kserve", "-kserve-router-scheduler"}
					generations := make([]int64, 0, len(suffixes))
					for _, suffix := range suffixes {
						d := &appsv1.Deployment{}
						Expect(envTest.Get(ctx, types.NamespacedName{Name: kmeta.ChildName(svc.Name, suffix), Namespace: testNs.Name}, d)).To(Succeed())
						generations = append(generations, d.Generation)
					}
					return generations
				}

				expectModelPodHop("https", scrapesHTTPS())

				// Asking for what the service already has rolls neither Deployment.
				expectReconciled()
				settled := deploymentGenerations()
				setDisableTLS("false")
				expectReconciled()
				Expect(deploymentGenerations()).To(Equal(settled))

				setDisableTLS("true")
				expectModelPodHop("http", scrapesHTTP())
				for i, generation := range deploymentGenerations() {
					Expect(generation).To(BeNumerically(">", settled[i]))
				}
				setDisableTLS("false")
				expectModelPodHop("https", scrapesHTTPS())
			},
			Entry("on the shipped scheduler preset", ""),
			Entry("on scheduler v0.9.0, which still reads the flag", "0.9.0"),
			Entry("on scheduler v0.10.0, which carries its config forward", "0.10.0"),
			Entry("on scheduler v0.11.0, which carries its config forward", "0.11.0"),
		)
	})
})
