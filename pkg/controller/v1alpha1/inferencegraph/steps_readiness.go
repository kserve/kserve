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
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/apis"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

const (
	// StepsReady reports whether every InferenceService reachable from the
	// graph's root node is ready. It is only set when the graph opts in with
	// constants.InferenceGraphAggregateReadinessAnnotationKey.
	StepsReady apis.ConditionType = "StepsReady"

	// StepsNotReadyReason is set on StepsReady and Ready when at least one
	// reachable InferenceService is missing or not ready.
	StepsNotReadyReason = "StepsNotReady"
)

// stepsReadiness is the result of checking the InferenceServices behind a graph.
type stepsReadiness struct {
	// NotReady lists reachable InferenceServices that exist but are not ready.
	NotReady []string
	// NotFound lists reachable InferenceServices that do not exist.
	NotFound []string
	// Unchecked lists reachable serviceUrl targets, which the controller cannot check.
	Unchecked []string
}

func (s stepsReadiness) ready() bool {
	return len(s.NotReady) == 0 && len(s.NotFound) == 0
}

func (s stepsReadiness) message() string {
	var parts []string
	if len(s.NotReady) > 0 {
		parts = append(parts, "not ready: "+strings.Join(s.NotReady, ", "))
	}
	if len(s.NotFound) > 0 {
		parts = append(parts, "not found: "+strings.Join(s.NotFound, ", "))
	}
	if len(s.Unchecked) > 0 {
		parts = append(parts, "unchecked serviceUrl: "+strings.Join(s.Unchecked, ", "))
	}
	return strings.Join(parts, "; ")
}

// aggregateReadinessEnabled reports whether the graph opted in to readiness
// that covers the InferenceServices behind it.
func aggregateReadinessEnabled(graph *v1alpha1.InferenceGraph) bool {
	return graph.Annotations[constants.InferenceGraphAggregateReadinessAnnotationKey] == "true"
}

// reachableTargets walks the graph from the root node and returns the
// InferenceService names and serviceUrl targets it can reach. Every step of
// every reachable node counts, whatever the router type or dependency, so all
// Splitter and Switch branches and Soft steps are included. Nodes that are not
// reachable from the root are ignored.
func reachableTargets(graph *v1alpha1.InferenceGraph) (services []string, urls []string) {
	visited := map[string]bool{}
	seenService := map[string]bool{}
	seenURL := map[string]bool{}
	var walk func(node string)
	walk = func(node string) {
		if visited[node] {
			return
		}
		visited[node] = true
		router, ok := graph.Spec.Nodes[node]
		if !ok {
			return
		}
		for _, step := range router.Steps {
			switch {
			case step.NodeName != "":
				walk(step.NodeName)
			case step.ServiceName != "":
				if !seenService[step.ServiceName] {
					seenService[step.ServiceName] = true
					services = append(services, step.ServiceName)
				}
			case step.ServiceURL != "":
				if !seenURL[step.ServiceURL] {
					seenURL[step.ServiceURL] = true
					urls = append(urls, step.ServiceURL)
				}
			}
		}
	}
	walk(v1alpha1.GraphRootNodeName)
	sort.Strings(services)
	sort.Strings(urls)
	return services, urls
}

// checkSteps reads the InferenceServices reachable from the graph's root.
func checkSteps(ctx context.Context, c client.Client, graph *v1alpha1.InferenceGraph) (stepsReadiness, error) {
	services, urls := reachableTargets(graph)
	result := stepsReadiness{Unchecked: urls}
	for _, name := range services {
		isvc := &v1beta1.InferenceService{}
		err := c.Get(ctx, types.NamespacedName{Namespace: graph.Namespace, Name: name}, isvc)
		switch {
		case apierr.IsNotFound(err):
			result.NotFound = append(result.NotFound, name)
		case err != nil:
			return stepsReadiness{}, err
		case !isvc.Status.IsReady():
			result.NotReady = append(result.NotReady, name)
		}
	}
	return result, nil
}

// applyStepsReadiness writes the StepsReady condition and folds it into Ready.
// The router's own readiness is left in Ready when the steps are ready, so
// Ready only changes when the steps hold the graph back. previousSteps and
// previousReady are the graph's conditions from before this reconcile. They
// keep each LastTransitionTime stable while its status does not change, and
// move it to now when it does, so a recovery is never dated before the failure.
func applyStepsReadiness(status *v1alpha1.InferenceGraphStatus, steps stepsReadiness, previousSteps, previousReady *apis.Condition, now apis.VolatileTime) {
	stepsCond := apis.Condition{
		Type:    StepsReady,
		Status:  corev1.ConditionTrue,
		Message: steps.message(),
	}
	if !steps.ready() {
		stepsCond.Status = corev1.ConditionFalse
		stepsCond.Reason = StepsNotReadyReason
	}
	stepsCond.LastTransitionTime = transitionTime(previousSteps, stepsCond.Status, now)
	setCondition(status, stepsCond)

	ready := status.GetCondition(apis.ConditionReady)
	if ready == nil {
		return
	}
	if !steps.ready() && ready.Status == corev1.ConditionTrue {
		ready = &apis.Condition{
			Type:    apis.ConditionReady,
			Status:  corev1.ConditionFalse,
			Reason:  StepsNotReadyReason,
			Message: fmt.Sprintf("InferenceServices behind the graph are not ready (%s)", steps.message()),
		}
	} else {
		// Either the steps are ready, or the router itself is not ready and its
		// reason takes precedence. Keep the router's condition.
		ready = ready.DeepCopy()
	}
	ready.LastTransitionTime = transitionTime(previousReady, ready.Status, now)
	setCondition(status, *ready)
}

// transitionTime keeps the previous LastTransitionTime while the status is
// unchanged and returns now when it changes.
func transitionTime(previous *apis.Condition, status corev1.ConditionStatus, now apis.VolatileTime) apis.VolatileTime {
	if previous != nil && previous.Status == status {
		return previous.LastTransitionTime
	}
	return now
}

// setCondition replaces the condition of the same type, or appends it.
func setCondition(status *v1alpha1.InferenceGraphStatus, cond apis.Condition) {
	for i := range status.Conditions {
		if status.Conditions[i].Type == cond.Type {
			status.Conditions[i] = cond
			return
		}
	}
	status.Conditions = append(status.Conditions, cond)
}

// aggregateReadinessServicesIndex indexes opted-in graphs by the names of the
// InferenceServices their steps reference, so an InferenceService event looks
// up its graphs without listing every graph in the namespace.
const aggregateReadinessServicesIndex = "aggregateReadinessServices"

func indexAggregateReadinessServices(obj client.Object) []string {
	graph, ok := obj.(*v1alpha1.InferenceGraph)
	if !ok || !aggregateReadinessEnabled(graph) {
		return nil
	}
	seen := map[string]bool{}
	var names []string
	for _, router := range graph.Spec.Nodes {
		for _, step := range router.Steps {
			if step.ServiceName != "" && !seen[step.ServiceName] {
				seen[step.ServiceName] = true
				names = append(names, step.ServiceName)
			}
		}
	}
	return names
}

// inferenceServiceReadinessChanged passes InferenceService creates and deletes,
// and only those updates that change its readiness.
var inferenceServiceReadinessChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldISVC, okOld := e.ObjectOld.(*v1beta1.InferenceService)
		newISVC, okNew := e.ObjectNew.(*v1beta1.InferenceService)
		if !okOld || !okNew {
			return true
		}
		return oldISVC.Status.IsReady() != newISVC.Status.IsReady()
	},
}

// graphsForInferenceService maps an InferenceService event to the graphs in
// the same namespace that opted in to aggregate readiness and reference it.
func (r *InferenceGraphReconciler) graphsForInferenceService(ctx context.Context, obj client.Object) []reconcile.Request {
	graphs := &v1alpha1.InferenceGraphList{}
	if err := r.List(ctx, graphs,
		client.InNamespace(obj.GetNamespace()),
		client.MatchingFields{aggregateReadinessServicesIndex: obj.GetName()},
	); err != nil {
		r.Log.Error(err, "failed to list inference graphs for inference service", "namespace", obj.GetNamespace(), "name", obj.GetName())
		return nil
	}
	requests := make([]reconcile.Request, 0, len(graphs.Items))
	for i := range graphs.Items {
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{Namespace: graphs.Items[i].Namespace, Name: graphs.Items[i].Name},
		})
	}
	return requests
}
