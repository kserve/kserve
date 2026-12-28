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

package crdvalidation_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	hpaNameMessage          = "horizontalPodAutoscalerConfig.name must not be set; the controller manages the HPA name"
	scalingModifiersMessage = "scalingModifiers must not be set; WVA controls the scaling metric formula and logic"
)

var _ = Describe("KEDA scaling CRD validation", func() {
	const ns = "keda-crd-validation"

	BeforeEach(func(ctx SpecContext) {
		Expect(envTest.Client.Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: ns},
		})).To(Or(Succeed(), MatchError(ContainSubstring("already exists"))))
	})

	DescribeTable("keda.advanced",
		func(ctx SpecContext, version, kind, path, name string, advanced map[string]any, wantErr string) {
			keda := map[string]any{"advanced": advanced}
			scaling := map[string]any{"maxReplicas": int64(3)}
			if path == "wva" {
				scaling["wva"] = map[string]any{"keda": keda}
			} else {
				keda["triggers"] = []any{map[string]any{
					"type":     "prometheus",
					"metadata": map[string]any{"serverAddress": "http://prometheus:9090", "query": "sum(up)", "threshold": "4"},
				}}
				scaling["keda"] = keda
			}

			obj := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "serving.kserve.io/" + version,
				"kind":       kind,
				"metadata": map[string]any{
					"name":      strings.ToLower(kind + "-" + version + "-" + path + "-" + name),
					"namespace": ns,
				},
				"spec": map[string]any{
					"model":   map[string]any{"uri": "gs://dummy"},
					"scaling": scaling,
				},
			}}

			err := envTest.Create(ctx, obj)
			if wantErr != "" {
				Expect(err).To(MatchError(ContainSubstring(wantErr)))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func(ctx SpecContext) {
				Expect(envTest.Client.Delete(ctx, obj)).To(Succeed())
			})
		},
		func(version, kind, path, name string, _ map[string]any, _ string) string {
			return strings.Join([]string{version, kind, path, name}, " ")
		},
		Entry(nil, "v1alpha2", "LLMInferenceService", "keda", "hpa-behavior", hpaBehavior, ""),
		Entry(nil, "v1alpha2", "LLMInferenceService", "wva", "hpa-behavior", hpaBehavior, ""),
		Entry(nil, "v1alpha2", "LLMInferenceServiceConfig", "keda", "hpa-behavior", hpaBehavior, ""),
		Entry(nil, "v1alpha2", "LLMInferenceServiceConfig", "wva", "hpa-behavior", hpaBehavior, ""),
		Entry(nil, "v1alpha1", "LLMInferenceService", "keda", "hpa-behavior", hpaBehavior, ""),
		Entry(nil, "v1alpha1", "LLMInferenceService", "wva", "hpa-behavior", hpaBehavior, ""),
		Entry(nil, "v1alpha1", "LLMInferenceServiceConfig", "keda", "hpa-behavior", hpaBehavior, ""),
		Entry(nil, "v1alpha1", "LLMInferenceServiceConfig", "wva", "hpa-behavior", hpaBehavior, ""),
		// Typed Go clients always send scalingModifiers, as an empty object when unset.
		Entry(nil, "v1alpha2", "LLMInferenceService", "wva", "empty-modifiers", withEmptyModifiers, ""),
		// name: "" was the only way to set behavior before the rule guarded an absent name.
		Entry(nil, "v1alpha2", "LLMInferenceService", "keda", "hpa-empty-name", hpaEmptyName, ""),
		Entry(nil, "v1alpha1", "LLMInferenceService", "keda", "hpa-empty-name", hpaEmptyName, ""),
		Entry(nil, "v1alpha2", "LLMInferenceService", "keda", "hpa-name", hpaName, hpaNameMessage),
		Entry(nil, "v1alpha1", "LLMInferenceService", "keda", "hpa-name", hpaName, hpaNameMessage),
		Entry(nil, "v1alpha2", "LLMInferenceService", "wva", "formula", withFormula, scalingModifiersMessage),
		Entry(nil, "v1alpha1", "LLMInferenceService", "wva", "formula", withFormula, scalingModifiersMessage),
	)
})

var (
	behavior = map[string]any{
		"scaleDown": map[string]any{"stabilizationWindowSeconds": int64(30)},
	}
	hpaBehavior        = map[string]any{"horizontalPodAutoscalerConfig": map[string]any{"behavior": behavior}}
	hpaEmptyName       = map[string]any{"horizontalPodAutoscalerConfig": map[string]any{"name": "", "behavior": behavior}}
	hpaName            = map[string]any{"horizontalPodAutoscalerConfig": map[string]any{"name": "user-hpa"}}
	withEmptyModifiers = map[string]any{"horizontalPodAutoscalerConfig": map[string]any{"behavior": behavior}, "scalingModifiers": map[string]any{}}
	withFormula        = map[string]any{"scalingModifiers": map[string]any{"formula": "wva_desired_replicas"}}
)
