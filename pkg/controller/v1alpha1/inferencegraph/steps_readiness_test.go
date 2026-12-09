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

package inferencegraph

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

func svcStep(name string) v1alpha1.InferenceStep {
	return v1alpha1.InferenceStep{InferenceTarget: v1alpha1.InferenceTarget{ServiceName: name}}
}

func nodeStep(name string) v1alpha1.InferenceStep {
	return v1alpha1.InferenceStep{InferenceTarget: v1alpha1.InferenceTarget{NodeName: name}}
}

func urlStep(url string) v1alpha1.InferenceStep {
	return v1alpha1.InferenceStep{InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: url}}
}

func graphWithNodes(nodes map[string]v1alpha1.InferenceRouter) *v1alpha1.InferenceGraph {
	return &v1alpha1.InferenceGraph{
		ObjectMeta: metav1.ObjectMeta{Name: "g", Namespace: "ns"},
		Spec:       v1alpha1.InferenceGraphSpec{Nodes: nodes},
	}
}

func TestReachableTargets(t *testing.T) {
	soft := svcStep("soft")
	soft.Dependency = v1alpha1.Soft
	hard := svcStep("hard")
	hard.Dependency = v1alpha1.Hard

	tests := map[string]struct {
		nodes        map[string]v1alpha1.InferenceRouter
		wantServices []string
		wantURLs     []string
	}{
		"every splitter branch counts": {
			nodes: map[string]v1alpha1.InferenceRouter{
				"root": {RouterType: v1alpha1.Splitter, Steps: []v1alpha1.InferenceStep{svcStep("a"), svcStep("b")}},
			},
			wantServices: []string{"a", "b"},
		},
		"every switch branch counts": {
			nodes: map[string]v1alpha1.InferenceRouter{
				"root": {RouterType: v1alpha1.Switch, Steps: []v1alpha1.InferenceStep{svcStep("dog"), svcStep("cat")}},
			},
			wantServices: []string{"cat", "dog"},
		},
		"soft and hard steps both count": {
			nodes: map[string]v1alpha1.InferenceRouter{
				"root": {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{soft, hard}},
			},
			wantServices: []string{"hard", "soft"},
		},
		"nested nodes are walked": {
			nodes: map[string]v1alpha1.InferenceRouter{
				"root":  {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{svcStep("a"), nodeStep("inner")}},
				"inner": {RouterType: v1alpha1.Ensemble, Steps: []v1alpha1.InferenceStep{svcStep("b"), svcStep("c")}},
			},
			wantServices: []string{"a", "b", "c"},
		},
		"unreachable nodes are ignored": {
			nodes: map[string]v1alpha1.InferenceRouter{
				"root":   {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{svcStep("a")}},
				"orphan": {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{svcStep("unused")}},
			},
			wantServices: []string{"a"},
		},
		"shared nodes and repeated services are listed once": {
			nodes: map[string]v1alpha1.InferenceRouter{
				"root":   {RouterType: v1alpha1.Ensemble, Steps: []v1alpha1.InferenceStep{nodeStep("x"), nodeStep("y")}},
				"x":      {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{nodeStep("shared"), svcStep("a")}},
				"y":      {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{nodeStep("shared"), svcStep("a")}},
				"shared": {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{svcStep("s")}},
			},
			wantServices: []string{"a", "s"},
		},
		"a cycle terminates": {
			nodes: map[string]v1alpha1.InferenceRouter{
				"root": {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{nodeStep("loop")}},
				"loop": {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{nodeStep("root"), svcStep("a")}},
			},
			wantServices: []string{"a"},
		},
		"serviceUrl steps are reported separately": {
			nodes: map[string]v1alpha1.InferenceRouter{
				"root": {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{svcStep("a"), urlStep("http://ext")}},
			},
			wantServices: []string{"a"},
			wantURLs:     []string{"http://ext"},
		},
		"a missing node is skipped": {
			nodes: map[string]v1alpha1.InferenceRouter{
				"root": {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{nodeStep("gone"), svcStep("a")}},
			},
			wantServices: []string{"a"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			services, urls := reachableTargets(graphWithNodes(tc.nodes))
			if diff := cmp.Diff(tc.wantServices, services); diff != "" {
				t.Errorf("services (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tc.wantURLs, urls); diff != "" {
				t.Errorf("urls (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReachableTargetsPrefersServiceNameOverResolvedURL(t *testing.T) {
	// Reconcile fills ServiceURL in memory for serviceName steps; such a step
	// must still be checked as an InferenceService.
	step := svcStep("a")
	step.ServiceURL = "http://a.ns.svc.cluster.local"
	services, urls := reachableTargets(graphWithNodes(map[string]v1alpha1.InferenceRouter{
		"root": {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{step}},
	}))
	if diff := cmp.Diff([]string{"a"}, services); diff != "" {
		t.Errorf("services (-want +got):\n%s", diff)
	}
	if len(urls) != 0 {
		t.Errorf("urls = %v, want none", urls)
	}
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1beta1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func isvc(name string, ready bool) *v1beta1.InferenceService {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return &v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
		Status: v1beta1.InferenceServiceStatus{
			Status: duckv1.Status{Conditions: duckv1.Conditions{{Type: apis.ConditionReady, Status: status}}},
		},
	}
}

func TestCheckSteps(t *testing.T) {
	graph := graphWithNodes(map[string]v1alpha1.InferenceRouter{
		"root": {RouterType: v1alpha1.Splitter, Steps: []v1alpha1.InferenceStep{
			svcStep("ready"), svcStep("unready"), svcStep("missing"), urlStep("http://ext"),
		}},
	})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(isvc("ready", true), isvc("unready", false)).Build()

	got, err := checkSteps(context.Background(), c, graph)
	if err != nil {
		t.Fatal(err)
	}
	want := stepsReadiness{NotReady: []string{"unready"}, NotFound: []string{"missing"}, Unchecked: []string{"http://ext"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
	if got.ready() {
		t.Error("ready() = true, want false")
	}
	if msg := got.message(); msg != "not ready: unready; not found: missing; unchecked serviceUrl: http://ext" {
		t.Errorf("message() = %q", msg)
	}
}

func TestApplyStepsReadiness(t *testing.T) {
	earlier := apis.VolatileTime{Inner: metav1.NewTime(time.Unix(100, 0))}
	now := apis.VolatileTime{Inner: metav1.NewTime(time.Unix(200, 0))}
	routerReady := func() v1alpha1.InferenceGraphStatus {
		return v1alpha1.InferenceGraphStatus{Status: duckv1.Status{Conditions: duckv1.Conditions{
			{Type: apis.ConditionReady, Status: corev1.ConditionTrue},
		}}}
	}

	t.Run("ready steps keep the router's Ready", func(t *testing.T) {
		status := routerReady()
		applyStepsReadiness(&status, stepsReadiness{Unchecked: []string{"http://ext"}}, nil, nil, now)
		if c := status.GetCondition(apis.ConditionReady); c.Status != corev1.ConditionTrue || c.Reason != "" {
			t.Errorf("Ready = %+v, want plain True", c)
		}
		c := status.GetCondition(StepsReady)
		if c.Status != corev1.ConditionTrue || c.Message != "unchecked serviceUrl: http://ext" || c.LastTransitionTime != now {
			t.Errorf("StepsReady = %+v", c)
		}
	})

	t.Run("unready steps make Ready false", func(t *testing.T) {
		status := routerReady()
		applyStepsReadiness(&status, stepsReadiness{NotReady: []string{"a"}}, nil, nil, now)
		c := status.GetCondition(apis.ConditionReady)
		if c.Status != corev1.ConditionFalse || c.Reason != StepsNotReadyReason {
			t.Errorf("Ready = %+v, want False/%s", c, StepsNotReadyReason)
		}
		if c := status.GetCondition(StepsReady); c.Status != corev1.ConditionFalse || c.Reason != StepsNotReadyReason {
			t.Errorf("StepsReady = %+v", c)
		}
	})

	t.Run("the router's own not-ready reason wins", func(t *testing.T) {
		status := v1alpha1.InferenceGraphStatus{Status: duckv1.Status{Conditions: duckv1.Conditions{
			{Type: apis.ConditionReady, Status: corev1.ConditionFalse, Reason: "RevisionMissing"},
		}}}
		applyStepsReadiness(&status, stepsReadiness{NotReady: []string{"a"}}, nil, nil, now)
		if c := status.GetCondition(apis.ConditionReady); c.Reason != "RevisionMissing" {
			t.Errorf("Ready reason = %q, want RevisionMissing", c.Reason)
		}
	})

	t.Run("transition time is kept while the status is unchanged", func(t *testing.T) {
		status := routerReady()
		previous := &apis.Condition{Type: StepsReady, Status: corev1.ConditionTrue, LastTransitionTime: earlier}
		applyStepsReadiness(&status, stepsReadiness{}, previous, nil, now)
		if c := status.GetCondition(StepsReady); c.LastTransitionTime != earlier {
			t.Errorf("LastTransitionTime = %v, want %v", c.LastTransitionTime, earlier)
		}
	})

	t.Run("transition time moves when the status changes", func(t *testing.T) {
		status := routerReady()
		previous := &apis.Condition{Type: StepsReady, Status: corev1.ConditionTrue, LastTransitionTime: earlier}
		applyStepsReadiness(&status, stepsReadiness{NotFound: []string{"a"}}, previous, nil, now)
		if c := status.GetCondition(StepsReady); c.LastTransitionTime != now {
			t.Errorf("LastTransitionTime = %v, want %v", c.LastTransitionTime, now)
		}
	})

	t.Run("recovery moves Ready's transition time past the failure", func(t *testing.T) {
		// Knative copies the ksvc's Ready, which still carries the time the
		// router became ready, earlier than the steps' failure.
		status := v1alpha1.InferenceGraphStatus{Status: duckv1.Status{Conditions: duckv1.Conditions{
			{Type: apis.ConditionReady, Status: corev1.ConditionTrue, LastTransitionTime: apis.VolatileTime{Inner: metav1.NewTime(time.Unix(10, 0))}},
		}}}
		previousSteps := &apis.Condition{Type: StepsReady, Status: corev1.ConditionFalse, LastTransitionTime: earlier}
		previousReady := &apis.Condition{Type: apis.ConditionReady, Status: corev1.ConditionFalse, LastTransitionTime: earlier}
		applyStepsReadiness(&status, stepsReadiness{}, previousSteps, previousReady, now)
		c := status.GetCondition(apis.ConditionReady)
		if c.Status != corev1.ConditionTrue || c.LastTransitionTime != now {
			t.Errorf("Ready = %+v, want True at %v", c, now)
		}
	})

	t.Run("Ready keeps its transition time while it stays false", func(t *testing.T) {
		status := routerReady()
		previousSteps := &apis.Condition{Type: StepsReady, Status: corev1.ConditionFalse, LastTransitionTime: earlier}
		previousReady := &apis.Condition{Type: apis.ConditionReady, Status: corev1.ConditionFalse, LastTransitionTime: earlier}
		applyStepsReadiness(&status, stepsReadiness{NotReady: []string{"a"}}, previousSteps, previousReady, now)
		if c := status.GetCondition(apis.ConditionReady); c.LastTransitionTime != earlier {
			t.Errorf("LastTransitionTime = %v, want %v", c.LastTransitionTime, earlier)
		}
	})
}

func TestInferenceServiceReadinessChanged(t *testing.T) {
	update := func(oldReady, newReady bool) event.UpdateEvent {
		return event.UpdateEvent{ObjectOld: isvc("a", oldReady), ObjectNew: isvc("a", newReady)}
	}
	if inferenceServiceReadinessChanged.Update(update(true, true)) {
		t.Error("an update that keeps readiness should be dropped")
	}
	if !inferenceServiceReadinessChanged.Update(update(true, false)) {
		t.Error("an update that changes readiness should pass")
	}
	if !inferenceServiceReadinessChanged.Create(event.CreateEvent{Object: isvc("a", true)}) {
		t.Error("creates should pass")
	}
	if !inferenceServiceReadinessChanged.Delete(event.DeleteEvent{Object: isvc("a", true)}) {
		t.Error("deletes should pass")
	}
}

func TestGraphsForInferenceService(t *testing.T) {
	optIn := func(name string, steps ...v1alpha1.InferenceStep) *v1alpha1.InferenceGraph {
		g := graphWithNodes(map[string]v1alpha1.InferenceRouter{
			"root": {RouterType: v1alpha1.Sequence, Steps: steps},
		})
		g.Name = name
		g.Annotations = map[string]string{constants.InferenceGraphAggregateReadinessAnnotationKey: "true"}
		return g
	}
	notOptedIn := optIn("not-opted-in", svcStep("a"))
	notOptedIn.Annotations = nil
	otherNamespace := optIn("other-ns", svcStep("a"))
	otherNamespace.Namespace = "other"

	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithIndex(&v1alpha1.InferenceGraph{}, aggregateReadinessServicesIndex, indexAggregateReadinessServices).
		WithObjects(
			optIn("uses-a", svcStep("a")),
			optIn("uses-b", svcStep("b")),
			notOptedIn,
			otherNamespace,
		).Build()
	r := &InferenceGraphReconciler{Client: c, Log: logr.Discard()}

	got := r.graphsForInferenceService(context.Background(), isvc("a", true))
	want := []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "uses-a"}}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}
