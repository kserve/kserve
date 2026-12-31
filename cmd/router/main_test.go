/*
Copyright 2023 The KServe Authors.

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
	"bufio"
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/wait"
	"knative.dev/pkg/apis"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/constants"
	pkgtest "github.com/kserve/kserve/pkg/testing"
)

func init() {
	pkgtest.SetupTestLogger()
}

func Int64Ptr(i int64) *int64 {
	return &i
}

func TestSimpleModelChainer(t *testing.T) {
	// Start a local HTTP server
	model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var request map[string]interface{}
		raw_request, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		err = json.Unmarshal(raw_request, &request)
		if err != nil {
			return
		}
		_, ok := request["instances"]
		assert.True(t, ok)

		response := map[string]interface{}{"predictions": "1"}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model1Url, err := apis.ParseURL(model1.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model1.Close()
	model2 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var request map[string]interface{}
		raw_request, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		err = json.Unmarshal(raw_request, &request)
		if err != nil {
			return
		}
		_, ok := request["predictions"]
		assert.True(t, ok)

		response := map[string]interface{}{"predictions": "2"}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model2Url, err := apis.ParseURL(model2.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model2.Close()

	graphSpec := v1alpha1.InferenceGraphSpec{
		Nodes: map[string]v1alpha1.InferenceRouter{
			"root": {
				RouterType: v1alpha1.Sequence,
				Steps: []v1alpha1.InferenceStep{
					{
						StepName: "model1",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: model1Url.String(),
						},
						MapPredictionsToInstances: true,
					},
					{
						StepName: "model2",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: model2Url.String(),
						},
						Data: "$response",
					},
				},
			},
		},
	}
	input := map[string]interface{}{
		"predictions": []string{
			"test",
			"test2",
		},
	}
	jsonBytes, _ := json.Marshal(input)
	headers := http.Header{
		"Authorization": {"Bearer Token"},
	}

	res, _, err := routeStep("root", graphSpec, jsonBytes, headers)
	if err != nil {
		t.Fatalf("routeStep failed: %v", err)
	}
	var response map[string]interface{}
	err = json.Unmarshal(res, &response)
	if err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	expectedResponse := map[string]interface{}{
		"predictions": "2",
	}
	t.Logf("final response:%v", response)
	assert.Equal(t, expectedResponse, response)
}

func TestSimpleModelEnsemble(t *testing.T) {
	// Start a local HTTP server
	model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		response := map[string]interface{}{"predictions": "1"}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model1Url, err := apis.ParseURL(model1.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model1.Close()
	model2 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatalf("failed to read request body: %v", err)
		}
		response := map[string]interface{}{"predictions": "2"}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model2Url, err := apis.ParseURL(model2.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model2.Close()

	graphSpec := v1alpha1.InferenceGraphSpec{
		Nodes: map[string]v1alpha1.InferenceRouter{
			"root": {
				RouterType: v1alpha1.Ensemble,
				Steps: []v1alpha1.InferenceStep{
					{
						StepName: "model1",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: model1Url.String(),
						},
					},
					{
						StepName: "model2",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: model2Url.String(),
						},
					},
				},
			},
		},
	}
	input := map[string]interface{}{
		"instances": []string{
			"test",
			"test2",
		},
	}
	jsonBytes, _ := json.Marshal(input)
	headers := http.Header{
		"Authorization": {"Bearer Token"},
	}
	res, _, err := routeStep("root", graphSpec, jsonBytes, headers)
	if err != nil {
		t.Fatalf("routeStep failed: %v", err)
	}
	var response map[string]interface{}
	err = json.Unmarshal(res, &response)
	if err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	expectedResponse := map[string]interface{}{
		"model1": map[string]interface{}{
			"predictions": "1",
		},
		"model2": map[string]interface{}{
			"predictions": "2",
		},
	}
	t.Logf("final response:%v", response)
	assert.Equal(t, expectedResponse, response)
}

// ensembleStepGoroutines counts the live goroutines started by routeStep for ensemble steps.
func ensembleStepGoroutines() int {
	stacks := make([]byte, 1<<20)
	stacks = stacks[:runtime.Stack(stacks, true)]
	return bytes.Count(stacks, []byte("router.routeStep.func"))
}

func TestEnsembleEarlyReturnDoesNotLeakStepGoroutines(t *testing.T) {
	failedStep := func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusInternalServerError)
		_, _ = rw.Write([]byte(`{"error": "failed"}`))
	}
	invalidStep := func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte("not json"))
	}

	testCases := map[string]struct {
		firstStep      http.HandlerFunc
		firstStepDep   v1alpha1.InferenceStepDependencyType
		slowStepBody   string
		expectedStatus int
		expectedErr    bool
	}{
		"failed hard dependency returns before a slower step responds": {
			firstStep:      failedStep,
			firstStepDep:   v1alpha1.Hard,
			slowStepBody:   `{"predictions": "slow"}`,
			expectedStatus: http.StatusInternalServerError,
		},
		"step error returns before a slower step responds": {
			firstStep:      invalidStep,
			slowStepBody:   `{"predictions": "slow"}`,
			expectedStatus: http.StatusInternalServerError,
			expectedErr:    true,
		},
		"step error returns before a slower step also errors": {
			firstStep:      invalidStep,
			slowStepBody:   "not json",
			expectedStatus: http.StatusInternalServerError,
			expectedErr:    true,
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			first := httptest.NewServer(tc.firstStep)
			defer first.Close()

			release := make(chan struct{})
			releaseSlowStep := sync.OnceFunc(func() { close(release) })
			slow := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
				<-release
				_, _ = rw.Write([]byte(tc.slowStepBody))
			}))
			defer slow.Close()
			defer releaseSlowStep()

			graphSpec := v1alpha1.InferenceGraphSpec{
				Nodes: map[string]v1alpha1.InferenceRouter{
					v1alpha1.GraphRootNodeName: {
						RouterType: v1alpha1.Ensemble,
						Steps: []v1alpha1.InferenceStep{
							{
								StepName:        "first",
								InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: first.URL},
								Dependency:      tc.firstStepDep,
							},
							{
								StepName:        "slow",
								InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: slow.URL},
							},
							// A second late step makes errChan hold more than one undelivered error.
							{
								StepName:        "slow-too",
								InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: slow.URL},
							},
						},
					},
				},
			}

			stepsBefore := ensembleStepGoroutines()
			var statusCode int
			var err error
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				_, statusCode, err = routeStep(v1alpha1.GraphRootNodeName, graphSpec, []byte("{}"), http.Header{})
			}()
			select {
			case <-returned:
			case <-time.After(5 * time.Second):
				t.Fatal("the ensemble node should return without waiting for the slow steps")
			}

			require.Greater(t, ensembleStepGoroutines(), stepsBefore, "the slow steps should still be running")
			releaseSlowStep()

			assert.Equal(t, tc.expectedStatus, statusCode)
			if tc.expectedErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Eventually(t, func() bool {
				return ensembleStepGoroutines() <= stepsBefore
			}, 5*time.Second, 10*time.Millisecond, "ensemble step goroutines are still running after the node returned")
		})
	}
}

func TestInferenceGraphWithCondition(t *testing.T) {
	// Start a local HTTP server
	model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		response := map[string]interface{}{
			"predictions": []map[string]interface{}{
				{
					"label": "cat",
					"score": []float32{
						0.1, 0.9,
					},
				},
			},
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model1Url, err := apis.ParseURL(model1.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model1.Close()
	model2 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		response := map[string]interface{}{
			"predictions": []map[string]interface{}{
				{
					"label": "dog",
					"score": []float32{
						0.8, 0.2,
					},
				},
			},
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model2Url, err := apis.ParseURL(model2.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model2.Close()

	// Start a local HTTP server
	model3 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		response := map[string]interface{}{
			"predictions": []map[string]interface{}{
				{
					"label": "beagle",
					"score": []float32{
						0.1, 0.9,
					},
				},
			},
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model3Url, err := apis.ParseURL(model3.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model3.Close()
	model4 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		response := map[string]interface{}{
			"predictions": []map[string]interface{}{
				{
					"label": "poodle",
					"score": []float32{
						0.8, 0.2,
					},
				},
			},
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model4Url, err := apis.ParseURL(model4.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model4.Close()

	graphSpec := v1alpha1.InferenceGraphSpec{
		Nodes: map[string]v1alpha1.InferenceRouter{
			"root": {
				RouterType: v1alpha1.Sequence,
				Steps: []v1alpha1.InferenceStep{
					{
						StepName: "step1",
						InferenceTarget: v1alpha1.InferenceTarget{
							NodeName: "animal-categorize",
						},
					},
					{
						StepName: "step2",
						InferenceTarget: v1alpha1.InferenceTarget{
							NodeName: "breed-categorize",
						},
						Condition: "predictions.#(label==\"dog\")",
					},
				},
			},
			"animal-categorize": {
				RouterType: v1alpha1.Switch,
				Steps: []v1alpha1.InferenceStep{
					{
						StepName: "model1",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: model1Url.String(),
						},
						Condition: "instances.#(modelId==\"1\")",
					},
					{
						StepName: "model2",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: model2Url.String(),
						},
						Condition: "instances.#(modelId==\"2\")",
					},
				},
			},
			"breed-categorize": {
				RouterType: v1alpha1.Ensemble,
				Steps: []v1alpha1.InferenceStep{
					{
						StepName: "model3",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: model3Url.String(),
						},
					},
					{
						StepName: "model4",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: model4Url.String(),
						},
					},
				},
			},
		},
	}
	input := map[string]interface{}{
		"instances": []map[string]string{
			{"modelId": "2"},
		},
	}
	jsonBytes, _ := json.Marshal(input)
	headers := http.Header{
		"Authorization": {"Bearer Token"},
	}
	res, _, err := routeStep("root", graphSpec, jsonBytes, headers)
	if err != nil {
		t.Fatalf("routeStep failed: %v", err)
	}
	var response map[string]interface{}
	err = json.Unmarshal(res, &response)
	if err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	expectedModel3Response := map[string]interface{}{
		"predictions": []interface{}{
			map[string]interface{}{
				"label": "beagle",
				"score": []interface{}{
					0.1, 0.9,
				},
			},
		},
	}

	expectedModel4Response := map[string]interface{}{
		"predictions": []interface{}{
			map[string]interface{}{
				"label": "poodle",
				"score": []interface{}{
					0.8, 0.2,
				},
			},
		},
	}
	t.Logf("final response:%v", response)
	assert.Equal(t, expectedModel3Response, response["model3"])
	assert.Equal(t, expectedModel4Response, response["model4"])
}

func TestInferenceGraphSequenceWithUnmetCondition(t *testing.T) {
	// Start a local HTTP server
	model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		response := map[string]interface{}{
			"predictions": []map[string]interface{}{
				{
					"label": "cat",
					"score": []float32{
						0.8, 0.2,
					},
				},
			},
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model1Url, err := apis.ParseURL(model1.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model1.Close()

	graphSpec := v1alpha1.InferenceGraphSpec{
		Nodes: map[string]v1alpha1.InferenceRouter{
			"root": {
				RouterType: v1alpha1.Sequence,
				Steps: []v1alpha1.InferenceStep{
					{
						StepName: "step1",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: model1Url.String(),
						},
					},
					{
						StepName: "step2",
						InferenceTarget: v1alpha1.InferenceTarget{
							ServiceURL: "http://dummy", // Because in this test, this step won't be run.
						},
						Condition: "predictions.#(label==\"dog\")",
					},
				},
			},
		},
	}
	input := map[string]interface{}{
		"instances": []map[string]string{
			{"modelId": "1"},
		},
	}
	jsonBytes, _ := json.Marshal(input)
	headers := http.Header{}
	res, statusCode, err := routeStep("root", graphSpec, jsonBytes, headers)
	if err != nil {
		t.Fatalf("routeStep failed: %v", err)
	}

	// Despite the condition for step2 is unmet, a 200 status code is expected.
	assert.Equal(t, http.StatusOK, statusCode)

	var response map[string]interface{}
	err = json.Unmarshal(res, &response)
	if err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	expectedResponse := map[string]interface{}{
		"predictions": []interface{}{
			map[string]interface{}{
				"label": "cat",
				"score": []interface{}{
					0.8, 0.2,
				},
			},
		},
	}
	t.Logf("final response:%v", response)
	assert.Equal(t, expectedResponse, response)
}

func TestCallServiceWhenNoneHeadersToPropagateIsEmpty(t *testing.T) {
	// Start a local HTTP server
	model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		// Putting headers as part of response so that we can assert the headers' presence later
		response := make(map[string]interface{})
		response["predictions"] = "1"
		matchedHeaders := map[string]bool{}
		for _, p := range compiledHeaderPatterns {
			for h, values := range req.Header {
				if _, ok := matchedHeaders[h]; !ok && p.MatchString(h) {
					matchedHeaders[h] = true
					response[h] = values[0]
				}
			}
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model1Url, err := apis.ParseURL(model1.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model1.Close()

	input := map[string]interface{}{
		"instances": []string{
			"test",
			"test2",
		},
	}
	jsonBytes, _ := json.Marshal(input)
	headers := http.Header{
		"Authorization":   {"Bearer Token"},
		"Test-Header-Key": {"Test-Header-Value"},
	}
	// Propagating no header
	compiledHeaderPatterns = []*regexp.Regexp{}
	res, _, err := callService(model1Url.String(), jsonBytes, headers)
	if err != nil {
		t.Fatalf("callService failed: %v", err)
	}
	var response map[string]interface{}
	err = json.Unmarshal(res, &response)
	if err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	expectedResponse := map[string]interface{}{
		"predictions": "1",
	}
	t.Logf("final response:%v", response)
	assert.Equal(t, expectedResponse, response)
}

func TestCallServiceWhen1HeaderToPropagate(t *testing.T) {
	// Start a local HTTP serverq
	model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		// Putting headers as part of response so that we can assert the headers' presence later
		response := make(map[string]interface{})
		response["predictions"] = "1"
		matchedHeaders := map[string]bool{}
		for _, p := range compiledHeaderPatterns {
			for h, values := range req.Header {
				if _, ok := matchedHeaders[h]; !ok && p.MatchString(h) {
					matchedHeaders[h] = true
					response[h] = values[0]
				}
			}
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model1Url, err := apis.ParseURL(model1.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model1.Close()

	input := map[string]interface{}{
		"instances": []string{
			"test",
			"test2",
		},
	}
	jsonBytes, _ := json.Marshal(input)
	headers := http.Header{
		"Authorization":   {"Bearer Token"},
		"Test-Header-Key": {"Test-Header-Value"},
	}
	// Propagating only 1 header "Test-Header-Key"
	headersToPropagate := []string{"Test-Header-Key"}
	compiledHeaderPatterns, err = compilePatterns(headersToPropagate)
	require.NoError(t, err)

	res, _, err := callService(model1Url.String(), jsonBytes, headers)
	require.NoError(t, err)

	var response map[string]interface{}
	err = json.Unmarshal(res, &response)
	require.NoError(t, err)

	expectedResponse := map[string]interface{}{
		"predictions":     "1",
		"Test-Header-Key": "Test-Header-Value",
	}
	t.Logf("final response:%v", response)
	assert.Equal(t, expectedResponse, response)
}

func TestCallServiceWhenMultipleHeadersToPropagate(t *testing.T) {
	// Start a local HTTP server
	model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		// Putting headers as part of response so that we can assert the headers' presence later
		response := make(map[string]interface{})
		response["predictions"] = "1"
		matchedHeaders := map[string]bool{}
		for _, p := range compiledHeaderPatterns {
			for h, values := range req.Header {
				if _, ok := matchedHeaders[h]; !ok && p.MatchString(h) {
					matchedHeaders[h] = true
					response[h] = values[0]
				}
			}
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model1Url, err := apis.ParseURL(model1.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model1.Close()

	input := map[string]interface{}{
		"instances": []string{
			"test",
			"test2",
		},
	}
	jsonBytes, _ := json.Marshal(input)
	headers := http.Header{
		"Authorization":   {"Bearer Token"},
		"Test-Header-Key": {"Test-Header-Value"},
	}
	// Propagating multiple headers "Test-Header-Key"
	headersToPropagate := []string{"Test-Header-Key", "Authorization"}
	compiledHeaderPatterns, err = compilePatterns(headersToPropagate)
	require.NoError(t, err)

	res, _, err := callService(model1Url.String(), jsonBytes, headers)
	if err != nil {
		t.Fatalf("callService failed: %v", err)
	}
	var response map[string]interface{}
	err = json.Unmarshal(res, &response)
	if err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	expectedResponse := map[string]interface{}{
		"predictions":     "1",
		"Test-Header-Key": "Test-Header-Value",
		"Authorization":   "Bearer Token",
	}
	t.Logf("final response:%v", response)
	assert.Equal(t, expectedResponse, response)
}

func TestMalformedURL(t *testing.T) {
	malformedURL := "http://single-1.default.{$your-domain}/switch"
	_, response, err := callService(malformedURL, []byte{}, http.Header{})
	require.Error(t, err)
	require.Equal(t, 500, response)
}

func TestCallServiceWhenMultipleHeadersToPropagateUsingPatterns(t *testing.T) {
	// Start a local HTTP server
	model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		// Putting headers as part of response so that we can assert the headers' presence later
		response := make(map[string]interface{})
		response["predictions"] = "1"
		matchedHeaders := map[string]bool{}
		for _, p := range compiledHeaderPatterns {
			for h, values := range req.Header {
				if _, ok := matchedHeaders[h]; !ok && p.MatchString(h) {
					matchedHeaders[h] = true
					response[h] = values[0]
				}
			}
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model1Url, err := apis.ParseURL(model1.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model1.Close()

	input := map[string]interface{}{
		"instances": []string{
			"test",
			"test2",
		},
	}
	jsonBytes, _ := json.Marshal(input)
	headers := http.Header{
		"Authorization": {"Bearer Token"},
		"Test-Header-1": {"Test-Header-1"},
		"Test-Header-2": {"Test-Header-2"},
		"Test-Header-3": {"Test-Header-3"},
		"X-Request-Id":  {"12345"},
		"X-B3-Trace-Id": {"67890"},
	}
	// Propagating multiple headers "Test-Header-Key"
	headersToPropagate := []string{"Test-Header-*", "Auth*", ".*Trace-Id.*"}
	compiledHeaderPatterns, err = compilePatterns(headersToPropagate)
	require.NoError(t, err)

	res, _, err := callService(model1Url.String(), jsonBytes, headers)
	if err != nil {
		t.Fatalf("callService failed: %v", err)
	}
	var response map[string]interface{}
	err = json.Unmarshal(res, &response)
	if err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	expectedResponse := map[string]interface{}{
		"predictions":   "1",
		"Test-Header-1": "Test-Header-1",
		"Test-Header-2": "Test-Header-2",
		"Test-Header-3": "Test-Header-3",
		"Authorization": "Bearer Token",
		"X-B3-Trace-Id": "67890",
	}
	t.Logf("final response:%v", response)
	require.Equal(t, expectedResponse, response)
}

func TestCallServiceW3CHeaders(t *testing.T) {
	previousPatterns, previousTimeouts := compiledHeaderPatterns, routerTimeouts
	t.Cleanup(func() {
		compiledHeaderPatterns, routerTimeouts = previousPatterns, previousTimeouts
	})
	routerTimeouts = nil
	const w3cPattern = "(?i)^(traceparent|tracestate|baggage)$"
	const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	for _, tc := range []struct {
		name     string
		patterns []string
		forward  bool
	}{
		{"unconfigured", nil, false},
		{"lowercase patterns miss canonical names", []string{"traceparent", "tracestate", "baggage"}, false},
		{"case insensitive W3C pattern", []string{w3cPattern}, true},
		{"overlapping patterns do not duplicate values", []string{w3cPattern, "(?i)^traceparent$", "(?i)^baggage$"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			compiledHeaderPatterns, err = compilePatterns(tc.patterns)
			require.NoError(t, err)
			// Parse wire-format names instead of constructing a noncanonical Header map.
			request, err := http.ReadRequest(bufio.NewReader(strings.NewReader(
				"POST / HTTP/1.1\r\nHost: router\r\n" +
					"traceparent: " + traceparent + "\r\nTrAcEsTaTe: vendor=state\r\n" +
					"baggage: user=alice\r\nbaggage: region=west\r\n" +
					"x-unrelated: secret\r\nx-traceparent: near-match\r\n\r\n")))
			require.NoError(t, err)
			defer request.Body.Close()
			require.Equal(t, []string{traceparent}, request.Header["Traceparent"])
			require.Equal(t, []string{"vendor=state"}, request.Header["Tracestate"])
			require.Equal(t, []string{"user=alice", "region=west"}, request.Header["Baggage"])
			received := make(chan http.Header, 1)
			downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received <- r.Header.Clone()
				w.WriteHeader(http.StatusOK)
			}))
			defer downstream.Close()
			_, status, err := callService(downstream.URL, []byte(`{}`), request.Header)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, status)
			headers := <-received
			for _, name := range []string{"traceparent", "tracestate", "baggage"} {
				if tc.forward {
					require.Equal(t, request.Header.Values(name), headers.Values(name), name)
				} else {
					require.Empty(t, headers.Values(name), name)
				}
			}
			require.Empty(t, headers.Values("X-Unrelated"))
			require.Empty(t, headers.Values("X-Traceparent"))
		})
	}
}

func TestCompilePatternsTraceHeaders(t *testing.T) {
	patterns, err := compilePatterns([]string{".*Trace-Id.*"})
	require.NoError(t, err)
	require.Len(t, patterns, 1)
	require.True(t, patterns[0].MatchString("X-B3-Trace-Id"))
	require.False(t, patterns[0].MatchString("Traceparent"))
	_, err = compilePatterns([]string{"*Trace-Id*"})
	require.Error(t, err)
}

func TestCallServiceWhenMultipleHeadersToPropagateUsingInvalidPattern(t *testing.T) {
	// Start a local HTTP server
	model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		// Putting headers as part of response so that we can assert the headers' presence later
		response := make(map[string]interface{})
		response["predictions"] = "1"
		matchedHeaders := map[string]bool{}
		for _, p := range compiledHeaderPatterns {
			for h, values := range req.Header {
				if _, ok := matchedHeaders[h]; !ok && p.MatchString(h) {
					matchedHeaders[h] = true
					response[h] = values[0]
				}
			}
		}
		responseBytes, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("failed to marshal response: %v", err)
		}
		_, err = rw.Write(responseBytes)
		if err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	model1Url, err := apis.ParseURL(model1.URL)
	if err != nil {
		t.Fatalf("Failed to parse model url")
	}
	defer model1.Close()

	input := map[string]interface{}{
		"instances": []string{
			"test",
			"test2",
		},
	}
	jsonBytes, _ := json.Marshal(input)
	headers := http.Header{
		"Authorization": {"Bearer Token"},
		"Test-Header-1": {"Test-Header-1"},
		"Test-Header-2": {"Test-Header-2"},
		"Test-Header-3": {"Test-Header-3"},
	}
	// Using invalid regex pattern
	headersToPropagate := []string{"Test-Header-[0-9", "Auth*"}
	compiledHeaderPatterns, err = compilePatterns(headersToPropagate)
	require.Error(t, err)

	res, _, err := callService(model1Url.String(), jsonBytes, headers)
	if err != nil {
		t.Fatalf("callService failed: %v", err)
	}
	var response map[string]interface{}
	err = json.Unmarshal(res, &response)
	if err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	// Invalid pattern should be ignored.
	expectedResponse := map[string]interface{}{
		"predictions":   "1",
		"Authorization": "Bearer Token",
	}
	t.Logf("final response:%v", response)
	require.Equal(t, expectedResponse, response)
}

func TestServerTimeout(t *testing.T) {
	testCases := []struct {
		name                string
		serverTimeout       *int64
		serviceStepDuration time.Duration
		expectError         bool
	}{
		{
			name:                "default",
			serverTimeout:       nil,
			serviceStepDuration: 1 * time.Millisecond,
			expectError:         false,
		},
		{
			name:                "timeout",
			serverTimeout:       Int64Ptr(1),
			serviceStepDuration: 1 * time.Second,
			expectError:         true,
		},
		{
			name:                "success",
			serverTimeout:       Int64Ptr(2),
			serviceStepDuration: 500 * time.Millisecond,
			expectError:         false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			drainSleepDuration = 0 * time.Millisecond // instant shutdown
			isShuttingDown = false

			// Setup and start dummy models
			model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				_, err := io.ReadAll(req.Body)
				if err != nil {
					return
				}
				time.Sleep(testCase.serviceStepDuration)
				response := map[string]interface{}{"predictions": "1"}
				responseBytes, _ := json.Marshal(response)
				_, _ = rw.Write(responseBytes)
			}))
			model1Url, err := apis.ParseURL(model1.URL)
			if err != nil {
				t.Fatalf("Failed to parse model url")
			}
			defer model1.Close()

			model2 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				_, err := io.ReadAll(req.Body)
				if err != nil {
					return
				}
				time.Sleep(testCase.serviceStepDuration)
				response := map[string]interface{}{"predictions": "2"}
				responseBytes, _ := json.Marshal(response)
				_, _ = rw.Write(responseBytes)
			}))
			model2Url, err := apis.ParseURL(model2.URL)
			if err != nil {
				t.Fatalf("Failed to parse model url")
			}
			defer model2.Close()

			// Create InferenceGraph
			graphSpec := v1alpha1.InferenceGraphSpec{
				Nodes: map[string]v1alpha1.InferenceRouter{
					"root": {
						RouterType: v1alpha1.Sequence,
						Steps: []v1alpha1.InferenceStep{
							{
								StepName: "model1",
								InferenceTarget: v1alpha1.InferenceTarget{
									ServiceURL: model1Url.String(),
								},
							},
							{
								StepName: "model2",
								InferenceTarget: v1alpha1.InferenceTarget{
									ServiceURL: model2Url.String(),
								},
								Data: "$response",
							},
						},
					},
				},
			}
			if testCase.serverTimeout != nil {
				timeout := *testCase.serverTimeout
				graphSpec.RouterTimeouts = &v1alpha1.InfereceGraphRouterTimeouts{
					ServerRead:  &timeout,
					ServerWrite: &timeout,
					ServerIdle:  &timeout,
				}
			}
			jsonBytes, _ := json.Marshal(graphSpec)
			*jsonGraph = string(jsonBytes)

			// Start InferenceGraph router server in a separate goroutine
			go func() {
				main()
			}()
			t.Cleanup(func() {
				http.DefaultServeMux = http.NewServeMux() // reset http handlers
				signalChan <- syscall.SIGTERM             // shutdown the server
				time.Sleep(100 * time.Millisecond)        // wait for server to release port before next subtest
			})

			// Retry until the server is up instead of a fixed sleep.
			client := &http.Client{}
			url := "http://localhost:" + strconv.Itoa(constants.RouterPort)
			var statusCode int
			var lastErr error
			err = wait.PollUntilContextTimeout(t.Context(), 50*time.Millisecond, 5*time.Second, true, func(ctx context.Context) (bool, error) {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(nil))
				if err != nil {
					return false, err
				}
				resp, reqErr := client.Do(req)
				if resp != nil {
					defer resp.Body.Close()
					statusCode = resp.StatusCode
				}
				lastErr = reqErr
				if reqErr != nil && errors.Is(reqErr, syscall.ECONNREFUSED) {
					return false, nil
				}
				return true, nil
			})
			require.NoError(t, err, "server did not become ready")

			if testCase.expectError {
				require.Error(t, lastErr)
				assert.Contains(t, lastErr.Error(), "EOF")
			} else {
				require.NoError(t, lastErr)
				assert.Equal(t, http.StatusOK, statusCode)
			}
		})
	}
}

func TestPickupRouteNeverReturnsNil(t *testing.T) {
	w1, w2 := int64(20), int64(80)
	routes := []v1alpha1.InferenceStep{
		{
			StepName: "model1",
			InferenceTarget: v1alpha1.InferenceTarget{
				ServiceURL: "http://example.com/model1",
			},
			Weight: &w1,
		},
		{
			StepName: "model2",
			InferenceTarget: v1alpha1.InferenceTarget{
				ServiceURL: "http://example.com/model2",
			},
			Weight: &w2,
		},
	}

	for i := range 10000 {
		route := pickupRoute(routes)
		require.NotNil(t, route, "pickupRoute returned nil on iteration %d", i)
	}
}

func TestPickupRouteAlwaysReturnsRouteForAllRandValues(t *testing.T) {
	w1, w2 := int64(30), int64(70)
	routes := []v1alpha1.InferenceStep{
		{
			StepName: "model1",
			InferenceTarget: v1alpha1.InferenceTarget{
				ServiceURL: "http://example.com/model1",
			},
			Weight: &w1,
		},
		{
			StepName: "model2",
			InferenceTarget: v1alpha1.InferenceTarget{
				ServiceURL: "http://example.com/model2",
			},
			Weight: &w2,
		},
	}

	for i := range 10000 {
		route := pickupRoute(routes)
		require.NotNil(t, route, "pickupRoute returned nil on iteration %d", i)
	}
}

func TestCryptoRandIntUpperBoundWithFix(t *testing.T) {
	for i := range 100_000 {
		n, err := crand.Int(crand.Reader, big.NewInt(100))
		require.NoError(t, err)
		require.True(t, n.Int64() >= 0 && n.Int64() < 100,
			"rand.Int(100) returned out-of-range value %d on iteration %d", n.Int64(), i)
	}
}

func TestGraphHandlerContentType(t *testing.T) {
	testCases := []struct {
		name                string
		stepResponse        string
		expectedContentType string
	}{
		{
			name:                "json response",
			stepResponse:        `{"predictions":"1"}`,
			expectedContentType: "application/json",
		},
		{
			name:                "html response is served as plain text",
			stepResponse:        `<html><script>alert(1)</script></html>`,
			expectedContentType: "text/plain; charset=utf-8",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			model := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				_, _ = rw.Write([]byte(testCase.stepResponse))
			}))
			defer model.Close()

			inferenceGraph = &v1alpha1.InferenceGraphSpec{
				Nodes: map[string]v1alpha1.InferenceRouter{
					v1alpha1.GraphRootNodeName: {
						RouterType: v1alpha1.Sequence,
						Steps: []v1alpha1.InferenceStep{
							{StepName: "model", InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: model.URL}},
						},
					},
				},
			}
			router := httptest.NewServer(http.HandlerFunc(graphHandler))
			defer router.Close()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, router.URL, bytes.NewBufferString(`{}`))
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)

			assert.Equal(t, testCase.expectedContentType, resp.Header.Get("Content-Type"))
			assert.Equal(t, testCase.stepResponse, string(body))
		})
	}
}

func TestEnsemblePreservesLargeIntegerIDs(t *testing.T) {
	t.Run("preserves large integers, repeated fields last-wins, and normal numbers", func(t *testing.T) {
		model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			_, _ = rw.Write([]byte(`{"predictions":[{"id":9007199254740993,"score":0.25,"count":42}]}`))
		}))
		defer model1.Close()

		model2 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			_, _ = rw.Write([]byte(`{"id":7,"id":8,"ratio":1.5}`))
		}))
		defer model2.Close()

		graphSpec := v1alpha1.InferenceGraphSpec{
			Nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: v1alpha1.Ensemble,
					Steps: []v1alpha1.InferenceStep{
						{
							StepName:        "model1",
							InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: model1.URL},
						},
						{
							StepName:        "model2",
							InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: model2.URL},
						},
					},
				},
			},
		}

		res, statusCode, err := routeStep(v1alpha1.GraphRootNodeName, graphSpec, []byte(`{"instances":["test"]}`), http.Header{})
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, statusCode)
		assert.Equal(t,
			`{"model1":{"predictions":[{"count":42,"id":9007199254740993,"score":0.25}]},"model2":{"id":8,"ratio":1.5}}`,
			string(res),
		)
	})

	t.Run("rejects trailing JSON data", func(t *testing.T) {
		model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			_, _ = rw.Write([]byte(`{"predictions":[{"id":9007199254740993}]}{"extra":1}`))
		}))
		defer model1.Close()

		graphSpec := v1alpha1.InferenceGraphSpec{
			Nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: v1alpha1.Ensemble,
					Steps: []v1alpha1.InferenceStep{
						{
							StepName:        "model1",
							InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: model1.URL},
						},
					},
				},
			},
		}

		_, statusCode, err := routeStep(v1alpha1.GraphRootNodeName, graphSpec, []byte(`{"instances":["test"]}`), http.Header{})
		require.Error(t, err)
		assert.Equal(t, http.StatusInternalServerError, statusCode)
	})
}

func TestSequenceMapPredictionsPreservesLargeIntegerIDs(t *testing.T) {
	t.Run("preserves large integers, repeated fields last-wins, and normal numbers", func(t *testing.T) {
		model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			_, _ = rw.Write([]byte(`{"predictions":[{"id":9007199254740993,"score":0.25,"count":42},{"id":7,"id":8}]}`))
		}))
		defer model1.Close()

		var model2Received []byte
		model2 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			var err error
			model2Received, err = io.ReadAll(req.Body)
			if err != nil {
				rw.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = rw.Write(model2Received)
		}))
		defer model2.Close()

		graphSpec := v1alpha1.InferenceGraphSpec{
			Nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: v1alpha1.Sequence,
					Steps: []v1alpha1.InferenceStep{
						{
							StepName:        "model1",
							InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: model1.URL},
						},
						{
							StepName:                  "model2",
							InferenceTarget:           v1alpha1.InferenceTarget{ServiceURL: model2.URL},
							Data:                      "$response",
							MapPredictionsToInstances: true,
						},
					},
				},
			},
		}

		res, statusCode, err := routeStep(v1alpha1.GraphRootNodeName, graphSpec, []byte(`{"instances":["test"]}`), http.Header{})
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, statusCode)
		expected := `{"instances":[{"count":42,"id":9007199254740993,"score":0.25},{"id":8}]}`
		assert.Equal(t, expected, string(model2Received))
		assert.Equal(t, expected, string(res))
	})

	t.Run("does not remap payload with trailing JSON data", func(t *testing.T) {
		rawPayload := `{"predictions":[{"id":9007199254740993}]}{"extra":1}`
		model1 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			_, _ = rw.Write([]byte(rawPayload))
		}))
		defer model1.Close()

		var model2Received []byte
		model2 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			var err error
			model2Received, err = io.ReadAll(req.Body)
			if err != nil {
				rw.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = rw.Write([]byte(`{"ok":true}`))
		}))
		defer model2.Close()

		graphSpec := v1alpha1.InferenceGraphSpec{
			Nodes: map[string]v1alpha1.InferenceRouter{
				v1alpha1.GraphRootNodeName: {
					RouterType: v1alpha1.Sequence,
					Steps: []v1alpha1.InferenceStep{
						{
							StepName:        "model1",
							InferenceTarget: v1alpha1.InferenceTarget{ServiceURL: model1.URL},
						},
						{
							StepName:                  "model2",
							InferenceTarget:           v1alpha1.InferenceTarget{ServiceURL: model2.URL},
							Data:                      "$response",
							MapPredictionsToInstances: true,
						},
					},
				},
			},
		}

		res, statusCode, err := routeStep(v1alpha1.GraphRootNodeName, graphSpec, []byte(`{"instances":["test"]}`), http.Header{})
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, statusCode)
		assert.Equal(t, rawPayload, string(model2Received))
		assert.Equal(t, `{"ok":true}`, string(res))
	})
}
