/*
Copyright 2023 The KServe Authors.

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
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/kserve/kserve/pkg/constants"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	. "github.com/onsi/gomega"
	gomegatypes "github.com/onsi/gomega/types"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

const (
	DefaultGatewayControllerName = "gateway.networking.k8s.io/gateway-controller"
)

var _ = Describe("LLMInferenceService Controller", func() {
	Context("Basic Reconciliation", func() {
		It("should create a basic single node deployment with just base refs", func(ctx SpecContext) {
			// given
			svcName := "test-llm"
			testNs := NewTestNamespace(ctx, envTest)

			modelConfig := LLMInferenceServiceConfig("model-fb-opt-125m",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigModelName("facebook/opt-125m"),
				WithConfigModelURI("hf://facebook/opt-125m"),
			)

			routerConfig := LLMInferenceServiceConfig("router-managed",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigManagedRouter(),
			)

			workloadConfig := LLMInferenceServiceConfig("workload-single-cpu",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigWorkloadTemplate(&corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "main",
							Image: "quay.io/pierdipi/vllm-cpu:latest",
							Env: []corev1.EnvVar{
								{
									Name:  "VLLM_LOGGING_LEVEL",
									Value: "DEBUG",
								},
							},
							LivenessProbe: &corev1.Probe{
								FailureThreshold:    5,
								InitialDelaySeconds: 30,
								PeriodSeconds:       30,
								TimeoutSeconds:      30,
							},
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("1"),
									corev1.ResourceMemory: resource.MustParse("10Gi"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("100m"),
									corev1.ResourceMemory: resource.MustParse("8Gi"),
								},
							},
						},
					},
				}),
			)

			Expect(envTest.Client.Create(ctx, modelConfig)).To(Succeed())
			Expect(envTest.Client.Create(ctx, routerConfig)).To(Succeed())
			Expect(envTest.Client.Create(ctx, workloadConfig)).To(Succeed())

			// Create LLMInferenceService using baseRefs only
			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithBaseRefs(
					corev1.LocalObjectReference{Name: "model-fb-opt-125m"},
					corev1.LocalObjectReference{Name: "router-managed"},
					corev1.LocalObjectReference{Name: "workload-single-cpu"},
				),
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
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedDeployment.Spec.Replicas).To(Equal(ptr.To[int32](1)))
			Expect(expectedDeployment).To(HaveContainerImage("quay.io/pierdipi/vllm-cpu:latest")) // Coming from preset
			Expect(expectedDeployment).To(BeOwnedBy(llmSvc))

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) error {
				routes, errList := managedRoutes(ctx, llmSvc)
				g.Expect(errList).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))
				g.Expect(llmisvc.IsHTTPRouteReady(&routes[0])).To(BeTrue())
				return nil
			}).WithContext(ctx).Should(Succeed())

			Eventually(LLMInferenceServiceIsReady(llmSvc, func(g Gomega, current *v1alpha2.LLMInferenceService) {
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "True"))

				// Verify versioned config resolution: Status.Annotations should map
				// each well-known config suffix to the actual config name used.
				// Uses the default "kserve-" prefix (matching LLM_INFERENCE_SERVICE_CONFIG_PREFIX default).
				g.Expect(current.Status.Annotations).NotTo(BeNil())

				for _, name := range llmisvc.WellKnownDefaultConfigs.UnsortedList() {
					g.Expect(current.Status.Annotations).To(HaveKeyWithValue(llmisvc.StaticWellKnownConfigResolverPrefix+strings.TrimPrefix(name, "kserve-"), name))
				}
			}, func(g Gomega, current *v1alpha2.LLMInferenceService) {
				g.Expect(current.Status.Workloads).NotTo(BeNil())
				g.Expect(current.Status.Workloads.Primary).NotTo(BeNil())
				g.Expect(current.Status.Workloads.Primary.TypedLocalObjectReference).To(Equal(corev1.TypedLocalObjectReference{
					APIGroup: ptr.To("apps"),
					Kind:     "Deployment",
					Name:     kmeta.ChildName(svcName, "-kserve"),
				}))
				g.Expect(current.Status.Workloads.Service).To(Equal(&corev1.TypedLocalObjectReference{
					Kind: "Service",
					Name: kmeta.ChildName(svcName, "-kserve-workload-svc"),
				}))
				g.Expect(current.Status.Workloads.Prefill).To(BeNil())
				// Scheduler is populated because "router-managed" config includes a
				// scheduler spec and the well-known kserve-config-llm-scheduler preset
				// provides the template.
				g.Expect(current.Status.Workloads.Scheduler).NotTo(BeNil())
				g.Expect(current.Status.Workloads.Scheduler.TypedLocalObjectReference).To(Equal(corev1.TypedLocalObjectReference{
					APIGroup: ptr.To("apps"),
					Kind:     "Deployment",
					Name:     kmeta.ChildName(svcName, "-kserve-router-scheduler"),
				}))

				// The refs are populated on the first reconcile after the
				// Deployments exist, before the Deployment status writes this test
				// makes are observed. Ready plus the observed replica counts is
				// what tells us the status has settled, which the idempotency
				// snapshot below depends on.
				g.Expect(current.Status).To(HaveCondition("Ready", "True"))
				g.Expect(current.Status.Workloads.Primary.ReadyReplicas).To(Equal(ptr.To[int32](1)))
				g.Expect(current.Status.Workloads.Scheduler.ReadyReplicas).To(Equal(ptr.To[int32](1)))
			})).WithContext(ctx).Should(Succeed())

			// Idempotency: trigger a no-op requeue and verify status.workloads
			// is unchanged through the full updateStatus round-trip.
			current := &v1alpha2.LLMInferenceService{}
			Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
			firstSnapshot := current.Status.Workloads.DeepCopy()
			beforeTriggerRV := current.ResourceVersion

			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				if current.Annotations == nil {
					current.Annotations = map[string]string{}
				}
				current.Annotations["test/idempotency-trigger"] = "1"
				return envTest.Update(ctx, current)
			})).To(Succeed())

			var afterTriggerRV string
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Annotations).To(HaveKeyWithValue("test/idempotency-trigger", "1"))
				g.Expect(current.Status.Workloads).To(Equal(firstSnapshot))
				g.Expect(current.ResourceVersion).NotTo(Equal(beforeTriggerRV))
				afterTriggerRV = current.ResourceVersion
			}).WithContext(ctx).Should(Succeed())

			Consistently(func(g Gomega, ctx context.Context) {
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Workloads).To(Equal(firstSnapshot))
				g.Expect(current.ResourceVersion).To(Equal(afterTriggerRV))
			}).WithContext(ctx).Should(Succeed())
		})

		DescribeTable("should carry merged KV cache configuration into a stable single-node workload",
			func(ctx SpecContext, testName, expectedSpecName string, secondary []v1alpha2.SecondaryTierSpec) {
				svcName := "test-kv-carrier-" + testName
				testNs := NewTestNamespace(ctx, envTest)

				modelConfig := LLMInferenceServiceConfig("model-config",
					InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
					WithConfigModelURI("hf://facebook/opt-125m"),
				)
				workloadConfig := LLMInferenceServiceConfig("workload-config",
					InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
					WithConfigWorkloadTemplate(&corev1.PodSpec{Containers: []corev1.Container{{
						Name:  "main",
						Image: "quay.io/pierdipi/vllm-cpu:latest",
						Env:   []corev1.EnvVar{{Name: "KSERVE_KV_TRANSFER_ARGS"}},
					}}}),
				)
				workloadConfig.Spec.KVCacheOffloading = &v1alpha2.KVCacheOffloadingSpec{
					CPU:       resource.MustParse("10Gi"),
					Secondary: secondary,
				}

				Expect(envTest.Create(ctx, modelConfig)).To(Succeed())
				Expect(envTest.Create(ctx, workloadConfig)).To(Succeed())

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithBaseRefs(
						corev1.LocalObjectReference{Name: modelConfig.Name},
						corev1.LocalObjectReference{Name: workloadConfig.Name},
					),
				)
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer testNs.DeleteAndWait(ctx, llmSvc)

				key := types.NamespacedName{Name: svcName + "-kserve", Namespace: testNs.Name}
				deployment := &appsv1.Deployment{}
				Eventually(func(g Gomega, ctx context.Context) {
					g.Expect(envTest.Get(ctx, key, deployment)).To(Succeed())
					g.Expect(deployment.Spec.Template.Spec.Containers).To(HaveLen(1))
					g.Expect(deployment.Spec.Template.Spec.Containers[0].Env).To(ContainElement(And(
						HaveField("Name", "KSERVE_KV_TRANSFER_ARGS"),
						HaveField("Value", ContainSubstring(`"spec_name":"`+expectedSpecName+`"`)),
					)))
					// The shipped single-node preset declares dshm at 1Gi for NCCL and
					// asks for 120% of the tier on top, so this pins the annotation, the
					// arithmetic and the preset's own baseline together against the real
					// preset rather than a synthetic one.
					shm := volumeByName(deployment.Spec.Template.Spec.Volumes, "dshm")
					g.Expect(shm).ToNot(BeNil())
					wantShm := resource.MustParse("13Gi")
					g.Expect(shm.EmptyDir.SizeLimit.Cmp(wantShm)).To(Equal(0),
						"dshm sizeLimit = %s, want 13Gi (1Gi preset baseline + 120%% of a 10Gi tier)",
						shm.EmptyDir.SizeLimit)
				}).WithContext(ctx).Should(Succeed())
				firstPodTemplate := deployment.Spec.Template.DeepCopy()
				firstGeneration := deployment.Generation

				// Touch the service to force another reconcile. Filling the slot is
				// string assembly, so a re-render that is not byte-identical rewrites
				// the pod template and rolls the workload.
				beforeTriggerRV := ""
				Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
					current := &v1alpha2.LLMInferenceService{}
					if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
						return err
					}
					if current.Annotations == nil {
						current.Annotations = map[string]string{}
					}
					current.Annotations["test/kv-carrier-idempotency"] = "1"
					beforeTriggerRV = current.ResourceVersion
					return envTest.Update(ctx, current)
				})).To(Succeed())

				// Wait for the trigger to land and for the controller to stop writing
				// before asserting anything held still. Requiring two consecutive reads
				// at the same ResourceVersion is what separates "settled" from "the
				// update landed but the status write has not happened yet" - the latter
				// moves the version in the middle of the window below. The polling interval
				// is that quiet period, so it is pinned rather than taken from the suite
				// default: it has to outlast the controller's status write under load.
				var afterTriggerRV string
				Eventually(func(g Gomega, ctx context.Context) {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
					g.Expect(current.Annotations).To(HaveKeyWithValue("test/kv-carrier-idempotency", "1"))
					g.Expect(current.ResourceVersion).NotTo(Equal(beforeTriggerRV))
					previous := afterTriggerRV
					afterTriggerRV = current.ResourceVersion
					g.Expect(afterTriggerRV).To(Equal(previous), "resource version is still moving")
				}).WithContext(ctx).WithPolling(250 * time.Millisecond).Should(Succeed())

				// A settled ResourceVersion is what makes the rest meaningful: a
				// controller still writing would keep moving it.
				Consistently(func(g Gomega, ctx context.Context) {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
					g.Expect(current.ResourceVersion).To(Equal(afterTriggerRV))

					currentDeployment := &appsv1.Deployment{}
					g.Expect(envTest.Get(ctx, key, currentDeployment)).To(Succeed())
					g.Expect(&currentDeployment.Spec.Template).To(Equal(firstPodTemplate))
					g.Expect(currentDeployment.Generation).To(Equal(firstGeneration))
				}).WithContext(ctx).WithTimeout(2 * time.Second).Should(Succeed())
			},
			Entry("for CPU-only offloading", "cpu", "CPUOffloadingSpec", nil),
			Entry("for tiered offloading", "tiered", "TieringOffloadingSpec", []v1alpha2.SecondaryTierSpec{{
				FileSystem: &v1alpha2.FileSystemTierSpec{EmptyDir: &v1alpha2.EmptyDirTierSpec{Size: resource.MustParse("10Gi")}},
			}}),
		)

		DescribeTable("should keep reconciling a service whose merged config carries a degenerate cpu tier",
			func(ctx SpecContext, testName, cpu string) {
				// A cpu that predates the current rules can already be sitting in a stored
				// config, and config merging runs on every reconcile. Re-rendering it must not
				// be what takes a running service down.
				testNs := NewTestNamespace(ctx, envTest)

				modelConfig := LLMInferenceServiceConfig("model-config",
					InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
					WithConfigModelURI("hf://facebook/opt-125m"),
				)
				workloadConfig := LLMInferenceServiceConfig("workload-config",
					InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
					WithConfigWorkloadTemplate(&corev1.PodSpec{Containers: []corev1.Container{{
						Name:  "main",
						Image: "quay.io/pierdipi/vllm-cpu:latest",
					}}}),
				)
				workloadConfig.Spec.KVCacheOffloading = &v1alpha2.KVCacheOffloadingSpec{
					CPU: resource.MustParse(cpu),
				}

				Expect(envTest.Create(ctx, modelConfig)).To(Succeed())
				Expect(envTest.Create(ctx, workloadConfig)).To(Succeed())

				svcName := "test-kv-degenerate-" + testName
				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithBaseRefs(
						corev1.LocalObjectReference{Name: modelConfig.Name},
						corev1.LocalObjectReference{Name: workloadConfig.Name},
					),
				)
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer testNs.DeleteAndWait(ctx, llmSvc)

				Eventually(func(g Gomega, ctx context.Context) {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.PresetsCombined), "True"))
				}).WithContext(ctx).Should(Succeed())

				Eventually(func(g Gomega, ctx context.Context) {
					deployment := &appsv1.Deployment{}
					g.Expect(envTest.Get(ctx, types.NamespacedName{Name: svcName + "-kserve", Namespace: testNs.Name}, deployment)).To(Succeed())
				}).WithContext(ctx).Should(Succeed())
			},
			Entry("for a zero cpu", "zero", "0"),
		)

		It("should report a spec that writes to the transfer-argument slot", func(ctx SpecContext) {
			// env merges by name, so a value the spec declares lands on the slot the
			// preset left empty for the controller. Filling over it would ignore it
			// silently; the service is marked instead, with its own reason, and keeps
			// whatever it was already serving.
			testNs := NewTestNamespace(ctx, envTest)

			modelConfig := LLMInferenceServiceConfig("model-config",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigModelURI("hf://facebook/opt-125m"),
			)
			workloadConfig := LLMInferenceServiceConfig("workload-config",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigWorkloadTemplate(&corev1.PodSpec{Containers: []corev1.Container{{
					Name:  "main",
					Image: "quay.io/pierdipi/vllm-cpu:latest",
					Env: []corev1.EnvVar{{
						Name:  "KSERVE_KV_TRANSFER_ARGS",
						Value: `--kv-transfer-config '{"kv_connector":"MyConnector"}'`,
					}},
				}}}),
			)
			workloadConfig.Spec.KVCacheOffloading = &v1alpha2.KVCacheOffloadingSpec{
				CPU: resource.MustParse("10Gi"),
			}

			Expect(envTest.Create(ctx, modelConfig)).To(Succeed())
			Expect(envTest.Create(ctx, workloadConfig)).To(Succeed())

			llmSvc := LLMInferenceService("test-kv-slot-conflict",
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithBaseRefs(
					corev1.LocalObjectReference{Name: modelConfig.Name},
					corev1.LocalObjectReference{Name: workloadConfig.Name},
				),
			)
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer testNs.DeleteAndWait(ctx, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.PresetsCombined), "False"))
				cond := current.Status.GetCondition(v1alpha2.PresetsCombined)
				g.Expect(cond).NotTo(BeNil())
				// Its own reason, not the generic CombineBaseError - the user has to
				// edit the spec, and the message says what to edit and where to put it.
				g.Expect(cond.Reason).To(Equal("KVTransferSlotConflict"))
				g.Expect(cond.Message).To(ContainSubstring("KSERVE_KV_TRANSFER_ARGS"))
				g.Expect(cond.Message).To(ContainSubstring("VLLM_ADDITIONAL_ARGS"))
				// The requeue policy is not something a user can act on.
				g.Expect(cond.Message).ToNot(ContainSubstring("terminal error"))
			}).WithContext(ctx).Should(Succeed())
		})

		It("should report a negative cpu against the field that carries it", func(ctx SpecContext) {
			// Admission only sees the user's own spec, so a size arriving from a preset
			// is caught by the dry-run over the merged config instead. The point is that
			// it names spec.kvCacheOffloading.cpu either way, rather than surfacing as an
			// engine crash once the pod is running.
			testNs := NewTestNamespace(ctx, envTest)

			modelConfig := LLMInferenceServiceConfig("model-config",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigModelURI("hf://facebook/opt-125m"),
			)
			workloadConfig := LLMInferenceServiceConfig("workload-config",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigWorkloadTemplate(&corev1.PodSpec{Containers: []corev1.Container{{
					Name:  "main",
					Image: "quay.io/pierdipi/vllm-cpu:latest",
				}}}),
			)
			workloadConfig.Spec.KVCacheOffloading = &v1alpha2.KVCacheOffloadingSpec{
				CPU: resource.MustParse("-1Gi"),
			}

			Expect(envTest.Create(ctx, modelConfig)).To(Succeed())
			Expect(envTest.Create(ctx, workloadConfig)).To(Succeed())

			llmSvc := LLMInferenceService("test-kv-negative-cpu",
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithBaseRefs(
					corev1.LocalObjectReference{Name: modelConfig.Name},
					corev1.LocalObjectReference{Name: workloadConfig.Name},
				),
			)
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer testNs.DeleteAndWait(ctx, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.PresetsCombined), "False"))
				cond := current.Status.GetCondition(v1alpha2.PresetsCombined)
				g.Expect(cond).NotTo(BeNil())
				g.Expect(cond.Message).To(ContainSubstring("spec.kvCacheOffloading.cpu"))
				g.Expect(cond.Message).To(ContainSubstring("must not be negative"))
			}).WithContext(ctx).Should(Succeed())
		})

		DescribeTable("should create a single node deployment with managed DRA",
			func(ctx SpecContext, testName string, containers []corev1.Container, extraAnnotations map[string]string, targetContainer string) {
				// given
				svcName := "test-llm-dra-" + testName
				testNs := NewTestNamespace(ctx, envTest)

				modelConfig := LLMInferenceServiceConfig("model-fb-opt-125m",
					InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
					WithConfigModelName("facebook/opt-125m"),
					WithConfigModelURI("hf://facebook/opt-125m"),
				)
				routerConfig := LLMInferenceServiceConfig("router-managed",
					InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
					WithConfigManagedRouter(),
				)
				workloadConfig := LLMInferenceServiceConfig("workload-single-cpu",
					InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
					WithConfigWorkloadTemplate(&corev1.PodSpec{Containers: containers}),
				)

				Expect(envTest.Client.Create(ctx, modelConfig)).To(Succeed())
				Expect(envTest.Client.Create(ctx, routerConfig)).To(Succeed())
				Expect(envTest.Client.Create(ctx, workloadConfig)).To(Succeed())

				annotations := map[string]string{
					constants.ManagedDRADeviceClassAnnotationKey: "gpu.nvidia.com",
					constants.ManagedDRADeviceCountAnnotationKey: "2",
					constants.ManagedDRACelSelectorAnnotationKey: "device.attributes['gpu.nvidia.com']['type'] == 'A100'\n" +
						"device.capacity['gpu.nvidia.com']['memory'].compareTo(quantity('40Gi')) > 0",
				}
				for k, v := range extraAnnotations {
					annotations[k] = v
				}

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithAnnotations(annotations),
					WithBaseRefs(
						corev1.LocalObjectReference{Name: "model-fb-opt-125m"},
						corev1.LocalObjectReference{Name: "router-managed"},
						corev1.LocalObjectReference{Name: "workload-single-cpu"},
					),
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
						Name:      svcName + "-kserve",
						Namespace: testNs.Name,
					}, expectedDeployment)
				}).WithContext(ctx).Should(Succeed())

				// Verify the ResourceClaimTemplate was created with correct values
				expectedTemplate := &resourcev1.ResourceClaimTemplate{}
				Eventually(func(g Gomega, ctx context.Context) error {
					return envTest.Get(ctx, types.NamespacedName{
						Name:      svcName + "-managed-dra",
						Namespace: testNs.Name,
					}, expectedTemplate)
				}).WithContext(ctx).Should(Succeed())

				// Check that it parsed the annotations correctly
				Expect(expectedTemplate.Spec.Spec.Devices.Requests).To(HaveLen(1))
				Expect(expectedTemplate.Spec.Spec.Devices.Requests[0].Name).To(Equal("device"))
				Expect(expectedTemplate.Spec.Spec.Devices.Requests[0].Exactly.DeviceClassName).To(Equal("gpu.nvidia.com"))
				Expect(expectedTemplate.Spec.Spec.Devices.Requests[0].Exactly.Count).To(Equal(int64(2)))

				for _, req := range expectedTemplate.Spec.Spec.Devices.Requests {
					Expect(req.Exactly.Selectors).To(HaveLen(2))
					Expect(req.Exactly.Selectors[0].CEL.Expression).To(ContainSubstring("type"))
					Expect(req.Exactly.Selectors[1].CEL.Expression).To(ContainSubstring("memory"))
				}

				// Verify the deployment has the DRA pod-level claim
				Expect(expectedDeployment.Spec.Template.Spec.ResourceClaims).To(HaveLen(1))
				Expect(expectedDeployment.Spec.Template.Spec.ResourceClaims[0].Name).To(Equal("managed-device"))
				Expect(expectedDeployment.Spec.Template.Spec.ResourceClaims[0].ResourceClaimTemplateName).To(Not(BeNil()))
				Expect(*expectedDeployment.Spec.Template.Spec.ResourceClaims[0].ResourceClaimTemplateName).To(Equal(svcName + "-managed-dra"))

				// Verify only the target container received the container-level claim
				var targetSeen bool
				for _, c := range expectedDeployment.Spec.Template.Spec.Containers {
					if c.Name == targetContainer {
						targetSeen = true
						Expect(c.Resources.Claims).To(HaveLen(1), "%s should receive the device claim", c.Name)
						Expect(c.Resources.Claims[0].Name).To(Equal("managed-device"))
					} else {
						Expect(c.Resources.Claims).To(BeEmpty(), "%s must not receive the device claim", c.Name)
					}
				}
				Expect(targetSeen).To(BeTrue(), "target container %q should be present in the deployment", targetContainer)
			},
			Entry("main-named workload, no container annotation -> claim on main",
				"main",
				[]corev1.Container{
					{Name: "main", Image: "quay.io/pierdipi/vllm-cpu:latest"},
					{Name: "sidecar", Image: "busybox:latest"},
				},
				nil,
				"main",
			),
			Entry("non-main first container, no container annotation -> claim on first container",
				"fallback",
				[]corev1.Container{
					{Name: "vllm", Image: "quay.io/pierdipi/vllm-cpu:latest"},
					{Name: "sidecar", Image: "busybox:latest"},
				},
				nil,
				"vllm",
			),
			Entry("container annotation set -> claim on annotated container",
				"annotated",
				[]corev1.Container{
					{Name: "init", Image: "busybox:latest"},
					{Name: "worker", Image: "quay.io/pierdipi/vllm-cpu:latest"},
					{Name: "sidecar", Image: "busybox:latest"},
				},
				map[string]string{constants.ManagedDRAContainerNameAnnotationKey: "worker"},
				"worker",
			),
		)

		It("should clean up the ResourceClaimTemplate when managed DRA is disabled", func(ctx SpecContext) {
			// given
			svcName := "test-llm-dra-cleanup"
			testNs := NewTestNamespace(ctx, envTest)

			modelConfig := LLMInferenceServiceConfig("model-fb-opt-125m",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigModelName("facebook/opt-125m"),
				WithConfigModelURI("hf://facebook/opt-125m"),
			)
			routerConfig := LLMInferenceServiceConfig("router-managed",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigManagedRouter(),
			)
			workloadConfig := LLMInferenceServiceConfig("workload-single-cpu",
				InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
				WithConfigWorkloadTemplate(&corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "main", Image: "quay.io/pierdipi/vllm-cpu:latest"},
					},
				}),
			)
			Expect(envTest.Client.Create(ctx, modelConfig)).To(Succeed())
			Expect(envTest.Client.Create(ctx, routerConfig)).To(Succeed())
			Expect(envTest.Client.Create(ctx, workloadConfig)).To(Succeed())

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithAnnotations(map[string]string{
					constants.ManagedDRADeviceClassAnnotationKey: "gpu.nvidia.com",
				}),
				WithBaseRefs(
					corev1.LocalObjectReference{Name: "model-fb-opt-125m"},
					corev1.LocalObjectReference{Name: "router-managed"},
					corev1.LocalObjectReference{Name: "workload-single-cpu"},
				),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			templateName := types.NamespacedName{Name: svcName + "-managed-dra", Namespace: testNs.Name}

			// First reconcile creates the template
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, templateName, &resourcev1.ResourceClaimTemplate{})
			}).WithContext(ctx).Should(Succeed())

			// Disable managed DRA by removing the annotation
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
					return err
				}
				delete(current.Annotations, constants.ManagedDRADeviceClassAnnotationKey)
				return envTest.Update(ctx, current)
			})).To(Succeed())

			// Reconcile must clean up the orphaned template instead of leaving it
			// to accumulate until the LLMInferenceService is deleted.
			Eventually(func(g Gomega, ctx context.Context) bool {
				err := envTest.Get(ctx, templateName, &resourcev1.ResourceClaimTemplate{})
				return errors.IsNotFound(err)
			}).WithContext(ctx).Should(BeTrue(),
				"orphaned ResourceClaimTemplate must be deleted when managed DRA is disabled")
		})
		It("should preserve pinned config annotations across reconciliations", func(ctx SpecContext) {
			// given
			svcName := "test-llm-pinning-stable"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - wait for initial reconciliation to populate Status.Annotations.
			// We check for PresetsCombined=True which indicates config merging completed,
			// without requiring the full router readiness flow.
			var pinnedAnnotations map[string]string
			Eventually(func(g Gomega, ctx context.Context) error {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.PresetsCombined), "True"))
				g.Expect(current.Status.Annotations).NotTo(BeNil())
				pinnedAnnotations = make(map[string]string, len(current.Status.Annotations))
				for k, v := range current.Status.Annotations {
					pinnedAnnotations[k] = v
				}
				return nil
			}).WithContext(ctx).Should(Succeed())

			// Trigger a new reconciliation by changing a spec field.
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
					llmSvc.Spec.Model.Name = ptr.To(*llmSvc.Spec.Model.Name + "-v2")
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// Verify annotations are stable after re-reconciliation.
			// Use Consistently to confirm they remain unchanged over a short observation window.
			Consistently(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.Annotations).NotTo(BeNil())
				for key, wantValue := range pinnedAnnotations {
					g.Expect(current.Status.Annotations).To(
						HaveKeyWithValue(key, wantValue),
						fmt.Sprintf("pinned annotation %q should be stable across reconciliations", key),
					)
				}
			}).WithContext(ctx).Should(Succeed())
		})

		It("should propagate kueue labels and annotations to the deployment", func(ctx SpecContext) {
			// given
			svcName := "test-llm-kueue"
			testNs := NewTestNamespace(ctx, envTest)

			localQueueName := "test-local-q"
			preemptPriority := "0"
			testValue := "test"

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithManagedScheduler(),
				// Add a kueue label and annotation to ensure value propagation to the deployment
				// the kueue functionality itself will not be tested here
				WithAnnotations(map[string]string{
					PreemptionReclaimAnnotationKey: preemptPriority,
					testValue:                      testValue, // dummy value, should not be propagated
				}),
				WithLabels(map[string]string{
					LocalQueueNameLabelKey: localQueueName,
					testValue:              testValue, // dummy value, should not be propagated
				}),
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
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedDeployment.Spec.Replicas).To(Equal(ptr.To[int32](1)))
			Expect(expectedDeployment).To(BeOwnedBy(llmSvc))

			By("checking the Deployment's top-level metadata")
			// Check that the kueue label/annotation was propagated
			Expect(expectedDeployment.Labels).To(HaveKeyWithValue(LocalQueueNameLabelKey, localQueueName))
			Expect(expectedDeployment.Annotations).To(gomega.HaveKeyWithValue(PreemptionReclaimAnnotationKey, preemptPriority))
			// Check that the arbitrary test label/annotation was NOT propagated (only approved prefixes are allowed)
			Expect(expectedDeployment.Labels).NotTo(HaveKeyWithValue(testValue, testValue))
			Expect(expectedDeployment.Annotations).NotTo(HaveKeyWithValue(testValue, testValue))

			By("checking the Deployment's pod template metadata")
			// Check that the kueue label/annotation was propagated
			Expect(expectedDeployment.Spec.Template.Labels).To(HaveKeyWithValue(LocalQueueNameLabelKey, localQueueName))
			Expect(expectedDeployment.Spec.Template.Annotations).To(gomega.HaveKeyWithValue(PreemptionReclaimAnnotationKey, preemptPriority))
			// Check that the arbitrary test label/annotation was NOT propagated to the template either
			Expect(expectedDeployment.Spec.Template.Labels).NotTo(HaveKeyWithValue(testValue, testValue))
			Expect(expectedDeployment.Spec.Template.Annotations).NotTo(HaveKeyWithValue(testValue, testValue))
		})

		It("should not propagate model-based-routing annotation to pod template", func(ctx SpecContext) {
			svcName := "test-llm-no-mbr-anno"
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

			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedDeployment.Spec.Template.Annotations).
				NotTo(HaveKey(llmisvc.AnnotationModelBasedRoutingEnabled))
		})

		It("should preserve externally set replicas when owner does not specify replicas", func(ctx SpecContext) {
			// given
			svcName := "test-llm-preserve-replicas"
			testNs := NewTestNamespace(ctx, envTest)
			deploymentName := types.NamespacedName{Name: svcName + "-kserve", Namespace: testNs.Name}

			// Create LLMInferenceService WITHOUT specifying replicas
			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				// Note: Not using WithReplicas() - replicas should be nil
			)

			// Verify replicas is nil in the spec
			Expect(llmSvc.Spec.Replicas).To(BeNil())

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - Deployment should be created with default replicas (1)
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, deploymentName, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedDeployment.Spec.Replicas).To(Equal(ptr.To[int32](1)))

			// Simulate external scaling (e.g., HPA scaling to 3 replicas)
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				deployment := &appsv1.Deployment{}
				if err := envTest.Get(ctx, deploymentName, deployment); err != nil {
					return err
				}
				deployment.Spec.Replicas = ptr.To[int32](3)
				return envTest.Update(ctx, deployment)
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// Trigger a reconciliation by updating a spec field in the LLMInferenceService.
			// Using a spec change (Model.Name) rather than an annotation ensures
			// compatibility with GenerationChangedPredicate if it's added in the future.
			errRetry = retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
					llmSvc.Spec.Model.Name = ptr.To(*llmSvc.Spec.Model.Name + "-updated")
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// Verify the externally set replicas are preserved after reconciliation
			Consistently(func(g Gomega, ctx context.Context) {
				deployment := &appsv1.Deployment{}
				g.Expect(envTest.Get(ctx, deploymentName, deployment)).To(Succeed())

				g.Expect(deployment.Spec.Replicas).To(Equal(ptr.To[int32](3)),
					"Externally set replicas should be preserved when owner doesn't specify replicas")
			}).WithContext(ctx).Should(Succeed())
		})

		It("should override externally set replicas when owner specifies replicas", func(ctx SpecContext) {
			// given
			svcName := "test-llm-override-replicas"
			testNs := NewTestNamespace(ctx, envTest)
			deploymentName := types.NamespacedName{Name: svcName + "-kserve", Namespace: testNs.Name}

			// Create LLMInferenceService WITH explicit replicas
			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
				WithReplicas(2), // Owner explicitly sets replicas
			)

			// Verify replicas is set in the spec
			Expect(llmSvc.Spec.Replicas).To(Equal(ptr.To[int32](2)))

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - Deployment should be created with owner-specified replicas (2)
			expectedDeployment := &appsv1.Deployment{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, deploymentName, expectedDeployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedDeployment.Spec.Replicas).To(Equal(ptr.To[int32](2)))

			// Simulate external scaling attempt (e.g., someone tries to manually scale to 5)
			errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				deployment := &appsv1.Deployment{}
				if err := envTest.Get(ctx, deploymentName, deployment); err != nil {
					return err
				}
				deployment.Spec.Replicas = ptr.To[int32](5)
				return envTest.Update(ctx, deployment)
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// Trigger a reconciliation by updating a spec field in the LLMInferenceService.
			// Using a spec change (Model.Name) rather than an annotation ensures
			// compatibility with GenerationChangedPredicate if it's added in the future.
			errRetry = retry.RetryOnConflict(retry.DefaultRetry, func() error {
				_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
					llmSvc.Spec.Model.Name = ptr.To(*llmSvc.Spec.Model.Name + "-updated")
					return nil
				})
				return errUpdate
			})
			Expect(errRetry).ToNot(HaveOccurred())

			// Verify the owner-specified replicas override the external change
			Eventually(func(g Gomega, ctx context.Context) {
				deployment := &appsv1.Deployment{}
				g.Expect(envTest.Get(ctx, deploymentName, deployment)).To(Succeed())

				g.Expect(deployment.Spec.Replicas).To(Equal(ptr.To[int32](2)),
					"Owner-specified replicas should override externally set replicas")
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("ImagePullSecrets propagation", func() {
		It("should propagate imagePullSecrets from default SA to the created single-node SA", func(ctx SpecContext) {
			// given
			svcName := "test-llm-ips-singlenode"
			testNs := NewTestNamespace(ctx, envTest,
				WithDefaultServiceAccountImagePullSecrets(
					corev1.LocalObjectReference{Name: "my-registry-secret"},
					corev1.LocalObjectReference{Name: "other-pull-secret"},
				),
			)

			// Use a template with the routing sidecar so the controller creates a ServiceAccount
			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithTemplate(&corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "main", Image: "test-vllm:latest"},
					},
					InitContainers: []corev1.Container{
						{Name: "llm-d-routing-sidecar", Image: "test-sidecar:latest"},
					},
				}),
				WithPrefill(SimpleWorkerPodSpec()),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - created SA should have the imagePullSecrets from the default SA
			expectedSA := &corev1.ServiceAccount{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedSA)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedSA).To(BeOwnedBy(llmSvc))
			Expect(expectedSA.ImagePullSecrets).To(ConsistOf(
				corev1.LocalObjectReference{Name: "my-registry-secret"},
				corev1.LocalObjectReference{Name: "other-pull-secret"},
			))
		})

		It("should create single-node SA with empty imagePullSecrets when default SA has none", func(ctx SpecContext) {
			// given
			svcName := "test-llm-ips-sn-empty"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithTemplate(&corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "main", Image: "test-vllm:latest"},
					},
					InitContainers: []corev1.Container{
						{Name: "llm-d-routing-sidecar", Image: "test-sidecar:latest"},
					},
				}),
				WithPrefill(SimpleWorkerPodSpec()),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then
			expectedSA := &corev1.ServiceAccount{}
			Eventually(func(g Gomega, ctx context.Context) error {
				return envTest.Get(ctx, types.NamespacedName{
					Name:      svcName + "-kserve",
					Namespace: testNs.Name,
				}, expectedSA)
			}).WithContext(ctx).Should(Succeed())

			Expect(expectedSA).To(BeOwnedBy(llmSvc))
			Expect(expectedSA.ImagePullSecrets).To(BeEmpty())
		})
	})

	Context("Routing reconciliation ", func() {
		When("HTTP route is managed", func() {
			It("should create routes pointing to the default gateway when both are managed", func(ctx SpecContext) {
				// given
				svcName := "test-llm-create-http-route"
				testNs := NewTestNamespace(ctx, envTest)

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

				// then
				expectedHTTPRoute := &gwapiv1.HTTPRoute{}
				Eventually(func(g Gomega, ctx context.Context) error {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					expectedHTTPRoute = &routes[0]

					return nil
				}).WithContext(ctx).Should(Succeed())

				Expect(expectedHTTPRoute).To(BeControlledBy(llmSvc))
				Expect(expectedHTTPRoute).To(HaveGatewayRefs(gwapiv1.ParentReference{Name: "kserve-ingress-gateway"}))
				// With completions-only routing, the catch-all rule uses a Service backend
				Expect(expectedHTTPRoute).To(HaveBackendRefs(BackendRefService(kmeta.ChildName(svcName, "-kserve-workload-svc"))))

				ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

				// HTTPRoute uses v1alpha2 backendRef for InferencePool rules when both CRDs are available
				Eventually(func(g Gomega, ctx context.Context) {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					g.Expect(&routes[0]).To(HaveBackendRefs(BackendRefInferencePoolV1Alpha2(svcName + "-inference-pool")))
				}).WithContext(ctx).Should(Succeed())

				Eventually(func(g Gomega, ctx context.Context) error {
					ip := igwapi.InferencePool{}
					return envTest.Client.Get(ctx, client.ObjectKey{Name: svcName + "-inference-pool", Namespace: llmSvc.GetNamespace()}, &ip)
				}).WithContext(ctx).Should(Succeed())

				// Verify the scheduler service (EPP service) has the expected ports including zmq
				Eventually(func(g Gomega, ctx context.Context) error {
					eppSvc := &corev1.Service{}
					g.Expect(envTest.Client.Get(ctx, client.ObjectKey{Name: svcName + "-epp-service", Namespace: llmSvc.GetNamespace()}, eppSvc)).To(Succeed())

					// Verify all expected ports are present (grpc, grpc-health, metrics, zmq)
					portNames := make(map[string]int32)
					for _, port := range eppSvc.Spec.Ports {
						portNames[port.Name] = port.Port
					}

					g.Expect(portNames).To(HaveKeyWithValue("grpc", int32(9002)))
					g.Expect(portNames).To(HaveKeyWithValue("grpc-health", int32(9003)))
					g.Expect(portNames).To(HaveKeyWithValue("metrics", int32(9090)))
					g.Expect(portNames).To(HaveKeyWithValue("zmq", int32(5557)))
					g.Expect(eppSvc.Spec.Ports).To(HaveLen(4))

					return nil
				}).WithContext(ctx).Should(Succeed())

				Eventually(LLMInferenceServiceIsReady(llmSvc, func(g Gomega, current *v1alpha2.LLMInferenceService) {
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "True"))
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.InferencePoolReady), "True"))
				})).WithContext(ctx).Should(Succeed())
			})

			It("should use referenced external InferencePool", func(ctx SpecContext) {
				// given
				svcName := "test-llm-create-http-route-inf-pool-ref"
				testNs := NewTestNamespace(ctx, envTest)

				infPoolName := kmeta.ChildName(svcName, "-my-inf-pool")

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithManagedRoute(),
					WithManagedGateway(),
					WithInferencePoolRef(infPoolName),
				)

				infPool := InferencePool(infPoolName,
					InNamespace[*igwapi.InferencePool](testNs.Name),
					WithSelector("app", "workload"),
					WithTargetPort(8000),
					WithExtensionRef("", "Service", kmeta.ChildName(svcName, "-epp-service"), 9002),
					WithInferencePoolReadyStatus(),
				)

				// when
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				Expect(envTest.Create(ctx, infPool)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
					testNs.DeleteAndWait(ctx, infPool)
				}()

				// then
				expectedHTTPRoute := &gwapiv1.HTTPRoute{}
				Eventually(func(g Gomega, ctx context.Context) error {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					expectedHTTPRoute = &routes[0]

					return nil
				}).WithContext(ctx).Should(Succeed())

				Expect(expectedHTTPRoute).To(BeControlledBy(llmSvc))
				Expect(expectedHTTPRoute).To(HaveGatewayRefs(gwapiv1.ParentReference{Name: "kserve-ingress-gateway"}))
				Expect(expectedHTTPRoute).To(HaveBackendRefs(BackendRefInferencePool(infPoolName)))
				// With completions-only routing, the catch-all rule uses a Service backend
				Expect(expectedHTTPRoute).To(HaveBackendRefs(BackendRefService(kmeta.ChildName(svcName, "-kserve-workload-svc"))))

				ensureInferencePoolReady(ctx, envTest.Client, infPool)
				ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

				Eventually(LLMInferenceServiceIsReady(llmSvc, func(g Gomega, current *v1alpha2.LLMInferenceService) {
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "True"))
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.InferencePoolReady), "True"))
				})).WithContext(ctx).Should(Succeed())
			})

			It("should refresh InferencePoolReady when referenced external InferencePool status changes", func(ctx SpecContext) {
				// given
				svcName := "test-llm-inf-pool-ref-status-watch"
				testNs := NewTestNamespace(ctx, envTest)

				infPoolName := kmeta.ChildName(svcName, "-my-inf-pool")

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithManagedRoute(),
					WithManagedGateway(),
					WithInferencePoolRef(infPoolName),
				)

				// Start with an unready pool (no status conditions).
				infPool := InferencePool(infPoolName,
					InNamespace[*igwapi.InferencePool](testNs.Name),
					WithSelector("app", "workload"),
					WithTargetPort(8000),
					WithExtensionRef("", "Service", kmeta.ChildName(svcName, "-epp-service"), 9002),
				)

				// when
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				Expect(envTest.Create(ctx, infPool)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
					testNs.DeleteAndWait(ctx, infPool)
				}()

				// then - InferencePoolReady starts as False for an unready external pool.
				Eventually(func(g Gomega, ctx context.Context) {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
					cond := current.Status.GetCondition(v1alpha2.InferencePoolReady)
					g.Expect(cond).ToNot(BeNil())
					g.Expect(cond.IsFalse()).To(BeTrue())
				}).WithContext(ctx).Should(Succeed())

				// when - external pool becomes ready
				updatedPool := &igwapi.InferencePool{}
				Expect(envTest.Get(ctx, client.ObjectKeyFromObject(infPool), updatedPool)).To(Succeed())
				routes := &gwapiv1.HTTPRouteList{}
				Expect(envTest.Client.List(ctx, routes, client.InNamespace(testNs.Name))).To(Succeed())
				WithInferencePoolReadyStatus(InferencePoolParentRefsFromRoutes(routes.Items)...)(updatedPool)
				Expect(envTest.Client.Status().Update(ctx, updatedPool)).To(Succeed())

				// then - LLMInferenceService status should follow the external pool update.
				Eventually(func(g Gomega, ctx context.Context) {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.InferencePoolReady), "True"))
				}).WithContext(ctx).Should(Succeed())
			})

			It("should create routes with normalized publisher paths when the model name has empty segments", func(ctx SpecContext) {
				// given
				svcName := "test-llm-publisher-path-slashes"
				modelName := "/app/root//model"
				testNs := NewTestNamespace(ctx, envTest)

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithModelName(modelName),
					WithManagedRoute(),
					WithManagedGateway(),
					WithManagedScheduler(),
				)

				// when
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				// then
				Eventually(func(g Gomega, ctx context.Context) {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))

					var publisherPaths []string
					for _, rule := range routes[0].Spec.Rules {
						for _, match := range rule.Matches {
							if path := ptr.Deref(match.Path, gwapiv1.HTTPPathMatch{}).Value; path != nil && strings.HasPrefix(*path, "/publishers/") {
								publisherPaths = append(publisherPaths, *path)
							}
						}
					}
					g.Expect(publisherPaths).ToNot(BeEmpty())
					for _, path := range publisherPaths {
						g.Expect(path).To(HavePrefix("/" + publisherModel(testNs.Name, "app/root/model")))
					}
				}).WithContext(ctx).Should(Succeed())
			})

			It("should create routes pointing to workload service when no scheduler is configured", func(ctx SpecContext) {
				// given
				llmSvcName := "test-llm-create-http-route-no-scheduler"
				testNs := NewTestNamespace(ctx, envTest)

				llmSvc := LLMInferenceService(llmSvcName,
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

				// then
				expectedHTTPRoute := &gwapiv1.HTTPRoute{}
				Eventually(func(g Gomega, ctx context.Context) error {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					expectedHTTPRoute = &routes[0]

					return nil
				}).WithContext(ctx).Should(Succeed())

				svcName := kmeta.ChildName(llmSvcName, "-kserve-workload-svc")

				Expect(expectedHTTPRoute).To(BeControlledBy(llmSvc))
				Expect(expectedHTTPRoute).To(HaveGatewayRefs(gwapiv1.ParentReference{Name: "kserve-ingress-gateway"}))
				Expect(expectedHTTPRoute).To(HaveBackendRefs(BackendRefService(svcName)))
				Expect(expectedHTTPRoute).To(Not(HaveBackendRefs(BackendRefInferencePool(kmeta.ChildName(llmSvcName, "-inference-pool")))))

				Eventually(func(g Gomega, ctx context.Context) error {
					svc := &corev1.Service{}
					err := envTest.Get(ctx, client.ObjectKey{Name: svcName, Namespace: testNs.Name}, svc)
					g.Expect(err).ToNot(HaveOccurred())
					g.Expect(svc.Spec.Selector).To(Equal(llmisvc.GetWorkloadLabelSelector(llmSvc.ObjectMeta, &llmSvc.Spec)))
					return nil
				}).WithContext(ctx).Should(Succeed())

				ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

				Eventually(LLMInferenceServiceIsReady(llmSvc, func(g Gomega, current *v1alpha2.LLMInferenceService) {
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "True"))
				})).WithContext(ctx).Should(Succeed())

				Consistently(func(g Gomega, ctx context.Context) error {
					ip := igwapi.InferencePool{}
					return envTest.Client.Get(ctx, client.ObjectKey{Name: llmSvcName + "-inference-pool", Namespace: llmSvc.GetNamespace()}, &ip)
				}).WithContext(ctx).
					Within(2 * time.Second).
					WithPolling(300 * time.Millisecond).
					Should(HaveOccurred())
			})

			It("should create HTTPRoute with defined spec", func(ctx SpecContext) {
				// given
				svcName := "test-llm-defined-http-route"
				testNs := NewTestNamespace(ctx, envTest)

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithManagedGateway(),
					WithHTTPRouteSpec(customRouteSpec(ctx, envTest.Client, testNs.Name, "my-ingress-gateway", "my-inference-service")),
				)

				// when
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				expectedHTTPRoute := &gwapiv1.HTTPRoute{}

				Eventually(func(g Gomega, ctx context.Context) error {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					expectedHTTPRoute = &routes[0]
					return nil
				}).WithContext(ctx).Should(Not(HaveOccurred()), "HTTPRoute should be created")

				Expect(expectedHTTPRoute).To(BeControlledBy(llmSvc))
				Expect(expectedHTTPRoute).To(HaveGatewayRefs(gwapiv1.ParentReference{Name: "my-ingress-gateway"}))
				Expect(expectedHTTPRoute).To(HaveBackendRefs(BackendRefService("my-inference-service")))
				Expect(expectedHTTPRoute).To(Not(HaveBackendRefs(BackendRefInferencePool(kmeta.ChildName(svcName, "-inference-pool")))))

				// Advanced fixture pattern: Update the HTTPRoute status using fixture functions
				updatedRoute := expectedHTTPRoute.DeepCopy()
				WithHTTPRouteReadyStatus(DefaultGatewayControllerName)(updatedRoute)
				Expect(envTest.Client.Status().Update(ctx, updatedRoute)).To(Succeed())

				Eventually(LLMInferenceServiceIsReady(llmSvc, func(g Gomega, current *v1alpha2.LLMInferenceService) {
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "True"))
				})).WithContext(ctx).Should(Succeed())
			})

			It("should delete managed HTTPRoute when ref is defined", func(ctx SpecContext) {
				// given
				svcName := "test-llm-update-http-route"
				testNs := NewTestNamespace(ctx, envTest)

				// Create the Gateway that the router-managed preset references
				gateway := Gateway("my-ingress-gateway",
					InNamespace[*gwapiv1.Gateway](testNs.Name),
					WithListener(gwapiv1.HTTPProtocolType),
					WithAddresses("203.0.113.1"),
					// Don't set the condition here initially
				)
				Expect(envTest.Client.Create(ctx, gateway)).To(Succeed())

				// Ensure the gateway becomes ready
				ensureGatewayReady(ctx, envTest.Client, gateway)

				defer func() {
					testNs.DeleteAndWait(ctx, gateway)
				}()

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

				Eventually(func(g Gomega, ctx context.Context) error {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))

					return nil
				}).WithContext(ctx).Should(Succeed())

				customHTTPRoute := HTTPRoute("my-custom-route", []HTTPRouteOption{
					InNamespace[*gwapiv1.HTTPRoute](testNs.Name),
					WithParentRef(GatewayParentRef(gateway.Name, gateway.Namespace)),
					WithHTTPRouteRule(
						HTTPRouteRuleWithBackendAndTimeouts(svcName+"-inference-pool", 8000, "/", "0s", "0s"),
					),
				}...)
				Expect(envTest.Client.Create(ctx, customHTTPRoute)).To(Succeed())

				// Make the HTTPRoute ready
				ensureHTTPRouteReady(ctx, envTest.Client, customHTTPRoute)

				// when - Update the HTTPRoute spec
				errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
					_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
						WithHTTPRouteRefs(HTTPRouteRef("my-custom-route"))(llmSvc)
						WithGatewayRefs(LLMGatewayRef(gateway.Name, gateway.Namespace))(llmSvc)
						return nil
					})
					return errUpdate
				})
				Expect(errRetry).ToNot(HaveOccurred())

				// then
				Eventually(func(g Gomega, ctx context.Context) error {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(BeEmpty())

					return nil
				}).WithContext(ctx).Should(Succeed())

				Eventually(LLMInferenceServiceIsReady(llmSvc, func(g Gomega, current *v1alpha2.LLMInferenceService) {
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "True"))
				})).WithContext(ctx).Should(Succeed())
			})

			It("should evaluate HTTPRoute readiness conditions", func(ctx SpecContext) {
				// given
				svcName := "test-llm-httproute-conditions"
				testNs := NewTestNamespace(ctx, envTest)

				ingressGateway := DefaultGateway(testNs.Name)
				Expect(envTest.Client.Create(ctx, ingressGateway)).To(Succeed())
				ensureGatewayReady(ctx, envTest.Client, ingressGateway)

				defer func() {
					testNs.DeleteAndWait(ctx, ingressGateway)
				}()

				customHTTPRoute := HTTPRoute("my-custom-route", []HTTPRouteOption{
					InNamespace[*gwapiv1.HTTPRoute](testNs.Name),
					WithParentRef(GatewayParentRef("kserve-ingress-gateway", testNs.Name)),
					WithHTTPRouteRule(
						HTTPRouteRuleWithBackendAndTimeouts(svcName+"-inference-pool", 8000, "/", "0s", "0s"),
					),
				}...)
				Expect(envTest.Client.Create(ctx, customHTTPRoute)).To(Succeed())

				// Make the HTTPRoute ready
				ensureHTTPRouteReady(ctx, envTest.Client, customHTTPRoute)

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithHTTPRouteRefs(HTTPRouteRef("my-custom-route")),
				)

				// when
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				// then - verify HTTPRoutesReady condition is set
				Eventually(func(g Gomega, ctx context.Context) error {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())

					// Check that HTTPRoutesReady condition exists and is True
					httpRoutesCondition := current.Status.GetCondition(v1alpha2.HTTPRoutesReady)
					g.Expect(httpRoutesCondition).ToNot(BeNil(), "HTTPRoutesReady condition should be set")
					g.Expect(httpRoutesCondition.IsTrue()).To(BeTrue(), "HTTPRoutesReady condition should be True")

					return nil
				}).WithContext(ctx).Should(Succeed(), "HTTPRoutesReady condition should be set to True")

				Eventually(LLMInferenceServiceIsReady(llmSvc, func(g Gomega, current *v1alpha2.LLMInferenceService) {
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "True"))
				})).WithContext(ctx).Should(Succeed())
			})

			It("should expand HTTPRoute with LoRA adapter header matches", func(ctx SpecContext) {
				// given
				svcName := "test-llm-lora-routing"
				testNs := NewTestNamespace(ctx, envTest)

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithModelName("base-model"),
					WithLoRAAdapters("lora-adapter-a", "lora-adapter-b"),
					WithManagedRoute(),
					WithManagedGateway(),
					WithManagedScheduler(),
				)

				// when
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				// then — HTTPRoute should contain header matches for the base model AND each LoRA adapter
				expectedHTTPRoute := &gwapiv1.HTTPRoute{}
				Eventually(func(g Gomega, ctx context.Context) error {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					expectedHTTPRoute = &routes[0]
					return nil
				}).WithContext(ctx).Should(Succeed())

				headerName := "X-Gateway-Model-Name"
				baseHeaderValue := fmt.Sprintf("publishers/%s/models/base-model", testNs.Name)
				adapterAHeaderValue := fmt.Sprintf("publishers/%s/models/lora-adapter-a", testNs.Name)
				adapterBHeaderValue := fmt.Sprintf("publishers/%s/models/lora-adapter-b", testNs.Name)

				Expect(expectedHTTPRoute).To(HaveHeaderMatch(headerName, baseHeaderValue))
				Expect(expectedHTTPRoute).To(HaveHeaderMatch(headerName, adapterAHeaderValue))
				Expect(expectedHTTPRoute).To(HaveHeaderMatch(headerName, adapterBHeaderValue))
			})

			It("should prune HTTPRoute adapter matches when all LoRA adapters are removed", func(ctx SpecContext) {
				// given
				svcName := "test-llm-lora-removal"
				testNs := NewTestNamespace(ctx, envTest)

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithModelName("base-model"),
					WithLoRAAdapters("lora-adapter-a", "lora-adapter-b"),
					WithManagedRoute(),
					WithManagedGateway(),
					WithManagedScheduler(),
				)

				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				headerName := "X-Gateway-Model-Name"
				baseHeaderValue := publisherModel(testNs.Name, "base-model")

				Eventually(func(g Gomega, ctx context.Context) error {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					g.Expect(&routes[0]).To(HaveHeaderMatch(headerName, publisherModel(testNs.Name, "lora-adapter-a")))
					g.Expect(&routes[0]).To(HaveHeaderMatch(headerName, publisherModel(testNs.Name, "lora-adapter-b")))

					return nil
				}).WithContext(ctx).Should(Succeed(), "adapter matches should be expanded before removal")

				// when - every adapter is removed
				errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
					_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
						llmSvc.Spec.Model.LoRA = nil
						return nil
					})
					return errUpdate
				})
				Expect(errRetry).ToNot(HaveOccurred())

				// then - the route matches on the base model and nothing else
				Eventually(func(g Gomega, ctx context.Context) error {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					g.Expect(modelRoutingHeaderValues(&routes[0], headerName)).To(HaveEach(baseHeaderValue))

					return nil
				}).WithContext(ctx).Should(Succeed(), "adapter matches should be pruned once the adapters are gone")

				expectRouteConverged(ctx, llmSvc)
			})
		})

		When("transitioning from managed to unmanaged router", func() {
			DescribeTable("owned resources should be deleted",

				func(ctx SpecContext, testName string, initialRouterSpec *v1alpha2.RouterSpec, specMutation func(*v1alpha2.LLMInferenceService)) {
					// given
					svcName := "test-llm-" + testName
					testNs := NewTestNamespace(ctx, envTest)

					llmSvc := LLMInferenceService(svcName,
						InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
						WithModelURI("hf://facebook/opt-125m"),
					)
					llmSvc.Spec.Router = initialRouterSpec

					// when - Create LLMInferenceService
					Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
					defer func() {
						testNs.DeleteAndWait(ctx, llmSvc)
					}()

					// then - HTTPRoute should be created with router labels
					Eventually(func(g Gomega, ctx context.Context) error {
						routes, errList := managedRoutes(ctx, llmSvc)
						g.Expect(errList).ToNot(HaveOccurred())
						g.Expect(routes).To(HaveLen(1))

						return nil
					}).WithContext(ctx).Should(Succeed(), "Should have managed HTTPRoute")

					// when - Update LLMInferenceService using the provided update function
					errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
						_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
							specMutation(llmSvc)
							return nil
						})
						return errUpdate
					})

					Expect(errRetry).ToNot(HaveOccurred())

					// then - HTTPRoute with router labels should be deleted
					Eventually(func(g Gomega, ctx context.Context) error {
						routes, errList := managedRoutes(ctx, llmSvc)
						g.Expect(errList).ToNot(HaveOccurred())
						g.Expect(routes).To(BeEmpty())

						return nil
					}).WithContext(ctx).Should(Succeed(), "Should have no managed HTTPRoutes with router when ")

					Eventually(LLMInferenceServiceIsReady(llmSvc)).WithContext(ctx).Should(Succeed())
				},
				Entry("should delete HTTPRoutes when spec.Router is set to nil",
					"router-spec-nil",
					&v1alpha2.RouterSpec{
						Route: &v1alpha2.GatewayRoutesSpec{
							HTTP: &v1alpha2.HTTPRouteSpec{}, // Default empty spec
						},
						Gateway: &v1alpha2.GatewaySpec{},
					},
					func(llmSvc *v1alpha2.LLMInferenceService) {
						llmSvc.Spec.Router = nil
					},
				),
			)
		})
	})

	Context("Custom Gateway Reference", func() {
		It("should not require default gateway when custom gateway is specified", func(ctx SpecContext) {
			// given - remove the default gateway
			defaultGateway := &gwapiv1.Gateway{}
			Expect(envTest.Client.Get(ctx, types.NamespacedName{
				Name:      constants.GatewayName,
				Namespace: constants.KServeNamespace,
			}, defaultGateway)).To(Succeed())

			gatewayToRestore := defaultGateway.DeepCopy()
			gatewayToRestore.ResourceVersion = "" // Clear for re-creation

			DeferCleanup(func(ctx context.Context) {
				// Restore the default gateway after the test (pass or fail)
				existing := &gwapiv1.Gateway{}
				err := envTest.Get(ctx, types.NamespacedName{
					Name:      constants.GatewayName,
					Namespace: constants.KServeNamespace,
				}, existing)
				if err == nil {
					// Gateway already exists, no restoration needed.
					return
				}
				// Whether NotFound or transient error, attempt to restore.
				Expect(client.IgnoreAlreadyExists(envTest.Client.Create(ctx, gatewayToRestore))).To(Succeed())
			})

			Expect(envTest.Client.Delete(ctx, defaultGateway)).To(Succeed())

			// Ensure the default gateway is actually deleted
			Eventually(func(g Gomega, ctx context.Context) bool {
				err := envTest.Client.Get(ctx, types.NamespacedName{
					Name:      constants.GatewayName,
					Namespace: constants.KServeNamespace,
				}, &gwapiv1.Gateway{})
				return errors.IsNotFound(err)
			}).WithContext(ctx).Should(BeTrue(), "default gateway should be deleted")

			// Create test namespace
			svcName := "test-llm-custom-gateway"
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

			customGatewayName := "my-custom-gateway"
			customGateway := Gateway(customGatewayName,
				InNamespace[*gwapiv1.Gateway](nsName),
				WithListener(gwapiv1.HTTPProtocolType),
				WithAddresses("203.0.113.42"),
			)
			Expect(envTest.Client.Create(ctx, customGateway)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, customGateway)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](nsName),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithGatewayRefs(LLMGatewayRef(customGatewayName, nsName)),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				Expect(envTest.Delete(ctx, llmSvc)).To(Succeed())
			}()

			// Wait for HTTPRoute to be created and verify it references the custom gateway
			var createdRoute *gwapiv1.HTTPRoute
			Eventually(func(g Gomega, ctx context.Context) error {
				routes, errList := managedRoutes(ctx, llmSvc)
				g.Expect(errList).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				g.Expect(&routes[0]).To(HaveGatewayRefs(gwapiv1.ParentReference{
					Name:      gwapiv1.ObjectName(customGatewayName),
					Namespace: ptr.To(gwapiv1.Namespace(nsName)),
				}))

				createdRoute = &routes[0]
				return nil
			}).WithContext(ctx).Should(Succeed(), "HTTPRoute should reference the custom gateway")

			// Simulate gateway controller setting HTTPRoute status
			ensureHTTPRouteReady(ctx, envTest.Client, createdRoute)

			// then - inspect status
			Eventually(func(g Gomega, ctx context.Context) error {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())

				// Check that RouterReady condition exists and is True
				routerCondition := current.Status.GetCondition(v1alpha2.RouterReady)
				g.Expect(routerCondition).ToNot(BeNil(), "RouterReady condition should be set")
				g.Expect(routerCondition.IsTrue()).To(BeTrue(), "RouterReady condition should be True")

				// Check that HTTPRoutesReady condition exists and is True
				httpRoutesCondition := current.Status.GetCondition(v1alpha2.HTTPRoutesReady)
				g.Expect(httpRoutesCondition).ToNot(BeNil(), "HTTPRoutesReady condition should be set")
				g.Expect(httpRoutesCondition.IsTrue()).To(BeTrue(), "HTTPRoutesReady condition should be True")

				return nil
			}).WithContext(ctx).Should(Succeed(), "LLMInferenceService should become ready with custom gateway")
		})

		It("should propagate SectionName to managed HTTPRoute ParentRef", func(ctx SpecContext) {
			// given
			svcName := "test-llm-section-name"
			testNs := NewTestNamespace(ctx, envTest)

			gatewayName := "my-sectioned-gateway"
			listenerName := "https"
			gateway := Gateway(gatewayName,
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListeners(gwapiv1.Listener{
					Name:     gwapiv1.SectionName(listenerName),
					Port:     443,
					Protocol: gwapiv1.HTTPSProtocolType,
					AllowedRoutes: &gwapiv1.AllowedRoutes{
						Namespaces: &gwapiv1.RouteNamespaces{
							From: ptr.To(gwapiv1.NamespacesFromAll),
						},
					},
				}),
				WithAddresses("203.0.113.99"),
			)
			Expect(envTest.Client.Create(ctx, gateway)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, gateway)
			defer func() {
				testNs.DeleteAndWait(ctx, gateway)
			}()

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithGatewayRefs(LLMGatewayRefWithSection(gatewayName, testNs.Name, listenerName)),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - managed HTTPRoute should have SectionName set on its ParentRef
			var createdRoute *gwapiv1.HTTPRoute
			Eventually(func(g Gomega, ctx context.Context) error {
				routes, errList := managedRoutes(ctx, llmSvc)
				g.Expect(errList).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				g.Expect(&routes[0]).To(HaveGatewayRefs(gwapiv1.ParentReference{
					Name:        gwapiv1.ObjectName(gatewayName),
					Namespace:   ptr.To(gwapiv1.Namespace(testNs.Name)),
					SectionName: ptr.To(gwapiv1.SectionName(listenerName)),
				}))

				createdRoute = &routes[0]
				return nil
			}).WithContext(ctx).Should(Succeed(), "HTTPRoute should reference the gateway with SectionName")

			ensureHTTPRouteReady(ctx, envTest.Client, createdRoute)

			Eventually(LLMInferenceServiceIsReady(llmSvc, func(g Gomega, current *v1alpha2.LLMInferenceService) {
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.HTTPRoutesReady), "True"))
			})).WithContext(ctx).Should(Succeed())
		})

		It("should not set SectionName on managed HTTPRoute ParentRef when unspecified", func(ctx SpecContext) {
			// given - backward compatibility: no SectionName means ParentRef.SectionName is nil
			svcName := "test-llm-no-section"
			testNs := NewTestNamespace(ctx, envTest)

			gatewayName := "my-plain-gateway"
			gateway := Gateway(gatewayName,
				InNamespace[*gwapiv1.Gateway](testNs.Name),
				WithListener(gwapiv1.HTTPProtocolType),
				WithAddresses("203.0.113.100"),
			)
			Expect(envTest.Client.Create(ctx, gateway)).To(Succeed())
			ensureGatewayReady(ctx, envTest.Client, gateway)
			defer func() {
				testNs.DeleteAndWait(ctx, gateway)
			}()

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithManagedRoute(),
				WithGatewayRefs(LLMGatewayRef(gatewayName, testNs.Name)),
			)

			// when
			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() {
				testNs.DeleteAndWait(ctx, llmSvc)
			}()

			// then - managed HTTPRoute should NOT have SectionName
			Eventually(func(g Gomega, ctx context.Context) error {
				routes, errList := managedRoutes(ctx, llmSvc)
				g.Expect(errList).ToNot(HaveOccurred())
				g.Expect(routes).To(HaveLen(1))

				for _, parentRef := range routes[0].Spec.ParentRefs {
					g.Expect(parentRef.SectionName).To(BeNil(),
						"ParentRef.SectionName should be nil when GatewayObjectReference omits sectionName")
				}

				return nil
			}).WithContext(ctx).Should(Succeed(), "HTTPRoute should reference the gateway without SectionName")
		})
	})

	Context("Removals from the managed HTTPRoute", func() {
		const (
			keptGateway    = "kept-gateway"
			removedGateway = "removed-gateway"
			listener       = "http"
			keptHost       = "kept.example.com"
			removedHost    = "removed.example.com"
		)

		DescribeTable("should reach the stored route",
			func(ctx SpecContext, svcName string, remove func(*v1alpha2.RouterSpec), removed func(Gomega, gwapiv1.HTTPRouteSpec)) {
				// given
				testNs := NewTestNamespace(ctx, envTest)
				for _, name := range []string{keptGateway, removedGateway} {
					gateway := Gateway(name,
						InNamespace[*gwapiv1.Gateway](testNs.Name),
						WithListeners(gwapiv1.Listener{Name: listener, Port: 80, Protocol: gwapiv1.HTTPProtocolType}),
						WithAddresses("203.0.113.42"),
					)
					Expect(envTest.Client.Create(ctx, gateway)).To(Succeed())
					ensureGatewayReady(ctx, envTest.Client, gateway)
				}

				routeSpec := HTTPRoute("inline",
					WithHostnames(keptHost, removedHost),
					WithHTTPRouteRule(HTTPRouteRuleWithBackendAndTimeouts("my-backend", 8000, "/", "0s", "0s")),
				).Spec
				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithHTTPRouteSpec(&routeSpec),
					WithGatewayRefs(
						LLMGatewayRefWithSection(keptGateway, testNs.Name, listener),
						LLMGatewayRef(removedGateway, testNs.Name),
					),
				)
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				Eventually(func(g Gomega, ctx context.Context) {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					g.Expect(routes[0].Spec.ParentRefs).To(HaveLen(2))
					g.Expect(routes[0].Spec.ParentRefs[0].SectionName).To(HaveValue(BeEquivalentTo(listener)))
					g.Expect(routes[0].Spec.Hostnames).To(HaveLen(2))
				}).WithContext(ctx).Should(Succeed(), "route should carry everything before the removal")

				// when
				Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
					_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
						remove(llmSvc.Spec.Router)
						return nil
					})
					return errUpdate
				})).To(Succeed())

				// then
				Eventually(func(g Gomega, ctx context.Context) {
					routes, errList := managedRoutes(ctx, llmSvc)
					g.Expect(errList).ToNot(HaveOccurred())
					g.Expect(routes).To(HaveLen(1))
					removed(g, routes[0].Spec)
				}).WithContext(ctx).Should(Succeed(), "removal should reach the stored route")

				expectRouteConverged(ctx, llmSvc)
			},
			Entry("when the last gateway ref is removed", "test-llm-drop-gateway-ref",
				func(router *v1alpha2.RouterSpec) { router.Gateway.Refs = router.Gateway.Refs[:1] },
				func(g Gomega, route gwapiv1.HTTPRouteSpec) {
					g.Expect(route.ParentRefs).To(HaveLen(1))
					g.Expect(route.ParentRefs[0].Name).To(BeEquivalentTo(keptGateway))
				},
			),
			Entry("when a gateway ref drops its sectionName", "test-llm-drop-section-name",
				func(router *v1alpha2.RouterSpec) { router.Gateway.Refs[0].SectionName = nil },
				func(g Gomega, route gwapiv1.HTTPRouteSpec) {
					g.Expect(route.ParentRefs).To(HaveLen(2))
					g.Expect(route.ParentRefs[0].SectionName).To(BeNil())
				},
			),
			Entry("when the last hostname is removed", "test-llm-drop-hostname",
				func(router *v1alpha2.RouterSpec) {
					router.Route.HTTP.Spec.Hostnames = router.Route.HTTP.Spec.Hostnames[:1]
				},
				func(g Gomega, route gwapiv1.HTTPRouteSpec) {
					g.Expect(route.Hostnames).To(Equal([]gwapiv1.Hostname{keptHost}))
				},
			),
		)
	})

	Context("Reference validation", func() {
		When("referenced Gateway does not exist", func() {
			It("should mark RouterReady condition as False with InvalidRefs reason", func(ctx SpecContext) {
				// given
				svcName := "test-llm-gateway-ref-not-found"
				testNs := NewTestNamespace(ctx, envTest)

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithHTTPRouteRefs(HTTPRouteRef("non-existent-route")),
					WithGatewayRefs(LLMGatewayRef("non-existent-gateway", testNs.Name)),
				)

				// when
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				// then
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					g.Expect(updatedLLMSvc.Status).To(HaveCondition(string(v1alpha2.RouterReady), "False"))

					routerCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.RouterReady)
					g.Expect(routerCondition).ToNot(BeNil())
					g.Expect(routerCondition.Reason).To(Equal(llmisvc.RefsInvalidReason))
					g.Expect(routerCondition.Message).To(ContainSubstring(testNs.Name + "/non-existent-gateway does not exist"))

					return nil
				}).WithContext(ctx).Should(Succeed())
			})
		})

		When("referenced parent Gateway from HTTPRoute does not exist", func() {
			It("should mark RouterReady condition as False with RefsInvalid reason", func(ctx SpecContext) {
				// given
				svcName := "test-llm-parent-gateway-ref-not-found"
				testNs := NewTestNamespace(ctx, envTest)

				// Create HTTPRoute spec that references a non-existent gateway
				customRouteSpec := &HTTPRoute("temp",
					WithParentRefs(GatewayParentRef("non-existent-parent-gateway", testNs.Name)),
					WithHTTPRule(
						WithBackendRefs(ServiceRef("some-backend", 8000, 1)),
					),
				).Spec

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithHTTPRouteSpec(customRouteSpec),
				)

				// when
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				// then
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					g.Expect(updatedLLMSvc.Status).To(HaveCondition(string(v1alpha2.RouterReady), "False"))

					routerCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.RouterReady)
					g.Expect(routerCondition).ToNot(BeNil())
					g.Expect(routerCondition.Reason).To(Equal(llmisvc.RefsInvalidReason))
					g.Expect(routerCondition.Message).To(ContainSubstring(fmt.Sprintf("Managed HTTPRoute references non-existent Gateway %s/non-existent-parent-gateway", testNs.Name)))

					return nil
				}).WithContext(ctx).Should(Succeed())
			})
		})

		When("referenced HTTPRoute does not exist", func() {
			It("should mark RouterReady condition as False with RefsInvalid reason", func(ctx SpecContext) {
				// given
				svcName := "test-llm-route-ref-not-found"
				testNs := NewTestNamespace(ctx, envTest)

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithHTTPRouteRefs(HTTPRouteRef("non-existent-route")),
					WithGatewayRefs(LLMGatewayRef(constants.GatewayName, constants.KServeNamespace)),
				)

				// when
				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				// then
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					g.Expect(updatedLLMSvc.Status).To(HaveCondition(string(v1alpha2.RouterReady), "False"))

					routerCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.RouterReady)
					g.Expect(routerCondition).ToNot(BeNil())
					g.Expect(routerCondition.Reason).To(Equal(llmisvc.RefsInvalidReason))
					g.Expect(routerCondition.Message).To(ContainSubstring(fmt.Sprintf("HTTPRoute %s/non-existent-route does not exist", testNs.Name)))

					return nil
				}).WithContext(ctx).Should(Succeed())
			})
		})
	})

	Context("Stale condition cleanup", func() {
		When("Gateway is created after LLMInferenceService references it", func() {
			It("should clear stale GatewaysReady condition when Gateway is created", func(ctx SpecContext) {
				// given
				svcName := "test-llm-stale-gateway-condition"
				testNs := NewTestNamespace(ctx, envTest)

				// Create HTTPRoute first so HTTPRoute validation passes (focus on Gateway stale condition)
				httpRoute := HTTPRoute("my-route", []HTTPRouteOption{
					InNamespace[*gwapiv1.HTTPRoute](testNs.Name),
				}...)
				Expect(envTest.Client.Create(ctx, httpRoute)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, httpRoute)
				}()

				// Create LLMInferenceService referencing a Gateway that doesn't exist yet
				// Must use WithHTTPRouteRefs (custom gateway requires custom routes, not managed routes)
				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithHTTPRouteRefs(HTTPRouteRef("my-route")),
					WithGatewayRefs(LLMGatewayRef("my-gateway", testNs.Name)),
				)

				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				// Verify GatewaysReady is False with RefsInvalid
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					gatewaysCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.GatewaysReady)
					g.Expect(gatewaysCondition).ToNot(BeNil())
					g.Expect(gatewaysCondition.IsFalse()).To(BeTrue())
					g.Expect(gatewaysCondition.Reason).To(Equal(llmisvc.RefsInvalidReason))
					g.Expect(gatewaysCondition.Message).To(ContainSubstring("my-gateway does not exist"))

					return nil
				}).WithContext(ctx).Should(Succeed())

				// when - Create the Gateway
				gateway := Gateway("my-gateway",
					InNamespace[*gwapiv1.Gateway](testNs.Name),
					WithListener(gwapiv1.HTTPProtocolType),
					WithAddresses("203.0.113.1"),
				)
				Expect(envTest.Client.Create(ctx, gateway)).To(Succeed())
				ensureGatewayReady(ctx, envTest.Client, gateway)
				defer func() {
					testNs.DeleteAndWait(ctx, gateway)
				}()

				// then - GatewaysReady stale condition should be cleared (no longer RefsInvalid)
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					gatewaysCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.GatewaysReady)
					// Condition should either be nil (cleared) or True (gateway is ready)
					if gatewaysCondition != nil {
						g.Expect(gatewaysCondition.Reason).ToNot(Equal(llmisvc.RefsInvalidReason),
							"Stale GatewaysReady condition with RefsInvalid should be cleared")
					}

					return nil
				}).WithContext(ctx).Should(Succeed())
			})

			It("should clear stale GatewaysReady condition when gateway ref omits namespace", func(ctx SpecContext) {
				// given
				svcName := "test-llm-stale-gateway-condition-no-ns"
				testNs := NewTestNamespace(ctx, envTest)

				// Create HTTPRoute first so HTTPRoute validation passes (focus on Gateway stale condition)
				httpRoute := HTTPRoute("my-route", []HTTPRouteOption{
					InNamespace[*gwapiv1.HTTPRoute](testNs.Name),
				}...)
				Expect(envTest.Client.Create(ctx, httpRoute)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, httpRoute)
				}()

				// Create LLMInferenceService referencing a same-namespace Gateway with namespace omitted.
				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithHTTPRouteRefs(HTTPRouteRef("my-route")),
					WithGatewayRefs(LLMGatewayRef("my-gateway", "")),
				)

				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				// Verify GatewaysReady is False with RefsInvalid
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					gatewaysCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.GatewaysReady)
					g.Expect(gatewaysCondition).ToNot(BeNil())
					g.Expect(gatewaysCondition.IsFalse()).To(BeTrue())
					g.Expect(gatewaysCondition.Reason).To(Equal(llmisvc.RefsInvalidReason))
					g.Expect(gatewaysCondition.Message).To(ContainSubstring("my-gateway does not exist"))

					return nil
				}).WithContext(ctx).Should(Succeed())

				// when - Create the referenced Gateway in the same namespace.
				gateway := Gateway("my-gateway",
					InNamespace[*gwapiv1.Gateway](testNs.Name),
					WithListener(gwapiv1.HTTPProtocolType),
					WithAddresses("203.0.113.1"),
				)
				Expect(envTest.Client.Create(ctx, gateway)).To(Succeed())
				ensureGatewayReady(ctx, envTest.Client, gateway)
				defer func() {
					testNs.DeleteAndWait(ctx, gateway)
				}()

				// then - GatewaysReady stale condition should be cleared (no longer RefsInvalid).
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					gatewaysCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.GatewaysReady)
					if gatewaysCondition != nil {
						g.Expect(gatewaysCondition.Reason).ToNot(Equal(llmisvc.RefsInvalidReason),
							"Stale GatewaysReady condition with RefsInvalid should be cleared")
					}

					return nil
				}).WithContext(ctx).Should(Succeed())
			})
		})

		When("HTTPRoute is created after LLMInferenceService references it", func() {
			It("should clear stale HTTPRoutesReady condition when HTTPRoute is created", func(ctx SpecContext) {
				// given
				svcName := "test-llm-stale-httproute-condition"
				testNs := NewTestNamespace(ctx, envTest)

				// Create the Gateway first so gateway validation passes
				gateway := Gateway("my-gateway",
					InNamespace[*gwapiv1.Gateway](testNs.Name),
					WithListener(gwapiv1.HTTPProtocolType),
					WithAddresses("203.0.113.1"),
				)
				Expect(envTest.Client.Create(ctx, gateway)).To(Succeed())
				ensureGatewayReady(ctx, envTest.Client, gateway)
				defer func() {
					testNs.DeleteAndWait(ctx, gateway)
				}()

				// Create LLMInferenceService referencing an HTTPRoute that doesn't exist yet
				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithHTTPRouteRefs(HTTPRouteRef("my-route")),
					WithGatewayRefs(LLMGatewayRef("my-gateway", testNs.Name)),
				)

				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				// Verify HTTPRoutesReady is False with RefsInvalid
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					httpRoutesCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.HTTPRoutesReady)
					g.Expect(httpRoutesCondition).ToNot(BeNil())
					g.Expect(httpRoutesCondition.IsFalse()).To(BeTrue())
					g.Expect(httpRoutesCondition.Reason).To(Equal(llmisvc.RefsInvalidReason))
					g.Expect(httpRoutesCondition.Message).To(ContainSubstring("my-route does not exist"))

					// GatewaysReady should NOT have stale RefsInvalid (gateway exists now)
					gatewaysCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.GatewaysReady)
					if gatewaysCondition != nil {
						g.Expect(gatewaysCondition.Reason).ToNot(Equal(llmisvc.RefsInvalidReason),
							"GatewaysReady should not have stale RefsInvalid when gateway exists")
					}

					return nil
				}).WithContext(ctx).Should(Succeed())

				// when - Create the HTTPRoute
				httpRoute := HTTPRoute("my-route", []HTTPRouteOption{
					InNamespace[*gwapiv1.HTTPRoute](testNs.Name),
					WithParentRef(GatewayParentRef("my-gateway", testNs.Name)),
					WithHTTPRouteRule(
						HTTPRouteRuleWithBackendAndTimeouts(svcName+"-kserve-workload-svc", 8000, "/", "0s", "0s"),
					),
				}...)
				Expect(envTest.Client.Create(ctx, httpRoute)).To(Succeed())
				ensureHTTPRouteReady(ctx, envTest.Client, httpRoute)
				defer func() {
					testNs.DeleteAndWait(ctx, httpRoute)
				}()

				// then - HTTPRoutesReady stale condition should be cleared
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					httpRoutesCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.HTTPRoutesReady)
					// Condition should either be nil (cleared) or True (route is ready)
					if httpRoutesCondition != nil {
						g.Expect(httpRoutesCondition.Reason).ToNot(Equal(llmisvc.RefsInvalidReason),
							"Stale HTTPRoutesReady condition with RefsInvalid should be cleared")
					}

					return nil
				}).WithContext(ctx).Should(Succeed())
			})
		})

		When("scheduler configuration is removed", func() {
			It("should clear SchedulerWorkloadReady condition when scheduler is no longer configured", func(ctx SpecContext) {
				// given
				svcName := "test-llm-stale-scheduler-condition"
				testNs := NewTestNamespace(ctx, envTest)

				// Create LLMInferenceService with scheduler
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

				ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

				// Verify SchedulerWorkloadReady condition exists
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					schedulerCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.SchedulerWorkloadReady)
					g.Expect(schedulerCondition).ToNot(BeNil(), "SchedulerWorkloadReady condition should exist when scheduler is configured")

					return nil
				}).WithContext(ctx).Should(Succeed())

				// when - Remove scheduler configuration
				errRetry := retry.RetryOnConflict(retry.DefaultRetry, func() error {
					_, errUpdate := ctrl.CreateOrUpdate(ctx, envTest.Client, llmSvc, func() error {
						llmSvc.Spec.Router.Scheduler = nil
						return nil
					})
					return errUpdate
				})
				Expect(errRetry).ToNot(HaveOccurred())

				// then - SchedulerWorkloadReady condition should be cleared
				Eventually(func(g Gomega, ctx context.Context) error {
					updatedLLMSvc := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updatedLLMSvc)).To(Succeed())

					schedulerCondition := updatedLLMSvc.Status.GetCondition(v1alpha2.SchedulerWorkloadReady)
					g.Expect(schedulerCondition).To(BeNil(),
						"SchedulerWorkloadReady condition should be cleared when scheduler is not configured")

					return nil
				}).WithContext(ctx).Should(Succeed())
			})
		})

		When("referenced external InferencePool status changes", func() {
			It("should update InferencePoolReady when the referenced pool becomes ready", func(ctx SpecContext) {
				// given
				svcName := "test-llm-stale-inferencepool-condition"
				testNs := NewTestNamespace(ctx, envTest)
				infPoolName := kmeta.ChildName(svcName, "-my-inf-pool")

				infPool := InferencePool(infPoolName,
					InNamespace[*igwapi.InferencePool](testNs.Name),
					WithSelector("app", "workload"),
					WithTargetPort(8000),
					WithExtensionRef("", "Service", kmeta.ChildName(svcName, "-epp-service"), 9002),
				)
				Expect(envTest.Create(ctx, infPool)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, infPool)
				}()

				llmSvc := LLMInferenceService(svcName,
					InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
					WithModelURI("hf://facebook/opt-125m"),
					WithManagedRoute(),
					WithManagedGateway(),
					WithInferencePoolRef(infPoolName),
				)

				Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
				defer func() {
					testNs.DeleteAndWait(ctx, llmSvc)
				}()

				ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)

				// Verify the initial not-ready state is reflected.
				Eventually(func(g Gomega, ctx context.Context) error {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())

					inferencePoolCondition := current.Status.GetCondition(v1alpha2.InferencePoolReady)
					g.Expect(inferencePoolCondition).ToNot(BeNil())
					g.Expect(inferencePoolCondition.IsFalse()).To(BeTrue())
					g.Expect(inferencePoolCondition.Reason).To(Equal("WaitingForGateway"))
					g.Expect(current.Status.Router).ToNot(BeNil())
					g.Expect(current.Status.Router.Scheduler.InferencePool).ToNot(BeNil())
					g.Expect(string(current.Status.Router.Scheduler.InferencePool.Name)).To(Equal(infPoolName))

					return nil
				}).WithContext(ctx).Should(Succeed())

				// when - the external pool transitions to ready
				ensureInferencePoolReady(ctx, envTest.Client, infPool)

				// then - InferencePoolReady should be refreshed to true
				Eventually(func(g Gomega, ctx context.Context) error {
					current := &v1alpha2.LLMInferenceService{}
					g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
					g.Expect(current.Status).To(HaveCondition(string(v1alpha2.InferencePoolReady), "True"))
					g.Expect(current.Status.Router).ToNot(BeNil())
					g.Expect(current.Status.Router.Scheduler.InferencePool).ToNot(BeNil())
					g.Expect(string(current.Status.Router.Scheduler.InferencePool.Name)).To(Equal(infPoolName))

					return nil
				}).WithContext(ctx).Should(Succeed())
			})
		})
	})

	Context("Readiness Event Emission", func() {
		It("should emit a Normal LLMInferenceServiceReady Event when transitioning NotReady to Ready", func(ctx SpecContext) {
			svcName := "test-llm-event-ready"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() { testNs.DeleteAndWait(ctx, llmSvc) }()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)
			ensureWorkloadDeploymentReady(ctx, envTest.Client, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition("Ready", "True"))
			}).WithContext(ctx).Should(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(findEvent(ctx, envTest.Client, llmSvc, string(llmisvc.LLMInferenceServiceReadyState))).NotTo(BeNil(),
					"Expected a Normal LLMInferenceServiceReady Event")
			}).WithContext(ctx).Should(Succeed())
		})

		It("should emit a Warning LLMInferenceServiceNotReady Event with MainWorkloadReady when transitioning Ready to NotReady", func(ctx SpecContext) {
			svcName := "test-llm-event-notready"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() { testNs.DeleteAndWait(ctx, llmSvc) }()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)
			ensureWorkloadDeploymentReady(ctx, envTest.Client, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition("Ready", "True"))
			}).WithContext(ctx).Should(Succeed())

			setWorkloadDeploymentNotReady(ctx, envTest.Client, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition("Ready", "False"))
			}).WithContext(ctx).Should(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				ev := findEvent(ctx, envTest.Client, llmSvc, string(llmisvc.LLMInferenceServiceNotReadyState))
				g.Expect(ev).NotTo(BeNil(), "Expected a Warning LLMInferenceServiceNotReady Event")
				g.Expect(ev.Message).To(ContainSubstring(string(v1alpha2.MainWorkloadReady)))
			}).WithContext(ctx).Should(Succeed())
		})

		It("should not emit a readiness Event when readiness is unchanged", func(ctx SpecContext) {
			svcName := "test-llm-event-noop"
			testNs := NewTestNamespace(ctx, envTest)

			llmSvc := LLMInferenceService(svcName,
				InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
				WithModelURI("hf://facebook/opt-125m"),
				WithModelName("facebook/opt-125m"),
				WithManagedRoute(),
				WithManagedGateway(),
			)

			Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
			defer func() { testNs.DeleteAndWait(ctx, llmSvc) }()

			ensureRouterManagedResourcesAreReady(ctx, envTest.Client, llmSvc)
			ensureWorkloadDeploymentReady(ctx, envTest.Client, llmSvc)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition("Ready", "True"))
			}).WithContext(ctx).Should(Succeed())

			readyEvents := func(ctx context.Context) int32 {
				return eventCount(ctx, envTest.Client, llmSvc, string(llmisvc.LLMInferenceServiceReadyState), "")
			}
			notReadyEvents := func(ctx context.Context) int32 {
				return eventCount(ctx, envTest.Client, llmSvc, string(llmisvc.LLMInferenceServiceNotReadyState), "")
			}

			// The K8s event recorder writes events asynchronously, so the
			// LLMInferenceServiceReady event may not exist yet even though the
			// status already shows Ready=True. Wait for it before capturing
			// the baseline to avoid a racy comparison below.
			Eventually(readyEvents).WithContext(ctx).Should(BeNumerically(">=", 1),
				"Expected initial LLMInferenceServiceReady event to be recorded")
			baselineCount := readyEvents(ctx)

			// when - a pass writes status, here only observedGeneration, and readiness stays
			forceObservedPass(ctx, llmSvc, HaveCondition("Ready", "True"))

			// then - the recorder delivers in order and this later pass runs after that one,
			// so the NotReady Event of this transition landing means that pass's Events did too.
			setWorkloadDeploymentNotReady(ctx, envTest.Client, llmSvc)
			Eventually(func(ctx context.Context) int32 {
				return eventCount(ctx, envTest.Client, llmSvc, string(llmisvc.LLMInferenceServiceNotReadyState), string(v1alpha2.MainWorkloadReady))
			}).WithContext(ctx).Should(BeNumerically(">=", 1))

			describeEvents := func() string { return serviceEvents(ctx, envTest.Client, llmSvc) }
			Expect(readyEvents(ctx)).To(Equal(baselineCount), describeEvents)
			Expect(notReadyEvents(ctx)).To(Equal(int32(1)), describeEvents)
		})
	})
})

func LLMInferenceServiceIsReady(llmSvc *v1alpha2.LLMInferenceService, assertFns ...func(g Gomega, current *v1alpha2.LLMInferenceService)) func(g Gomega, ctx context.Context) error {
	return func(g Gomega, ctx context.Context) error {
		current := &v1alpha2.LLMInferenceService{}
		g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
		g.Expect(current.Status).To(HaveCondition(string(v1alpha2.PresetsCombined), "True"))
		g.Expect(current.Status).To(HaveCondition(string(v1alpha2.RouterReady), "True"))

		// Overall condition depends on owned resources such as Deployment.
		// When running on EnvTest certain controllers are not built-in, and that
		// includes deployment controllers, ReplicaSet controllers, etc.
		// Therefore, we can only observe a successful reconcile when testing against the actual cluster
		if envTest.UsingExistingCluster() {
			g.Expect(current.Status).To(HaveCondition("Ready", "True"))
		}

		for _, assertFn := range assertFns {
			assertFn(g, current)
		}

		return nil
	}
}

func managedRoutes(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) ([]gwapiv1.HTTPRoute, error) {
	httpRoutes := &gwapiv1.HTTPRouteList{}
	listOpts := &client.ListOptions{
		Namespace:     llmSvc.Namespace,
		LabelSelector: labels.SelectorFromSet(llmisvc.RouterLabels(llmSvc)),
	}
	err := envTest.List(ctx, httpRoutes, listOpts)
	return httpRoutes.Items, ignoreNoMatch(err)
}

func publisherModel(namespace, model string) string {
	return fmt.Sprintf("publishers/%s/models/%s", namespace, model)
}

// modelRoutingHeaderValues returns all values matched by the named header.
func modelRoutingHeaderValues(route *gwapiv1.HTTPRoute, headerName string) []string {
	var values []string
	for _, rule := range route.Spec.Rules {
		for _, match := range rule.Matches {
			for _, h := range match.Headers {
				if string(h.Name) == headerName {
					values = append(values, h.Value)
				}
			}
		}
	}

	return values
}

// expectRouteConverged checks that a further pass does not write the managed HTTPRoute.
// It counts Updated Events because the API server drops an identical write, which
// leaves the generation and resourceVersion unchanged.
// Call it after a change that updated the route.
func expectRouteConverged(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) {
	GinkgoHelper()

	routeWrites := func() int32 {
		return eventCount(ctx, envTest.Client, llmSvc, "Updated", "HTTPRoute")
	}
	Eventually(routeWrites).WithContext(ctx).Should(BeNumerically(">", 0), "the change should have updated the HTTPRoute")
	writes := routeWrites()

	forceObservedPass(ctx, llmSvc)

	Consistently(routeWrites).WithContext(ctx).WithTimeout(2*time.Second).WithPolling(250*time.Millisecond).
		Should(Equal(writes), "HTTPRoute should converge instead of being rewritten on every reconcile")
}

func ignoreNoMatch(err error) error {
	if meta.IsNoMatchError(err) {
		return nil
	}

	return err
}

// ensureGatewayReady sets up Gateway status conditions to simulate a ready Gateway
// Only runs in non-cluster mode
func ensureGatewayReady(ctx context.Context, c client.Client, gateway *gwapiv1.Gateway) {
	if envTest.UsingExistingCluster() {
		return
	}

	// Get the current gateway
	createdGateway := &gwapiv1.Gateway{}
	Expect(c.Get(ctx, client.ObjectKeyFromObject(gateway), createdGateway)).To(Succeed())

	// Set the status conditions to simulate the Gateway controller making it ready
	createdGateway.Status.Conditions = []metav1.Condition{
		{
			Type:               string(gwapiv1.GatewayConditionAccepted),
			Status:             metav1.ConditionTrue,
			Reason:             "Accepted",
			Message:            "Gateway accepted",
			LastTransitionTime: metav1.Now(),
		},
		{
			Type:               string(gwapiv1.GatewayConditionProgrammed),
			Status:             metav1.ConditionTrue,
			Reason:             "Ready",
			Message:            "Gateway is ready",
			LastTransitionTime: metav1.Now(),
		},
	}

	// Update the status
	Expect(c.Status().Update(ctx, createdGateway)).To(Succeed())

	// Verify the gateway is now ready
	Eventually(func(g Gomega, ctx context.Context) bool {
		updatedGateway := &gwapiv1.Gateway{}
		g.Expect(c.Get(ctx, client.ObjectKeyFromObject(gateway), updatedGateway)).To(Succeed())
		return llmisvc.IsGatewayReady(updatedGateway)
	}).WithContext(ctx).Should(BeTrue())
}

// ensureHTTPRouteReady sets up HTTPRoute status conditions to simulate a ready HTTPRoute
// Only runs in non-cluster mode
func ensureHTTPRouteReady(ctx context.Context, c client.Client, route *gwapiv1.HTTPRoute) {
	if envTest.UsingExistingCluster() {
		return
	}

	// Get the current HTTPRoute
	createdRoute := &gwapiv1.HTTPRoute{}
	Expect(c.Get(ctx, client.ObjectKeyFromObject(route), createdRoute)).To(Succeed())

	// Set the status conditions to simulate the Gateway controller making the HTTPRoute ready
	// HTTPRoute readiness is determined by parent status conditions
	if len(createdRoute.Spec.ParentRefs) > 0 {
		createdRoute.Status.Parents = make([]gwapiv1.RouteParentStatus, len(createdRoute.Spec.ParentRefs))
		for i, parentRef := range createdRoute.Spec.ParentRefs {
			createdRoute.Status.Parents[i] = gwapiv1.RouteParentStatus{
				ParentRef:      parentRef,
				ControllerName: "gateway.networking.k8s.io/gateway-controller",
				Conditions: []metav1.Condition{
					{
						Type:               string(gwapiv1.RouteConditionAccepted),
						Status:             metav1.ConditionTrue,
						Reason:             "Accepted",
						Message:            "HTTPRoute accepted",
						LastTransitionTime: metav1.Now(),
					},
					{
						Type:               string(gwapiv1.RouteConditionResolvedRefs),
						Status:             metav1.ConditionTrue,
						Reason:             "ResolvedRefs",
						Message:            "HTTPRoute references resolved",
						LastTransitionTime: metav1.Now(),
					},
				},
			}
		}
	}

	// Update the status
	Expect(c.Status().Update(ctx, createdRoute)).To(Succeed())

	// Verify the HTTPRoute is now ready
	Eventually(func(g Gomega, ctx context.Context) bool {
		updatedRoute := &gwapiv1.HTTPRoute{}
		g.Expect(c.Get(ctx, client.ObjectKeyFromObject(route), updatedRoute)).To(Succeed())
		return llmisvc.IsHTTPRouteReady(updatedRoute)
	}).WithContext(ctx).Should(BeTrue())
}

// ensureInferencePoolReady sets up InferencePool status conditions to simulate a ready InferencePool.
// Gateway parent refs are derived from HTTPRoutes in the pool's namespace so that the pool's
// status parents match the gateways the reconciler actually resolves.
func ensureInferencePoolReady(ctx context.Context, c client.Client, pool *igwapi.InferencePool) {
	if envTest.UsingExistingCluster() {
		return
	}

	createdPool := &igwapi.InferencePool{}
	Expect(c.Get(ctx, client.ObjectKeyFromObject(pool), createdPool)).To(Succeed())

	routes := &gwapiv1.HTTPRouteList{}
	Expect(c.List(ctx, routes, client.InNamespace(pool.Namespace))).To(Succeed())
	gatewayRefs := InferencePoolParentRefsFromRoutes(routes.Items)

	WithInferencePoolReadyStatus(gatewayRefs...)(createdPool)
	Expect(c.Status().Update(ctx, createdPool)).To(Succeed())

	updatedPool := &igwapi.InferencePool{}
	Eventually(func(g Gomega, ctx context.Context) bool {
		updatedPool = &igwapi.InferencePool{}
		g.Expect(c.Get(ctx, client.ObjectKeyFromObject(pool), updatedPool)).To(Succeed())
		return llmisvc.IsInferencePoolReady(updatedPool)
	}).WithContext(ctx).Should(BeTrue(), fmt.Sprintf("Expected InferencePool to be ready, got: %#v", updatedPool.Status))
}

// Only runs in non-cluster mode
func ensureRouterManagedResourcesAreReady(ctx context.Context, c client.Client, llmSvc *v1alpha2.LLMInferenceService) {
	if envTest.UsingExistingCluster() {
		return
	}

	gomega.Eventually(func(g gomega.Gomega, ctx context.Context) {
		// Get managed gateways and make them ready
		gateways := &gwapiv1.GatewayList{}
		listOpts := &client.ListOptions{
			Namespace:     llmSvc.Namespace,
			LabelSelector: labels.SelectorFromSet(llmisvc.RouterLabels(llmSvc)),
		}
		err := c.List(ctx, gateways, listOpts)
		if err != nil && !errors.IsNotFound(err) {
			g.Expect(err).NotTo(gomega.HaveOccurred())
		}

		logf.FromContext(ctx).Info("Marking Gateway resources ready", "gateways", gateways)
		for _, gateway := range gateways.Items {
			// Update gateway status to ready
			updatedGateway := gateway.DeepCopy()
			WithGatewayReadyStatus()(updatedGateway)
			g.Expect(c.Status().Update(ctx, updatedGateway)).To(gomega.Succeed())
		}

		// Get managed HTTPRoutes and make them ready
		httpRoutes := &gwapiv1.HTTPRouteList{}
		err = c.List(ctx, httpRoutes, listOpts)
		if err != nil && !errors.IsNotFound(err) {
			g.Expect(err).NotTo(gomega.HaveOccurred())
		}

		logf.FromContext(ctx).Info("Marking HTTPRoute resources ready", "routes", httpRoutes)
		for _, route := range httpRoutes.Items {
			// Update HTTPRoute status to ready
			updatedRoute := route.DeepCopy()
			WithHTTPRouteReadyStatus(DefaultGatewayControllerName)(updatedRoute)
			g.Expect(c.Status().Update(ctx, updatedRoute)).To(gomega.Succeed())
		}

		// Ensure at least one HTTPRoute was found and made ready
		g.Expect(httpRoutes.Items).To(gomega.HaveLen(1), "Expected exactly one managed HTTPRoute")

		infPoolsListOpts := &client.ListOptions{
			Namespace:     llmSvc.Namespace,
			LabelSelector: labels.SelectorFromSet(llmisvc.SchedulerLabels(llmSvc)),
		}

		infPools := &igwapi.InferencePoolList{}
		err = c.List(ctx, infPools, infPoolsListOpts)
		if err != nil && !errors.IsNotFound(err) {
			g.Expect(err).NotTo(gomega.HaveOccurred())
		}
		gatewayRefs := InferencePoolParentRefsFromRoutes(httpRoutes.Items)
		logf.FromContext(ctx).Info("Marking InferencePool resources ready", "inferencepools", infPools, "gatewayRefs", gatewayRefs)
		for _, pool := range infPools.Items {
			updatedPool := pool.DeepCopy()
			WithInferencePoolReadyStatus(gatewayRefs...)(updatedPool)
			g.Expect(c.Status().Update(ctx, updatedPool)).To(gomega.Succeed())
		}

		// A managed InferencePool exists exactly when a scheduler Deployment does:
		// reconcileSchedulerDeployment and reconcileSchedulerInferencePool are gated
		// on the same predicate, and the Deployment is reconciled first. Specs
		// without a scheduler spec, or with an external pool ref, have neither.
		if len(infPools.Items) > 0 {
			g.Expect(ensureSchedulerDeploymentReady(ctx, c, llmSvc)).To(gomega.Succeed())
		}
		g.Expect(ensureMainDeploymentAvailable(ctx, c, llmSvc)).To(gomega.Succeed())
	}).WithContext(ctx).Should(gomega.Succeed())
}

// ensureSchedulerDeploymentReady writes ready status onto the scheduler Deployment,
// standing in for the Deployment controller that envtest does not run. It errors when
// there is none, so it cannot report success having written nothing. Only call it for
// specs that configure a scheduler.
func ensureSchedulerDeploymentReady(ctx context.Context, c client.Client, llmSvc *v1alpha2.LLMInferenceService) error {
	if envTest.UsingExistingCluster() {
		return nil
	}

	schedulerListOpts := &client.ListOptions{
		Namespace:     llmSvc.Namespace,
		LabelSelector: labels.SelectorFromSet(llmisvc.SchedulerLabels(llmSvc)),
	}
	deployments := &appsv1.DeploymentList{}
	if err := c.List(ctx, deployments, schedulerListOpts); err != nil {
		return fmt.Errorf("failed to list scheduler deployments for %s: %w", llmSvc.Name, err)
	}
	if len(deployments.Items) == 0 {
		return fmt.Errorf("no scheduler Deployment for %s alongside the managed InferencePool", llmSvc.Name)
	}

	logf.FromContext(ctx).Info("Marking scheduler ready", "deployments", deployments)
	for _, d := range deployments.Items {
		dep := d.DeepCopy()
		dep.Status.Replicas = 1
		dep.Status.ReadyReplicas = 1
		dep.Status.AvailableReplicas = 1
		dep.Status.Conditions = append(dep.Status.Conditions, appsv1.DeploymentCondition{
			Type:   appsv1.DeploymentAvailable,
			Status: corev1.ConditionTrue,
		})
		if err := c.Status().Update(ctx, dep); err != nil {
			return fmt.Errorf("failed to update scheduler deployment %s status: %w", dep.Name, err)
		}
	}
	return nil
}

// ensureMainDeploymentAvailable writes available status onto the main workload
// Deployment, standing in for the Deployment controller that envtest does not run. The
// workload is a Deployment for single-node specs and a LeaderWorkerSet when spec.worker
// is set, so it errors unless one of the two exists and cannot report success having
// written nothing.
func ensureMainDeploymentAvailable(ctx context.Context, c client.Client, llmSvc *v1alpha2.LLMInferenceService) error {
	if envTest.UsingExistingCluster() {
		return nil
	}

	workloadListOpts := &client.ListOptions{
		Namespace: llmSvc.Namespace,
		LabelSelector: labels.SelectorFromSet(map[string]string{
			constants.KubernetesAppNameLabelKey: llmSvc.Name,
			constants.KServeComponentLabelKey:   constants.KServeComponentWorkload,
		}),
	}
	deployments := &appsv1.DeploymentList{}
	if err := c.List(ctx, deployments, workloadListOpts); err != nil {
		return fmt.Errorf("failed to list workload deployments for %s: %w", llmSvc.Name, err)
	}

	if len(deployments.Items) == 0 {
		// An LWS carries the kserve component label only when its leader template is
		// nil, so the workload selector above cannot find it. App name and part-of are
		// set unconditionally. This matches the prefill LWS too, which is fine for an
		// existence check.
		lwss := &lwsapi.LeaderWorkerSetList{}
		if err := c.List(ctx, lwss, &client.ListOptions{
			Namespace: llmSvc.Namespace,
			LabelSelector: labels.SelectorFromSet(map[string]string{
				constants.KubernetesAppNameLabelKey: llmSvc.Name,
				constants.KubernetesPartOfLabelKey:  constants.LLMInferenceServicePartOfValue,
			}),
		}); err != nil {
			return fmt.Errorf("failed to list leader worker sets for %s: %w", llmSvc.Name, err)
		}
		if len(lwss.Items) == 0 {
			return fmt.Errorf("no main workload for %s as either a Deployment or a LeaderWorkerSet", llmSvc.Name)
		}
	}

	for _, d := range deployments.Items {
		dep := d.DeepCopy()
		dep.Status.Replicas = 1
		dep.Status.ReadyReplicas = 1
		dep.Status.AvailableReplicas = 1
		dep.Status.Conditions = append(dep.Status.Conditions, appsv1.DeploymentCondition{
			Type:   appsv1.DeploymentAvailable,
			Status: corev1.ConditionTrue,
		})
		if err := c.Status().Update(ctx, dep); err != nil {
			return fmt.Errorf("failed to update workload deployment %s status: %w", dep.Name, err)
		}
	}
	return nil
}

func customRouteSpec(ctx context.Context, c client.Client, nsName, gatewayRefName, backendRefName string) *gwapiv1.HTTPRouteSpec {
	customGateway := Gateway(gatewayRefName,
		InNamespace[*gwapiv1.Gateway](nsName),
		WithClassName("istio"),
		WithListeners(gwapiv1.Listener{
			Name:     "http",
			Port:     9991,
			Protocol: gwapiv1.HTTPProtocolType,
			AllowedRoutes: &gwapiv1.AllowedRoutes{
				Namespaces: &gwapiv1.RouteNamespaces{
					From: ptr.To(gwapiv1.NamespacesFromAll),
				},
			},
		}),
		WithGatewayReadyStatus(),
	)

	Expect(c.Create(ctx, customGateway)).To(Succeed())
	Expect(c.Status().Update(ctx, customGateway)).To(Succeed())

	route := HTTPRoute("custom-route", []HTTPRouteOption{
		InNamespace[*gwapiv1.HTTPRoute](nsName),
		WithParentRef(GatewayParentRef(gatewayRefName, nsName)),
		WithHTTPRouteRule(
			HTTPRouteRuleWithBackendAndTimeouts(backendRefName, 8000, "/", "0s", "0s"),
		),
	}...)

	// Create the HTTPRoute so we can make it ready
	Expect(c.Create(ctx, route)).To(Succeed())

	// Ensure the HTTPRoute becomes ready
	ensureHTTPRouteReady(ctx, c, route)

	httpRouteSpec := &route.Spec

	return httpRouteSpec
}

func ensureWorkloadDeploymentReady(ctx context.Context, c client.Client, llmSvc *v1alpha2.LLMInferenceService) {
	if envTest.UsingExistingCluster() {
		return
	}

	deployName := types.NamespacedName{
		Name:      kmeta.ChildName(llmSvc.GetName(), "-kserve"),
		Namespace: llmSvc.GetNamespace(),
	}

	Eventually(func(g Gomega, ctx context.Context) {
		dep := &appsv1.Deployment{}
		g.Expect(c.Get(ctx, deployName, dep)).To(Succeed())

		dep.Status.Conditions = []appsv1.DeploymentCondition{
			{
				Type:   appsv1.DeploymentAvailable,
				Status: corev1.ConditionTrue,
			},
		}
		g.Expect(c.Status().Update(ctx, dep)).To(Succeed())
	}).WithContext(ctx).Should(Succeed())
}

func setWorkloadDeploymentNotReady(ctx context.Context, c client.Client, llmSvc *v1alpha2.LLMInferenceService) {
	deployName := types.NamespacedName{
		Name:      kmeta.ChildName(llmSvc.GetName(), "-kserve"),
		Namespace: llmSvc.GetNamespace(),
	}

	Eventually(func(g Gomega, ctx context.Context) {
		dep := &appsv1.Deployment{}
		g.Expect(c.Get(ctx, deployName, dep)).To(Succeed())

		dep.Status.Conditions = []appsv1.DeploymentCondition{
			{
				Type:    appsv1.DeploymentAvailable,
				Status:  corev1.ConditionFalse,
				Reason:  "MinimumReplicasUnavailable",
				Message: "Deployment does not have minimum availability",
			},
		}
		g.Expect(c.Status().Update(ctx, dep)).To(Succeed())
	}).WithContext(ctx).Should(Succeed())
}

func findEvent(ctx context.Context, c client.Client, llmSvc *v1alpha2.LLMInferenceService, reason string) *corev1.Event {
	events := &corev1.EventList{}
	if err := c.List(ctx, events, client.InNamespace(llmSvc.GetNamespace())); err != nil {
		return nil
	}
	for i := range events.Items {
		ev := &events.Items[i]
		if ev.InvolvedObject.Kind == "LLMInferenceService" &&
			ev.InvolvedObject.Name == llmSvc.GetName() &&
			ev.Reason == reason {
			return ev
		}
	}
	return nil
}

// eventCount sums Count over the service's Events with this reason and a message
// containing messageSubstr. The recorder merges repeats of an identical Event into one
// object, so the number of objects does not change when an Event fires again.
func eventCount(ctx context.Context, c client.Client, llmSvc *v1alpha2.LLMInferenceService, reason, messageSubstr string) int32 {
	events := &corev1.EventList{}
	if err := c.List(ctx, events, client.InNamespace(llmSvc.GetNamespace())); err != nil {
		return 0
	}
	var count int32
	for _, ev := range events.Items {
		if ev.InvolvedObject.Kind == "LLMInferenceService" &&
			ev.InvolvedObject.Name == llmSvc.GetName() &&
			ev.Reason == reason &&
			strings.Contains(ev.Message, messageSubstr) {
			count += ev.Count
		}
	}
	return count
}

// serviceEvents lists the service's Events for failure messages.
func serviceEvents(ctx context.Context, c client.Client, llmSvc *v1alpha2.LLMInferenceService) string {
	events := &corev1.EventList{}
	if err := c.List(ctx, events, client.InNamespace(llmSvc.GetNamespace())); err != nil {
		return err.Error()
	}
	var lines []string
	for _, ev := range events.Items {
		if ev.InvolvedObject.Kind == "LLMInferenceService" && ev.InvolvedObject.Name == llmSvc.GetName() {
			lines = append(lines, fmt.Sprintf("%s %s x%d: %s", ev.Type, ev.Reason, ev.Count, ev.Message))
		}
	}
	return strings.Join(lines, "\n")
}

// forceObservedPass changes a spec field that no child resource reads, then waits for a
// pass that observed the new generation. A service without LoRA adapters ignores this
// annotation. PostProcessReconcile writes observedGeneration even when a pass fails
// early, so callers pass matchers for the status they rely on, checked in the same poll.
func forceObservedPass(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, statusMatchers ...gomegatypes.GomegaMatcher) {
	GinkgoHelper()
	Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &v1alpha2.LLMInferenceService{}
		if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
			return err
		}
		before := current.Generation
		if current.Spec.Annotations == nil {
			current.Spec.Annotations = map[string]string{}
		}
		current.Spec.Annotations[llmisvc.AnnotationLoRAModelRoutingStrategy] = string(llmisvc.LoRAModelRoutingStrategyExact)
		if err := envTest.Update(ctx, current); err != nil {
			return err
		}
		Expect(current.Generation).To(BeNumerically(">", before), "the spec change must bump the generation")
		return nil
	})).To(Succeed())

	expectGenerationObserved(ctx, llmSvc, statusMatchers...)
}

// expectGenerationObserved waits for status to report the service's current generation
// and to match statusMatchers, in one poll.
func expectGenerationObserved(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, statusMatchers ...gomegatypes.GomegaMatcher) {
	GinkgoHelper()
	Eventually(func(g Gomega, ctx context.Context) {
		current := &v1alpha2.LLMInferenceService{}
		g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
		g.Expect(current.Status.ObservedGeneration).To(Equal(current.Generation))
		g.Expect(current.Status).To(SatisfyAll(statusMatchers...))
	}).WithContext(ctx).Should(Succeed())
}

// llmSvcStatus reads the service's status, for polling it with status matchers:
// Eventually(llmSvcStatus).WithContext(ctx).WithArguments(llmSvc).Should(...).
func llmSvcStatus(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (v1alpha2.LLMInferenceServiceStatus, error) {
	current := &v1alpha2.LLMInferenceService{}
	err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)
	return current.Status, err
}

// volumeByName returns the named volume, or nil when the pod spec has none.
func volumeByName(volumes []corev1.Volume, name string) *corev1.Volume {
	for i := range volumes {
		if volumes[i].Name == name {
			return &volumes[i]
		}
	}
	return nil
}
