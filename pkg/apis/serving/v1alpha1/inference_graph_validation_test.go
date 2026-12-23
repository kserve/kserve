/*
Copyright 2022 The KServe Authors.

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
	"errors"
	"fmt"
	"testing"

	"github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func makeTestInferenceGraph() InferenceGraph {
	ig := InferenceGraph{
		TypeMeta: metav1.TypeMeta{
			Kind:       "InferenceGraph",
			APIVersion: "v1alpha1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: "foo-bar",
		},
		Spec: InferenceGraphSpec{},
	}
	return ig
}

func TestInferenceGraph_ValidateCreate(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	scenarios := map[string]struct {
		ig              InferenceGraph
		update          map[string]string
		nodes           map[string]InferenceRouter
		errMatcher      types.GomegaMatcher
		warningsMatcher types.GomegaMatcher
	}{
		"simple": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(nil),
			warningsMatcher: gomega.BeEmpty(),
		},
		"alphanumeric model name": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				name: "Abc-123",
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "Abc-123", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name starts with number": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				name: "4abc-3",
			},
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "4abc-3", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name starts with dash": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				name: "-abc-3",
			},
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "-abc-3", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name ends with dash": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				name: "abc-3-",
			},
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "abc-3-", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name includes dot": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				name: "abc.123",
			},
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "abc.123", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name includes spaces": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				name: "abc 123",
			},
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "abc 123", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"without root node": {
			ig:              makeTestInferenceGraph(),
			nodes:           make(map[string]InferenceRouter),
			errMatcher:      gomega.MatchError(errors.New(RootNodeNotFoundError)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"with root node": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(nil),
			warningsMatcher: gomega.BeEmpty(),
		},
		"invalid weight for splitter": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []InferenceStep{
						{
							Weight: proto.Int64(80),
							InferenceTarget: InferenceTarget{
								NodeName: "test",
							},
						},
						{
							Weight: proto.Int64(30),
							InferenceTarget: InferenceTarget{
								ServiceURL: "http://foo-bar.local/",
							},
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidWeightError, "foo-bar", GraphRootNodeName)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"weight missing in splitter": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []InferenceStep{
						{
							InferenceTarget: InferenceTarget{
								ServiceName: "test",
							},
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(WeightNotProvidedError, "foo-bar", GraphRootNodeName, "test")),
			warningsMatcher: gomega.BeEmpty(),
		},
		"simple splitter": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []InferenceStep{
						{
							Weight: proto.Int64(80),
							InferenceTarget: InferenceTarget{
								ServiceName: "service1",
							},
						},
						{
							Weight: proto.Int64(20),
							InferenceTarget: InferenceTarget{
								ServiceName: "service2",
							},
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(nil),
			warningsMatcher: gomega.BeEmpty(),
		},
		"step inference target not provided": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []InferenceStep{
						{
							Weight: proto.Int64(100),
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(TargetNotProvidedError, 0, "", GraphRootNodeName, "foo-bar")),
			warningsMatcher: gomega.BeEmpty(),
		},
		"invalid inference graph target": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []InferenceStep{
						{
							Weight: proto.Int64(100),
							InferenceTarget: InferenceTarget{
								ServiceName: "service",
								NodeName:    "test",
							},
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidTargetError, 0, "", GraphRootNodeName, "foo-bar")),
			warningsMatcher: gomega.BeEmpty(),
		},
		"duplicate step name": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []InferenceStep{
						{
							StepName: "step1",
							Weight:   proto.Int64(80),
							InferenceTarget: InferenceTarget{
								ServiceName: "service1",
							},
						},
						{
							StepName: "step1",
							Weight:   proto.Int64(20),
							InferenceTarget: InferenceTarget{
								ServiceName: "service2",
							},
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(DuplicateStepNameError, GraphRootNodeName, "foo-bar", "step1")),
			warningsMatcher: gomega.BeEmpty(),
		},
	}

	validator := InferenceGraphValidator{}
	for testName, scenario := range scenarios {
		t.Run(testName, func(t *testing.T) {
			ig := &scenario.ig
			for igField, value := range scenario.update {
				ig.update(igField, value)
			}
			ig.Spec.Nodes = scenario.nodes
			warnings, err := validator.ValidateCreate(t.Context(), ig)
			if !g.Expect(gomega.MatchError(err)).To(gomega.Equal(scenario.errMatcher)) {
				t.Errorf("got %t, want %t", err, scenario.errMatcher)
			}
			if !g.Expect(warnings).To(scenario.warningsMatcher) {
				t.Errorf("got %s, want %t", warnings, scenario.warningsMatcher)
			}
		})
	}
}

func TestInferenceGraph_ValidateUpdate(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	oldIg := makeTestInferenceGraph()
	old := oldIg.DeepCopy()
	scenarios := map[string]struct {
		ig              InferenceGraph
		update          map[string]string
		nodes           map[string]InferenceRouter
		errMatcher      types.GomegaMatcher
		warningsMatcher types.GomegaMatcher
	}{
		"no change": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(nil),
			warningsMatcher: gomega.BeEmpty(),
		},
	}

	validator := InferenceGraphValidator{}
	for testName, scenario := range scenarios {
		t.Run(testName, func(t *testing.T) {
			ig := &scenario.ig
			for igField, value := range scenario.update {
				ig.update(igField, value)
			}
			ig.Spec.Nodes = scenario.nodes
			warnings, err := validator.ValidateUpdate(t.Context(), old, ig)
			if !g.Expect(gomega.MatchError(err)).To(gomega.Equal(scenario.errMatcher)) {
				t.Errorf("got %t, want %t", err, scenario.errMatcher)
			}
			if !g.Expect(warnings).To(scenario.warningsMatcher) {
				t.Errorf("got %s, want %t", warnings, scenario.warningsMatcher)
			}
		})
	}
}

func TestInferenceGraph_ValidateDelete(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	scenarios := map[string]struct {
		ig              InferenceGraph
		update          map[string]string
		nodes           map[string]InferenceRouter
		errMatcher      types.GomegaMatcher
		warningsMatcher types.GomegaMatcher
	}{
		"simple": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]InferenceRouter{
				GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(nil),
			warningsMatcher: gomega.BeEmpty(),
		},
	}

	validator := InferenceGraphValidator{}
	for testName, scenario := range scenarios {
		t.Run(testName, func(t *testing.T) {
			ig := &scenario.ig
			for igField, value := range scenario.update {
				ig.update(igField, value)
			}
			ig.Spec.Nodes = scenario.nodes
			warnings, err := validator.ValidateDelete(t.Context(), ig)
			if !g.Expect(gomega.MatchError(err)).To(gomega.Equal(scenario.errMatcher)) {
				t.Errorf("got %t, want %t", err, scenario.errMatcher)
			}
			if !g.Expect(warnings).To(scenario.warningsMatcher) {
				t.Errorf("got %s, want %t", warnings, scenario.warningsMatcher)
			}
		})
	}
}

func (ig *InferenceGraph) update(igField string, value string) {
	if igField == "Name" {
		ig.Name = value
	}
}

func TestInferenceGraph_ValidateFallbackNodes(t *testing.T) {
	steps := func(n int) []InferenceStep {
		s := make([]InferenceStep, n)
		for i := range s {
			s[i] = InferenceStep{
				StepName:        fmt.Sprintf("model-%d", i),
				InferenceTarget: InferenceTarget{ServiceName: fmt.Sprintf("model-%d", i)},
			}
		}
		return s
	}
	withStep := func(update func(*InferenceStep)) []InferenceStep {
		s := steps(2)
		update(&s[1])
		return s
	}

	scenarios := map[string]struct {
		node       InferenceRouter
		errMatcher types.GomegaMatcher
	}{
		"valid fallback node": {
			node:       InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(200), Steps: steps(2)},
			errMatcher: gomega.Succeed(),
		},
		"valid fallback node with a node step": {
			node: InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(1), Steps: withStep(func(s *InferenceStep) {
				s.InferenceTarget = InferenceTarget{NodeName: "other"}
			})},
			errMatcher: gomega.Succeed(),
		},
		"fallback node without a deadline": {
			node:       InferenceRouter{RouterType: Fallback, Steps: steps(2)},
			errMatcher: gomega.MatchError(fmt.Errorf(FallbackDeadlineNotProvidedError, GraphRootNodeName, "foo-bar")),
		},
		"fallback node with a zero deadline": {
			node:       InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(0), Steps: steps(2)},
			errMatcher: gomega.MatchError(fmt.Errorf(InvalidDeadlineError, GraphRootNodeName, "foo-bar", 0)),
		},
		"fallback node with a negative deadline": {
			node:       InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(-5), Steps: steps(2)},
			errMatcher: gomega.MatchError(fmt.Errorf(InvalidDeadlineError, GraphRootNodeName, "foo-bar", -5)),
		},
		"fallback node without steps": {
			node:       InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(200)},
			errMatcher: gomega.MatchError(fmt.Errorf(FallbackStepsError, GraphRootNodeName, "foo-bar", 0)),
		},
		"fallback node with a single step": {
			node:       InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(200), Steps: steps(1)},
			errMatcher: gomega.MatchError(fmt.Errorf(FallbackStepsError, GraphRootNodeName, "foo-bar", 1)),
		},
		"deadline on a non-fallback node": {
			node:       InferenceRouter{RouterType: Ensemble, DeadlineMillis: proto.Int64(200), Steps: steps(2)},
			errMatcher: gomega.MatchError(fmt.Errorf(DeadlineNotSupportedError, GraphRootNodeName, "foo-bar", Ensemble)),
		},
		"fallback step with a weight": {
			node: InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(200), Steps: withStep(func(s *InferenceStep) {
				s.Weight = proto.Int64(50)
			})},
			errMatcher: gomega.MatchError(fmt.Errorf(FallbackStepFieldError, 1, "model-1", GraphRootNodeName, "foo-bar", "weight")),
		},
		"fallback step with a condition": {
			node: InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(200), Steps: withStep(func(s *InferenceStep) {
				s.Condition = "predictions"
			})},
			errMatcher: gomega.MatchError(fmt.Errorf(FallbackStepFieldError, 1, "model-1", GraphRootNodeName, "foo-bar", "condition")),
		},
		"fallback step with a dependency": {
			node: InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(200), Steps: withStep(func(s *InferenceStep) {
				s.Dependency = Hard
			})},
			errMatcher: gomega.MatchError(fmt.Errorf(FallbackStepFieldError, 1, "model-1", GraphRootNodeName, "foo-bar", "dependency")),
		},
		"fallback step with data": {
			node: InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(200), Steps: withStep(func(s *InferenceStep) {
				s.Data = "$response"
			})},
			errMatcher: gomega.MatchError(fmt.Errorf(FallbackStepFieldError, 1, "model-1", GraphRootNodeName, "foo-bar", "data")),
		},
		"fallback step mapping predictions to instances": {
			node: InferenceRouter{RouterType: Fallback, DeadlineMillis: proto.Int64(200), Steps: withStep(func(s *InferenceStep) {
				s.MapPredictionsToInstances = true
			})},
			errMatcher: gomega.MatchError(fmt.Errorf(FallbackStepFieldError, 1, "model-1", GraphRootNodeName, "foo-bar", "mapPredictionsToInstances")),
		},
		"ensemble node is unaffected": {
			node:       InferenceRouter{RouterType: Ensemble, Steps: steps(1)},
			errMatcher: gomega.Succeed(),
		},
	}

	validator := InferenceGraphValidator{}
	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			ig := makeTestInferenceGraph()
			ig.Spec.Nodes = map[string]InferenceRouter{GraphRootNodeName: scenario.node}
			warnings, err := validator.ValidateCreate(t.Context(), &ig)
			g.Expect(err).To(scenario.errMatcher)
			g.Expect(warnings).To(gomega.BeEmpty())

			_, err = validator.ValidateUpdate(t.Context(), &ig, &ig)
			g.Expect(err).To(scenario.errMatcher)
		})
	}
}
