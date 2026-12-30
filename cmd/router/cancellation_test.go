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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
)

// blockingModel serves requests that never finish on their own. It reports on
// started when a request arrives and on cancelled when the router abandons it.
func blockingModel(t *testing.T) (url string, started, cancelled <-chan struct{}) {
	t.Helper()
	startedCh := make(chan struct{}, 8)
	cancelledCh := make(chan struct{}, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// net/http notices a closed connection only after the body is read.
		_, _ = io.Copy(io.Discard, r.Body)
		startedCh <- struct{}{}
		select {
		case <-r.Context().Done():
			cancelledCh <- struct{}{}
		case <-time.After(30 * time.Second):
			_, _ = w.Write([]byte(`{"predictions":[1]}`))
		}
	}))
	t.Cleanup(server.Close)
	return server.URL, startedCh, cancelledCh
}

// useGraph installs graph and timeouts as the router's globals for one test.
func useGraph(t *testing.T, graph v1alpha1.InferenceGraphSpec, timeouts *v1alpha1.InfereceGraphRouterTimeouts) {
	t.Helper()
	prevGraph, prevTimeouts := inferenceGraph, routerTimeouts
	inferenceGraph, routerTimeouts = &graph, timeouts
	t.Cleanup(func() { inferenceGraph, routerTimeouts = prevGraph, prevTimeouts })
}

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestGraphHandlerCancelsDownstreamCallsWhenClientLeaves(t *testing.T) {
	weight := int64(100)
	graphs := map[string]func(url string) v1alpha1.InferenceGraphSpec{
		"sequence": func(url string) v1alpha1.InferenceGraphSpec {
			return v1alpha1.InferenceGraphSpec{Nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{
					{StepName: "model", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: url}},
				}},
			}}
		},
		"ensemble": func(url string) v1alpha1.InferenceGraphSpec {
			return v1alpha1.InferenceGraphSpec{Nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Ensemble, Steps: []v1alpha1.InferenceStep{
					{StepName: "model", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: url}},
				}},
			}}
		},
		"splitter to nested node": func(url string) v1alpha1.InferenceGraphSpec {
			return v1alpha1.InferenceGraphSpec{Nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Splitter, Steps: []v1alpha1.InferenceStep{
					{StepName: "nested", Weight: &weight, InferenceTarget: v1alpha1.InferenceTarget{NodeName: "nested"}},
				}},
				"nested": {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{
					{StepName: "model", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: url}},
				}},
			}}
		},
	}

	for name, graph := range graphs {
		t.Run(name, func(t *testing.T) {
			stepsBefore := ensembleStepGoroutines()
			modelURL, started, cancelled := blockingModel(t)
			useGraph(t, graph(modelURL), nil)
			router := httptest.NewServer(http.HandlerFunc(graphHandler))
			t.Cleanup(func() {
				router.Close()
				assert.Eventually(t, func() bool {
					return ensembleStepGoroutines() <= stepsBefore
				}, 5*time.Second, 10*time.Millisecond)
			})

			ctx, cancel := context.WithCancel(t.Context())
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, router.URL, strings.NewReader(`{"instances":[1]}`))
			require.NoError(t, err)
			clientDone := make(chan struct{})
			go func() {
				defer close(clientDone)
				if resp, err := http.DefaultClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}()

			waitFor(t, started, "the model call to start")
			cancel()
			waitFor(t, clientDone, "the client to give up")
			waitFor(t, cancelled, "the router to cancel the model call")
		})
	}
}

func TestGraphHandlerCancelsDownstreamCallsAfterServerWriteTimeout(t *testing.T) {
	modelURL, started, cancelled := blockingModel(t)
	writeTimeout := int64(1)
	useGraph(t, v1alpha1.InferenceGraphSpec{Nodes: map[string]v1alpha1.InferenceRouter{
		v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{
			{StepName: "model", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: modelURL}},
		}},
	}}, &v1alpha1.InfereceGraphRouterTimeouts{ServerWrite: &writeTimeout})

	handlerDone := make(chan struct{})
	go func() {
		defer close(handlerDone)
		graphHandler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)))
	}()

	waitFor(t, started, "the model call to start")
	waitFor(t, cancelled, "the router to cancel the model call")
	waitFor(t, handlerDone, "the handler to return")
}

// slowBody delivers its content only after delay, like a slow upload.
type slowBody struct {
	delay time.Duration
	r     io.Reader
}

func (b *slowBody) Read(p []byte) (int, error) {
	if b.delay > 0 {
		time.Sleep(b.delay)
		b.delay = 0
	}
	return b.r.Read(p)
}

func TestGraphHandlerCountsBodyUploadAgainstServerWriteTimeout(t *testing.T) {
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"predictions":[1]}`))
	}))
	t.Cleanup(model.Close)
	writeTimeout := int64(1)
	useGraph(t, v1alpha1.InferenceGraphSpec{Nodes: map[string]v1alpha1.InferenceRouter{
		v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{
			{StepName: "model", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: model.URL}},
		}},
	}}, &v1alpha1.InfereceGraphRouterTimeouts{ServerWrite: &writeTimeout})

	// The upload outlasts serverWrite, so no response can be sent and the
	// model must not be called.
	body := &slowBody{delay: 1500 * time.Millisecond, r: strings.NewReader(`{}`)}
	graphHandler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", body))
	assert.Equal(t, int32(0), calls.Load())
}

func TestEnsembleCancelsRemainingStepsWhenHardDependencyFails(t *testing.T) {
	slowURL, started, cancelled := blockingModel(t)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Fail only once the slow step is in flight, so it has something to cancel.
		select {
		case <-started:
		case <-time.After(5 * time.Second):
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	t.Cleanup(failing.Close)

	graph := v1alpha1.InferenceGraphSpec{Nodes: map[string]v1alpha1.InferenceRouter{
		v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Ensemble, Steps: []v1alpha1.InferenceStep{
			{StepName: "failing", Dependency: v1alpha1.Hard, InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: failing.URL}},
			{StepName: "slow", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: slowURL}},
		}},
	}}

	stepsBefore := ensembleStepGoroutines()
	_, status, err := routeStep(t.Context(), v1alpha1.GraphRootNodeName, graph, []byte(`{}`), http.Header{})
	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, status)
	waitFor(t, cancelled, "the ensemble to cancel the slow step")
	assert.Eventually(t, func() bool {
		return ensembleStepGoroutines() <= stepsBefore
	}, 5*time.Second, 10*time.Millisecond)
}

type errorSpySink struct {
	base    logr.LogSink
	counter *atomic.Pointer[atomic.Int32]
}

func (s errorSpySink) Init(info logr.RuntimeInfo) { s.base.Init(info) }
func (s errorSpySink) Enabled(level int) bool     { return s.base.Enabled(level) }
func (s errorSpySink) Info(level int, msg string, keysAndValues ...any) {
	s.base.Info(level, msg, keysAndValues...)
}

func (s errorSpySink) Error(err error, msg string, keysAndValues ...any) {
	if c := s.counter.Load(); c != nil {
		c.Add(1)
	}
	s.base.Error(err, msg, keysAndValues...)
}

func (s errorSpySink) WithValues(keysAndValues ...any) logr.LogSink {
	return errorSpySink{base: s.base.WithValues(keysAndValues...), counter: s.counter}
}

func (s errorSpySink) WithName(name string) logr.LogSink {
	return errorSpySink{base: s.base.WithName(name), counter: s.counter}
}

var errorLogCounter atomic.Pointer[atomic.Int32]

func init() {
	log = logr.New(errorSpySink{base: log.GetSink(), counter: &errorLogCounter})
}

func captureErrorLogs(t *testing.T) *atomic.Int32 {
	t.Helper()
	var count atomic.Int32
	errorLogCounter.Store(&count)
	t.Cleanup(func() { errorLogCounter.Store(nil) })
	return &count
}

func TestCancelledCallsDoNotLogErrors(t *testing.T) {
	t.Run("failed hard step in ensemble", func(t *testing.T) {
		errorLogs := captureErrorLogs(t)
		slow1URL, started1, cancelled1 := blockingModel(t)
		slow2URL, started2, cancelled2 := blockingModel(t)
		failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-started1:
			case <-time.After(5 * time.Second):
			}
			select {
			case <-started2:
			case <-time.After(5 * time.Second):
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
		}))
		t.Cleanup(failing.Close)

		graph := v1alpha1.InferenceGraphSpec{Nodes: map[string]v1alpha1.InferenceRouter{
			v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Ensemble, Steps: []v1alpha1.InferenceStep{
				{StepName: "failing", Dependency: v1alpha1.Hard, InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: failing.URL}},
				{StepName: "slow1", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: slow1URL}},
				{StepName: "slow2", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: slow2URL}},
			}},
		}}

		stepsBefore := ensembleStepGoroutines()
		_, status, err := routeStep(t.Context(), v1alpha1.GraphRootNodeName, graph, []byte(`{}`), http.Header{})
		require.NoError(t, err)
		assert.Equal(t, http.StatusInternalServerError, status)
		waitFor(t, cancelled1, "slow1 to be cancelled")
		waitFor(t, cancelled2, "slow2 to be cancelled")
		assert.Eventually(t, func() bool {
			return ensembleStepGoroutines() <= stepsBefore
		}, 5*time.Second, 10*time.Millisecond)
		assert.Equal(t, int32(0), errorLogs.Load())
	})

	t.Run("client disconnects from ensemble", func(t *testing.T) {
		errorLogs := captureErrorLogs(t)
		slow1URL, started1, cancelled1 := blockingModel(t)
		slow2URL, started2, cancelled2 := blockingModel(t)
		slow3URL, started3, cancelled3 := blockingModel(t)
		useGraph(t, v1alpha1.InferenceGraphSpec{Nodes: map[string]v1alpha1.InferenceRouter{
			v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Ensemble, Steps: []v1alpha1.InferenceStep{
				{StepName: "slow1", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: slow1URL}},
				{StepName: "slow2", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: slow2URL}},
				{StepName: "slow3", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: slow3URL}},
			}},
		}}, nil)
		router := httptest.NewServer(http.HandlerFunc(graphHandler))

		stepsBefore := ensembleStepGoroutines()
		ctx, cancel := context.WithCancel(t.Context())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, router.URL, strings.NewReader(`{}`))
		require.NoError(t, err)
		clientDone := make(chan struct{})
		go func() {
			defer close(clientDone)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}()

		waitFor(t, started1, "slow1 to start")
		waitFor(t, started2, "slow2 to start")
		waitFor(t, started3, "slow3 to start")
		cancel()
		waitFor(t, clientDone, "client to give up")
		waitFor(t, cancelled1, "slow1 to be cancelled")
		waitFor(t, cancelled2, "slow2 to be cancelled")
		waitFor(t, cancelled3, "slow3 to be cancelled")
		router.Close()
		assert.Eventually(t, func() bool {
			return ensembleStepGoroutines() <= stepsBefore
		}, 5*time.Second, 10*time.Millisecond)
		assert.Equal(t, int32(0), errorLogs.Load())
	})

	t.Run("serverWrite timeout still logs error", func(t *testing.T) {
		errorLogs := captureErrorLogs(t)
		modelURL, started, cancelled := blockingModel(t)
		writeTimeout := int64(1)
		useGraph(t, v1alpha1.InferenceGraphSpec{Nodes: map[string]v1alpha1.InferenceRouter{
			v1alpha1.GraphRootNodeName: {RouterType: v1alpha1.Sequence, Steps: []v1alpha1.InferenceStep{
				{StepName: "model", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: modelURL}},
			}},
		}}, &v1alpha1.InfereceGraphRouterTimeouts{ServerWrite: &writeTimeout})

		handlerDone := make(chan struct{})
		go func() {
			defer close(handlerDone)
			graphHandler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)))
		}()

		waitFor(t, started, "model to start")
		waitFor(t, cancelled, "model to be cancelled")
		waitFor(t, handlerDone, "handler to return")
		assert.Greater(t, errorLogs.Load(), int32(0))
	})
}
