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

package placement

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
)

// NodeRequirement is one alternative from a config's requirements. A node
// matches when it carries the selector's labels, satisfies the expressions and
// has the resources, all at once. Resources are what one pod needs; a node that
// has them counts even if other pods use them now.
type NodeRequirement struct {
	NodeSelector map[string]string
	// MatchExpressions form one node affinity term.
	MatchExpressions []corev1.NodeSelectorRequirement
	Resources        corev1.ResourceList
}

// Fit is how a requirement fits the cluster.
type Fit string

const (
	// FitCompatible means at least one node shape matches.
	FitCompatible Fit = "Compatible"
	// FitNoMatchingNodes means no node shape matches. A resource no node has
	// is a mismatch, since pods that request it can't schedule either.
	FitNoMatchingNodes Fit = "NoMatchingNodes"
	// FitUnknown means no node shape matches and the nodes can't tell whether
	// one would: there are no nodes, or a shape with the requested resources
	// meets everything else and fails only on labels no node publishes. A
	// missing label is never a match, except that NotIn and DoesNotExist hold
	// where a label is missing, as in the scheduler.
	FitUnknown Fit = "Unknown"
)

// Result is how one requirement fits the cluster's node shapes.
type Result struct {
	Fit Fit
	// Shapes indexes the shapes the requirement matches, in Matcher.Shapes order.
	Shapes []int
	// MissingLabels are the label keys the requirement needs that no node
	// publishes. They explain an Unknown fit on a cluster with nodes: whatever
	// publishes them, such as a GPU operator or Node Feature Discovery, isn't
	// installed.
	MissingLabels []string
}

// Matcher matches requirements against a fixed set of node shapes and caches
// the result per distinct requirement, which many configs share. Build a new
// Matcher when the nodes change. It is safe for concurrent use.
type Matcher struct {
	shapes          []Shape
	publishedLabels map[string]bool

	mu    sync.Mutex
	cache map[string]Result
}

// NewMatcher groups nodes into shapes for matching.
func NewMatcher(nodes []corev1.Node) *Matcher {
	m := &Matcher{
		shapes:          ShapesOf(nodes),
		publishedLabels: map[string]bool{},
		cache:           map[string]Result{},
	}
	for _, shape := range m.shapes {
		for k := range shape.Labels {
			m.publishedLabels[k] = true
		}
	}
	return m
}

// Shapes returns a copy of the node shapes that Result.Shapes indexes.
func (m *Matcher) Shapes() []Shape {
	shapes := make([]Shape, 0, len(m.shapes))
	for _, s := range m.shapes {
		shapes = append(shapes, Shape{
			Labels:      maps.Clone(s.Labels),
			Taints:      slices.Clone(s.Taints),
			Allocatable: s.Allocatable.DeepCopy(),
		})
	}
	return shapes
}

// Match reports how req fits the node shapes. It returns an error for a
// requirement the API server would reject on a pod, and for one that selects on
// kubernetes.io/hostname, which shapes leave out.
func (m *Matcher) Match(req NodeRequirement) (Result, error) {
	if err := validate(req); err != nil {
		return Result{}, err
	}
	key := requirementKey(req)
	m.mu.Lock()
	cached, ok := m.cache[key]
	m.mu.Unlock()
	if ok {
		return cached.clone(), nil
	}

	result := m.match(req)
	m.mu.Lock()
	m.cache[key] = result
	m.mu.Unlock()
	return result.clone(), nil
}

func validate(req NodeRequirement) error {
	if err := metav1validation.ValidateLabels(req.NodeSelector, field.NewPath("nodeSelector")).ToAggregate(); err != nil {
		return fmt.Errorf("invalid nodeSelector: %w", err)
	}
	if len(req.MatchExpressions) > 0 {
		selector := &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: req.MatchExpressions}}}
		if _, err := nodeaffinity.NewNodeSelector(selector); err != nil {
			return fmt.Errorf("invalid matchExpressions: %w", err)
		}
	}
	_, onHostname := req.NodeSelector[corev1.LabelHostname]
	if onHostname || slices.ContainsFunc(req.MatchExpressions, func(e corev1.NodeSelectorRequirement) bool {
		return e.Key == corev1.LabelHostname
	}) {
		return fmt.Errorf("a requirement can't select on %s: it names one node, not a kind of node", corev1.LabelHostname)
	}
	for _, name := range slices.Sorted(maps.Keys(req.Resources)) {
		if msgs := validation.IsQualifiedName(string(name)); len(msgs) > 0 {
			return fmt.Errorf("invalid resources: %q is not a valid resource name: %s", name, strings.Join(msgs, "; "))
		}
		q := req.Resources[name]
		if q.Sign() < 0 {
			return fmt.Errorf("invalid resources: %s must not be negative, got %s", name, q.String())
		}
		if isExtendedResource(name) && q.MilliValue()%1000 != 0 {
			return fmt.Errorf("invalid resources: %s must be a whole number, got %s", name, q.String())
		}
	}
	return nil
}

// isExtendedResource follows the API server: a name with a domain other than
// kubernetes.io, such as amd.com/gpu, that isn't a quota "requests." name.
// Pods must request these in whole units.
func isExtendedResource(name corev1.ResourceName) bool {
	s := string(name)
	native := !strings.Contains(s, "/") || strings.Contains(s, corev1.ResourceDefaultNamespacePrefix)
	return !native && !strings.HasPrefix(s, corev1.DefaultResourceRequestsPrefix)
}

func (m *Matcher) match(req NodeRequirement) Result {
	result := Result{Fit: FitNoMatchingNodes, Shapes: m.matchingShapes(req)}
	if len(result.Shapes) > 0 {
		result.Fit = FitCompatible
		return result
	}

	missing := m.missingLabels(req)
	if len(m.shapes) == 0 || (len(missing) > 0 && len(m.matchingShapes(withoutLabels(req, missing))) > 0) {
		result.Fit = FitUnknown
		result.MissingLabels = missing
	}
	return result
}

// matchingShapes indexes the shapes that have req's resources and match its
// labels and expressions.
func (m *Matcher) matchingShapes(req NodeRequirement) []int {
	var affinity *corev1.Affinity
	if len(req.MatchExpressions) > 0 {
		affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: req.MatchExpressions}},
			},
		}}
	}
	required := nodeaffinity.NewRequiredNodeAffinity(req.NodeSelector, affinity)

	var shapes []int
	for i, shape := range m.shapes {
		if !hasResources(shape.Allocatable, req.Resources) {
			continue
		}
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Labels: shape.Labels}}
		// Match validated the requirement, so matching can't fail.
		if matches, _ := required.Match(node); matches {
			shapes = append(shapes, i)
		}
	}
	return shapes
}

// withoutLabels drops the selector entries and expressions on the given label
// keys, leaving what the nodes can answer.
func withoutLabels(req NodeRequirement, keys []string) NodeRequirement {
	known := NodeRequirement{Resources: req.Resources}
	for k, v := range req.NodeSelector {
		if slices.Contains(keys, k) {
			continue
		}
		if known.NodeSelector == nil {
			known.NodeSelector = map[string]string{}
		}
		known.NodeSelector[k] = v
	}
	for _, expr := range req.MatchExpressions {
		if !slices.Contains(keys, expr.Key) {
			known.MatchExpressions = append(known.MatchExpressions, expr)
		}
	}
	return known
}

// missingLabels lists the label keys req needs that no node publishes. NotIn
// and DoesNotExist hold on nodes without the label, so their keys aren't
// needed.
func (m *Matcher) missingLabels(req NodeRequirement) []string {
	labels := map[string]bool{}
	for k := range req.NodeSelector {
		if !m.publishedLabels[k] {
			labels[k] = true
		}
	}
	for _, expr := range req.MatchExpressions {
		switch expr.Operator {
		case corev1.NodeSelectorOpNotIn, corev1.NodeSelectorOpDoesNotExist:
			continue
		}
		if !m.publishedLabels[expr.Key] {
			labels[expr.Key] = true
		}
	}

	if len(labels) == 0 {
		return nil
	}
	missing := make([]string, 0, len(labels))
	for k := range labels {
		missing = append(missing, k)
	}
	sort.Strings(missing)
	return missing
}

func hasResources(allocatable, requested corev1.ResourceList) bool {
	for name, q := range requested {
		if q.Sign() <= 0 {
			continue
		}
		available, ok := allocatable[name]
		if !ok || available.Cmp(q) < 0 {
			return false
		}
	}
	return true
}

func (r Result) clone() Result {
	r.Shapes = slices.Clone(r.Shapes)
	r.MissingLabels = slices.Clone(r.MissingLabels)
	return r
}

func requirementKey(req NodeRequirement) string {
	var b strings.Builder
	for _, k := range sortedKeys(req.NodeSelector) {
		b.WriteString("s\x00" + k + "\x00" + req.NodeSelector[k] + "\x00")
	}
	for _, expr := range req.MatchExpressions {
		b.WriteString("e\x00" + expr.Key + "\x00" + string(expr.Operator) + "\x00" + fmt.Sprintf("%q", expr.Values) + "\x00")
	}
	b.WriteString("r\x00" + resourceListKey(req.Resources))
	return b.String()
}
