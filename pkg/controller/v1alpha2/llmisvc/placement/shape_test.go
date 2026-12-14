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
	"time"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/placement"
)

type nodeOption func(*corev1.Node)

func node(name string, labels map[string]string, allocatable map[string]string, opts ...nodeOption) corev1.Node {
	n := corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{corev1.LabelHostname: name}},
		Status:     corev1.NodeStatus{Allocatable: corev1.ResourceList{}},
	}
	for k, v := range labels {
		n.Labels[k] = v
	}
	for k, v := range allocatable {
		n.Status.Allocatable[corev1.ResourceName(k)] = resource.MustParse(v)
	}
	for _, opt := range opts {
		opt(&n)
	}
	return n
}

func tainted(taints ...corev1.Taint) nodeOption {
	return func(n *corev1.Node) { n.Spec.Taints = append(n.Spec.Taints, taints...) }
}

func cordoned(n *corev1.Node) { n.Spec.Unschedulable = true }

// quantities makes allocatable lists comparable regardless of how a quantity was
// written.
func quantities(list corev1.ResourceList) map[string]string {
	out := make(map[string]string, len(list))
	for name, q := range list {
		out[string(name)] = q.String()
	}
	return out
}

func TestShapesOf(t *testing.T) {
	mi300x := map[string]string{"pool": "mi300x", "amd.com/gpu.product-name": "MI300X"}
	eightGPUs := map[string]string{"amd.com/gpu": "8"}
	reserved := corev1.Taint{Key: "dedicated", Value: "ml-team", Effect: corev1.TaintEffectNoSchedule}
	gpuTaint := corev1.Taint{Key: "amd.com/gpu", Effect: corev1.TaintEffectNoSchedule}
	addedAt := metav1.NewTime(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	gpuTaintAddedLater := gpuTaint
	gpuTaintAddedLater.TimeAdded = &addedAt

	tests := []struct {
		name  string
		nodes []corev1.Node
		want  []placement.Shape
	}{
		{
			name:  "no nodes give no shapes",
			nodes: nil,
			want:  []placement.Shape{},
		},
		{
			name: "nodes that differ only in hostname share a shape",
			nodes: []corev1.Node{
				node("a", mi300x, map[string]string{"amd.com/gpu": "8", "memory": "2Ti"}),
				node("b", mi300x, map[string]string{"amd.com/gpu": "8", "memory": "2048Gi"}),
			},
			want: []placement.Shape{{
				Labels:      mi300x,
				Taints:      []corev1.Taint{},
				Allocatable: corev1.ResourceList{"amd.com/gpu": resource.MustParse("8"), "memory": resource.MustParse("2Ti")},
			}},
		},
		{
			name: "quantities written in different formats share a shape",
			nodes: []corev1.Node{
				node("a", mi300x, map[string]string{"cpu": "192", "memory": "1Gi"}),
				node("b", mi300x, map[string]string{"cpu": "192000m", "memory": "1073741824"}),
			},
			want: []placement.Shape{{
				Labels:      mi300x,
				Taints:      []corev1.Taint{},
				Allocatable: corev1.ResourceList{"cpu": resource.MustParse("192"), "memory": resource.MustParse("1Gi")},
			}},
		},
		{
			name: "different allocatable resources are different shapes",
			nodes: []corev1.Node{
				node("a", mi300x, map[string]string{"amd.com/gpu": "8", "memory": "2Ti"}),
				node("b", mi300x, map[string]string{"amd.com/gpu": "8", "memory": "2049Gi"}),
			},
			want: []placement.Shape{
				{
					Labels:      mi300x,
					Taints:      []corev1.Taint{},
					Allocatable: corev1.ResourceList{"amd.com/gpu": resource.MustParse("8"), "memory": resource.MustParse("2Ti")},
				},
				{
					Labels:      mi300x,
					Taints:      []corev1.Taint{},
					Allocatable: corev1.ResourceList{"amd.com/gpu": resource.MustParse("8"), "memory": resource.MustParse("2049Gi")},
				},
			},
		},
		{
			name: "taint order and the time a taint was added don't split a shape",
			nodes: []corev1.Node{
				node("a", mi300x, eightGPUs, tainted(reserved, gpuTaint)),
				node("b", mi300x, eightGPUs, tainted(gpuTaintAddedLater, reserved)),
			},
			want: []placement.Shape{{
				Labels:      mi300x,
				Taints:      []corev1.Taint{gpuTaint, reserved},
				Allocatable: corev1.ResourceList{"amd.com/gpu": resource.MustParse("8")},
			}},
		},
		{
			name: "different taints are different shapes",
			nodes: []corev1.Node{
				node("open", mi300x, eightGPUs),
				node("reserved", mi300x, eightGPUs, tainted(reserved)),
			},
			want: []placement.Shape{
				{
					Labels:      mi300x,
					Taints:      []corev1.Taint{},
					Allocatable: corev1.ResourceList{"amd.com/gpu": resource.MustParse("8")},
				},
				{
					Labels:      mi300x,
					Taints:      []corev1.Taint{reserved},
					Allocatable: corev1.ResourceList{"amd.com/gpu": resource.MustParse("8")},
				},
			},
		},
		{
			name: "a cordoned node keeps its shape",
			nodes: []corev1.Node{
				node("open", mi300x, eightGPUs),
				node("cordoned", mi300x, eightGPUs, cordoned),
			},
			want: []placement.Shape{{
				Labels:      mi300x,
				Taints:      []corev1.Taint{},
				Allocatable: corev1.ResourceList{"amd.com/gpu": resource.MustParse("8")},
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := placement.ShapesOf(tt.nodes)

			assert.Len(t, got, len(tt.want))
			for i := range min(len(got), len(tt.want)) {
				assert.Equal(t, tt.want[i].Labels, got[i].Labels, "shape %d labels", i)
				assert.Equal(t, tt.want[i].Taints, got[i].Taints, "shape %d taints", i)
				assert.Equal(t, quantities(tt.want[i].Allocatable), quantities(got[i].Allocatable), "shape %d allocatable", i)
			}
		})
	}
}

func TestShapesOfIgnoresNodeOrder(t *testing.T) {
	nodes := []corev1.Node{
		node("mi300x-a", map[string]string{"pool": "mi300x"}, map[string]string{"amd.com/gpu": "8", "memory": "2Ti"}),
		node("h100-a", map[string]string{"pool": "h100"}, map[string]string{"nvidia.com/gpu": "8"}),
		node("mi300x-b", map[string]string{"pool": "mi300x"}, map[string]string{"amd.com/gpu": "8", "memory": "2049Gi"}),
		node("cpu-a", map[string]string{"pool": "cpu"}, map[string]string{"cpu": "64"}),
	}
	reversed := slices.Clone(nodes)
	slices.Reverse(reversed)

	assert.Equal(t, placement.ShapesOf(nodes), placement.ShapesOf(reversed))
}
