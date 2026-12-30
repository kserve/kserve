/*
Copyright 2025 The KServe Authors.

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
	"fmt"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
)

var _ = Describe("LLMInferenceService Scheduler Config", func() {
	Context("Inline scheduler config", func() {
		It("should use inline scheduler config in the scheduler deployment", func(ctx SpecContext) {
			// given
			svcName := "test-llm-inline-scheduler-config"
			testNs := NewTestNamespace(ctx, envTest)

			customSchedulerConfig := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: custom-plugin
  parameters:
    customParam: customValue
schedulingProfiles:
- name: custom
  plugins:
  - pluginRef: custom-plugin
    weight: 5
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(customSchedulerConfig),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment is created and uses the inline config
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Verify the deployment uses the custom inline config
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected to find --config-text with inline config in scheduler deployment")
			Expect(configText).To(ContainSubstring("custom-plugin"))
			Expect(configText).To(ContainSubstring("customParam"))

			// Verify status.workloads references include the scheduler
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, types.NamespacedName{Name: svcName, Namespace: testNs.Name}, current)).To(Succeed())
				g.Expect(current.Status.Workloads).NotTo(BeNil())
				g.Expect(current.Status.Workloads.Scheduler).NotTo(BeNil())
				g.Expect(current.Status.Workloads.Scheduler.TypedLocalObjectReference).To(Equal(corev1.TypedLocalObjectReference{
					APIGroup: ptr.To("apps"),
					Kind:     "Deployment",
					Name:     kmeta.ChildName(svcName, "-kserve-router-scheduler"),
				}))
			}).WithContext(ctx).Should(Succeed())

			// when - remove managed scheduler
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, types.NamespacedName{Name: svcName, Namespace: testNs.Name}, current); err != nil {
					return err
				}
				current.Spec.Router.Scheduler = nil
				return envTest.Update(ctx, current)
			})).To(Succeed())

			// then - scheduler deployment should be deleted
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, &appsv1.Deployment{})
			}).WithContext(ctx).Should(MatchError(ContainSubstring("not found")))

			// status.workloads.scheduler should be nil, other refs preserved
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, types.NamespacedName{Name: svcName, Namespace: testNs.Name}, current)).To(Succeed())
				g.Expect(current.Status.Workloads).NotTo(BeNil())
				g.Expect(current.Status.Workloads.Scheduler).To(BeNil())
				g.Expect(current.Status.Workloads.Primary).NotTo(BeNil())
				g.Expect(current.Status.Workloads.Service).NotTo(BeNil())
			}).WithContext(ctx).Should(Succeed())
		})

		It("should not override config when args already contain --config-text or --configFile", func(ctx SpecContext) {
			// given
			svcName := "test-llm-config-already-set"
			testNs := NewTestNamespace(ctx, envTest)

			// Create scheduler template with existing --config-text
			modelConfig := LLMInferenceServiceConfig("model-config",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigModelName("facebook/opt-125m"),
				WithConfigModelURI("hf://facebook/opt-125m"),
			)

			routerConfig := LLMInferenceServiceConfig("router-with-custom-args",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
			)
			routerConfig.Spec.Router = &v1alpha2.RouterSpec{
				Gateway: &v1alpha2.GatewaySpec{},
				Route:   &v1alpha2.GatewayRoutesSpec{},
				Scheduler: &v1alpha2.SchedulerSpec{
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "main",
								Image: "ghcr.io/llm-d/llm-d-router-endpoint-picker:v0.10.0",
								Args: []string{
									"--config-text",
									"existing-config-from-template",
									"--poolName",
									"test-pool",
								},
								Ports: []corev1.ContainerPort{
									{Name: "grpc", ContainerPort: 9002, Protocol: corev1.ProtocolTCP},
									{Name: "grpc-health", ContainerPort: 9003, Protocol: corev1.ProtocolTCP},
									{Name: "metrics", ContainerPort: 9090, Protocol: corev1.ProtocolTCP},
								},
							},
						},
					},
					Pool: &v1alpha2.InferencePoolSpec{},
				},
			}

			Expect(envTest.Client.Create(ctx, modelConfig)).To(Succeed())
			Expect(envTest.Client.Create(ctx, routerConfig)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithBaseRefs(
					corev1.LocalObjectReference{Name: "model-config"},
					corev1.LocalObjectReference{Name: "router-with-custom-args"},
				),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment preserves the existing --config-text from template
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Verify that the existing --config-text is preserved (not overwritten or duplicated)
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected to find --config-text in scheduler deployment")
			Expect(configText).To(Equal("existing-config-from-template"))
			Expect(countConfigTextArgs(expectedDeployment)).To(Equal(1), "Expected exactly one --config-text argument")
		})
	})

	Context("File scheduler config", func() {
		DescribeTable("reconciles a --config-file template while TLS is on", func(ctx SpecContext, svcName string, args ...string) {
			// given
			testNs := NewTestNamespace(ctx, envTest)
			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedScheduler(),
			)
			llmSvc.Spec.Router.Scheduler.Template = &corev1.PodSpec{
				Containers: []corev1.Container{{Name: "main", Args: args}},
			}

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			DeferCleanup(func(ctx SpecContext) {
				testNs.DeleteAndWait(ctx, llmSvc)
			})

			// then
			Eventually(func(g Gomega, ctx context.Context) {
				scheduler := &appsv1.Deployment{}
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(llmSvc.Name, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, scheduler)).To(Succeed())

				epp := schedulerMainContainer(scheduler)
				g.Expect(epp.Command).To(ContainElement("--secure-serving=true"), "the spec needs TLS on")
				g.Expect(epp.Args).To(Equal(args))
				g.Expect(epp.Command).NotTo(ContainElement(HavePrefix("--model-server-metrics-scheme")))
			}).WithContext(ctx).Should(Succeed())
			expectEvent(ctx, llmSvc, "MetricsSchemeNotApplied")
		},
			Entry("path as its own arg", "test-llm-config-file-tls", "--config-file", "/etc/epp/config.yaml"),
			Entry("path after an equals sign", "test-llm-config-file-eq-tls", "--config-file=/etc/epp/config.yaml"),
		)
	})

	Context("Unsafe ZMQ endpoint upgrade", func() {
		It("keeps the old scheduler deployment and reports a terminal error", func(ctx SpecContext) {
			svcName := "test-llm-unsafe-zmq-upgrade"
			testNs := NewTestNamespace(ctx, envTest)

			unsafeConfig := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: precise-prefix-cache-producer
  parameters:
    kvEventsConfig:
      zmqEndpoint: tcp://*:5557
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(unsafeConfig),
			)
			llmSvc.Spec.Router.Scheduler.Annotations = map[string]string{
				"app.kubernetes.io/version": "1.0.0",
			}
			llmSvc.Spec.Router.Scheduler.Template = &corev1.PodSpec{
				Containers: []corev1.Container{{
					Name:  "main",
					Image: "ghcr.io/llm-d/llm-d-router-endpoint-picker:v1.0.0",
					Ports: []corev1.ContainerPort{
						{Name: "grpc", ContainerPort: 9002, Protocol: corev1.ProtocolTCP},
						{Name: "grpc-health", ContainerPort: 9003, Protocol: corev1.ProtocolTCP},
						{Name: "metrics", ContainerPort: 9090, Protocol: corev1.ProtocolTCP},
					},
				}},
			}

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			deployment := &appsv1.Deployment{}
			deploymentKey := types.NamespacedName{
				Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
				Namespace: testNs.Name,
			}
			Eventually(func(ctx context.Context) error {
				return envTest.Get(ctx, deploymentKey, deployment)
			}).WithContext(ctx).Should(Succeed())
			oldImage := deployment.Spec.Template.Spec.Containers[0].Image
			oldMain := schedulerMainContainer(deployment)
			Expect(slices.Concat(oldMain.Command, oldMain.Args)).NotTo(ContainElement(HavePrefix("--max-request-body-size")),
				"llm-d-router v1.0.0 exits on the unknown flag")

			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, types.NamespacedName{Name: svcName, Namespace: testNs.Name}, current); err != nil {
					return err
				}
				current.Spec.Router.Scheduler.Annotations = map[string]string{
					"app.kubernetes.io/version": "1.1.0",
				}
				current.Spec.Router.Scheduler.Template.Containers[0].Image = "ghcr.io/llm-d/llm-d-router-endpoint-picker:v1.1.0"
				return envTest.Update(ctx, current)
			})).To(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				updated := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, types.NamespacedName{Name: svcName, Namespace: testNs.Name}, updated)).To(Succeed())
				condition := updated.Status.GetCondition(v1alpha2.SchedulerWorkloadReady)
				g.Expect(condition).NotTo(BeNil())
				g.Expect(condition.Reason).To(Equal("UnsafeKVEventsZMQEndpoint"))
				g.Expect(condition.Message).To(ContainSubstring("any peer that can reach the socket"))
			}).WithContext(ctx).Should(Succeed())

			Consistently(func(g Gomega, ctx context.Context) {
				current := &appsv1.Deployment{}
				g.Expect(envTest.Get(ctx, deploymentKey, current)).To(Succeed())
				g.Expect(current.Spec.Template.Spec.Containers[0].Image).To(Equal(oldImage))
			}).WithContext(ctx).Should(Succeed())

			safeConfig := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: precise-prefix-cache-producer
  parameters:
    kvEventsConfig:
      discoverPods: true
      podDiscoveryConfig:
        socketPort: 5557
`
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, types.NamespacedName{Name: svcName, Namespace: testNs.Name}, current); err != nil {
					return err
				}
				WithSchedulerConfigInline(safeConfig)(current)
				return envTest.Update(ctx, current)
			})).To(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				current := &appsv1.Deployment{}
				g.Expect(envTest.Get(ctx, deploymentKey, current)).To(Succeed())
				g.Expect(current.Spec.Template.Spec.Containers[0].Image).To(Equal("ghcr.io/llm-d/llm-d-router-endpoint-picker:v1.1.0"))
				main := schedulerMainContainer(current)
				g.Expect(slices.Concat(main.Command, main.Args)).To(ContainElement("--max-request-body-size=0"))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("ConfigMap ref scheduler config", func() {
		It("should resolve scheduler config from ConfigMap ref and use it in deployment", func(ctx SpecContext) {
			// given
			svcName := "test-llm-configmap-ref-scheduler"
			testNs := NewTestNamespace(ctx, envTest)

			configMapData := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: configmap-plugin
schedulingProfiles:
- name: configmap-profile
  plugins:
  - pluginRef: configmap-plugin
    weight: 10
`
			configMap := SchedulerConfigMap("scheduler-config-custom", testNs.Name, configMapData)
			Expect(envTest.Client.Create(ctx, configMap)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigRef("scheduler-config-custom", ""),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment uses the config from ConfigMap
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Verify the deployment uses config from ConfigMap
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected to find --config-text with ConfigMap config in scheduler deployment")
			Expect(configText).To(ContainSubstring("configmap-plugin"))
			Expect(configText).To(ContainSubstring("configmap-profile"))
		})

		It("should use custom key from ConfigMap ref", func(ctx SpecContext) {
			// given
			svcName := "test-llm-configmap-custom-key"
			testNs := NewTestNamespace(ctx, envTest)

			configMapData := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: custom-key-plugin
schedulingProfiles:
- name: custom-key-profile
  plugins:
  - pluginRef: custom-key-plugin
`
			configMap := SchedulerConfigMapWithKey("scheduler-config-custom-key", testNs.Name, "my-custom-key", configMapData)
			Expect(envTest.Client.Create(ctx, configMap)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigRef("scheduler-config-custom-key", "my-custom-key"),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Verify the deployment uses config from the custom key
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected to find --config-text with custom key config")
			Expect(configText).To(ContainSubstring("custom-key-plugin"))
		})
	})

	Context("ConfigMap update triggers reconciliation", func() {
		It("should update scheduler deployment when referenced ConfigMap is updated", func(ctx SpecContext) {
			// given
			svcName := "test-llm-configmap-update"
			testNs := NewTestNamespace(ctx, envTest)

			initialConfigData := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: initial-plugin
schedulingProfiles:
- name: initial-profile
  plugins:
  - pluginRef: initial-plugin
`
			configMap := SchedulerConfigMap("scheduler-config-update", testNs.Name, initialConfigData)
			Expect(envTest.Client.Create(ctx, configMap)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigRef("scheduler-config-update", ""),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// Wait for initial deployment
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Verify initial config
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected initial config in scheduler deployment")
			Expect(configText).To(ContainSubstring("initial-plugin"))

			// when - update ConfigMap
			updatedConfigData := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: updated-plugin
schedulingProfiles:
- name: updated-profile
  plugins:
  - pluginRef: updated-plugin
`
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				updatedConfigMap := &corev1.ConfigMap{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(configMap), updatedConfigMap); err != nil {
					return err
				}
				updatedConfigMap.Data["epp"] = updatedConfigData
				return envTest.Update(ctx, updatedConfigMap)
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// then - verify the deployment is updated with new config
			updatedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				updatedDeployment = &appsv1.Deployment{}
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, updatedDeployment); err != nil {
					return err
				}

				// Check for updated config using helper function
				configText, found := getSchedulerConfigText(updatedDeployment)
				g.Expect(found).To(BeTrue(), "Expected to find --config-text in updated deployment")
				g.Expect(configText).To(ContainSubstring("updated-plugin"))
				return nil
			}).WithContext(ctx).Should(Succeed(), fmt.Sprintf("Expected to find updated scheduler config in updated deployment %#v", updatedDeployment))
		})
	})

	Context("Default scheduler config with llm-d-router < 1.0.0", func() {
		It("should use default scheduler config when no config is specified (non-prefill)", func(ctx SpecContext) {
			// given
			svcName := "test-llm-default-scheduler-config"
			testNs := NewTestNamespace(ctx, envTest)

			// Override the scheduler template in the test namespace with version 0.11.0
			// so routerVersionSupportsPreset returns false and the controller falls back
			// to the legacy schedulerConfigText() instead of injecting the preset.
			schedulerCfg := LLMInferenceServiceConfig("kserve-config-llm-scheduler",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigSchedulerTemplate("0.11.0"),
			)
			Expect(envTest.Client.Create(ctx, schedulerCfg)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)
			// No Config specified - should use default

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment uses default config (for non-prefill mode)
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// The scheduler template carries llm-d-router version 0.11.0 which is
			// below routerPresetMinVersion (1.0.0), so the controller falls back
			// to the hardcoded schedulerConfigText() with the legacy plugin set.
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected default config in scheduler deployment")
			Expect(configText).To(ContainSubstring("apiVersion: llm-d.ai/v1alpha1"))
			Expect(configText).To(ContainSubstring("single-profile-handler"))
			Expect(configText).To(ContainSubstring("queue-scorer"))
			Expect(configText).To(ContainSubstring("prefix-cache-scorer"))
			Expect(schedulerProfileNames(configText)).To(ConsistOf("default"))
		})

		It("should use prefill/decode scheduler config when prefill is configured", func(ctx SpecContext) {
			// given
			svcName := "test-llm-prefill-scheduler-config"
			testNs := NewTestNamespace(ctx, envTest)

			schedulerCfg := LLMInferenceServiceConfig("kserve-config-llm-scheduler",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigSchedulerTemplate("0.11.0"),
			)
			Expect(envTest.Client.Create(ctx, schedulerCfg)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithPrefill(&corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "main",
							Image: "quay.io/pierdipi/vllm-cpu:latest",
						},
					},
				}),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment uses P/D config
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// llm-d-router version 0.11.0 < routerPresetMinVersion (1.0.0), so
			// the controller falls back to schedulerConfigText() with legacy P/D plugins.
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected P/D config in scheduler deployment")
			Expect(configText).To(ContainSubstring("apiVersion: llm-d.ai/v1alpha1"))
			Expect(configText).To(ContainSubstring("prefill-filter"))
			Expect(configText).To(ContainSubstring("decode-filter"))
			Expect(configText).To(ContainSubstring("disagg-profile-handler"))
			Expect(configText).To(ContainSubstring("queue-scorer"))
			Expect(configText).To(ContainSubstring("prefix-cache-scorer"))
			Expect(schedulerProfileNames(configText)).To(ConsistOf("prefill", "decode"))
		})
	})

	Context("Default scheduler config with llm-d-router >= 1.0.0", func() {
		It("should use default preset plugins (non-prefill)", func(ctx SpecContext) {
			// given
			svcName := "test-llm-preset-default"
			testNs := NewTestNamespace(ctx, envTest)

			// Override the scheduler template in the test namespace with version 1.0.0
			// so routerVersionSupportsPreset returns true and the controller injects
			// the default EPPConfig preset instead of the legacy schedulerConfigText().
			schedulerCfg := LLMInferenceServiceConfig("kserve-config-llm-scheduler",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigSchedulerTemplate("1.0.0"),
			)
			Expect(envTest.Client.Create(ctx, schedulerCfg)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment uses preset plugins from
			// config-llm-scheduler-eppconfig-default.yaml
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)).To(Succeed())

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected preset config in scheduler deployment")
				g.Expect(configText).To(MatchRegexp(`(?m)^apiVersion: llm-d\.ai/v1$`))

				pluginTypes, err := pluginTypesFromConfig(configText)
				g.Expect(err).NotTo(HaveOccurred())

				g.Expect(pluginTypes).To(ContainElements(
					"approx-prefix-cache-producer",
					"inflight-load-producer",
					"prefix-cache-affinity-filter",
					"token-load-scorer",
				))
				g.Expect(pluginTypes).NotTo(ContainElement("single-profile-handler"),
					"legacy plugin should not appear when using presets")
				g.Expect(pluginTypes).NotTo(ContainElement("queue-scorer"),
					"legacy plugin should not appear when using presets")

				g.Expect(schedulerProfileNames(configText)).To(ConsistOf("default"))
			}).WithContext(ctx).Should(Succeed())
		})

		It("should set GOMEMLIMIT with headroom from the scheduler memory limit", func(ctx SpecContext) {
			svcName := "test-llm-gomemlimit-headroom"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)).To(Succeed())

				main := schedulerMainContainer(expectedDeployment)
				g.Expect(main.Env).To(ContainElement(corev1.EnvVar{
					Name:  "GOMEMLIMIT",
					Value: "15461882266",
				}))
				for _, env := range main.Env {
					if env.Name == "GOMEMLIMIT" {
						g.Expect(env.ValueFrom).To(BeNil())
					}
				}
				g.Expect(main.Resources.Limits.Memory().String()).To(Equal("16Gi"))
			}).WithContext(ctx).Should(Succeed())
		})

		It("should render the configured request body limit and keep a user-set GOMEMLIMIT", func(ctx SpecContext) {
			svcName := "test-llm-epp-body-limit"
			testNs := NewTestNamespace(ctx, envTest)

			PatchIngressConfigKey(ctx, envTest.Client, "llmInferenceServiceEPPMaxRequestBodySize", "64MiB")
			defer PatchIngressConfigKey(ctx, envTest.Client, "llmInferenceServiceEPPMaxRequestBodySize", nil)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)
			llmSvc.Spec.Router.Scheduler.Template = &corev1.PodSpec{
				Containers: []corev1.Container{{
					Name: "main",
					Env: []corev1.EnvVar{{
						Name:  "GOMEMLIMIT",
						Value: "8GiB",
					}},
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceMemory: resource.MustParse("8Gi"),
						},
					},
				}},
			}

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)).To(Succeed())

				main := schedulerMainContainer(expectedDeployment)
				g.Expect(slices.Concat(main.Command, main.Args)).To(ContainElement("--max-request-body-size=64MiB"))
				g.Expect(main.Env).To(ContainElement(corev1.EnvVar{
					Name:  "GOMEMLIMIT",
					Value: "8GiB",
				}))
				g.Expect(main.Resources.Limits.Memory().String()).To(Equal("8Gi"))
			}).WithContext(ctx).Should(Succeed())
		})

		It("should preserve a user-specified GOMEMLIMIT resource reference", func(ctx SpecContext) {
			svcName := "test-llm-user-gomemlimit-ref"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)
			llmSvc.Spec.Router.Scheduler.Template = &corev1.PodSpec{
				Containers: []corev1.Container{{
					Name: "main",
					Env: []corev1.EnvVar{{
						Name: "GOMEMLIMIT",
						ValueFrom: &corev1.EnvVarSource{
							ResourceFieldRef: &corev1.ResourceFieldSelector{
								ContainerName: "main",
								Resource:      "limits.memory",
								Divisor:       resource.MustParse("1Ki"),
							},
						},
					}},
				}},
			}

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)).To(Succeed())

				var gomemlimit *corev1.EnvVar
				for i := range schedulerMainContainer(expectedDeployment).Env {
					if schedulerMainContainer(expectedDeployment).Env[i].Name == "GOMEMLIMIT" {
						gomemlimit = &schedulerMainContainer(expectedDeployment).Env[i]
						break
					}
				}
				g.Expect(gomemlimit).NotTo(BeNil())
				g.Expect(gomemlimit.Value).To(BeEmpty())
				g.Expect(gomemlimit.ValueFrom).NotTo(BeNil())
				g.Expect(gomemlimit.ValueFrom.ResourceFieldRef).NotTo(BeNil())
				g.Expect(gomemlimit.ValueFrom.ResourceFieldRef.ContainerName).To(Equal("main"))
				g.Expect(gomemlimit.ValueFrom.ResourceFieldRef.Resource).To(Equal("limits.memory"))
				g.Expect(gomemlimit.ValueFrom.ResourceFieldRef.Divisor.String()).To(Equal("1Ki"))
			}).WithContext(ctx).Should(Succeed())
		})

		It("should use P/D disaggregation preset plugins when prefill is configured", func(ctx SpecContext) {
			// given
			svcName := "test-llm-preset-pd"
			testNs := NewTestNamespace(ctx, envTest)

			schedulerCfg := LLMInferenceServiceConfig("kserve-config-llm-scheduler",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigSchedulerTemplate("1.0.0"),
			)
			Expect(envTest.Client.Create(ctx, schedulerCfg)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithPrefill(&corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "main",
							Image: "quay.io/pierdipi/vllm-cpu:latest",
						},
					},
				}),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment uses preset plugins from
			// config-llm-scheduler-eppconfig-default-pd.yaml
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)).To(Succeed())

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected P/D preset config in scheduler deployment")
				g.Expect(configText).To(MatchRegexp(`(?m)^apiVersion: llm-d\.ai/v1$`))

				pluginTypes, err := pluginTypesFromConfig(configText)
				g.Expect(err).NotTo(HaveOccurred())

				g.Expect(pluginTypes).To(ContainElements(
					"always-disagg-pd-decider",
					"disagg-profile-handler",
					"prefill-filter",
					"decode-filter",
					"approx-prefix-cache-producer",
					"inflight-load-producer",
					"prefix-cache-affinity-filter",
					"token-load-scorer",
					"active-request-scorer",
				))
				g.Expect(pluginTypes).NotTo(ContainElement("disagg-headers-handler"),
					"deprecated plugin should not appear in preset")
				g.Expect(pluginTypes).NotTo(ContainElement("queue-scorer"),
					"legacy plugin should not appear when using presets")

				g.Expect(schedulerProfileNames(configText)).To(ConsistOf("prefill", "decode"))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("System namespace ConfigMap fallback", func() {
		It("should resolve ConfigMap from system namespace when not found in service namespace", func(ctx SpecContext) {
			// given
			svcName := "test-llm-system-ns-configmap"
			testNs := NewTestNamespace(ctx, envTest)

			systemConfigData := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: system-namespace-plugin
schedulingProfiles:
- name: system-profile
  plugins:
  - pluginRef: system-namespace-plugin
`
			systemConfigMap := SchedulerConfigMap("config-scheduler-system", constants.KServeNamespace, systemConfigData)
			Expect(envTest.Client.Create(ctx, systemConfigMap)).To(Succeed())
			defer func() {
				Expect(envTest.Client.Delete(ctx, systemConfigMap)).To(Succeed())
			}()

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigRef("config-scheduler-system", ""),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment uses the config from system namespace
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Verify the deployment uses config from system namespace
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected to find config from system namespace in scheduler deployment")
			Expect(configText).To(ContainSubstring("system-namespace-plugin"))
		})
	})

	Context("Scheduler config error handling", func() {
		It("should report error when referenced ConfigMap does not exist", func(ctx SpecContext) {
			// given
			svcName := "test-llm-missing-configmap"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigRef("non-existent-configmap", ""),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - the scheduler deployment should not be created and status should indicate error
			Consistently(func(g Gomega, ctx context.Context) error {
				deployment := &appsv1.Deployment{}
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, deployment)
			}).WithContext(ctx).
				Within(2 * time.Second).
				WithPolling(300 * time.Millisecond).
				Should(HaveOccurred())
		})

		It("should report error when ConfigMap is missing the referenced key", func(ctx SpecContext) {
			// given
			svcName := "test-llm-missing-key"
			testNs := NewTestNamespace(ctx, envTest)

			// Create ConfigMap without the expected key
			configMap := SchedulerConfigMapWithKey("scheduler-config-wrong-key", testNs.Name, "wrong-key", "some-config")
			Expect(envTest.Client.Create(ctx, configMap)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigRef("scheduler-config-wrong-key", ""),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - the scheduler deployment should not be created
			Consistently(func(g Gomega, ctx context.Context) error {
				deployment := &appsv1.Deployment{}
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, deployment)
			}).WithContext(ctx).
				Within(2 * time.Second).
				WithPolling(300 * time.Millisecond).
				Should(HaveOccurred())
		})
	})

	Context("Scheduler config via baseRefs", func() {
		It("should inherit scheduler config from baseRef LLMInferenceServiceConfig", func(ctx SpecContext) {
			// given
			svcName := "test-llm-baseref-scheduler-config"
			testNs := NewTestNamespace(ctx, envTest)

			schedulerConfigData := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: baseref-plugin
schedulingProfiles:
- name: baseref-profile
  plugins:
  - pluginRef: baseref-plugin
`
			configMap := SchedulerConfigMap("scheduler-config-baseref", testNs.Name, schedulerConfigData)
			Expect(envTest.Client.Create(ctx, configMap)).To(Succeed())

			// Create LLMInferenceServiceConfig with scheduler config ref
			modelConfig := LLMInferenceServiceConfig("model-with-scheduler",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigModelName("facebook/opt-125m"),
				WithConfigModelURI("hf://facebook/opt-125m"),
				WithConfigSchedulerConfigRef("scheduler-config-baseref", ""),
			)
			Expect(envTest.Client.Create(ctx, modelConfig)).To(Succeed())

			routerConfig := LLMInferenceServiceConfig("router-managed-baseref",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigManagedRouter(),
			)
			Expect(envTest.Client.Create(ctx, routerConfig)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithBaseRefs(
					corev1.LocalObjectReference{Name: "model-with-scheduler"},
					corev1.LocalObjectReference{Name: "router-managed-baseref"},
				),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment uses the config from baseRef
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Verify the deployment uses config inherited from baseRef
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected to find config from baseRef in scheduler deployment")
			Expect(configText).To(ContainSubstring("baseref-plugin"))
		})

		It("should inherit inline scheduler config from baseRef LLMInferenceServiceConfig", func(ctx SpecContext) {
			// given
			svcName := "test-llm-baseref-inline-config"
			testNs := NewTestNamespace(ctx, envTest)

			inlineSchedulerConfig := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: inline-baseref-plugin
schedulingProfiles:
- name: inline-baseref-profile
  plugins:
  - pluginRef: inline-baseref-plugin
`

			// Create LLMInferenceServiceConfig with inline scheduler config
			modelConfig := LLMInferenceServiceConfig("model-with-inline-scheduler",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigModelName("facebook/opt-125m"),
				WithConfigModelURI("hf://facebook/opt-125m"),
				WithConfigSchedulerConfigInline(inlineSchedulerConfig),
			)
			Expect(envTest.Client.Create(ctx, modelConfig)).To(Succeed())

			routerConfig := LLMInferenceServiceConfig("router-managed-inline",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigManagedRouter(),
			)
			Expect(envTest.Client.Create(ctx, routerConfig)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithBaseRefs(
					corev1.LocalObjectReference{Name: "model-with-inline-scheduler"},
					corev1.LocalObjectReference{Name: "router-managed-inline"},
				),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler deployment uses the inline config from baseRef
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			// Verify the deployment uses inline config inherited from baseRef
			configText, found := getSchedulerConfigText(expectedDeployment)
			Expect(found).To(BeTrue(), "Expected to find inline config from baseRef in scheduler deployment")
			Expect(configText).To(ContainSubstring("inline-baseref-plugin"))
			Expect(configText).To(ContainSubstring("inline-baseref-profile"))
		})
	})

	Context("Leader election flag injection", func() {
		It("should inject --ha-enable-leader-election when replicas > 1", func(ctx SpecContext) {
			// given
			svcName := "test-llm-ha-replicas-gt-1"
			nsName := kmeta.ChildName(svcName, "-test")
			namespace := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: nsName,
				},
			}

			Expect(envTest.Client.Create(ctx, namespace)).To(Succeed())
			defer func() {
				envTest.DeleteAll(ctx, namespace)
			}()

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](nsName),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerReplicas(2),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				Expect(envTest.Delete(ctx, llmSvc)).To(Succeed())
			}()

			// then
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: nsName,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(hasLeaderElectionFlag(expectedDeployment)).To(BeTrue(),
				"Expected --ha-enable-leader-election flag when replicas > 1")
		})

		It("should NOT inject --ha-enable-leader-election when replicas = 1", func(ctx SpecContext) {
			// given
			svcName := "test-llm-ha-replicas-eq-1"
			nsName := kmeta.ChildName(svcName, "-test")
			namespace := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: nsName,
				},
			}

			Expect(envTest.Client.Create(ctx, namespace)).To(Succeed())
			defer func() {
				envTest.DeleteAll(ctx, namespace)
			}()

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](nsName),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerReplicas(1),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				Expect(envTest.Delete(ctx, llmSvc)).To(Succeed())
			}()

			// then
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: nsName,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(hasLeaderElectionFlag(expectedDeployment)).To(BeFalse(),
				"Expected NO --ha-enable-leader-election flag when replicas = 1")
		})

		It("should NOT inject --ha-enable-leader-election when replicas is not specified", func(ctx SpecContext) {
			// given
			svcName := "test-llm-ha-replicas-nil"
			nsName := kmeta.ChildName(svcName, "-test")
			namespace := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: nsName,
				},
			}

			Expect(envTest.Client.Create(ctx, namespace)).To(Succeed())
			defer func() {
				envTest.DeleteAll(ctx, namespace)
			}()

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](nsName),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				// No scheduler replicas specified
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				Expect(envTest.Delete(ctx, llmSvc)).To(Succeed())
			}()

			// then
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: nsName,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(hasLeaderElectionFlag(expectedDeployment)).To(BeFalse(),
				"Expected NO --ha-enable-leader-election flag when replicas is not specified")
		})

		It("should NOT duplicate --ha-enable-leader-election when flag already exists", func(ctx SpecContext) {
			// given
			svcName := "test-llm-ha-flag-exists"
			nsName := kmeta.ChildName(svcName, "-test")
			namespace := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: nsName,
				},
			}

			Expect(envTest.Client.Create(ctx, namespace)).To(Succeed())
			defer func() {
				envTest.DeleteAll(ctx, namespace)
			}()

			// Create scheduler template with existing --ha-enable-leader-election
			modelConfig := LLMInferenceServiceConfig("model-ha-config",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](nsName),
				WithConfigModelName("facebook/opt-125m"),
				WithConfigModelURI("hf://facebook/opt-125m"),
			)

			routerConfig := LLMInferenceServiceConfig("router-with-ha-flag",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](nsName),
			)
			routerConfig.Spec.Router = &v1alpha2.RouterSpec{
				Gateway: &v1alpha2.GatewaySpec{},
				Route:   &v1alpha2.GatewayRoutesSpec{},
				Scheduler: &v1alpha2.SchedulerSpec{
					Replicas: ptr.To[int32](3),
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "main",
								Image: "ghcr.io/llm-d/llm-d-router-endpoint-picker:v0.10.0",
								Args: []string{
									"--ha-enable-leader-election",
									"--poolName",
									"test-pool",
								},
								Ports: []corev1.ContainerPort{
									{Name: "grpc", ContainerPort: 9002, Protocol: corev1.ProtocolTCP},
									{Name: "grpc-health", ContainerPort: 9003, Protocol: corev1.ProtocolTCP},
									{Name: "metrics", ContainerPort: 9090, Protocol: corev1.ProtocolTCP},
								},
							},
						},
					},
					Pool: &v1alpha2.InferencePoolSpec{},
				},
			}

			Expect(envTest.Client.Create(ctx, modelConfig)).To(Succeed())
			Expect(envTest.Client.Create(ctx, routerConfig)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](nsName),
				WithBaseRefs(
					corev1.LocalObjectReference{Name: "model-ha-config"},
					corev1.LocalObjectReference{Name: "router-with-ha-flag"},
				),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				Expect(envTest.Delete(ctx, llmSvc)).To(Succeed())
			}()

			// then
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: nsName,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(countLeaderElectionFlags(expectedDeployment)).To(Equal(1),
				"Expected exactly one --ha-enable-leader-election flag (not duplicated)")
		})
	})

	Context("Scheduler RBAC", func() {
		It("should create scheduler role with leases permission for leader election", func(ctx SpecContext) {
			// given
			svcName := "test-llm-scheduler-rbac"
			nsName := kmeta.ChildName(svcName, "-test")
			namespace := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: nsName,
				},
			}

			Expect(envTest.Client.Create(ctx, namespace)).To(Succeed())
			defer func() {
				envTest.DeleteAll(ctx, namespace)
			}()

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](nsName),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				Expect(envTest.Delete(ctx, llmSvc)).To(Succeed())
			}()

			// then - verify the scheduler role is created with leases permission
			expectedRole := &rbacv1.Role{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-epp-role",
					Namespace: nsName,
				}, expectedRole)
			}).WithContext(ctx).Should(Succeed())

			// Verify leases permission exists
			hasLeasesPermission := false
			for _, rule := range expectedRole.Rules {
				for _, apiGroup := range rule.APIGroups {
					if apiGroup == "coordination.k8s.io" {
						for _, resource := range rule.Resources {
							if resource == "leases" {
								hasLeasesPermission = true
								// Verify all necessary verbs for leader election
								Expect(rule.Verbs).To(ContainElements("get", "list", "watch", "create", "update", "patch", "delete"))
							}
						}
					}
				}
			}
			Expect(hasLeasesPermission).To(BeTrue(), "Expected scheduler role to have leases permission for leader election")

			// Verify llm-d.ai API group permission exists for inferenceobjectives and inferencemodelrewrites
			hasLLMDAIPermission := false
			for _, rule := range expectedRole.Rules {
				for _, apiGroup := range rule.APIGroups {
					if apiGroup == "llm-d.ai" {
						Expect(rule.Resources).To(ContainElements("inferenceobjectives", "inferencemodelrewrites"))
						Expect(rule.Verbs).To(ContainElements("get", "list", "watch"))
						hasLLMDAIPermission = true
					}
				}
			}
			Expect(hasLLMDAIPermission).To(BeTrue(), "Expected scheduler role to have llm-d.ai API group permission for inferenceobjectives and inferencemodelrewrites")

			// Verify inference.networking.k8s.io API group permission exists for inferencepools, inferenceobjectives, and inferencemodels
			hasGIEPermission := false
			for _, rule := range expectedRole.Rules {
				for _, apiGroup := range rule.APIGroups {
					if apiGroup == "inference.networking.k8s.io" {
						Expect(rule.Resources).To(ContainElements("inferencepools", "inferenceobjectives", "inferencemodels"))
						Expect(rule.Verbs).To(ContainElements("get", "list", "watch"))
						hasGIEPermission = true
					}
				}
			}
			Expect(hasGIEPermission).To(BeTrue(), "Expected scheduler role to have inference.networking.k8s.io API group permission for inferencepools, inferenceobjectives, and inferencemodels")

			// Verify events permission exists for leader election event recording
			hasEventsPermission := false
			for _, rule := range expectedRole.Rules {
				for _, apiGroup := range rule.APIGroups {
					if apiGroup == "" { // core API group
						for _, resource := range rule.Resources {
							if resource == "events" {
								hasEventsPermission = true
								// Verify verbs for event recording during leader election
								Expect(rule.Verbs).To(ContainElements("create", "patch"))
							}
						}
					}
				}
			}
			Expect(hasEventsPermission).To(BeTrue(), "Expected scheduler role to have events permission for leader election event recording")
		})
	})

	Context("Standalone tokenizer plugin decomposition", func() {
		It("should decompose precise-prefix-cache-scorer into 3-plugin pipeline with tokenizer URL", func(ctx SpecContext) {
			// given
			svcName := "test-llm-uds-tokenizer-inject"
			testNs := NewTestNamespace(ctx, envTest)

			precisePrefixConfig := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: precise-prefix-cache-scorer
  parameters:
    indexerConfig:
      tokenProcessorConfig:
        blockSize: 16
        hashSeed: "42"
- type: queue-scorer
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: precise-prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(precisePrefixConfig),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the scheduler config has the decomposed 3-plugin pipeline
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment); err != nil {
					return err
				}

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected to find --config-text in scheduler deployment")
				g.Expect(configText).NotTo(ContainSubstring("precise-prefix-cache-scorer"))
				g.Expect(configText).To(ContainSubstring(kmeta.ChildName(svcName, "-tokenizer")))
				g.Expect(configText).To(ContainSubstring("modelName: /mnt/models/base"))

				pluginTypes, err := pluginTypesFromConfig(configText)
				g.Expect(err).NotTo(HaveOccurred())
				assertPipelineOrder(g, pluginTypes)

				return nil
			}).WithContext(ctx).Should(Succeed())
		})

		It("should strip legacy UDS tokenizer fields after decomposition", func(ctx SpecContext) {
			// given
			svcName := "test-llm-uds-tokenizer-override"
			testNs := NewTestNamespace(ctx, envTest)

			//nolint:gosec // G101: not a credential, scheduler config YAML
			configWithExistingTokenizer := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: precise-prefix-cache-scorer
  parameters:
    indexerConfig:
      tokenProcessorConfig:
        blockSize: 16
        hashSeed: "42"
      tokenizersPoolConfig:
        modelName: "wrong-model-name"
        uds:
          socketFile: /wrong/path/tokenizer.socket
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: precise-prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(configWithExistingTokenizer),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - legacy UDS fields should be gone, replaced by standalone tokenizer
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment); err != nil {
					return err
				}

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected to find --config-text in scheduler deployment")
				g.Expect(configText).To(ContainSubstring("token-producer"))
				g.Expect(configText).To(ContainSubstring(kmeta.ChildName(svcName, "-tokenizer")))
				g.Expect(configText).To(ContainSubstring("modelName: /mnt/models/base"))
				g.Expect(configText).NotTo(ContainSubstring("wrong-model-name"))
				g.Expect(configText).NotTo(ContainSubstring("/wrong/path"))
				g.Expect(configText).NotTo(ContainSubstring("socketFile"))
				g.Expect(configText).NotTo(ContainSubstring("tokenizersPoolConfig"))
				return nil
			}).WithContext(ctx).Should(Succeed())
		})

		It("should not inject tokenizersPoolConfig when no precise-prefix-cache-scorer plugin", func(ctx SpecContext) {
			// given
			svcName := "test-llm-uds-no-precise-prefix"
			testNs := NewTestNamespace(ctx, envTest)

			configWithoutPrecisePrefix := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: queue-scorer
- type: prefix-cache-scorer
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(configWithoutPrecisePrefix),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify no tokenizersPoolConfig is injected
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment); err != nil {
					return err
				}

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected to find --config-text in scheduler deployment")
				g.Expect(configText).NotTo(ContainSubstring("tokenizersPoolConfig"))
				g.Expect(configText).NotTo(ContainSubstring("modelName: base"))
				return nil
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("tokenProcessorConfig migration from indexerConfig to top-level parameters", func() {
		It("should decompose precise-prefix-cache-scorer and preserve tokenProcessorConfig", func(ctx SpecContext) {
			// given
			svcName := "test-llm-tpc-migrate"
			testNs := NewTestNamespace(ctx, envTest)

			oldFormatConfig := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: precise-prefix-cache-scorer
  parameters:
    indexerConfig:
      tokenProcessorConfig:
        blockSize: 64
        hashSeed: "42"
      kvBlockIndexConfig:
        enableMetrics: true
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: precise-prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(oldFormatConfig),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - precise-prefix-cache-scorer is decomposed into 3-plugin pipeline
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment); err != nil {
					return err
				}

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected to find --config-text in scheduler deployment")
				g.Expect(configText).To(ContainSubstring("token-producer"))
				g.Expect(configText).To(ContainSubstring("precise-prefix-cache-producer"))
				g.Expect(configText).To(ContainSubstring("prefix-cache-scorer"))
				g.Expect(configText).NotTo(ContainSubstring("precise-prefix-cache-scorer"))
				g.Expect(configText).To(ContainSubstring(kmeta.ChildName(svcName, "-tokenizer")))
				g.Expect(configText).To(ContainSubstring("modelName: /mnt/models/base"))

				g.Expect(configText).To(ContainSubstring("blockSize: 64"),
					"tokenProcessorConfig.blockSize should be promoted from indexerConfig to top-level producer params")
				g.Expect(configText).To(ContainSubstring("hashSeed:"),
					"tokenProcessorConfig.hashSeed should be promoted from indexerConfig to top-level producer params")
				return nil
			}).WithContext(ctx).Should(Succeed())
		})

		It("should decompose precise-prefix-cache-scorer even with top-level tokenProcessorConfig", func(ctx SpecContext) {
			// given
			svcName := "test-llm-tpc-no-overwrite"
			testNs := NewTestNamespace(ctx, envTest)

			newFormatConfig := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: precise-prefix-cache-scorer
  parameters:
    tokenProcessorConfig:
      blockSize: 128
      hashSeed: "99"
    indexerConfig:
      tokenProcessorConfig:
        blockSize: 64
        hashSeed: "42"
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: precise-prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(newFormatConfig),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - plugin decomposition happens regardless of tokenProcessorConfig placement
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment); err != nil {
					return err
				}

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected to find --config-text in scheduler deployment")
				g.Expect(configText).To(ContainSubstring("token-producer"))
				g.Expect(configText).To(ContainSubstring("precise-prefix-cache-producer"))
				g.Expect(configText).NotTo(ContainSubstring("precise-prefix-cache-scorer"))
				g.Expect(configText).To(ContainSubstring(kmeta.ChildName(svcName, "-tokenizer")))
				g.Expect(configText).To(ContainSubstring("modelName: /mnt/models/base"))

				g.Expect(configText).To(ContainSubstring("blockSize: 128"),
					"top-level tokenProcessorConfig should take priority over nested")
				g.Expect(configText).To(ContainSubstring("hashSeed: \"99\""),
					"top-level tokenProcessorConfig.hashSeed should be preserved")
				return nil
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Scheduler SA credential propagation", func() {
		It("should propagate annotations and imagePullSecrets from main workload SA to generated scheduler SA", func(ctx SpecContext) {
			// given
			svcName := "test-llm-sa-propagation"
			testNs := NewTestNamespace(ctx, envTest)

			// Create a main workload SA with annotations and imagePullSecrets
			mainSA := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "main-workload-sa",
					Namespace: testNs.Name,
					Annotations: map[string]string{
						"eks.amazonaws.com/role-arn": "arn:aws:iam::123456789012:role/my-model-role",
						"custom-annotation":          "custom-value",
					},
				},
				ImagePullSecrets: []corev1.LocalObjectReference{
					{Name: "my-registry-secret"},
				},
			}
			Expect(envTest.Client.Create(ctx, mainSA)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithTemplate(&corev1.PodSpec{
					ServiceAccountName: "main-workload-sa",
					Containers: []corev1.Container{
						{
							Name:  "main",
							Image: "quay.io/test/vllm:latest",
						},
					},
				}),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the generated scheduler SA has propagated credentials
			schedulerSA := &corev1.ServiceAccount{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-epp-sa",
					Namespace: testNs.Name,
				}, schedulerSA); err != nil {
					return err
				}

				g.Expect(schedulerSA.Annotations).To(HaveKeyWithValue(
					"eks.amazonaws.com/role-arn", "arn:aws:iam::123456789012:role/my-model-role"))
				g.Expect(schedulerSA.Annotations).To(HaveKeyWithValue(
					"custom-annotation", "custom-value"))
				g.Expect(schedulerSA.ImagePullSecrets).To(ContainElement(
					corev1.LocalObjectReference{Name: "my-registry-secret"}))
				return nil
			}).WithContext(ctx).Should(Succeed())
		})

		It("should not add extra credentials when no main workload SA is specified", func(ctx SpecContext) {
			// given
			svcName := "test-llm-sa-no-propagation"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				// No WithTemplate - so no ServiceAccountName set
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - verify the generated scheduler SA has no extra credentials
			schedulerSA := &corev1.ServiceAccount{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-epp-sa",
					Namespace: testNs.Name,
				}, schedulerSA)
			}).WithContext(ctx).Should(Succeed())

			Expect(schedulerSA.ImagePullSecrets).To(BeEmpty())
			// Annotations should only contain system-managed ones (if any), not credential annotations
			Expect(schedulerSA.Annotations).ToNot(HaveKey("eks.amazonaws.com/role-arn"))
		})

		It("should update scheduler SA when main workload SA credentials change", func(ctx SpecContext) {
			// given
			svcName := "test-llm-sa-update"
			testNs := NewTestNamespace(ctx, envTest)

			// Create a main workload SA with initial annotations
			mainSA := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "updatable-sa",
					Namespace: testNs.Name,
					Annotations: map[string]string{
						"eks.amazonaws.com/role-arn": "arn:aws:iam::123456789012:role/initial-role",
					},
				},
			}
			Expect(envTest.Client.Create(ctx, mainSA)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithTemplate(&corev1.PodSpec{
					ServiceAccountName: "updatable-sa",
					Containers: []corev1.Container{
						{
							Name:  "main",
							Image: "quay.io/test/vllm:latest",
						},
					},
				}),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// Wait for initial scheduler SA creation with initial annotation
			schedulerSA := &corev1.ServiceAccount{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-epp-sa",
					Namespace: testNs.Name,
				}, schedulerSA); err != nil {
					return err
				}

				g.Expect(schedulerSA.Annotations).To(HaveKeyWithValue(
					"eks.amazonaws.com/role-arn", "arn:aws:iam::123456789012:role/initial-role"))
				return nil
			}).WithContext(ctx).Should(Succeed())

			// when - update main SA annotations
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				updatedSA := &corev1.ServiceAccount{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(mainSA), updatedSA); err != nil {
					return err
				}
				updatedSA.Annotations["eks.amazonaws.com/role-arn"] = "arn:aws:iam::123456789012:role/updated-role"
				updatedSA.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "new-secret"}}
				return envTest.Update(ctx, updatedSA)
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// Trigger re-reconciliation by updating the LLMInferenceService
			errRetry = retry.RetryOnConflict(retry.DefaultRetry, func() error {
				updatedSvc := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedSvc); err != nil {
					return err
				}
				if updatedSvc.Annotations == nil {
					updatedSvc.Annotations = make(map[string]string)
				}
				updatedSvc.Annotations["reconcile-trigger"] = "update-sa"
				return envTest.Update(ctx, updatedSvc)
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// then - scheduler SA should be updated with new credentials
			Eventually(func(g Gomega, ctx context.Context) error {
				updatedSchedulerSA := &corev1.ServiceAccount{}
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-epp-sa",
					Namespace: testNs.Name,
				}, updatedSchedulerSA); err != nil {
					return err
				}

				g.Expect(updatedSchedulerSA.Annotations).To(HaveKeyWithValue(
					"eks.amazonaws.com/role-arn", "arn:aws:iam::123456789012:role/updated-role"))
				g.Expect(updatedSchedulerSA.ImagePullSecrets).To(ContainElement(
					corev1.LocalObjectReference{Name: "new-secret"}))
				return nil
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("v0.9.0 prefix-cache-scorer parameter removal", func() {
		It("should remove all parameters except prefixMatchInfoProducerName from prefix-cache-scorer", func(ctx SpecContext) {
			svcName := "test-llm-pcs-param-removal"
			testNs := NewTestNamespace(ctx, envTest)

			configWithPrefixCacheParams := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: prefix-cache-scorer
  parameters:
    blockSizeTokens: 16
    prefixMatchInfoProducerName: my-producer
- type: queue-scorer
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(configWithPrefixCacheParams),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment); err != nil {
					return err
				}

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected to find --config-text in scheduler deployment")
				g.Expect(configText).To(ContainSubstring("prefixMatchInfoProducerName: my-producer"))
				g.Expect(configText).NotTo(ContainSubstring("blockSizeTokens"))
				return nil
			}).WithContext(ctx).Should(Succeed())
		})

		It("should remove parameters entirely when no prefixMatchInfoProducerName is present", func(ctx SpecContext) {
			svcName := "test-llm-pcs-param-all-removed"
			testNs := NewTestNamespace(ctx, envTest)

			configWithOnlyDeprecatedParams := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: prefix-cache-scorer
  parameters:
    blockSizeTokens: 16
- type: queue-scorer
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(configWithOnlyDeprecatedParams),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment); err != nil {
					return err
				}

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected to find --config-text in scheduler deployment")
				g.Expect(configText).NotTo(ContainSubstring("blockSizeTokens"))
				g.Expect(configText).To(ContainSubstring("prefix-cache-scorer"))
				hasParams, err := pluginHasParameters(configText, "prefix-cache-scorer")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(hasParams).To(BeFalse(), "prefix-cache-scorer should have no parameters after removing deprecated blockSizeTokens")
				return nil
			}).WithContext(ctx).Should(Succeed())
		})

		It("should not touch prefix-cache-scorer without parameters", func(ctx SpecContext) {
			svcName := "test-llm-pcs-no-params"
			testNs := NewTestNamespace(ctx, envTest)

			configWithNoParams := `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: prefix-cache-scorer
- type: queue-scorer
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
`

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				WithSchedulerConfigInline(configWithNoParams),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				if err := envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, expectedDeployment); err != nil {
					return err
				}

				configText, found := getSchedulerConfigText(expectedDeployment)
				g.Expect(found).To(BeTrue(), "Expected to find --config-text in scheduler deployment")
				g.Expect(configText).To(ContainSubstring("prefix-cache-scorer"))
				return nil
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Multi-GPU-vendor pooling via workload label propagation", func() {
		It("should create InferencePool with default workload labels that AMD pods can match", func(ctx SpecContext) {
			// This test verifies the multi-GPU-vendor pooling pattern:
			// 1. NVIDIA instance with default scheduler creates InferencePool with default workload labels
			// 2. AMD instance with no router uses spec.labels to match the NVIDIA InferencePool selector
			nvidiaSvcName := "test-llm-nvidia"
			amdSvcName := "test-llm-amd"
			testNs := NewTestNamespace(ctx, envTest)

			// Create NVIDIA instance with default scheduler
			nvidiaLLMSvc := LLMInferenceService(nvidiaSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, nvidiaLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, nvidiaLLMSvc)
			}()

			// Verify InferencePool is created with default workload label selector
			ip := &igwapi.InferencePool{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      nvidiaSvcName + "-inference-pool",
					Namespace: testNs.Name,
				}, ip)
			}).WithContext(ctx).Should(Succeed())

			Expect(ip.Spec.Selector.MatchLabels).To(HaveKeyWithValue(
				igwapi.LabelKey("app.kubernetes.io/name"), igwapi.LabelValue(nvidiaSvcName)))
			Expect(ip.Spec.Selector.MatchLabels).To(HaveKeyWithValue(
				igwapi.LabelKey("kserve.io/component"), igwapi.LabelValue("workload")))
			Expect(ip.Spec.Selector.MatchLabels).To(HaveKeyWithValue(
				igwapi.LabelKey("app.kubernetes.io/part-of"), igwapi.LabelValue("llminferenceservice")))

			// Create AMD instance with no router, using spec.labels to match NVIDIA's InferencePool
			amdLLMSvc := LLMInferenceService(amdSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithWorkloadLabels(map[string]string{
					"app.kubernetes.io/name":    nvidiaSvcName,
					"app.kubernetes.io/part-of": "llminferenceservice",
					"kserve.io/component":       "workload",
				}),
			)

			Expect(envTest.Create(ctx, amdLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, amdLLMSvc)
			}()

			// Verify AMD workload deployment is created and its pod template labels
			// match the NVIDIA InferencePool selector
			amdDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      amdSvcName + "-kserve",
					Namespace: testNs.Name,
				}, amdDeployment)
			}).WithContext(ctx).Should(Succeed())

			podLabels := amdDeployment.Spec.Template.Labels
			for labelKey, labelValue := range ip.Spec.Selector.MatchLabels {
				Expect(podLabels).To(HaveKeyWithValue(string(labelKey), string(labelValue)),
					"AMD pod template label %q should match NVIDIA InferencePool selector", labelKey)
			}

			expectNoManagedScheduler(ctx, amdLLMSvc, nvidiaLLMSvc)
		})

		It("should propagate InferencePool ref matchLabels to AMD workload pods (pool ref)", func(ctx SpecContext) {
			// This test verifies Option 2 of the multi-GPU-vendor pooling pattern:
			// The AMD instance references the NVIDIA InferencePool via .spec.router.scheduler.pool.ref.name
			// and the controller automatically propagates the pool's matchLabels to AMD workload pods.
			nvidiaSvcName := "test-llm-nvidia-poolref"
			amdSvcName := "test-llm-amd-poolref"
			testNs := NewTestNamespace(ctx, envTest)

			// Create NVIDIA instance with managed scheduler (creates an InferencePool)
			nvidiaLLMSvc := LLMInferenceService(nvidiaSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, nvidiaLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, nvidiaLLMSvc)
			}()

			// Wait for the NVIDIA InferencePool to be created
			nvidiaPoolName := nvidiaSvcName + "-inference-pool"
			ip := &igwapi.InferencePool{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      nvidiaPoolName,
					Namespace: testNs.Name,
				}, ip)
			}).WithContext(ctx).Should(Succeed())

			// Create AMD instance referencing the NVIDIA InferencePool (no router/gateway/scheduler)
			amdLLMSvc := LLMInferenceService(amdSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithInferencePoolRef(nvidiaPoolName),
			)

			Expect(envTest.Create(ctx, amdLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, amdLLMSvc)
			}()

			// Verify AMD workload deployment has the NVIDIA InferencePool's matchLabels
			amdDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      amdSvcName + "-kserve",
					Namespace: testNs.Name,
				}, amdDeployment)
			}).WithContext(ctx).Should(Succeed())

			podLabels := amdDeployment.Spec.Template.Labels
			Expect(podLabels).To(HaveKeyWithValue(constants.KubernetesAppNameLabelKey, nvidiaSvcName),
				"AMD pod should have the NVIDIA instance's app name label from the InferencePool selector")
			Expect(podLabels).To(HaveKeyWithValue(constants.KubernetesPartOfLabelKey, constants.LLMInferenceServicePartOfValue),
				"AMD pod should have the part-of label from the InferencePool selector")
			Expect(podLabels).To(HaveKeyWithValue(constants.KServeComponentLabelKey, constants.KServeComponentWorkload),
				"AMD pod should have the component label from the InferencePool selector")

			expectNoManagedScheduler(ctx, amdLLMSvc, nvidiaLLMSvc)
		})

		It("should propagate InferencePool ref matchLabels to single-node P/D workload pods (pool ref)", func(ctx SpecContext) {
			nvidiaSvcName := "test-llm-nvidia-pd-sn"
			amdSvcName := "test-llm-amd-pd-sn"
			testNs := NewTestNamespace(ctx, envTest)

			// Create NVIDIA instance with managed scheduler (creates an InferencePool)
			nvidiaLLMSvc := LLMInferenceService(nvidiaSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, nvidiaLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, nvidiaLLMSvc)
			}()

			// Wait for the NVIDIA InferencePool to be created
			nvidiaPoolName := nvidiaSvcName + "-inference-pool"
			ip := &igwapi.InferencePool{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      nvidiaPoolName,
					Namespace: testNs.Name,
				}, ip)
			}).WithContext(ctx).Should(Succeed())

			// Create AMD instance with pool ref and prefill (single-node P/D)
			amdLLMSvc := LLMInferenceService(amdSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithInferencePoolRef(nvidiaPoolName),
				WithPrefill(SimpleWorkerPodSpec()),
			)

			Expect(envTest.Create(ctx, amdLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, amdLLMSvc)
			}()

			// Verify main deployment has pool ref labels
			amdMainDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      amdSvcName + "-kserve",
					Namespace: testNs.Name,
				}, amdMainDeployment)
			}).WithContext(ctx).Should(Succeed())

			mainLabels := amdMainDeployment.Spec.Template.Labels
			Expect(mainLabels).To(HaveKeyWithValue(constants.KubernetesAppNameLabelKey, nvidiaSvcName))
			Expect(mainLabels).To(HaveKeyWithValue(constants.KubernetesPartOfLabelKey, constants.LLMInferenceServicePartOfValue))
			Expect(mainLabels).To(HaveKeyWithValue(constants.KServeComponentLabelKey, constants.KServeComponentWorkload))

			// Verify prefill deployment has pool ref labels
			amdPrefillDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      amdSvcName + "-kserve-prefill",
					Namespace: testNs.Name,
				}, amdPrefillDeployment)
			}).WithContext(ctx).Should(Succeed())

			prefillLabels := amdPrefillDeployment.Spec.Template.Labels
			Expect(prefillLabels).To(HaveKeyWithValue(constants.KubernetesAppNameLabelKey, nvidiaSvcName))
			Expect(prefillLabels).To(HaveKeyWithValue(constants.KubernetesPartOfLabelKey, constants.LLMInferenceServicePartOfValue))
			Expect(prefillLabels).To(HaveKeyWithValue(constants.KServeComponentLabelKey, constants.KServeComponentWorkload))
		})

		It("should propagate InferencePool ref matchLabels to multi-node non-P/D workload pods (pool ref)", func(ctx SpecContext) {
			nvidiaSvcName := "test-llm-nvidia-mn"
			amdSvcName := "test-llm-amd-mn"
			testNs := NewTestNamespace(ctx, envTest)

			// Create NVIDIA instance with managed scheduler (creates an InferencePool)
			nvidiaLLMSvc := LLMInferenceService(nvidiaSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, nvidiaLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, nvidiaLLMSvc)
			}()

			// Wait for the NVIDIA InferencePool to be created
			nvidiaPoolName := nvidiaSvcName + "-inference-pool"
			ip := &igwapi.InferencePool{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      nvidiaPoolName,
					Namespace: testNs.Name,
				}, ip)
			}).WithContext(ctx).Should(Succeed())

			// Create AMD instance with pool ref and multi-node (leader + worker templates)
			amdLLMSvc := LLMInferenceService(amdSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithInferencePoolRef(nvidiaPoolName),
				WithTemplate(SimpleWorkerPodSpec()),
				WithWorker(SimpleWorkerPodSpec()),
				WithParallelism(ParallelismSpec(
					WithDataParallelism(4),
					WithDataLocalParallelism(1),
				)),
			)

			Expect(envTest.Create(ctx, amdLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, amdLLMSvc)
			}()

			// Verify the main LWS leader template has pool ref labels
			amdLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      amdSvcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, amdLWS)
			}).WithContext(ctx).Should(Succeed())

			Expect(amdLWS.Spec.LeaderWorkerTemplate.LeaderTemplate).ToNot(BeNil(),
				"Leader template should be set when WithTemplate is used")
			leaderLabels := amdLWS.Spec.LeaderWorkerTemplate.LeaderTemplate.Labels
			Expect(leaderLabels).To(HaveKeyWithValue(constants.KubernetesAppNameLabelKey, nvidiaSvcName))
			Expect(leaderLabels).To(HaveKeyWithValue(constants.KubernetesPartOfLabelKey, constants.LLMInferenceServicePartOfValue))
			Expect(leaderLabels).To(HaveKeyWithValue(constants.KServeComponentLabelKey, constants.KServeComponentWorkload))
		})

		It("should propagate InferencePool ref matchLabels to multi-node P/D workload pods (pool ref)", func(ctx SpecContext) {
			nvidiaSvcName := "test-llm-nvidia-pd-mn"
			amdSvcName := "test-llm-amd-pd-mn"
			testNs := NewTestNamespace(ctx, envTest)

			// Create NVIDIA instance with managed scheduler (creates an InferencePool)
			nvidiaLLMSvc := LLMInferenceService(nvidiaSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, nvidiaLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, nvidiaLLMSvc)
			}()

			// Wait for the NVIDIA InferencePool to be created
			nvidiaPoolName := nvidiaSvcName + "-inference-pool"
			ip := &igwapi.InferencePool{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      nvidiaPoolName,
					Namespace: testNs.Name,
				}, ip)
			}).WithContext(ctx).Should(Succeed())

			// Create AMD instance with pool ref, multi-node, and P/D
			amdLLMSvc := LLMInferenceService(amdSvcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithInferencePoolRef(nvidiaPoolName),
				WithTemplate(SimpleWorkerPodSpec()),
				WithWorker(SimpleWorkerPodSpec()),
				WithParallelism(ParallelismSpec(
					WithDataParallelism(4),
					WithDataLocalParallelism(1),
				)),
				WithPrefill(SimpleWorkerPodSpec()),
				WithPrefillWorker(SimpleWorkerPodSpec()),
				WithPrefillParallelism(ParallelismSpec(
					WithDataParallelism(4),
					WithDataLocalParallelism(1),
				)),
			)

			Expect(envTest.Create(ctx, amdLLMSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, amdLLMSvc)
			}()

			// Verify the main LWS leader template has pool ref labels
			amdMainLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      amdSvcName + "-kserve-mn",
					Namespace: testNs.Name,
				}, amdMainLWS)
			}).WithContext(ctx).Should(Succeed())

			Expect(amdMainLWS.Spec.LeaderWorkerTemplate.LeaderTemplate).ToNot(BeNil())
			mainLeaderLabels := amdMainLWS.Spec.LeaderWorkerTemplate.LeaderTemplate.Labels
			Expect(mainLeaderLabels).To(HaveKeyWithValue(constants.KubernetesAppNameLabelKey, nvidiaSvcName))
			Expect(mainLeaderLabels).To(HaveKeyWithValue(constants.KubernetesPartOfLabelKey, constants.LLMInferenceServicePartOfValue))
			Expect(mainLeaderLabels).To(HaveKeyWithValue(constants.KServeComponentLabelKey, constants.KServeComponentWorkload))

			// Verify the prefill LWS leader template has pool ref labels
			amdPrefillLWS := &lwsapi.LeaderWorkerSet{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, client.ObjectKey{
					Name:      amdSvcName + "-kserve-mn-prefill",
					Namespace: testNs.Name,
				}, amdPrefillLWS)
			}).WithContext(ctx).Should(Succeed())

			Expect(amdPrefillLWS.Spec.LeaderWorkerTemplate.LeaderTemplate).ToNot(BeNil())
			prefillLeaderLabels := amdPrefillLWS.Spec.LeaderWorkerTemplate.LeaderTemplate.Labels
			Expect(prefillLeaderLabels).To(HaveKeyWithValue(constants.KubernetesAppNameLabelKey, nvidiaSvcName))
			Expect(prefillLeaderLabels).To(HaveKeyWithValue(constants.KubernetesPartOfLabelKey, constants.LLMInferenceServicePartOfValue))
			Expect(prefillLeaderLabels).To(HaveKeyWithValue(constants.KServeComponentLabelKey, constants.KServeComponentWorkload))
		})
	})

	Context("EPP port defaulting for upgrade compatibility", func() {
		// The port defaulting for configs that omit port (pre-GIE-v1.2.0 upgrade
		// scenario) is covered by the v1alpha2pool conversion (convertExtensionRefToV1)
		// and combineBaseRefsConfig. Integration tests for the nil-port case are not
		// feasible here because the v1alpha2 CEL rule rejects creating configs without
		// port, and the v1alpha1 conversion defaults port to 9002 during ConvertTo.

		It("should not override explicitly set EPP port", func(ctx SpecContext) {
			svcName := "test-llm-port-explicit"
			testNs := NewTestNamespace(ctx, envTest)

			schedulerCfg := LLMInferenceServiceConfig("kserve-config-llm-scheduler",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
			)
			schedulerCfg.Spec.Router = &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Pool: &v1alpha2.InferencePoolSpec{
						Spec: &igwapi.InferencePoolSpec{
							EndpointPickerRef: &igwapi.EndpointPickerRef{
								Kind:        "Service",
								Name:        igwapi.ObjectName(kmeta.ChildName(svcName, "-epp-service")),
								Port:        ptr.To(igwapi.Port{Number: 8080}),
								FailureMode: igwapi.EndpointPickerFailOpen,
							},
							Selector: igwapi.LabelSelector{
								MatchLabels: map[igwapi.LabelKey]igwapi.LabelValue{
									"app": "placeholder",
								},
							},
							TargetPorts: []igwapi.Port{{Number: 8000}},
						},
					},
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:  "main",
							Image: "ghcr.io/llm-d/llm-d-inference-scheduler:v0.7.1",
							Ports: []corev1.ContainerPort{
								{Name: "grpc", ContainerPort: 8080, Protocol: corev1.ProtocolTCP},
								{Name: "grpc-health", ContainerPort: 9003, Protocol: corev1.ProtocolTCP},
								{Name: "metrics", ContainerPort: 9090, Protocol: corev1.ProtocolTCP},
							},
						}},
					},
				},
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
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			ip := &igwapi.InferencePool{}
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Get(ctx, client.ObjectKey{
					Name:      svcName + "-inference-pool",
					Namespace: testNs.Name,
				}, ip)).To(Succeed())
				g.Expect(ip.Spec.EndpointPickerRef.Port).NotTo(BeNil())
				g.Expect(ip.Spec.EndpointPickerRef.Port.Number).To(Equal(igwapi.PortNumber(8080)))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Legacy InferencePool API group in --pool-group", func() {
		createServiceWithPoolGroup := func(ctx SpecContext, svcName, version string) (*v1alpha2.LLMInferenceService, *TestNamespace) {
			testNs := NewTestNamespace(ctx, envTest)

			modelConfig := LLMInferenceServiceConfig("model-config",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigModelName("facebook/opt-125m"),
				WithConfigModelURI("hf://facebook/opt-125m"),
			)

			routerConfig := LLMInferenceServiceConfig("router-with-legacy-pool-group",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
			)
			routerConfig.Spec.Router = &v1alpha2.RouterSpec{
				Gateway: &v1alpha2.GatewaySpec{},
				Route:   &v1alpha2.GatewayRoutesSpec{},
				Scheduler: &v1alpha2.SchedulerSpec{
					Annotations: map[string]string{"app.kubernetes.io/version": version},
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "main",
								Image: "ghcr.io/llm-d/llm-d-router-endpoint-picker:v" + version,
								Args: []string{
									"--pool-name",
									"test-pool",
									"--pool-group",
									constants.InferencePoolV1Alpha2APIGroupName,
								},
								Ports: []corev1.ContainerPort{
									{Name: "grpc", ContainerPort: 9002, Protocol: corev1.ProtocolTCP},
									{Name: "grpc-health", ContainerPort: 9003, Protocol: corev1.ProtocolTCP},
									{Name: "metrics", ContainerPort: 9090, Protocol: corev1.ProtocolTCP},
								},
							},
						},
					},
					Pool: &v1alpha2.InferencePoolSpec{},
				},
			}

			Expect(envTest.Client.Create(ctx, modelConfig)).To(Succeed())
			Expect(envTest.Client.Create(ctx, routerConfig)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithBaseRefs(
					corev1.LocalObjectReference{Name: "model-config"},
					corev1.LocalObjectReference{Name: "router-with-legacy-pool-group"},
				),
			)
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())

			return llmSvc, testNs
		}

		getSchedulerArgs := func(ctx context.Context, g Gomega, svcName, namespace string) []string {
			deployment := &appsv1.Deployment{}
			g.Expect(envTest.Get(ctx, types.NamespacedName{
				Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
				Namespace: namespace,
			}, deployment)).To(Succeed())
			for _, c := range deployment.Spec.Template.Spec.Containers {
				if c.Name == "main" {
					return c.Args
				}
			}
			return nil
		}

		It("should rewrite the legacy pool group and emit a warning event for scheduler >= 0.11.0", func(ctx SpecContext) {
			// given
			svcName := "test-llm-legacy-pool-group"
			llmSvc, testNs := createServiceWithPoolGroup(ctx, svcName, "0.11.0")
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			Eventually(func(g Gomega, ctx context.Context) {
				args := getSchedulerArgs(ctx, g, svcName, testNs.Name)
				g.Expect(args).To(ContainElements("--pool-group", constants.InferencePoolV1APIGroupName))
				g.Expect(args).NotTo(ContainElement(constants.InferencePoolV1Alpha2APIGroupName))
			}).WithContext(ctx).Should(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				ev := findEvent(ctx, envTest.Client, llmSvc, "DeprecatedInferencePoolGroup")
				g.Expect(ev).NotTo(BeNil())
				g.Expect(ev.Type).To(Equal(corev1.EventTypeWarning))
				g.Expect(ev.Message).To(ContainSubstring("router.scheduler.template"))
			}).WithContext(ctx).Should(Succeed())

			// the user's spec is left as-is
			stored := &v1alpha2.LLMInferenceServiceConfig{}
			Expect(envTest.Get(ctx, types.NamespacedName{Name: "router-with-legacy-pool-group", Namespace: testNs.Name}, stored)).To(Succeed())
			Expect(stored.Spec.Router.Scheduler.Template.Containers[0].Args).To(ContainElement(constants.InferencePoolV1Alpha2APIGroupName))
		})

		It("should keep the legacy pool group for scheduler < 0.11.0", func(ctx SpecContext) {
			// given
			svcName := "test-llm-legacy-pool-group-old"
			llmSvc, testNs := createServiceWithPoolGroup(ctx, svcName, "0.10.0")
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			Eventually(func(g Gomega, ctx context.Context) {
				args := getSchedulerArgs(ctx, g, svcName, testNs.Name)
				g.Expect(args).To(ContainElements("--pool-group", constants.InferencePoolV1Alpha2APIGroupName))
			}).WithContext(ctx).Should(Succeed())

			Consistently(func(ctx context.Context) *corev1.Event {
				return findEvent(ctx, envTest.Client, llmSvc, "DeprecatedInferencePoolGroup")
			}).WithContext(ctx).WithTimeout(2 * time.Second).Should(BeNil())
		})
	})

	Context("Model server metrics port flag", func() {
		It("should warn and keep reconciling when the port cannot be moved into the config", func(ctx SpecContext) {
			svcName := "test-llm-metrics-port-flag"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)
			// Kubernetes expands the reference when the container starts, so the
			// controller cannot read the port.
			llmSvc.Spec.Router.Scheduler.Template = &corev1.PodSpec{
				Containers: []corev1.Container{{
					Name: "main",
					Args: []string{"--model-server-metrics-port=$(METRICS_PORT)"},
				}},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer testNs.DeleteAndWait(ctx, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) {
				d := &appsv1.Deployment{}
				g.Expect(envTest.Get(ctx, types.NamespacedName{
					Name:      kmeta.ChildName(svcName, "-kserve-router-scheduler"),
					Namespace: testNs.Name,
				}, d)).To(Succeed())
				for _, c := range d.Spec.Template.Spec.Containers {
					g.Expect(slices.Concat(c.Command, c.Args)).NotTo(ContainElement(ContainSubstring("model-server-metrics-port")))
				}
			}).WithContext(ctx).Should(Succeed())

			expectEvent(ctx, llmSvc, "MetricsPortNotApplied")
		})

		It("should not claim the port is dropped when the reconcile fails", func(ctx SpecContext) {
			svcName := "test-llm-metrics-port-failure"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)
			// The path cannot be moved into a file, so the Deployment is never updated.
			llmSvc.Spec.Router.Scheduler.Template = &corev1.PodSpec{
				Containers: []corev1.Container{{
					Name: "main",
					Args: []string{
						"--config-file", "/etc/scheduler/config.yaml",
						"--model-server-metrics-path=/custom/metrics",
						"--model-server-metrics-port=8002",
					},
				}},
			}
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer testNs.DeleteAndWait(ctx, llmSvc)

			expectEvent(ctx, llmSvc, "Error")
			Consistently(func(ctx context.Context) *corev1.Event {
				return findEvent(ctx, envTest.Client, llmSvc, "MetricsPortNotApplied")
			}).WithContext(ctx).WithTimeout(2 * time.Second).Should(BeNil())
		})
	})

	Context("Removals in the desired state", func() {
		It("should drop inference pool selector keys removed from the spec", func(ctx SpecContext) {
			// given - a pool selector the service owns, carrying an extra key
			svcName := "test-llm-pool-selector-removal"
			testNs := NewTestNamespace(ctx, envTest)

			const extraKey igwapi.LabelKey = "tier"

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)
			llmSvc.Spec.Router.Scheduler.Pool = &v1alpha2.InferencePoolSpec{
				Spec: &igwapi.InferencePoolSpec{
					Selector: igwapi.LabelSelector{
						MatchLabels: map[igwapi.LabelKey]igwapi.LabelValue{
							"app.kubernetes.io/name": igwapi.LabelValue(svcName),
							extraKey:                 "gpu",
						},
					},
					TargetPorts: []igwapi.Port{{Number: 8000}},
					EndpointPickerRef: &igwapi.EndpointPickerRef{
						Kind: "Service",
						Name: igwapi.ObjectName(kmeta.ChildName(svcName, "-epp-service")),
						Port: &igwapi.Port{Number: 9002},
					},
				},
			}

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			poolKey := types.NamespacedName{
				Name:      kmeta.ChildName(svcName, "-inference-pool"),
				Namespace: testNs.Name,
			}

			Eventually(func(g Gomega, ctx context.Context) error {
				pool := &igwapi.InferencePool{}
				g.Expect(envTest.Get(ctx, poolKey, pool)).To(Succeed())
				g.Expect(pool.Spec.Selector.MatchLabels).To(HaveKey(extraKey))

				return nil
			}).WithContext(ctx).Should(Succeed(), "the pool should start with both selector keys")

			// when - the key is removed from the service spec
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha2.LLMInferenceService{}
				if errGet := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); errGet != nil {
					return errGet
				}
				delete(current.Spec.Router.Scheduler.Pool.Spec.Selector.MatchLabels, extraKey)

				return envTest.Update(ctx, current)
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// then - the pool stops selecting on it
			Eventually(func(g Gomega, ctx context.Context) error {
				pool := &igwapi.InferencePool{}
				g.Expect(envTest.Get(ctx, poolKey, pool)).To(Succeed())
				g.Expect(pool.Spec.Selector.MatchLabels).ToNot(HaveKey(extraKey))

				return nil
			}).WithContext(ctx).Should(Succeed(), "the removed selector key should be dropped from the pool")

			expectSettles(ctx, poolKey, &igwapi.InferencePool{}, client.Object.GetGeneration)
		})

		It("should revoke role rules that are not in the desired state", func(ctx SpecContext) {
			// given - the scheduler's rules are hardcoded in the controller, so a rule
			// only disappears from the desired state when a release narrows it. Drift is
			// the only way to exercise that here, and it stands in for the upgrade: a
			// rule the controller no longer intends to grant must not survive.
			svcName := "test-llm-role-rule-revocation"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			roleKey := types.NamespacedName{
				Name:      kmeta.ChildName(svcName, "-epp-role"),
				Namespace: testNs.Name,
			}

			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, roleKey, &rbacv1.Role{})
			}).WithContext(ctx).Should(Succeed(), "the scheduler role should be created")

			// when - a rule the controller never asked for is added
			widerGrant := rbacv1.PolicyRule{
				APIGroups: []string{""},
				Resources: []string{"secrets"},
				Verbs:     []string{"get", "list", "watch"},
			}

			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &rbacv1.Role{}
				if errGet := envTest.Get(ctx, roleKey, current); errGet != nil {
					return errGet
				}
				current.Rules = append(current.Rules, widerGrant)

				return envTest.Update(ctx, current)
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// The controller watches the service but does not watch Roles.
			patch := client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"labels":{"trigger-reconcile":"yes"}}}`))
			Expect(envTest.Patch(ctx, llmSvc, patch)).To(Succeed())

			// then - the controller takes it back
			Eventually(func(g Gomega, ctx context.Context) error {
				current := &rbacv1.Role{}
				g.Expect(envTest.Get(ctx, roleKey, current)).To(Succeed())
				g.Expect(current.Rules).ToNot(ContainElement(widerGrant))

				return nil
			}).WithContext(ctx).Should(Succeed(), "a rule outside the desired state should be revoked")

			expectSettles(ctx, roleKey, &rbacv1.Role{}, client.Object.GetResourceVersion)
		})
	})
})

// expectNoManagedScheduler asserts that llmSvc has no InferencePool and no scheduler
// Deployment of its own, while peer has a scheduler under the same name pattern, so the
// absence can't come from checking a name the controller never uses. It waits for
// status.workloads, written only after the scheduler step returned: observedGeneration
// can't show that, a pass that fails before the step bumps it too. The short window is for
// a scheduler that only appears on a later pass.
func expectNoManagedScheduler(ctx context.Context, llmSvc, peer *v1alpha2.LLMInferenceService) {
	GinkgoHelper()

	Eventually(func(ctx context.Context) error {
		return envTest.Get(ctx, client.ObjectKey{
			Name:      kmeta.ChildName(peer.Name, "-kserve-router-scheduler"),
			Namespace: peer.Namespace,
		}, &appsv1.Deployment{})
	}).WithContext(ctx).Should(Succeed())

	Eventually(func(g Gomega, ctx context.Context) {
		current := &v1alpha2.LLMInferenceService{}
		g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
		g.Expect(current.Status.Workloads).ToNot(BeNil())
	}).WithContext(ctx).Should(Succeed())

	Consistently(func(g Gomega, ctx context.Context) {
		err := envTest.Get(ctx, client.ObjectKey{
			Name:      kmeta.ChildName(llmSvc.Name, "-inference-pool"),
			Namespace: llmSvc.Namespace,
		}, &igwapi.InferencePool{})
		g.Expect(errors.IsNotFound(err)).To(BeTrue(),
			"%s should not create its own InferencePool, got: %v", llmSvc.Name, err)

		err = envTest.Get(ctx, client.ObjectKey{
			Name:      kmeta.ChildName(llmSvc.Name, "-kserve-router-scheduler"),
			Namespace: llmSvc.Namespace,
		}, &appsv1.Deployment{})
		g.Expect(errors.IsNotFound(err)).To(BeTrue(),
			"%s should not create a scheduler deployment, got: %v", llmSvc.Name, err)
	}).WithContext(ctx).
		Within(500 * time.Millisecond).
		WithPolling(100 * time.Millisecond).
		Should(Succeed())
}

// schedulerContainerName is the expected name of the main container in the scheduler deployment
const schedulerContainerName = "main"

// getSchedulerConfigText extracts the --config-text argument value from a scheduler deployment.
// Returns the config text and a boolean indicating whether it was found.
func getSchedulerConfigText(deployment *appsv1.Deployment) (configText string, found bool) {
	for _, container := range deployment.Spec.Template.Spec.Containers {
		if container.Name == schedulerContainerName {
			for i, arg := range container.Args {
				if arg == "--config-text" && i+1 < len(container.Args) {
					return container.Args[i+1], true
				}
			}
		}
	}
	return "", false
}

// schedulerProfileNames parses a --config-text EndpointPickerConfig (JSON or YAML)
// and returns the names of its scheduling profiles. This keeps assertions
// independent of the serialization format the controller emits.
func schedulerProfileNames(configText string) []string {
	obj := map[string]interface{}{}
	if err := yaml.Unmarshal([]byte(configText), &obj); err != nil {
		return nil
	}
	profiles, _ := obj["schedulingProfiles"].([]interface{})
	names := make([]string, 0, len(profiles))
	for _, p := range profiles {
		if pm, ok := p.(map[string]interface{}); ok {
			if name, ok := pm["name"].(string); ok {
				names = append(names, name)
			}
		}
	}
	return names
}

// countConfigTextArgs counts how many --config-text arguments exist in the scheduler deployment.
// Used to verify that config is not duplicated.
func countConfigTextArgs(deployment *appsv1.Deployment) int {
	count := 0
	for _, container := range deployment.Spec.Template.Spec.Containers {
		if container.Name == schedulerContainerName {
			for _, arg := range container.Args {
				if arg == "--config-text" {
					count++
				}
			}
		}
	}
	return count
}

// hasLeaderElectionFlag checks if the scheduler deployment has the --ha-enable-leader-election flag
func hasLeaderElectionFlag(deployment *appsv1.Deployment) bool {
	return countLeaderElectionFlags(deployment) > 0
}

// countLeaderElectionFlags counts how many leader election flags exist in the scheduler deployment
func countLeaderElectionFlags(deployment *appsv1.Deployment) int {
	count := 0
	for _, container := range deployment.Spec.Template.Spec.Containers {
		if container.Name == schedulerContainerName {
			for _, arg := range container.Args {
				if arg == "--ha-enable-leader-election" || arg == "-ha-enable-leader-election" {
					count++
				}
			}
		}
	}
	return count
}

// pluginTypesFromConfig parses the scheduler config YAML and returns the
// ordered list of plugin type strings.
func pluginTypesFromConfig(configText string) ([]string, error) {
	var parsed struct {
		Plugins []struct {
			Type string `json:"type"`
		} `json:"plugins"`
	}
	if err := yaml.Unmarshal([]byte(configText), &parsed); err != nil {
		return nil, err
	}
	pluginTypes := make([]string, len(parsed.Plugins))
	for i, p := range parsed.Plugins {
		pluginTypes[i] = p.Type
	}
	return pluginTypes, nil
}

func schedulerMainContainer(deployment *appsv1.Deployment) corev1.Container {
	for _, container := range deployment.Spec.Template.Spec.Containers {
		if container.Name == schedulerContainerName {
			return container
		}
	}
	return corev1.Container{}
}

func pluginHasParameters(configText, pluginType string) (bool, error) {
	var parsed struct {
		Plugins []struct {
			Type       string                 `json:"type"`
			Parameters map[string]interface{} `json:"parameters,omitempty"`
		} `json:"plugins"`
	}
	if err := yaml.Unmarshal([]byte(configText), &parsed); err != nil {
		return false, err
	}
	for _, p := range parsed.Plugins {
		if p.Type == pluginType {
			return len(p.Parameters) > 0, nil
		}
	}
	return false, fmt.Errorf("plugin %q not found", pluginType)
}

// assertPipelineOrder verifies that the 3-plugin pipeline appears in the
// correct relative order: token-producer < precise-prefix-cache-producer < prefix-cache-scorer.
func assertPipelineOrder(g Gomega, pluginTypes []string) {
	tokenIdx, producerIdx, scorerIdx := -1, -1, -1
	for i, t := range pluginTypes {
		switch t {
		case "token-producer":
			g.Expect(tokenIdx).To(Equal(-1), "duplicate token-producer in plugin list")
			tokenIdx = i
		case "precise-prefix-cache-producer":
			g.Expect(producerIdx).To(Equal(-1), "duplicate precise-prefix-cache-producer in plugin list")
			producerIdx = i
		case "prefix-cache-scorer":
			g.Expect(scorerIdx).To(Equal(-1), "duplicate prefix-cache-scorer in plugin list")
			scorerIdx = i
		}
	}
	g.Expect(tokenIdx).NotTo(Equal(-1), "token-producer not found")
	g.Expect(producerIdx).NotTo(Equal(-1), "precise-prefix-cache-producer not found")
	g.Expect(scorerIdx).NotTo(Equal(-1), "prefix-cache-scorer not found")
	g.Expect(tokenIdx).To(BeNumerically("<", producerIdx),
		"token-producer must appear before precise-prefix-cache-producer")
	g.Expect(producerIdx).To(BeNumerically("<", scorerIdx),
		"precise-prefix-cache-producer must appear before prefix-cache-scorer")
}

// Pool status writes leave generation unchanged. Roles have no generation, so track their resource version.
func expectSettles[V comparable](ctx context.Context, key types.NamespacedName, empty client.Object, version func(client.Object) V) {
	settled := empty.DeepCopyObject().(client.Object)
	Expect(envTest.Get(ctx, key, settled)).To(Succeed())
	initial := version(settled)

	Consistently(func(g Gomega, ctx context.Context) error {
		current := empty.DeepCopyObject().(client.Object)
		g.Expect(envTest.Get(ctx, key, current)).To(Succeed())
		g.Expect(version(current)).To(Equal(initial))

		return nil
	}).WithContext(ctx).WithTimeout(2*time.Second).WithPolling(250*time.Millisecond).
		Should(Succeed(), "object should converge instead of being rewritten on every reconcile")
}
