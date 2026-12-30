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

package llminferenceservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	pkgtest "github.com/kserve/kserve/pkg/testing"
)

func TestDefaulterV1Alpha1IgnoredPoolSpec(t *testing.T) {
	const (
		noPicker = `{"spec":{"selector":{"app":"opt"},"targetPortNumber":8000}}`
		nameless = `{"spec":{"selector":{"app":"opt"},"targetPortNumber":8000,"extensionRef":{"failureMode":"FailOpen"}}}`
		emptyRef = `{"ref":{},"spec":{"selector":{"app":"opt"},"targetPortNumber":8000}}`
		withRef  = `{"ref":{"name":"opt-pool"},"spec":{"selector":{"app":"opt"},"targetPortNumber":8000}}`
		picker   = `{"spec":{"selector":{"app":"opt"},"targetPortNumber":8000,"extensionRef":{"name":"epp","failureMode":"FailOpen"}}}`
	)
	router := func(pool *v1alpha2.InferencePoolSpec) *v1alpha2.RouterSpec {
		return &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{Pool: pool}}
	}
	emptyPool := router(&v1alpha2.InferencePoolSpec{})
	poolRef := router(&v1alpha2.InferencePoolSpec{Ref: &corev1.LocalObjectReference{Name: "opt-pool"}})
	otherRef := router(&v1alpha2.InferencePoolSpec{Ref: &corev1.LocalObjectReference{Name: "opt-pool-2"}})
	poolSpec := router(&v1alpha2.InferencePoolSpec{Spec: &igwapi.InferencePoolSpec{TargetPorts: []igwapi.Port{{Number: 8000}}}})
	refAndSpec := router(&v1alpha2.InferencePoolSpec{Ref: poolRef.Scheduler.Pool.Ref, Spec: poolSpec.Scheduler.Pool.Spec})

	for _, tt := range []struct {
		name      string
		operation admissionv1.Operation
		pool      string
		stored    *v1alpha2.RouterSpec
		read      func() error
		warning   string
		wantErr   string
	}{
		{name: "stored with an empty pool", pool: noPicker, stored: emptyPool, warning: ignoredPoolSpecWarning},
		{name: "stored with an empty pool, extensionRef without a name", pool: nameless, stored: emptyPool, warning: ignoredPoolSpecWarning},
		{name: "stored with an empty pool, extensionRef added", pool: picker, stored: emptyPool},
		{name: "stored with an empty pool, no pool spec", pool: `{}`, stored: emptyPool},
		{name: "stored with an empty pool, pool reference added", pool: withRef, stored: emptyPool},
		{name: "stored with an empty pool, pool reference without a name added", pool: emptyRef, stored: emptyPool},
		{name: "stored with a pool reference without a name", pool: emptyRef, stored: router(&v1alpha2.InferencePoolSpec{Ref: &corev1.LocalObjectReference{}}), warning: ignoredPoolSpecWarning},
		{name: "stored with a pool spec", pool: noPicker, stored: poolSpec},
		{name: "stored with the same pool reference", pool: withRef, stored: poolRef, warning: ignoredPoolSpecWithRefWarning},
		{name: "stored with the same pool reference and a spec", pool: withRef, stored: refAndSpec},
		{name: "stored with another pool reference", pool: withRef, stored: otherRef},
		{name: "stored with a pool reference that is removed", pool: noPicker, stored: poolRef},
		{name: "stored without a pool", pool: noPicker, stored: router(nil)},
		{name: "stored without a router", pool: noPicker},
		{name: "create", operation: admissionv1.Create, pool: noPicker, stored: emptyPool},
		{
			name: "read fails", pool: noPicker, stored: emptyPool, read: func() error { return errors.New("etcd is down") },
			wantErr: "failed to read the stored LLMInferenceService models/opt: etcd is down",
		},
		{
			name: "read panics", pool: noPicker, stored: emptyPool, read: func() error { panic("boom") },
			wantErr: "panic: boom [recovered]",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			defaulter := newDefaulterForDefaultTests(t, false)
			scheme := defaulter.Client.Scheme()
			mgr, err := ctrl.NewManager(&rest.Config{}, ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
			require.NoError(t, err)
			require.NoError(t, (&LLMInferenceServiceDefaulterV1Alpha1{
				Client:    defaulter.Client,
				Clientset: defaulter.Clientset,
				APIReader: ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(&v1alpha2.LLMInferenceService{
					ObjectMeta: metav1.ObjectMeta{Name: "opt", Namespace: "models"},
					Spec:       v1alpha2.LLMInferenceServiceSpec{Router: tt.stored},
				}).WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if tt.read != nil {
							return tt.read()
						}
						return c.Get(ctx, key, obj, opts...)
					},
				}).Build(),
			}).SetupWithManager(mgr))

			service := func(pool string) []byte {
				return []byte(`{"apiVersion":"serving.kserve.io/v1alpha1","kind":"LLMInferenceService","metadata":{"name":"opt","namespace":"models"},` +
					`"spec":{"model":{"uri":"hf://facebook/opt-125m"},"router":{"scheduler":{"pool":` + pool + `}}}}`)
			}
			req := &admissionv1.AdmissionRequest{UID: "1", Name: "opt", Namespace: "models", Operation: admissionv1.Update}
			if tt.operation != "" {
				req.Operation = tt.operation
			}
			req.Object.Raw = service(tt.pool)
			// The watch cache can show an empty pool whatever is stored.
			req.OldObject.Raw = service(`{}`)
			resp := review(t, mgr, req)

			if tt.wantErr != "" {
				assert.False(t, resp.Allowed)
				assert.Equal(t, tt.wantErr, resp.Result.Message)
				return
			}
			require.True(t, resp.Allowed, resp.Result)
			var patches []jsonpatch.Operation
			require.NoError(t, json.Unmarshal(resp.Patch, &patches))
			assert.Contains(t, patches, jsonpatch.NewOperation("add", "/spec/model/name", "opt"), "the defaults are set")
			removal := jsonpatch.NewOperation("remove", "/spec/router/scheduler/pool/spec", nil)
			if tt.warning == "" {
				assert.NotContains(t, patches, removal)
				assert.Empty(t, resp.Warnings)
				return
			}
			// The defaulter can patch fields inside the pool spec, so the removal has to come last.
			assert.Equal(t, removal, patches[len(patches)-1])
			assert.Equal(t, []string{tt.warning}, resp.Warnings)
		})
	}
}

func TestDefaulterV1Alpha1NeedsAPIReader(t *testing.T) {
	assert.ErrorContains(t, (&LLMInferenceServiceDefaulterV1Alpha1{}).SetupWithManager(nil), "needs an APIReader")
}

// review sends req to the path that the shipped manifest has for the v1alpha1 defaulter.
func review(t *testing.T, mgr ctrl.Manager, req *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	t.Helper()
	body, err := json.Marshal(&admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"}, Request: req,
	})
	require.NoError(t, err)
	httpReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, v1alpha1DefaulterPath(t), bytes.NewReader(body))
	httpReq.Header.Set("Content-Type", runtime.ContentTypeJSON)
	recorder := httptest.NewRecorder()
	mgr.GetWebhookServer().WebhookMux().ServeHTTP(recorder, httpReq)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body)

	answer := &admissionv1.AdmissionReview{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), answer))
	return answer.Response
}

func v1alpha1DefaulterPath(t *testing.T) string {
	t.Helper()
	manifests, err := os.Open(filepath.Join(pkgtest.ProjectRoot(), "config", "webhook", "llmisvc", "manifests.yaml"))
	require.NoError(t, err)
	defer manifests.Close()
	decoder := yaml.NewYAMLOrJSONDecoder(manifests, 4096)
	for {
		config := &admissionregistrationv1.MutatingWebhookConfiguration{}
		require.NoError(t, decoder.Decode(config), "the manifest has a v1alpha1 defaulter")
		if config.Kind != "MutatingWebhookConfiguration" {
			continue
		}
		for _, webhook := range config.Webhooks {
			if webhook.Name == "llminferenceservice.kserve-webhook-server.v1alpha1.defaulter" {
				return *webhook.ClientConfig.Service.Path
			}
		}
	}
}
