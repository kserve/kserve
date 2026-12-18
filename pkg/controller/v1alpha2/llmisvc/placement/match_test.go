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
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/placement"
)

// cluster has two MI300X nodes that differ only in allocatable memory, so they
// are two shapes, an H100 node and a CPU node. The pool label names each shape
// in expectations.
func cluster() []corev1.Node {
	return []corev1.Node{
		node("mi300x-a", map[string]string{"pool": "mi300x", "amd.com/gpu.product-name": "MI300X"},
			map[string]string{"amd.com/gpu": "8", "cpu": "192", "memory": "2Ti"}),
		node("mi300x-b", map[string]string{"pool": "mi300x", "amd.com/gpu.product-name": "MI300X"},
			map[string]string{"amd.com/gpu": "8", "cpu": "192", "memory": "2049Gi"}),
		node("h100-a", map[string]string{
			"pool":                   "h100",
			"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3",
			"nvidia.com/gpu.memory":  "81559",
		}, map[string]string{"nvidia.com/gpu": "8", "cpu": "96", "memory": "1Ti"}),
		node("cpu-a", map[string]string{"pool": "cpu"}, map[string]string{"cpu": "64", "memory": "256Gi"}),
	}
}

func pools(m *placement.Matcher, result placement.Result) []string {
	if len(result.Shapes) == 0 {
		return nil
	}
	out := make([]string, 0, len(result.Shapes))
	for _, i := range result.Shapes {
		out = append(out, m.Shapes()[i].Labels["pool"])
	}
	slices.Sort(out)
	return out
}

func resources(pairs ...string) corev1.ResourceList {
	list := corev1.ResourceList{}
	for i := 0; i+1 < len(pairs); i += 2 {
		list[corev1.ResourceName(pairs[i])] = resource.MustParse(pairs[i+1])
	}
	return list
}

func TestMatcherMatch(t *testing.T) {
	h100Variants := corev1.NodeSelectorRequirement{
		Key:      "nvidia.com/gpu.product",
		Operator: corev1.NodeSelectorOpIn,
		Values:   []string{"NVIDIA-H100-80GB-HBM3", "NVIDIA-H100-NVL"},
	}
	memoryAbove := func(mib string) corev1.NodeSelectorRequirement {
		return corev1.NodeSelectorRequirement{Key: "nvidia.com/gpu.memory", Operator: corev1.NodeSelectorOpGt, Values: []string{mib}}
	}

	tests := []struct {
		name             string
		req              placement.NodeRequirement
		wantFit          placement.Fit
		wantPools        []string
		wantMissingLabel []string
	}{
		{
			name:      "an empty requirement matches every shape",
			req:       placement.NodeRequirement{},
			wantFit:   placement.FitCompatible,
			wantPools: []string{"cpu", "h100", "mi300x", "mi300x"},
		},
		{
			name: "labels and resources on the same node",
			req: placement.NodeRequirement{
				NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI300X"},
				Resources:    resources("amd.com/gpu", "4"),
			},
			wantFit:   placement.FitCompatible,
			wantPools: []string{"mi300x", "mi300x"},
		},
		{
			name: "more devices than any node has",
			req: placement.NodeRequirement{
				NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI300X"},
				Resources:    resources("amd.com/gpu", "16"),
			},
			wantFit: placement.FitNoMatchingNodes,
		},
		{
			name:    "a published label with another value",
			req:     placement.NodeRequirement{NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI250X"}},
			wantFit: placement.FitNoMatchingNodes,
		},
		{
			name:    "labels on one shape and resources on another don't add up",
			req:     placement.NodeRequirement{NodeSelector: map[string]string{"pool": "h100"}, Resources: resources("amd.com/gpu", "1")},
			wantFit: placement.FitNoMatchingNodes,
		},
		{
			name:      "an In and a Gt expression in one affinity term",
			req:       placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{h100Variants, memoryAbove("80000")}},
			wantFit:   placement.FitCompatible,
			wantPools: []string{"h100"},
		},
		{
			name:    "a Gt expression above every node's value",
			req:     placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{h100Variants, memoryAbove("90000")}},
			wantFit: placement.FitNoMatchingNodes,
		},
		{
			name: "memory that only one of the MI300X shapes has",
			req: placement.NodeRequirement{
				NodeSelector: map[string]string{"pool": "mi300x"},
				Resources:    resources("memory", "2049Gi"),
			},
			wantFit:   placement.FitCompatible,
			wantPools: []string{"mi300x"},
		},
		{
			name:      "a zero request needs nothing published",
			req:       placement.NodeRequirement{NodeSelector: map[string]string{"pool": "cpu"}, Resources: resources("gpu.intel.com/xe", "0")},
			wantFit:   placement.FitCompatible,
			wantPools: []string{"cpu"},
		},
		{
			name:      "a fractional CPU request",
			req:       placement.NodeRequirement{Resources: resources("cpu", "500m")},
			wantFit:   placement.FitCompatible,
			wantPools: []string{"cpu", "h100", "mi300x", "mi300x"},
		},
		{
			name:             "a label no node publishes is unknown, not a mismatch",
			req:              placement.NodeRequirement{NodeSelector: map[string]string{"amd.com/gpu.vram": "192G"}},
			wantFit:          placement.FitUnknown,
			wantMissingLabel: []string{"amd.com/gpu.vram"},
		},
		{
			name: "an expression on a label no node publishes is unknown",
			req: placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{
				{Key: "feature.node.kubernetes.io/rdma.available", Operator: corev1.NodeSelectorOpExists},
			}},
			wantFit:          placement.FitUnknown,
			wantMissingLabel: []string{"feature.node.kubernetes.io/rdma.available"},
		},
		{
			name: "a label no node publishes, on nodes with the resources, is unknown",
			req: placement.NodeRequirement{
				NodeSelector: map[string]string{"amd.com/gpu.vram": "192G"},
				Resources:    resources("amd.com/gpu", "8"),
			},
			wantFit:          placement.FitUnknown,
			wantMissingLabel: []string{"amd.com/gpu.vram"},
		},
		{
			name: "a published label with another value is a mismatch, even with a label no node publishes",
			req: placement.NodeRequirement{
				NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI325X", "amd.com/gpu.vram": "256G"},
				Resources:    resources("amd.com/gpu", "8"),
			},
			wantFit: placement.FitNoMatchingNodes,
		},
		{
			name: "labels and resources on different shapes are a mismatch, even with a label no node publishes",
			req: placement.NodeRequirement{
				NodeSelector: map[string]string{"pool": "h100"},
				MatchExpressions: []corev1.NodeSelectorRequirement{
					{Key: "feature.node.kubernetes.io/rdma.available", Operator: corev1.NodeSelectorOpExists},
				},
				Resources: resources("amd.com/gpu", "1"),
			},
			wantFit: placement.FitNoMatchingNodes,
		},
		{
			name:    "a resource no node has is a mismatch, not unknown",
			req:     placement.NodeRequirement{Resources: resources("gpu.intel.com/xe", "1")},
			wantFit: placement.FitNoMatchingNodes,
		},
		{
			name: "another vendor's labels and resources are a mismatch, not unknown",
			req: placement.NodeRequirement{
				NodeSelector: map[string]string{"gpu.intel.com/product": "Max-1550"},
				Resources:    resources("gpu.intel.com/xe", "1"),
			},
			wantFit: placement.FitNoMatchingNodes,
		},
		{
			name: "NotIn and DoesNotExist hold where the label is missing",
			req: placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{
				{Key: "example.com/reserved", Operator: corev1.NodeSelectorOpDoesNotExist},
				{Key: "example.com/tier", Operator: corev1.NodeSelectorOpNotIn, Values: []string{"batch"}},
			}},
			wantFit:   placement.FitCompatible,
			wantPools: []string{"cpu", "h100", "mi300x", "mi300x"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := placement.NewMatcher(cluster())

			got, err := m.Match(tt.req)

			require.NoError(t, err)
			assert.Equal(t, tt.wantFit, got.Fit)
			assert.Equal(t, tt.wantPools, pools(m, got))
			assert.Equal(t, tt.wantMissingLabel, got.MissingLabels)
		})
	}
}

func TestMatcherWithoutNodesKnowsNothing(t *testing.T) {
	m := placement.NewMatcher(nil)

	got, err := m.Match(placement.NodeRequirement{})

	require.NoError(t, err)
	assert.Equal(t, placement.FitUnknown, got.Fit)
	assert.Empty(t, got.Shapes)
}

func TestMatcherRejectsInvalidRequirements(t *testing.T) {
	tests := []struct {
		name    string
		req     placement.NodeRequirement
		wantErr string
	}{
		{
			name: "a Gt value that isn't a number",
			req: placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{
				{Key: "nvidia.com/gpu.memory", Operator: corev1.NodeSelectorOpGt, Values: []string{"eighty"}},
			}},
			wantErr: "invalid matchExpressions",
		},
		{
			name: "an Exists expression with a value",
			req: placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{
				{Key: "feature.node.kubernetes.io/rdma.available", Operator: corev1.NodeSelectorOpExists, Values: []string{""}},
			}},
			wantErr: "invalid matchExpressions",
		},
		{
			name:    "a nodeSelector key that isn't a label key",
			req:     placement.NodeRequirement{NodeSelector: map[string]string{"gpu product": "MI300X"}},
			wantErr: "invalid nodeSelector",
		},
		{
			name:    "a nodeSelector value that isn't a label value",
			req:     placement.NodeRequirement{NodeSelector: map[string]string{"amd.com/gpu.product-name": "MI300X / MI325X"}},
			wantErr: "invalid nodeSelector",
		},
		{
			name:    "a negative resource",
			req:     placement.NodeRequirement{Resources: resources("amd.com/gpu", "-1")},
			wantErr: "amd.com/gpu must not be negative",
		},
		{
			name:    "a fractional GPU request",
			req:     placement.NodeRequirement{Resources: resources("amd.com/gpu", "500m")},
			wantErr: "amd.com/gpu must be a whole number",
		},
		{
			name:    "a resource name that isn't a qualified name",
			req:     placement.NodeRequirement{Resources: resources("amd.com/gpu count", "1")},
			wantErr: "not a valid resource name",
		},
		{
			name:    "a nodeSelector on the hostname",
			req:     placement.NodeRequirement{NodeSelector: map[string]string{corev1.LabelHostname: "h100-a"}},
			wantErr: "can't select on kubernetes.io/hostname",
		},
		{
			name: "an expression on the hostname",
			req: placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{
				{Key: corev1.LabelHostname, Operator: corev1.NodeSelectorOpNotIn, Values: []string{"h100-a"}},
			}},
			wantErr: "can't select on kubernetes.io/hostname",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := placement.NewMatcher(cluster())

			_, err := m.Match(tt.req)

			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestMatcherValidatesRequirementsWithCachedResults(t *testing.T) {
	m := placement.NewMatcher(cluster())
	exists := corev1.NodeSelectorRequirement{Key: "pool", Operator: corev1.NodeSelectorOpExists}
	existsWithValue := exists
	existsWithValue.Values = []string{""}

	_, err := m.Match(placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{exists}})
	require.NoError(t, err)

	_, err = m.Match(placement.NodeRequirement{MatchExpressions: []corev1.NodeSelectorRequirement{existsWithValue}})
	require.ErrorContains(t, err, "invalid matchExpressions")
}

func TestMatcherShapesAreCopies(t *testing.T) {
	m := placement.NewMatcher(cluster())
	for _, shape := range m.Shapes() {
		delete(shape.Labels, "pool")
	}

	got, err := m.Match(placement.NodeRequirement{NodeSelector: map[string]string{"pool": "h100"}})

	require.NoError(t, err)
	assert.Equal(t, []string{"h100"}, pools(m, got))
}

func TestMatcherCachedResultsAreCopies(t *testing.T) {
	m := placement.NewMatcher(cluster())
	req := placement.NodeRequirement{NodeSelector: map[string]string{"pool": "h100"}}

	first, err := m.Match(req)
	require.NoError(t, err)
	first.Shapes[0] = 99

	second, err := m.Match(req)
	require.NoError(t, err)
	assert.Equal(t, []string{"h100"}, pools(m, second))
}
