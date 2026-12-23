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

package inferencegraph

import (
	"errors"
	"fmt"
	"testing"

	"github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
)

func makeTestInferenceGraph() v1alpha1.InferenceGraph {
	ig := v1alpha1.InferenceGraph{
		TypeMeta: metav1.TypeMeta{
			Kind:       "InferenceGraph",
			APIVersion: "v1alpha1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: "foo-bar",
		},
		Spec: v1alpha1.InferenceGraphSpec{},
	}
	return ig
}

func TestInferenceGraph_ValidateCreate(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	scenarios := map[string]struct {
		ig              v1alpha1.InferenceGraph
		update          map[string]string
		nodes           map[string]v1alpha1.InferenceRouter
		errMatcher      types.GomegaMatcher
		warningsMatcher types.GomegaMatcher
	}{
		"simple": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(nil),
			warningsMatcher: gomega.BeEmpty(),
		},
		"alphanumeric model name": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				"Name": "Abc-123",
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "Abc-123", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name starts with number": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				"Name": "4abc-3",
			},
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "4abc-3", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name starts with dash": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				"Name": "-abc-3",
			},
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "-abc-3", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name ends with dash": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				"Name": "abc-3-",
			},
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "abc-3-", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name includes dot": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				"Name": "abc.123",
			},
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "abc.123", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"name includes spaces": {
			ig: makeTestInferenceGraph(),
			update: map[string]string{
				"Name": "abc 123",
			},
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidGraphNameFormatError, "abc 123", GraphNameFmt)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"without root node": {
			ig:              makeTestInferenceGraph(),
			nodes:           make(map[string]v1alpha1.InferenceRouter),
			errMatcher:      gomega.MatchError(errors.New(RootNodeNotFoundError)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"with root node": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {},
			},
			errMatcher:      gomega.MatchError(nil),
			warningsMatcher: gomega.BeEmpty(),
		},
		"invalid weight for splitter": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []v1alpha1.InferenceStep{
						{
							Weight: proto.Int64(80),
							InferenceTarget: v1alpha1.InferenceTarget{
								NodeName: "test",
							},
						},
						{
							Weight: proto.Int64(30),
							InferenceTarget: v1alpha1.InferenceTarget{
								ServiceURL: "http://foo-bar.local/",
							},
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidWeightError, "foo-bar", v1alpha1.GraphRootNodeName)),
			warningsMatcher: gomega.BeEmpty(),
		},
		"weight missing in splitter": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []v1alpha1.InferenceStep{
						{
							InferenceTarget: v1alpha1.InferenceTarget{
								ServiceName: "test",
							},
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(WeightNotProvidedError, "foo-bar", v1alpha1.GraphRootNodeName, "test")),
			warningsMatcher: gomega.BeEmpty(),
		},
		"simple splitter": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []v1alpha1.InferenceStep{
						{
							Weight: proto.Int64(80),
							InferenceTarget: v1alpha1.InferenceTarget{
								ServiceName: "service1",
							},
						},
						{
							Weight: proto.Int64(20),
							InferenceTarget: v1alpha1.InferenceTarget{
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
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []v1alpha1.InferenceStep{
						{
							Weight: proto.Int64(100),
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(TargetNotProvidedError, 0, "", v1alpha1.GraphRootNodeName, "foo-bar")),
			warningsMatcher: gomega.BeEmpty(),
		},
		"invalid inference graph target": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []v1alpha1.InferenceStep{
						{
							Weight: proto.Int64(100),
							InferenceTarget: v1alpha1.InferenceTarget{
								ServiceName: "service",
								NodeName:    "test",
							},
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(InvalidTargetError, 0, "", v1alpha1.GraphRootNodeName, "foo-bar")),
			warningsMatcher: gomega.BeEmpty(),
		},
		"duplicate step name": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: "Splitter",
					Steps: []v1alpha1.InferenceStep{
						{
							StepName: "step1",
							Weight:   proto.Int64(80),
							InferenceTarget: v1alpha1.InferenceTarget{
								ServiceName: "service1",
							},
						},
						{
							StepName: "step1",
							Weight:   proto.Int64(20),
							InferenceTarget: v1alpha1.InferenceTarget{
								ServiceName: "service2",
							},
						},
					},
				},
			},
			errMatcher:      gomega.MatchError(fmt.Errorf(DuplicateStepNameError, v1alpha1.GraphRootNodeName, "foo-bar", "step1")),
			warningsMatcher: gomega.BeEmpty(),
		},
	}

	validator := InferenceGraphValidator{}
	for testName, scenario := range scenarios {
		t.Run(testName, func(t *testing.T) {
			ig := &scenario.ig
			for igField, value := range scenario.update {
				updateGraph(ig, igField, value)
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
		ig              v1alpha1.InferenceGraph
		update          map[string]string
		nodes           map[string]v1alpha1.InferenceRouter
		errMatcher      types.GomegaMatcher
		warningsMatcher types.GomegaMatcher
	}{
		"no change": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {},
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
				updateGraph(ig, igField, value)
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
		ig              v1alpha1.InferenceGraph
		update          map[string]string
		nodes           map[string]v1alpha1.InferenceRouter
		errMatcher      types.GomegaMatcher
		warningsMatcher types.GomegaMatcher
	}{
		"simple": {
			ig: makeTestInferenceGraph(),
			nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {},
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
				updateGraph(ig, igField, value)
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

func updateGraph(ig *v1alpha1.InferenceGraph, igField string, value string) {
	if igField == "Name" {
		ig.Name = value
	}
}
