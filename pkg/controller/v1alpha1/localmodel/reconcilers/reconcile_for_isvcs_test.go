/*
Copyright 2025 The KServe Authors.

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

package reconcilers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
)

const (
	notFoundStatus = `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"not found","reason":"NotFound","details":{},"code":404}`
	rejectedStatus = `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"injected: the API server rejected the serving PVC","reason":"InternalError","details":{},"code":500}`
)

// newServingPVCFailingClientset returns a real clientset talking to a server
// that accepts PV creation and rejects serving PVC creation, which is what a
// quota or admission rejection looks like to the reconciler.
func newServingPVCFailingClientset(t *testing.T, pvcPosts *int) *kubernetes.Clientset {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/persistentvolumeclaims"):
			*pvcPosts++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(rejectedStatus))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/persistentvolumes"):
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(notFoundStatus))
		}
	}))
	t.Cleanup(server.Close)
	clientset, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	require.NoError(t, err)
	return clientset
}

// A serving PVC that cannot be created has to come back from ReconcileForIsvcs.
// Swallowing it lets the reconcile report success, so it is not retried and the
// cache looks healthy while the PVCs its consumers mount do not exist.
func TestReconcileForIsvcs_ReturnsServingPVCError(t *testing.T) {
	cache := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "my-model"},
	}
	nodeGroup := &v1alpha1.LocalModelNodeGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "default"},
	}

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))

	pvcPosts := 0
	err := ReconcileForIsvcs(
		context.Background(),
		newLocalModelCacheClient(t, cache),
		newServingPVCFailingClientset(t, &pvcPosts),
		scheme,
		logr.Discard(),
		cache,
		nil,
		map[string]*v1alpha1.LocalModelNodeGroup{"default": nodeGroup},
		nodeGroup,
		isvcConsumer("serving-isvc", "ns1"),
		map[string]bool{},
	)
	require.Equal(t, 1, pvcPosts, "the desired serving PVC must be sent to the API server")
	require.Error(t, err, "a rejected serving PVC must fail the reconcile so it is retried")
	require.Contains(t, err.Error(), "injected: the API server rejected the serving PVC")
}
