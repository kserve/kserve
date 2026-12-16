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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

var _ = Describe("LLMInferenceServiceConfig selection block", func() {
	fourMI300X := []v1alpha2.PlacementRequirement{{
		Node: &v1alpha2.NodeRequirement{
			Resources:    corev1.ResourceList{"amd.com/gpu": resource.MustParse("4")},
			NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI300X"},
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key:      "amd.com/gpu.vram",
				Operator: corev1.NodeSelectorOpGt,
				Values:   []string{"190"},
			}},
		},
	}}

	labeledMI300X := []v1alpha2.LabeledPlacementRequirement{{
		Labels:               map[string]string{"example.com/gpu.product": "mi300x"},
		PlacementRequirement: fourMI300X[0],
	}}

	It("should merge a config that carries selection into a service that names it", func(ctx SpecContext) {
		// given - a config with requirements for every role and an override per role
		testNs := NewTestNamespace(ctx, envTest)
		selection := &v1alpha2.SelectionSpec{
			Requirements: labeledMI300X,
			Roles: &v1alpha2.RoleRequirements{
				Decode:  &v1alpha2.RoleRequirement{Worker: &v1alpha2.WorkerRequirement{Requirements: fourMI300X}},
				Prefill: &v1alpha2.RoleRequirement{Requirements: fourMI300X},
			},
		}
		cfg := LLMInferenceServiceConfig("llama-mi300x",
			InNamespace[*v1alpha2.LLMInferenceServiceConfig](testNs.Name),
			WithConfigSelection(selection),
		)
		// Written as v1alpha1, so the v1alpha1 config webhook and schema accept the
		// block too, and the read below goes through the conversion webhook.
		v1alpha1Cfg := &v1alpha1.LLMInferenceServiceConfig{}
		Expect(v1alpha1Cfg.ConvertFrom(cfg)).To(Succeed())
		Expect(envTest.Create(ctx, v1alpha1Cfg)).To(Succeed())

		stored := &v1alpha2.LLMInferenceServiceConfig{}
		Expect(envTest.Get(ctx, client.ObjectKeyFromObject(cfg), stored)).To(Succeed())
		Expect(stored.Spec.Selection).To(Equal(selection))

		llmSvc := LLMInferenceService("test-llm-selection",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithModelName("facebook/opt-125m"),
			WithBaseRefs(corev1.LocalObjectReference{Name: cfg.Name}),
		)

		// when
		Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
		defer func() {
			testNs.DeleteAndWait(ctx, llmSvc)
		}()

		// then - the merged spec passes validation as an LLMInferenceService, which
		// it wouldn't with the config's selection still in it
		Eventually(func(g Gomega, ctx context.Context) {
			current := &v1alpha2.LLMInferenceService{}
			g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
			g.Expect(current.Status).To(HaveCondition(string(v1alpha2.PresetsCombined), "True"))
		}).WithContext(ctx).Should(Succeed())
	})

	It("should reject selection on a service", func(ctx SpecContext) {
		testNs := NewTestNamespace(ctx, envTest)
		llmSvc := LLMInferenceService("test-llm-own-selection",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithModelName("facebook/opt-125m"),
		)
		llmSvc.Spec.Selection = &v1alpha2.SelectionSpec{Requirements: labeledMI300X}

		err := envTest.Create(ctx, llmSvc)

		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err).To(MatchError(ContainSubstring("spec.selection: Forbidden")))
	})
})
