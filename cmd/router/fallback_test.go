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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
)

// never is a gate that is never opened: a mock model behind it answers only when its request is cancelled.
var never = make(chan struct{})

// mockModel is a model server whose answer is held back until a gate is closed. It records when it
// is called, when it answers and when the router cancels a request it has not answered yet.
type mockModel struct {
	*httptest.Server
	called    chan struct{}
	answered  chan struct{}
	cancelled chan struct{}
}

// newMockModel starts a model that answers with status and a body naming the model once gate is
// closed. A nil gate answers right away.
func newMockModel(t *testing.T, name string, status int, gate <-chan struct{}) *mockModel {
	t.Helper()
	m := &mockModel{
		called:    make(chan struct{}, 100),
		answered:  make(chan struct{}, 100),
		cancelled: make(chan struct{}, 100),
	}
	stop := make(chan struct{})
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		m.called <- struct{}{}
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				m.cancelled <- struct{}{}
				return
			case <-stop:
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"predictions":[%q]}`, name)
		m.answered <- struct{}{}
	}))
	t.Cleanup(func() {
		close(stop)
		m.Close()
	})
	return m
}

func body(name string) []byte {
	return []byte(fmt.Sprintf(`{"predictions":[%q]}`, name))
}

// waitFor fails the test if ch does not receive within a generous timeout.
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting until %s", what)
	}
}

// fallbackGraph returns a graph whose root Fallback node prefers the steps in the order given.
func fallbackGraph(deadlineMillis int64, urls ...string) v1alpha1.InferenceGraphSpec {
	steps := make([]v1alpha1.InferenceStep, len(urls))
	for i, u := range urls {
		steps[i] = v1alpha1.InferenceStep{
			StepName:        fmt.Sprintf("step-%d", i),
			InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: u},
		}
	}
	return v1alpha1.InferenceGraphSpec{
		Nodes: map[string]v1alpha1.InferenceRouter{
			v1alpha1.GraphRootNodeName: {
				RouterType:     v1alpha1.Fallback,
				DeadlineMillis: &deadlineMillis,
				Steps:          steps,
			},
		},
	}
}

type routeResult struct {
	response   []byte
	statusCode int
	err        error
	elapsed    time.Duration
}

// routeAsync runs the root node in the background, so a test can act on the models while it runs.
func routeAsync(ctx context.Context, graph v1alpha1.InferenceGraphSpec, input []byte) <-chan routeResult {
	done := make(chan routeResult, 1)
	go func() {
		start := time.Now()
		response, statusCode, err := routeStep(ctx, v1alpha1.GraphRootNodeName, graph, input, http.Header{})
		done <- routeResult{response, statusCode, err, time.Since(start)}
	}()
	return done
}

func waitResult(t *testing.T, done <-chan routeResult) routeResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the fallback node did not return")
		return routeResult{}
	}
}

// fallbackGoroutines counts the live step goroutines started by Fallback nodes.
func fallbackGoroutines() int {
	stacks := make([]byte, 1<<20)
	stacks = stacks[:runtime.Stack(stacks, true)]
	return bytes.Count(stacks, []byte("router.routeFallbackNode.func"))
}

func assertNoFallbackGoroutines(t *testing.T) {
	t.Helper()
	assert.Eventually(t, func() bool { return fallbackGoroutines() == 0 }, 10*time.Second, 10*time.Millisecond,
		"fallback step goroutines are still running after the node returned")
}

const longDeadline = 60_000 // ms, long enough that reaching it fails the test

func TestFallbackReturnsPreferredWhenItSucceedsAfterTheFallback(t *testing.T) {
	release := make(chan struct{})
	preferred := newMockModel(t, "preferred", http.StatusOK, release)
	fast := newMockModel(t, "fast", http.StatusOK, nil)

	done := routeAsync(t.Context(), fallbackGraph(longDeadline, preferred.URL, fast.URL), []byte(`{}`))
	waitFor(t, fast.answered, "the fast model answers")
	waitFor(t, preferred.called, "the preferred model is called")
	select {
	case r := <-done:
		t.Fatalf("the node returned %s before the preferred model answered", r.response)
	default:
	}
	close(release)

	r := waitResult(t, done)
	require.NoError(t, r.err)
	assert.Equal(t, http.StatusOK, r.statusCode)
	assert.Equal(t, body("preferred"), r.response)
	assertNoFallbackGoroutines(t)
}

func TestFallbackReturnsPreferredWhenItSucceedsFirst(t *testing.T) {
	release := make(chan struct{})
	preferred := newMockModel(t, "preferred", http.StatusOK, release)
	fast := newMockModel(t, "fast", http.StatusOK, never)

	done := routeAsync(t.Context(), fallbackGraph(longDeadline, preferred.URL, fast.URL), []byte(`{}`))
	// Without waiting, the router could cancel the fast call before it reaches the fast model.
	waitFor(t, fast.called, "the fast model is called")
	close(release)

	r := waitResult(t, done)
	require.NoError(t, r.err)
	assert.Equal(t, body("preferred"), r.response)
	waitFor(t, fast.cancelled, "the router cancels the request to the fast model")
	assertNoFallbackGoroutines(t)
}

func TestFallbackReturnsFallbackWhenPreferredMissesTheDeadline(t *testing.T) {
	const deadline = 100 * time.Millisecond
	preferred := newMockModel(t, "preferred", http.StatusOK, never)
	fast := newMockModel(t, "fast", http.StatusOK, nil)

	r := waitResult(t, routeAsync(t.Context(), fallbackGraph(deadline.Milliseconds(), preferred.URL, fast.URL), []byte(`{}`)))
	require.NoError(t, r.err)
	assert.Equal(t, http.StatusOK, r.statusCode)
	assert.Equal(t, body("fast"), r.response)
	assert.GreaterOrEqual(t, r.elapsed, deadline, "the node should wait for the preferred model until the deadline")
	// Scheduling and the race detector add some delay; the overshoot is normally well under a millisecond.
	assert.Less(t, r.elapsed, deadline+time.Second, "the node should return at the deadline")
	t.Logf("returned %v after a %v deadline", r.elapsed-deadline, deadline)
	waitFor(t, preferred.cancelled, "the router cancels the request to the preferred model")
	assertNoFallbackGoroutines(t)
}

func TestFallbackDoesNotWaitForTheDeadlineWhenPreferredFails(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	for name, preferredURL := range map[string]func(t *testing.T) string{
		"error status": func(t *testing.T) string {
			return newMockModel(t, "preferred", http.StatusInternalServerError, nil).URL
		},
		"connection refused": func(_ *testing.T) string { return closed.URL },
	} {
		t.Run(name, func(t *testing.T) {
			fast := newMockModel(t, "fast", http.StatusOK, nil)
			r := waitResult(t, routeAsync(t.Context(), fallbackGraph(longDeadline, preferredURL(t), fast.URL), []byte(`{}`)))
			require.NoError(t, r.err)
			assert.Equal(t, http.StatusOK, r.statusCode)
			assert.Equal(t, body("fast"), r.response)
			assertNoFallbackGoroutines(t)
		})
	}
}

func TestFallbackReturnsPreferredWhenFallbackFails(t *testing.T) {
	release := make(chan struct{})
	preferred := newMockModel(t, "preferred", http.StatusOK, release)
	fast := newMockModel(t, "fast", http.StatusServiceUnavailable, nil)

	done := routeAsync(t.Context(), fallbackGraph(longDeadline, preferred.URL, fast.URL), []byte(`{}`))
	waitFor(t, fast.answered, "the fast model fails")
	close(release)

	r := waitResult(t, done)
	require.NoError(t, r.err)
	assert.Equal(t, http.StatusOK, r.statusCode)
	assert.Equal(t, body("preferred"), r.response)
}

func TestFallbackReturnsTheFirstStepResultWhenEveryStepFails(t *testing.T) {
	preferred := newMockModel(t, "preferred", http.StatusServiceUnavailable, nil)
	fast := newMockModel(t, "fast", http.StatusInternalServerError, nil)

	r := waitResult(t, routeAsync(t.Context(), fallbackGraph(longDeadline, preferred.URL, fast.URL), []byte(`{}`)))
	require.NoError(t, r.err)
	assert.Equal(t, http.StatusServiceUnavailable, r.statusCode, "the first step's status is returned, as Splitter and Switch do")
	assert.Equal(t, body("preferred"), r.response)
	assert.Less(t, r.elapsed, 10*time.Second, "the node should not wait for the deadline")
}

func TestFallbackFailsWhenEveryStepFailsToConnect(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	r := waitResult(t, routeAsync(t.Context(), fallbackGraph(longDeadline, closed.URL, closed.URL), []byte(`{}`)))
	require.Error(t, r.err)
	assert.Equal(t, http.StatusInternalServerError, r.statusCode)
	assert.Nil(t, r.response)
}

func TestFallbackFailsWithGatewayTimeoutWhenNoStepSucceedsInTime(t *testing.T) {
	testCases := map[string]struct {
		fastStatus int
		fastGate   <-chan struct{}
	}{
		"every step misses the deadline":                                {fastStatus: http.StatusOK, fastGate: never},
		"the fallback fails and the preferred step misses the deadline": {fastStatus: http.StatusInternalServerError},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			preferred := newMockModel(t, "preferred", http.StatusOK, never)
			fast := newMockModel(t, "fast", tc.fastStatus, tc.fastGate)

			r := waitResult(t, routeAsync(t.Context(), fallbackGraph(50, preferred.URL, fast.URL), []byte(`{}`)))
			require.Error(t, r.err)
			assert.Contains(t, r.err.Error(), "within its deadline of 50ms")
			assert.Equal(t, http.StatusGatewayTimeout, r.statusCode)
			assert.Nil(t, r.response, "a Fallback node never makes up a response")
			waitFor(t, preferred.cancelled, "the router cancels the request to the preferred model")
			if tc.fastGate != nil {
				waitFor(t, fast.cancelled, "the router cancels the request to the fast model")
			}
			assertNoFallbackGoroutines(t)
		})
	}
}

func TestFallbackHonoursAnEarlierParentDeadline(t *testing.T) {
	const parentDeadline = 100 * time.Millisecond

	t.Run("the fallback succeeded", func(t *testing.T) {
		preferred := newMockModel(t, "preferred", http.StatusOK, never)
		fast := newMockModel(t, "fast", http.StatusOK, nil)
		ctx, cancel := context.WithTimeout(t.Context(), parentDeadline)
		defer cancel()

		r := waitResult(t, routeAsync(ctx, fallbackGraph(longDeadline, preferred.URL, fast.URL), []byte(`{}`)))
		require.NoError(t, r.err)
		assert.Equal(t, body("fast"), r.response)
		assert.Less(t, r.elapsed, 10*time.Second, "the parent deadline should end the node, not deadlineMillis")
		waitFor(t, preferred.cancelled, "the router cancels the request to the preferred model")
	})

	t.Run("no step succeeded", func(t *testing.T) {
		preferred := newMockModel(t, "preferred", http.StatusOK, never)
		fast := newMockModel(t, "fast", http.StatusOK, never)
		ctx, cancel := context.WithTimeout(t.Context(), parentDeadline)
		defer cancel()

		r := waitResult(t, routeAsync(ctx, fallbackGraph(longDeadline, preferred.URL, fast.URL), []byte(`{}`)))
		require.Error(t, r.err)
		assert.Equal(t, http.StatusGatewayTimeout, r.statusCode)
		assert.NotContains(t, r.err.Error(), "1m0s", "the error should name the parent's deadline")
	})
	assertNoFallbackGoroutines(t)
}

func TestFallbackStopsWhenTheCallerCancels(t *testing.T) {
	preferred := newMockModel(t, "preferred", http.StatusOK, never)
	fast := newMockModel(t, "fast", http.StatusOK, never)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := routeAsync(ctx, fallbackGraph(longDeadline, preferred.URL, fast.URL), []byte(`{}`))
	waitFor(t, preferred.called, "the preferred model is called")
	waitFor(t, fast.called, "the fast model is called")
	cancel()

	r := waitResult(t, done)
	require.ErrorIs(t, r.err, context.Canceled)
	waitFor(t, preferred.cancelled, "the router cancels the request to the preferred model")
	waitFor(t, fast.cancelled, "the router cancels the request to the fast model")
	assertNoFallbackGoroutines(t)
}

func TestFallbackCancelsANestedNodeStep(t *testing.T) {
	preprocess := newMockModel(t, "preprocess", http.StatusOK, nil)
	preferred := newMockModel(t, "preferred", http.StatusOK, never)
	fast := newMockModel(t, "fast", http.StatusOK, nil)
	deadline := int64(100)
	graph := v1alpha1.InferenceGraphSpec{
		Nodes: map[string]v1alpha1.InferenceRouter{
			v1alpha1.GraphRootNodeName: {
				RouterType:     v1alpha1.Fallback,
				DeadlineMillis: &deadline,
				Steps: []v1alpha1.InferenceStep{
					{StepName: "pipeline", InferenceTarget: v1alpha1.InferenceTarget{NodeName: "pipeline"}},
					{StepName: "fast", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: fast.URL}},
				},
			},
			"pipeline": {
				RouterType: v1alpha1.Sequence,
				Steps: []v1alpha1.InferenceStep{
					{StepName: "preprocess", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: preprocess.URL}},
					{StepName: "preferred", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: preferred.URL}, Data: "$response"},
				},
			},
		},
	}

	r := waitResult(t, routeAsync(t.Context(), graph, []byte(`{}`)))
	require.NoError(t, r.err)
	assert.Equal(t, body("fast"), r.response)
	waitFor(t, preferred.cancelled, "the router cancels the request inside the nested node")
	assertNoFallbackGoroutines(t)
}

// A Fallback node that misses its deadline fails the graph with 504, also when it is the step of
// another node.
func TestFallbackNestedInAnotherNodeFailsWithGatewayTimeout(t *testing.T) {
	hundred := int64(100)
	testCases := map[string]v1alpha1.InferenceRouter{
		"Sequence": {RouterType: v1alpha1.Sequence},
		"Splitter": {RouterType: v1alpha1.Splitter},
		"Switch":   {RouterType: v1alpha1.Switch},
		"Ensemble": {RouterType: v1alpha1.Ensemble},
	}
	for name, parent := range testCases {
		t.Run(name, func(t *testing.T) {
			preferred := newMockModel(t, "preferred", http.StatusOK, never)
			deadline := int64(50)
			parent.Steps = []v1alpha1.InferenceStep{{
				StepName:        "fallback",
				InferenceTarget: v1alpha1.InferenceTarget{NodeName: "fallback"},
				Weight:          &hundred, // Splitter
			}}
			if parent.RouterType == v1alpha1.Switch {
				// In a Sequence, a condition would be checked against the previous step's response.
				parent.Steps[0].Condition = "instances"
			}
			graph := v1alpha1.InferenceGraphSpec{
				Nodes: map[string]v1alpha1.InferenceRouter{
					v1alpha1.GraphRootNodeName: parent,
					"fallback": {
						RouterType:     v1alpha1.Fallback,
						DeadlineMillis: &deadline,
						Steps: []v1alpha1.InferenceStep{
							{StepName: "preferred", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: preferred.URL}},
						},
					},
				},
			}

			r := waitResult(t, routeAsync(t.Context(), graph, []byte(`{"instances":[1]}`)))
			require.Error(t, r.err)
			assert.Contains(t, r.err.Error(), "within its deadline of 50ms")
			assert.Equal(t, http.StatusGatewayTimeout, r.statusCode)
			waitFor(t, preferred.cancelled, "the router cancels the request to the preferred model")
			assertNoFallbackGoroutines(t)
		})
	}
}

// Each request gets its own deadline: a request whose preferred model is slow does not delay or
// change the answer of another request.
func TestFallbackConcurrentRequestsAreIndependent(t *testing.T) {
	const requests = 20
	// The preferred model answers requests with an even id and holds the others until cancelled.
	stop := make(chan struct{})
	preferred := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID int }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.ID%2 == 1 {
			select {
			case <-r.Context().Done():
			case <-stop:
			}
			return
		}
		_, _ = fmt.Fprintf(w, `{"predictions":["preferred-%d"]}`, req.ID)
	}))
	t.Cleanup(func() { close(stop); preferred.Close() })
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID int }
		_ = json.NewDecoder(r.Body).Decode(&req)
		_, _ = fmt.Fprintf(w, `{"predictions":["fast-%d"]}`, req.ID)
	}))
	defer fast.Close()
	graph := fallbackGraph(200, preferred.URL, fast.URL)

	var wg sync.WaitGroup
	results := make([]routeResult, requests)
	for i := range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = <-routeAsync(t.Context(), graph, []byte(fmt.Sprintf(`{"id":%d}`, i)))
		}()
	}
	wg.Wait()

	for i, r := range results {
		require.NoError(t, r.err, "request %d", i)
		if i%2 == 0 {
			assert.Equal(t, []byte(fmt.Sprintf(`{"predictions":["preferred-%d"]}`, i)), r.response)
			assert.Less(t, r.elapsed, 200*time.Millisecond, "request %d should not wait for other requests' deadlines", i)
		} else {
			assert.Equal(t, []byte(fmt.Sprintf(`{"predictions":["fast-%d"]}`, i)), r.response)
		}
	}
	assertNoFallbackGoroutines(t)
}

func TestFallbackRejectsAMissingDeadline(t *testing.T) {
	model := newMockModel(t, "model", http.StatusOK, nil)
	graph := fallbackGraph(1, model.URL, model.URL)
	node := graph.Nodes[v1alpha1.GraphRootNodeName]
	node.DeadlineMillis = nil
	graph.Nodes[v1alpha1.GraphRootNodeName] = node

	_, statusCode, err := routeStep(t.Context(), v1alpha1.GraphRootNodeName, graph, []byte(`{}`), http.Header{})
	require.Error(t, err)
	assert.Equal(t, http.StatusInternalServerError, statusCode)
	assert.Empty(t, model.called, "no step should be called")
}

func TestFirstSuccessfulStep(t *testing.T) {
	ok := &fallbackStepResult{statusCode: http.StatusOK}
	failed := &fallbackStepResult{statusCode: http.StatusInternalServerError}
	errored := &fallbackStepResult{err: context.DeadlineExceeded}

	testCases := map[string]struct {
		results         []*fallbackStepResult
		deadlineReached bool
		index           int
		decided         bool
	}{
		"nothing returned yet":                       {results: []*fallbackStepResult{nil, nil}, index: -1},
		"the fallback returned first":                {results: []*fallbackStepResult{nil, ok}, index: -1},
		"the preferred step succeeded":               {results: []*fallbackStepResult{ok, nil}, index: 0, decided: true},
		"the preferred step failed":                  {results: []*fallbackStepResult{failed, ok}, index: 1, decided: true},
		"the preferred step errored":                 {results: []*fallbackStepResult{errored, ok}, index: 1, decided: true},
		"the preferred step failed, fallback runs":   {results: []*fallbackStepResult{failed, nil}, index: -1},
		"every step failed":                          {results: []*fallbackStepResult{failed, errored}, index: -1, decided: true},
		"deadline: the preferred step is running":    {results: []*fallbackStepResult{nil, ok}, deadlineReached: true, index: 1, decided: true},
		"deadline: both returned at the same moment": {results: []*fallbackStepResult{ok, ok}, deadlineReached: true, index: 0, decided: true},
		"deadline: only the second fallback is done": {results: []*fallbackStepResult{nil, nil, ok}, deadlineReached: true, index: 2, decided: true},
		"deadline: nothing succeeded":                {results: []*fallbackStepResult{nil, failed}, deadlineReached: true, index: -1, decided: true},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			index, decided := firstSuccessfulStep(tc.results, tc.deadlineReached)
			assert.Equal(t, tc.index, index)
			assert.Equal(t, tc.decided, decided)
		})
	}
}

// A node without deadlineMillis serializes as before, so existing graphs are unchanged.
func TestInferenceRouterWithoutDeadlineSerializesUnchanged(t *testing.T) {
	out, err := json.Marshal(v1alpha1.InferenceRouter{RouterType: v1alpha1.Ensemble})
	require.NoError(t, err)
	assert.JSONEq(t, `{"routerType":"Ensemble"}`, string(out))
}

func TestErrorStatusCode(t *testing.T) {
	testCases := map[string]struct {
		stepStatus int
		want       int
	}{
		"a nested Fallback node missed its deadline":        {stepStatus: http.StatusGatewayTimeout, want: http.StatusGatewayTimeout},
		"a nested Switch node matched no route":             {stepStatus: http.StatusNotFound, want: http.StatusNotFound},
		"the step's response could not be read":             {stepStatus: http.StatusOK, want: http.StatusInternalServerError},
		"the step failed without a status, e.g. on connect": {stepStatus: 0, want: http.StatusInternalServerError},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, errorStatusCode(tc.stepStatus))
		})
	}
}
