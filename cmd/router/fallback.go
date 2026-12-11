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

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
)

// fallbackStepResult is what one step of a Fallback node returned.
type fallbackStepResult struct {
	index      int
	response   []byte
	statusCode int
	err        error
}

func (r *fallbackStepResult) succeeded() bool {
	return r.err == nil && isSuccessFul(r.statusCode)
}

// firstSuccessfulStep walks the results in step order and returns the index of the first step that
// succeeded. A step that has not returned yet has a nil result. Before the deadline, the walk stops
// at such a step, since that preferred step may still succeed: decided is false and the node keeps
// waiting. After the deadline, steps without a result are skipped. When decided is true and index
// is -1, no step succeeded.
func firstSuccessfulStep(results []*fallbackStepResult, deadlineReached bool) (index int, decided bool) {
	for i, r := range results {
		if r == nil {
			if deadlineReached {
				continue
			}
			return -1, false
		}
		if r.succeeded() {
			return i, true
		}
	}
	return -1, true
}

// routeFallbackNode sends the input to all steps of a Fallback node in parallel. It returns the
// response of the first step, in the order the steps are listed, that succeeds (no error and a 2xx
// status code) within the node's deadline:
//
//   - as soon as a step succeeds and every step listed before it has failed, without waiting for the
//     steps listed after it;
//   - when the deadline is reached, the first listed step that has already succeeded.
//
// When no step succeeds before the deadline, the node fails with 504 Gateway Timeout. When every step
// fails before the deadline, the node returns what the first step returned, as Splitter and Switch
// nodes do.
//
// The deadline is measured from when the node starts, with the monotonic clock, and never extends an
// earlier deadline of ctx. When the node returns, the requests still in flight are cancelled. This
// closes their connections to the models, but whether the model servers stop computing depends on
// each server.
func routeFallbackNode(ctx context.Context, nodeName string, node v1alpha1.InferenceRouter, graph v1alpha1.InferenceGraphSpec, input []byte, headers http.Header) ([]byte, int, error) {
	if node.DeadlineMillis == nil || *node.DeadlineMillis < 1 {
		return nil, http.StatusInternalServerError, fmt.Errorf("fallback node %q needs deadlineMillis of at least 1", nodeName)
	}
	if len(node.Steps) == 0 {
		return nil, http.StatusInternalServerError, fmt.Errorf("fallback node %q has no steps", nodeName)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, time.Duration(*node.DeadlineMillis)*time.Millisecond)
	defer cancel()

	// Buffered so that steps still running when the node returns can deliver their result and exit.
	resultChan := make(chan fallbackStepResult, len(node.Steps))
	for i := range node.Steps {
		step := &node.Steps[i]
		log.Info("Starting execution of step", "node", nodeName, "stepName", step.StepName)
		go func() {
			response, statusCode, err := executeStep(ctx, step, graph, input, headers)
			resultChan <- fallbackStepResult{index: i, response: response, statusCode: statusCode, err: err}
		}()
	}

	results := make([]*fallbackStepResult, len(node.Steps))
	record := func(r fallbackStepResult) {
		results[r.index] = &r
	}
	// Once every step has returned, firstSuccessfulStep has decided, so this loop always ends.
	for {
		select {
		case r := <-resultChan:
			record(r)
			if index, decided := firstSuccessfulStep(results, false); decided {
				return fallbackNodeResponse(ctx, nodeName, node, results, index, start)
			}
		case <-ctx.Done():
			// A step may have returned at the same moment the deadline was reached.
			for drained := false; !drained; {
				select {
				case r := <-resultChan:
					record(r)
				default:
					drained = true
				}
			}
			index, _ := firstSuccessfulStep(results, true)
			return fallbackNodeResponse(ctx, nodeName, node, results, index, start)
		}
	}
}

func fallbackNodeResponse(ctx context.Context, nodeName string, node v1alpha1.InferenceRouter, results []*fallbackStepResult, index int, start time.Time) ([]byte, int, error) {
	elapsed := time.Since(start)
	if index >= 0 {
		r := results[index]
		log.Info("Fallback node selected a step", "node", nodeName, "stepName", node.Steps[index].StepName,
			"stepIndex", index, "fallback", index > 0, "elapsed", elapsed)
		return r.response, r.statusCode, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			// The deadline of ctx may come from a parent node and be earlier than deadlineMillis.
			deadline, _ := ctx.Deadline()
			err := fmt.Errorf("no step of fallback node %q succeeded within its deadline of %v",
				nodeName, deadline.Sub(start).Round(time.Millisecond))
			log.Error(err, "Fallback node failed", "node", nodeName, "elapsed", elapsed)
			return nil, http.StatusGatewayTimeout, err
		}
		// The client went away: nobody reads this response.
		return nil, http.StatusInternalServerError, ctxErr
	}
	first := results[0]
	log.Info("Every step of the fallback node failed, returning the first step's result", "node", nodeName,
		"stepName", node.Steps[0].StepName, "statusCode", first.statusCode, "error", first.err, "elapsed", elapsed)
	if first.err != nil {
		return nil, http.StatusInternalServerError, first.err
	}
	return first.response, first.statusCode, nil
}
