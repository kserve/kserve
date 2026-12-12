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
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
)

var _ = Describe("Scheduler flow control status", func() {
	const (
		gateOnConfig = `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
featureGates: [flowControl]
plugins:
- type: queue-scorer
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
`
		gateOffConfig = `
apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: queue-scorer
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
`
		configMapName = "flow-control-config"
	)

	withSchedulerMainArgs := func(args ...string) LLMInferenceServiceOption {
		return func(llmSvc *v1alpha2.LLMInferenceService) {
			llmSvc.Spec.Router.Scheduler.Template = &corev1.PodSpec{
				Containers: []corev1.Container{{Name: "main", Args: args}},
			}
		}
	}

	createService := func(ctx context.Context, opts ...LLMInferenceServiceOption) *v1alpha2.LLMInferenceService {
		testNs := NewTestNamespace(ctx, envTest)
		cm := SchedulerConfigMap(configMapName, testNs.Name, gateOnConfig)
		Expect(envTest.Client.Create(ctx, cm)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			Expect(envTest.Delete(ctx, cm)).To(Succeed())
		})

		llmSvc := LLMInferenceService("test-flow-control-status", append([]LLMInferenceServiceOption{
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithReplicas(1),
			WithManagedScheduler(),
		}, opts...)...)
		Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			testNs.DeleteAndWait(ctx, llmSvc)
		})
		return llmSvc
	}

	flowControl := func(g Gomega, ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) v1alpha2.FlowControlState {
		current := &v1alpha2.LLMInferenceService{}
		g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
		g.Expect(current).To(HaveField("Status.Router.Scheduler.Features", Not(BeNil())))
		return current.Status.Router.Scheduler.Features.FlowControl
	}

	DescribeTable("reports the flowControl gate of the scheduler Deployment",
		func(ctx SpecContext, want v1alpha2.FlowControlState, opts ...LLMInferenceServiceOption) {
			llmSvc := createService(ctx, opts...)

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(flowControl(g, ctx, llmSvc)).To(Equal(want))
			}).WithContext(ctx).Should(Succeed())
		},
		Entry("default config", v1alpha2.FlowControlDisabled),
		Entry("inline config with the gate", v1alpha2.FlowControlEnabled, WithSchedulerConfigInline(gateOnConfig)),
		Entry("ConfigMap config with the gate", v1alpha2.FlowControlEnabled, WithSchedulerConfigRef(configMapName, "")),
		Entry("flag turning off the config gate", v1alpha2.FlowControlDisabled,
			WithSchedulerConfigInline(gateOnConfig), withSchedulerMainArgs("--feature-gates=flowControl=false")),
		Entry("flag setting the gate", v1alpha2.FlowControlEnabled, withSchedulerMainArgs("--feature-gates=flowControl")),
		Entry("flag from an env variable", v1alpha2.FlowControlUnknown, withSchedulerMainArgs("--feature-gates=$(EPP_FEATURE_GATES)")),
	)

	It("reports a gate change in the first status written for its generation", func(ctx SpecContext) {
		// given
		llmSvc := createService(ctx, WithSchedulerConfigInline(gateOnConfig))
		Eventually(func(g Gomega, ctx context.Context) {
			g.Expect(flowControl(g, ctx, llmSvc)).To(Equal(v1alpha2.FlowControlEnabled))
		}).WithContext(ctx).Should(Succeed())

		// A watch delivers every written revision, also one the next reconcile overwrites.
		watcher, err := client.NewWithWatch(envTest.Config, client.Options{Scheme: envTest.Client.Scheme()})
		Expect(err).ToNot(HaveOccurred())
		events, err := watcher.Watch(ctx, &v1alpha2.LLMInferenceServiceList{}, client.InNamespace(llmSvc.Namespace))
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(events.Stop)

		// when
		var generation int64
		Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current := &v1alpha2.LLMInferenceService{}
			if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
				return err
			}
			WithSchedulerConfigInline(gateOffConfig)(current)
			err := envTest.Update(ctx, current)
			generation = current.Generation
			return err
		})).To(Succeed())

		// then
		var reported *v1alpha2.LLMInferenceService
		Eventually(func(g Gomega) {
			for reported == nil {
				select {
				case event, open := <-events.ResultChan():
					g.Expect(open).To(BeTrue(), "watch closed")
					if !open {
						return
					}
					if svc, ok := event.Object.(*v1alpha2.LLMInferenceService); ok && svc.Status.ObservedGeneration == generation {
						reported = svc
					}
				default:
					g.Expect(reported).ToNot(BeNil(), "no status written for generation %d yet", generation)
					return
				}
			}
		}).WithContext(ctx).Should(Succeed())
		Expect(reported).To(HaveField("Status.Router.Scheduler.Features.FlowControl", v1alpha2.FlowControlDisabled))
	})
})
