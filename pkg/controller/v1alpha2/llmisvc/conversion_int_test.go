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
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

var _ = Describe("LLMInferenceService status through v1alpha1", Ordered, ContinueOnFailure, func() {
	var (
		webhooksOnly *Client

		gateway = gwapiv1.ObjectReference{Group: "gateway.networking.k8s.io", Kind: "Gateway", Namespace: new(gwapiv1.Namespace("gateways")), Name: "public"}
		route   = gwapiv1.ObjectReference{Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Namespace: new(gwapiv1.Namespace("models")), Name: "opt-route"}
		pool    = gwapiv1.ObjectReference{Group: "inference.networking.k8s.io", Kind: "InferencePool", Namespace: new(gwapiv1.Namespace("models")), Name: "opt-pool"}
		epp     = gwapiv1.ObjectReference{Kind: "Service", Namespace: new(gwapiv1.Namespace("models")), Name: "opt-epp"}
		want    = v1alpha2.RouterStatus{
			Gateways: []v1alpha2.ObservedGateway{{
				ObjectReference: gateway,
				Listeners:       []gwapiv1.SectionName{"https"},
				HTTPRoutes:      []gwapiv1.ObjectReference{route},
			}},
			Scheduler: &v1alpha2.ObservedSchedulerStatus{
				InferencePool: &pool, Service: &epp,
				Features: &v1alpha2.SchedulerFeatures{FlowControl: v1alpha2.FlowControlEnabled},
			},
			Group: &v1alpha2.GroupStatus{Name: "canary", Members: []v1alpha2.GroupMemberStatus{{Name: "opt", Weight: 100}}},
		}
		workloads = &v1alpha2.WorkloadStatus{Primary: &v1alpha2.ObservedWorkloadStatus{
			TypedLocalObjectReference: corev1.TypedLocalObjectReference{Kind: "Deployment", Name: "opt"},
			ReadyReplicas:             new(int32(1)),
		}}
		applied = []v1alpha2.AppliedConfigRef{
			{Name: "base", Namespace: "models", Source: v1alpha2.AppliedConfigSourceUserRef},
		}
		addresses = []v1alpha2.SourcedAddress{{
			Addressable: duckv1.Addressable{URL: apis.HTTPS("opt.example.com")},
			Origin:      &gateway,
			Models:      []v1alpha2.ModelSourcedAddressStatus{{Name: "opt"}},
		}}
		annotations = map[string]string{"pinned": "config"}
	)

	// A running controller writes a lost status back before a spec can look.
	BeforeAll(func(ctx SpecContext) {
		webhooksOnly = NewEnvTest(WithWebhookManifests(
			filepath.Join(ProjectRoot(), "config", "webhook", "llmisvc", "manifests.yaml"))).
			WithWebhooks(SetupWebhooks).
			Start(context.Background())
		RequiredResources(ctx, webhooksOnly.Client, constants.KServeNamespace)
	})

	stored := func(ctx context.Context, key client.ObjectKey) *v1alpha2.LLMInferenceService {
		GinkgoHelper()
		llmSvc := &v1alpha2.LLMInferenceService{}
		Expect(webhooksOnly.Get(ctx, key, llmSvc)).To(Succeed())
		return llmSvc
	}

	// readV1Alpha1 stores a service with the expected status and reads it through v1alpha1.
	readV1Alpha1 := func(ctx context.Context) *v1alpha1.LLMInferenceService {
		GinkgoHelper()
		llmSvc := LLMInferenceService("opt",
			InNamespace[*v1alpha2.LLMInferenceService](NewTestNamespace(ctx, webhooksOnly).Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithManagedRoute(),
			WithManagedGateway(),
			WithManagedScheduler(),
		)
		key := client.ObjectKeyFromObject(llmSvc)
		Eventually(func() error {
			return webhooksOnly.Create(ctx, llmSvc)
		}).WithContext(ctx).Should(Succeed())
		llmSvc.Status.Router = want.DeepCopy()
		llmSvc.Status.Workloads = workloads.DeepCopy()
		llmSvc.Status.AppliedConfigRefs = applied
		llmSvc.Status.Addresses = addresses
		llmSvc.Status.Annotations = annotations
		Expect(webhooksOnly.Status().Update(ctx, llmSvc)).To(Succeed())
		Expect(stored(ctx, key).Status.Router).To(HaveValue(Equal(want)), "setup: the stored object has the router status")

		old := &v1alpha1.LLMInferenceService{}
		Expect(webhooksOnly.Get(ctx, key, old)).To(Succeed())
		return old
	}

	It("should show the router status in a read", func(ctx SpecContext) {
		Expect(readV1Alpha1(ctx).Status.Router).To(HaveValue(Equal(v1alpha1.RouterStatus{
			Gateways: []v1alpha1.ObservedGateway{{
				ObjectReference: gateway,
				Listeners:       []gwapiv1.SectionName{"https"},
				HTTPRoutes:      []gwapiv1.ObjectReference{route},
			}},
			Scheduler: &v1alpha1.ObservedSchedulerStatus{
				InferencePool: &pool, Service: &epp,
				Features: &v1alpha1.SchedulerFeatures{FlowControl: v1alpha1.FlowControlEnabled},
			},
			Group: &v1alpha1.GroupStatus{Name: "canary", Members: []v1alpha1.GroupMemberStatus{{Name: "opt", Weight: 100}}},
		})))
	})

	It("should keep the stored status on an update", func(ctx SpecContext) {
		old := readV1Alpha1(ctx)
		old.Labels = map[string]string{"updated-through": "v1alpha1"}
		Expect(webhooksOnly.Update(ctx, old)).To(Succeed())

		after := stored(ctx, client.ObjectKeyFromObject(old))
		Expect(after.Labels).To(HaveKeyWithValue("updated-through", "v1alpha1"))
		Expect(after.Status.Router).To(HaveValue(Equal(want)))
		Expect(after.Status.Workloads).To(Equal(workloads))
		Expect(after.Status.AppliedConfigRefs).To(Equal(applied))
		Expect(after.Status.Addresses).To(Equal(addresses))
		Expect(after.Status.Annotations).To(Equal(annotations))
	})

	It("should not write an object on an update without changes", func(ctx SpecContext) {
		old := readV1Alpha1(ctx)
		before := old.ResourceVersion
		Expect(webhooksOnly.Update(ctx, old)).To(Succeed())
		Expect(old.ResourceVersion).To(Equal(before))
	})

	It("should keep the stored status on a status write", func(ctx SpecContext) {
		old := readV1Alpha1(ctx)
		old.Status.URL = apis.HTTPS("written-through.v1alpha1")
		Expect(webhooksOnly.Status().Update(ctx, old)).To(Succeed())

		after := stored(ctx, client.ObjectKeyFromObject(old))
		Expect(after.Status.URL).To(Equal(apis.HTTPS("written-through.v1alpha1")))
		Expect(after.Status.Router).To(HaveValue(Equal(want)))
		Expect(after.Status.Workloads).To(Equal(workloads))
		Expect(after.Status.AppliedConfigRefs).To(Equal(applied))
		Expect(after.Status.Addresses).To(Equal(addresses))
		Expect(after.Status.Annotations).To(Equal(annotations))
	})

	It("should keep config references on a v1alpha1 label edit", func(ctx SpecContext) {
		ns := NewTestNamespace(ctx, webhooksOnly)
		config := LLMInferenceServiceConfig("base", InNamespace[*v1alpha2.LLMInferenceServiceConfig](ns.Name))
		Eventually(func() error {
			return webhooksOnly.Create(ctx, config)
		}).WithContext(ctx).Should(Succeed())
		refs := []v1alpha2.UntypedObjectReference{{Name: "opt", Namespace: gwapiv1.Namespace(ns.Name)}}
		config.Status.ReferencedBy = refs
		Expect(webhooksOnly.Status().Update(ctx, config)).To(Succeed())

		key := client.ObjectKeyFromObject(config)
		old := &v1alpha1.LLMInferenceServiceConfig{}
		Expect(webhooksOnly.Get(ctx, key, old)).To(Succeed())
		Expect(old.Status.ReferencedBy).To(ConsistOf(v1alpha1.UntypedObjectReference(refs[0])))
		old.Labels = map[string]string{"updated-through": "v1alpha1"}
		Expect(webhooksOnly.Update(ctx, old)).To(Succeed())

		after := &v1alpha2.LLMInferenceServiceConfig{}
		Expect(webhooksOnly.Get(ctx, key, after)).To(Succeed())
		Expect(after.Labels).To(HaveKeyWithValue("updated-through", "v1alpha1"))
		Expect(after.Status.ReferencedBy).To(Equal(refs))
	})
})
