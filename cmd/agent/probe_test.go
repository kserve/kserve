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
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"go.uber.org/zap"
	netheader "knative.dev/networking/pkg/http/header"
	"knative.dev/serving/pkg/queue"
)

// The agent answers queue-proxy's rewritten readiness probe by running the
// original probe against the user container. This pins the contract the
// injector relies on: not ready while the model server is down, ready when it
// is up, and a probe without the K-Network-Probe header is refused.
func TestAgentProbeFollowsUserContainer(t *testing.T) {
	var userReady atomic.Bool
	server, _ := buildServer("9081", 8080, nil, nil, userReady.Load, zap.NewNop().Sugar())

	probe := func(withHeader bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		// queue-proxy's prober sends the kubelet user agent, which the
		// Drainer routes to its HealthCheck instead of the proxy.
		req.Header.Set("User-Agent", netheader.KubeProbeUAPrefix+"1.31")
		if withHeader {
			req.Header.Set(netheader.ProbeKey, queue.Name)
		}
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)
		return rec
	}

	if got := probe(true).Code; got != http.StatusServiceUnavailable {
		t.Errorf("model server down: probe status = %d, want %d", got, http.StatusServiceUnavailable)
	}
	userReady.Store(true)
	if got := probe(true).Code; got != http.StatusOK {
		t.Errorf("model server up: probe status = %d, want %d", got, http.StatusOK)
	}
	if got := probe(false).Code; got != http.StatusBadRequest {
		t.Errorf("no K-Network-Probe header: status = %d, want %d", got, http.StatusBadRequest)
	}
}
