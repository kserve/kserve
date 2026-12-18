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

package v1alpha1

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The v1alpha1 validator keeps its own checklist, so the shared selection check
// must be wired here explicitly.
func TestConfigValidatorRejectsInvalidSelection_V1Alpha1(t *testing.T) {
	config := &LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "mi300x-profile", Namespace: "default"},
		Spec: LLMInferenceServiceSpec{Selection: &SelectionSpec{Roles: &RoleRequirements{Prefill: &RoleRequirement{
			Worker: &WorkerRequirement{Requirements: []PlacementRequirement{{
				Node: &NodeRequirement{NodeSelector: map[string]string{corev1.LabelHostname: "node-1"}},
			}}},
		}}}},
	}

	_, err := (&LLMInferenceServiceConfigValidator{}).ValidateCreate(t.Context(), config)

	require.ErrorContains(t, err, "spec.selection.roles.prefill.worker.requirements[0].node.nodeSelector")
}
