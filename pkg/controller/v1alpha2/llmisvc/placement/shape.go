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

// Package placement matches the placement requirements of pods against the nodes
// of a cluster. It reports whether some node could run the pods; it doesn't
// reserve or check free capacity, and the scheduler still places the pods. It is
// kind-agnostic: callers translate their own API types into NodeRequirement.
package placement

import (
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Shape is a group of nodes that every node requirement matches alike: the same
// labels, taints and allocatable resources.
type Shape struct {
	Labels      map[string]string
	Taints      []corev1.Taint
	Allocatable corev1.ResourceList
}

// ShapesOf groups nodes into shapes, ordered so the same nodes always give the
// same result. The kubernetes.io/hostname label is left out, since it is unique
// per node and would make every node its own shape; Match rejects a requirement
// that selects on it.
func ShapesOf(nodes []corev1.Node) []Shape {
	byKey := map[string]Shape{}
	for i := range nodes {
		node := &nodes[i]
		shape := Shape{
			Labels:      shapeLabels(node.Labels),
			Taints:      shapeTaints(node.Spec.Taints),
			Allocatable: node.Status.Allocatable,
		}
		key := shapeKey(shape)
		if _, ok := byKey[key]; !ok {
			shape.Allocatable = shape.Allocatable.DeepCopy()
			byKey[key] = shape
		}
	}

	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	shapes := make([]Shape, 0, len(keys))
	for _, key := range keys {
		shapes = append(shapes, byKey[key])
	}
	return shapes
}

func shapeLabels(labels map[string]string) map[string]string {
	out := make(map[string]string, len(labels))
	for k, v := range labels {
		if k != corev1.LabelHostname {
			out[k] = v
		}
	}
	return out
}

// shapeTaints drops TimeAdded, which differs between nodes tainted alike.
func shapeTaints(taints []corev1.Taint) []corev1.Taint {
	out := make([]corev1.Taint, 0, len(taints))
	for _, t := range taints {
		out = append(out, corev1.Taint{Key: t.Key, Value: t.Value, Effect: t.Effect})
	}
	slices.SortFunc(out, func(a, b corev1.Taint) int {
		return strings.Compare(taintKey(a), taintKey(b))
	})
	return out
}

func shapeKey(s Shape) string {
	var b strings.Builder
	for _, k := range sortedKeys(s.Labels) {
		b.WriteString("l\x00" + k + "\x00" + s.Labels[k] + "\x00")
	}
	for _, t := range s.Taints {
		b.WriteString("t\x00" + taintKey(t) + "\x00")
	}
	b.WriteString("a\x00" + resourceListKey(s.Allocatable))
	return b.String()
}

func taintKey(t corev1.Taint) string {
	return t.Key + "\x00" + t.Value + "\x00" + string(t.Effect)
}

// resourceListKey writes quantities as plain decimals, so 1Gi and 1073741824,
// or 1 and 1000m, give the same key.
func resourceListKey(list corev1.ResourceList) string {
	names := make([]string, 0, len(list))
	for name := range list {
		names = append(names, string(name))
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		b.WriteString(name + "\x00" + decimal(list[corev1.ResourceName(name)]) + "\x00")
	}
	return b.String()
}

// decimal writes q without trailing zeros, whatever format it was written in.
func decimal(q resource.Quantity) string {
	s := q.AsDec().String()
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
