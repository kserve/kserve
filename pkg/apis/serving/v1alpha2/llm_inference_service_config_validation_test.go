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

package v1alpha2

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
)

// Adapters declared in an LLMInferenceServiceConfig are merged into the service spec
// and reach the controller unchanged. LLMInferenceServiceValidator only ever sees the
// unmerged service, so the config validator is the only place they can be caught.
func TestValidateLoRAAdaptersFromConfig(t *testing.T) {
	t.Parallel()

	validator := &LLMInferenceServiceConfigValidator{}

	makeConfig := func(modelName *string, adapters ...LLMModelSpec) *LLMInferenceServiceConfig {
		return &LLMInferenceServiceConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "preset", Namespace: "default"},
			Spec: LLMInferenceServiceSpec{
				Model: LLMModelSpec{
					URI:  apis.URL{Scheme: "hf", Host: "base-model"},
					Name: modelName,
					LoRA: &LoRASpec{Adapters: adapters},
				},
			},
		}
	}
	adapter := func(name, host string) LLMModelSpec {
		return LLMModelSpec{URI: apis.URL{Scheme: "hf", Host: host}, Name: ptr.To(name)}
	}

	t.Run("no lora", func(t *testing.T) {
		t.Parallel()
		config := makeConfig(nil)
		config.Spec.Model.LoRA = nil
		require.NoError(t, validator.validate(t.Context(), config))
	})

	t.Run("valid adapters", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, validator.validate(t.Context(),
			makeConfig(nil, adapter("adapter-1", "a1"), adapter("adapter-2", "a2"))))
	})

	t.Run("duplicate adapter names", func(t *testing.T) {
		t.Parallel()
		err := validator.validate(t.Context(),
			makeConfig(nil, adapter("dup", "a1"), adapter("dup", "a2")))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.model.lora.adapters[1].name")
	})

	t.Run("adapter name missing", func(t *testing.T) {
		t.Parallel()
		err := validator.validate(t.Context(),
			makeConfig(nil, LLMModelSpec{URI: apis.URL{Scheme: "hf", Host: "a1"}}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.model.lora.adapters[0].name")
	})

	t.Run("adapter name is path traversal", func(t *testing.T) {
		t.Parallel()
		err := validator.validate(t.Context(), makeConfig(nil, adapter("..", "a1")))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.model.lora.adapters[0].name")
	})

	t.Run("maxRank bound", func(t *testing.T) {
		t.Parallel()
		config := makeConfig(nil, adapter("adapter-1", "a1"))
		config.Spec.Model.LoRA.MaxRank = ptr.To(int32(0))
		err := validator.validate(t.Context(), config)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.model.lora.maxRank")
	})

	// The base model name is supplied by the LLMInferenceService at merge time. A config
	// that does not set one must not have its own object name stand in, or an adapter
	// legitimately named after the preset would be rejected.
	t.Run("adapter named after the config object is allowed", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, validator.validate(t.Context(), makeConfig(nil, adapter("preset", "a1"))))
	})

	t.Run("adapter colliding with an explicit base model name is rejected", func(t *testing.T) {
		t.Parallel()
		err := validator.validate(t.Context(), makeConfig(ptr.To("base"), adapter("base", "a1")))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.model.lora.adapters[0].name")
	})
}

// A config may carry selection, whatever else it sets: an add-on has no model and
// no template, and still constrains the pods of the services it is merged into.
func TestConfigValidatorAcceptsSelection(t *testing.T) {
	validator := &LLMInferenceServiceConfigValidator{}
	fourMI300X := []PlacementRequirement{{
		Node: &NodeRequirement{
			Resources:    corev1.ResourceList{"amd.com/gpu": resource.MustParse("4")},
			NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI300X"},
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key:      "amd.com/gpu.vram",
				Operator: corev1.NodeSelectorOpGt,
				Values:   []string{"190"},
			}},
		},
	}}
	labeledMI300X := []LabeledPlacementRequirement{{
		Labels:               map[string]string{"example.com/gpu.product": "mi300x"},
		PlacementRequirement: fourMI300X[0],
	}}

	for _, tt := range []struct {
		name      string
		selection *SelectionSpec
	}{
		{name: "requirements for every role", selection: &SelectionSpec{Requirements: labeledMI300X}},
		{
			name: "role overrides on a config that sets no prefill",
			selection: &SelectionSpec{Roles: &RoleRequirements{
				Decode:  &RoleRequirement{Requirements: fourMI300X, Worker: &WorkerRequirement{Requirements: fourMI300X}},
				Prefill: &RoleRequirement{Requirements: fourMI300X},
			}},
		},
		{name: "no requirements", selection: &SelectionSpec{}},
		{
			name: "fractional native resource",
			selection: &SelectionSpec{Requirements: []LabeledPlacementRequirement{{PlacementRequirement: PlacementRequirement{
				Node: &NodeRequirement{Resources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}},
			}}}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := &LLMInferenceServiceConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "mi300x-profile", Namespace: "default"},
				Spec:       LLMInferenceServiceSpec{Selection: tt.selection},
			}

			_, err := validator.ValidateCreate(t.Context(), config)

			require.NoError(t, err)
		})
	}
}

func TestConfigValidatorRejectsInvalidSelection(t *testing.T) {
	validator := &LLMInferenceServiceConfigValidator{}
	topLevel := func(node NodeRequirement) []LabeledPlacementRequirement {
		return []LabeledPlacementRequirement{{PlacementRequirement: PlacementRequirement{Node: &node}}}
	}
	requirements := func(node NodeRequirement) []PlacementRequirement {
		return []PlacementRequirement{{Node: &node}}
	}
	onHostname := NodeRequirement{NodeSelector: map[string]string{corev1.LabelHostname: "node-1"}}

	for _, tt := range []struct {
		name      string
		selection SelectionSpec
		path      string
	}{
		{
			name:      "invalid entry label",
			selection: SelectionSpec{Requirements: []LabeledPlacementRequirement{{Labels: map[string]string{"example.com/gpu": "MI300X 192GB"}, PlacementRequirement: PlacementRequirement{Node: &NodeRequirement{}}}}},
			path:      "spec.selection.requirements[0].labels",
		},
		{
			name:      "invalid node selector label",
			selection: SelectionSpec{Requirements: topLevel(NodeRequirement{NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI300X 192GB"}})},
			path:      "spec.selection.requirements[0].node.nodeSelector",
		},
		{
			name:      "hostname in node selector",
			selection: SelectionSpec{Requirements: topLevel(onHostname)},
			path:      "spec.selection.requirements[0].node.nodeSelector[kubernetes.io/hostname]",
		},
		{
			name:      "negative resource",
			selection: SelectionSpec{Requirements: topLevel(NodeRequirement{Resources: corev1.ResourceList{"amd.com/gpu": resource.MustParse("-4")}})},
			path:      "spec.selection.requirements[0].node.resources[amd.com/gpu]",
		},
		{
			name:      "fractional extended resource",
			selection: SelectionSpec{Requirements: topLevel(NodeRequirement{Resources: corev1.ResourceList{"amd.com/gpu": resource.MustParse("500m")}})},
			path:      "spec.selection.requirements[0].node.resources[amd.com/gpu]",
		},
		{
			name:      "invalid resource name",
			selection: SelectionSpec{Requirements: topLevel(NodeRequirement{Resources: corev1.ResourceList{"amd gpu": resource.MustParse("4")}})},
			path:      "spec.selection.requirements[0].node.resources[amd gpu]",
		},
		{
			name: "match expression that doesn't parse",
			selection: SelectionSpec{Requirements: topLevel(NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{
				{Key: "amd.com/gpu.product-name", Operator: corev1.NodeSelectorOpIn, Values: []string{"MI300X"}},
				{Key: "amd.com/gpu.vram", Operator: corev1.NodeSelectorOpGt, Values: []string{"192GB"}},
			}})},
			path: "spec.selection.requirements[0].node.matchExpressions[1]",
		},
		{
			name: "hostname in match expression",
			selection: SelectionSpec{Requirements: topLevel(NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{
				{Key: "amd.com/gpu.vram", Operator: corev1.NodeSelectorOpExists},
				{Key: corev1.LabelHostname, Operator: corev1.NodeSelectorOpNotIn, Values: []string{"node-1"}},
			}})},
			path: "spec.selection.requirements[0].node.matchExpressions[1].key",
		},
		{
			name:      "decode override",
			selection: SelectionSpec{Roles: &RoleRequirements{Decode: &RoleRequirement{Requirements: requirements(onHostname)}}},
			path:      "spec.selection.roles.decode.requirements[0].node.nodeSelector",
		},
		{
			name:      "decode worker override",
			selection: SelectionSpec{Roles: &RoleRequirements{Decode: &RoleRequirement{Worker: &WorkerRequirement{Requirements: requirements(onHostname)}}}},
			path:      "spec.selection.roles.decode.worker.requirements[0].node.nodeSelector",
		},
		{
			name:      "prefill override",
			selection: SelectionSpec{Roles: &RoleRequirements{Prefill: &RoleRequirement{Requirements: requirements(onHostname)}}},
			path:      "spec.selection.roles.prefill.requirements[0].node.nodeSelector",
		},
		{
			name:      "prefill worker override",
			selection: SelectionSpec{Roles: &RoleRequirements{Prefill: &RoleRequirement{Worker: &WorkerRequirement{Requirements: requirements(onHostname)}}}},
			path:      "spec.selection.roles.prefill.worker.requirements[0].node.nodeSelector",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := &LLMInferenceServiceConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "mi300x-profile", Namespace: "default"},
				Spec:       LLMInferenceServiceSpec{Selection: &tt.selection},
			}

			_, err := validator.ValidateCreate(t.Context(), config)

			require.ErrorContains(t, err, tt.path)
		})
	}
}
