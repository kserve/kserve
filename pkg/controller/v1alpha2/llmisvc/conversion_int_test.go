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
	"knative.dev/pkg/apis"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

var _ = Describe("LLMInferenceService router status through v1alpha1", Ordered, ContinueOnFailure, func() {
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
			Scheduler: &v1alpha2.ObservedSchedulerStatus{InferencePool: &pool, Service: &epp},
		}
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

	// readV1Alpha1 stores a service with the wanted router status and reads it through v1alpha1.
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
			Scheduler: &v1alpha1.ObservedSchedulerStatus{InferencePool: &pool, Service: &epp},
		})))
	})

	It("should keep the stored router status on an update", func(ctx SpecContext) {
		old := readV1Alpha1(ctx)
		old.Labels = map[string]string{"updated-through": "v1alpha1"}
		Expect(webhooksOnly.Update(ctx, old)).To(Succeed())

		after := stored(ctx, client.ObjectKeyFromObject(old))
		Expect(after.Labels).To(HaveKeyWithValue("updated-through", "v1alpha1"))
		Expect(after.Status.Router).To(HaveValue(Equal(want)))
	})

	It("should keep the stored router status on a status write", func(ctx SpecContext) {
		old := readV1Alpha1(ctx)
		old.Status.URL = apis.HTTPS("written-through.v1alpha1")
		Expect(webhooksOnly.Status().Update(ctx, old)).To(Succeed())

		after := stored(ctx, client.ObjectKeyFromObject(old))
		Expect(after.Status.URL).To(Equal(apis.HTTPS("written-through.v1alpha1")))
		Expect(after.Status.Router).To(HaveValue(Equal(want)))
	})
})
