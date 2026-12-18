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

package placement_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/placement"
)

var (
	onMI300X   = placement.NodeRequirement{NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI300X"}, Resources: resources("amd.com/gpu", "8")}
	onH100     = placement.NodeRequirement{NodeSelector: map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3"}, Resources: resources("nvidia.com/gpu", "8")}
	onMI250X   = placement.NodeRequirement{NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI250X"}}
	onIntelGPU = placement.NodeRequirement{Resources: resources("gpu.intel.com/xe", "1")}
	withRDMA   = placement.NodeRequirement{NodeSelector: map[string]string{"feature.node.kubernetes.io/rdma.available": "true"}}
	with192GB  = placement.NodeRequirement{NodeSelector: map[string]string{"amd.com/gpu.vram": "192G"}, Resources: resources("amd.com/gpu", "8")}
)

func TestMatcherMatchRole(t *testing.T) {
	tests := []struct {
		name             string
		alternatives     []placement.NodeRequirement
		wantFit          placement.Fit
		wantRequirement  int
		wantPools        []string
		wantMissingLabel []string
	}{
		{
			name:            "a role without requirements fits",
			alternatives:    nil,
			wantFit:         placement.FitCompatible,
			wantRequirement: -1,
		},
		{
			name:            "the first alternative that fits wins",
			alternatives:    []placement.NodeRequirement{onMI250X, onH100, onMI300X},
			wantFit:         placement.FitCompatible,
			wantRequirement: 1,
			wantPools:       []string{"h100"},
		},
		{
			name:            "alternatives that match no nodes make the role match none",
			alternatives:    []placement.NodeRequirement{onMI250X, onIntelGPU, {Resources: resources("amd.com/gpu", "16")}},
			wantFit:         placement.FitNoMatchingNodes,
			wantRequirement: -1,
		},
		{
			name:             "an unknown alternative makes the role unknown, with what any of them misses",
			alternatives:     []placement.NodeRequirement{withRDMA, onMI250X, with192GB},
			wantFit:          placement.FitUnknown,
			wantRequirement:  -1,
			wantMissingLabel: []string{"amd.com/gpu.vram", "feature.node.kubernetes.io/rdma.available"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := placement.NewMatcher(cluster())

			got, err := m.MatchRole(tt.alternatives)

			require.NoError(t, err)
			assert.Equal(t, tt.wantFit, got.Fit)
			assert.Equal(t, tt.wantRequirement, got.Requirement)
			assert.Equal(t, tt.wantPools, pools(m, got.Result))
			assert.Equal(t, tt.wantMissingLabel, got.MissingLabels)
		})
	}
}

func TestMatcherMatchRoleWithoutNodes(t *testing.T) {
	m := placement.NewMatcher(nil)

	noRequirements, err := m.MatchRole(nil)
	require.NoError(t, err)
	emptyAlternative, err := m.MatchRole([]placement.NodeRequirement{{}})
	require.NoError(t, err)

	assert.Equal(t, placement.FitCompatible, noRequirements.Fit, "a role without requirements fits even without nodes")
	assert.Equal(t, placement.FitUnknown, emptyAlternative.Fit, "an empty alternative needs a node")
}

func TestMatcherMatchRoles(t *testing.T) {
	m := placement.NewMatcher(cluster())

	got, err := m.MatchRoles(map[string][]placement.NodeRequirement{
		"main":    {onMI300X},
		"prefill": {onMI250X, onH100},
	})

	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, placement.FitCompatible, got["main"].Fit)
	assert.Equal(t, 0, got["main"].Requirement)
	assert.Equal(t, placement.FitCompatible, got["prefill"].Fit)
	assert.Equal(t, 1, got["prefill"].Requirement)
}

func TestMatcherMatchRolesNamesTheInvalidRequirement(t *testing.T) {
	m := placement.NewMatcher(cluster())
	invalid := placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{
		{Key: "nvidia.com/gpu.memory", Operator: corev1.NodeSelectorOpLt},
	}}

	_, err := m.MatchRoles(map[string][]placement.NodeRequirement{
		"main":          {onMI300X},
		"prefillWorker": {onMI250X, invalid},
	})

	require.ErrorContains(t, err, "role prefillWorker: requirement 1: invalid matchExpressions")
}

func TestCombineRoles(t *testing.T) {
	compatible := placement.RoleResult{Result: placement.Result{Fit: placement.FitCompatible}}
	noMatch := placement.RoleResult{Result: placement.Result{Fit: placement.FitNoMatchingNodes}}
	unknown := placement.RoleResult{Result: placement.Result{Fit: placement.FitUnknown}}

	tests := []struct {
		name    string
		results map[string]placement.RoleResult
		want    placement.Fit
	}{
		{
			name:    "no roles",
			results: nil,
			want:    placement.FitCompatible,
		},
		{
			name:    "every role fits",
			results: map[string]placement.RoleResult{"main": compatible, "prefill": compatible},
			want:    placement.FitCompatible,
		},
		{
			name:    "a role that can't fit outweighs one that might",
			results: map[string]placement.RoleResult{"main": unknown, "prefill": noMatch},
			want:    placement.FitNoMatchingNodes,
		},
		{
			name:    "an unknown role leaves the candidate unknown",
			results: map[string]placement.RoleResult{"main": compatible, "worker": unknown},
			want:    placement.FitUnknown,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, placement.CombineRoles(tt.results))
		})
	}
}
