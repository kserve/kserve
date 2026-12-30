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

package llmisvc

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func preciseRewriteService() *v1alpha2.LLMInferenceService {
	return &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "qwen", Namespace: "team", UID: "uid"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model:  v1alpha2.LLMModelSpec{Name: ptr.To("Qwen/Qwen2.5-0.5B-Instruct")},
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{TokenizerPool: &v1alpha2.TokenizerPoolSpec{}}},
		},
	}
}

func rewriteReconciler(t *testing.T, available bool, objects ...client.Object) *LLMISVCReconciler {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, netv1.AddToScheme(scheme))
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(inferenceModelRewriteGVK, meta.RESTScopeNamespace)
	mapper.Add(v1alpha2.LLMInferenceServiceGVK, meta.RESTScopeNamespace)

	return &LLMISVCReconciler{
		Client:                fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(objects...).Build(),
		EventRecorder:         record.NewFakeRecorder(10),
		modelRewriteAvailable: available,
	}
}

func getRewrite(t *testing.T, r *LLMISVCReconciler, svc *v1alpha2.LLMInferenceService) (*unstructured.Unstructured, error) {
	t.Helper()
	rewrite := &unstructured.Unstructured{}
	rewrite.SetGroupVersionKind(inferenceModelRewriteGVK)
	err := r.Get(t.Context(), client.ObjectKey{Namespace: svc.Namespace, Name: preciseModelRewriteName(svc)}, rewrite)
	return rewrite, err
}

// The gateway advertises publishers/<namespace>/models/<name>, but the engines
// publish KV events under the served name and the precise producer keys blocks
// by the request's target model. The rewrite makes the two keys meet.
func TestPreciseModelRewriteMapsPublisherAlias(t *testing.T) {
	svc := preciseRewriteService()
	r := rewriteReconciler(t, true)

	require.NoError(t, r.reconcilePreciseModelRewrite(t.Context(), svc))

	rewrite, err := getRewrite(t, r, svc)
	require.NoError(t, err)
	assert.True(t, metav1.IsControlledBy(rewrite, svc))

	pool, _, _ := unstructured.NestedStringMap(rewrite.Object, "spec", "poolRef")
	assert.Equal(t, map[string]string{"group": "inference.networking.k8s.io", "name": "qwen-inference-pool"}, pool)

	rules, _, _ := unstructured.NestedSlice(rewrite.Object, "spec", "rules")
	require.Len(t, rules, 1)
	rule := rules[0].(map[string]interface{})
	match, _, _ := unstructured.NestedString(rule["matches"].([]interface{})[0].(map[string]interface{}), "model", "value")
	assert.Equal(t, "publishers/team/models/Qwen/Qwen2.5-0.5B-Instruct", match)
	target, _, _ := unstructured.NestedString(rule["targets"].([]interface{})[0].(map[string]interface{}), "modelRewrite")
	assert.Equal(t, "Qwen/Qwen2.5-0.5B-Instruct", target)
}

// The rewrite is an optional llm-d API: a cluster without it must still
// reconcile the rest of the service.
func TestPreciseModelRewriteSkippedWithoutCRD(t *testing.T) {
	svc := preciseRewriteService()
	r := rewriteReconciler(t, false)

	require.NoError(t, r.reconcilePreciseModelRewrite(t.Context(), svc))

	_, err := getRewrite(t, r, svc)
	assert.True(t, apierrors.IsNotFound(err))
}

func TestPreciseModelRewriteRemovedOnOptOut(t *testing.T) {
	svc := preciseRewriteService()
	r := rewriteReconciler(t, true, svc)
	require.NoError(t, r.reconcilePreciseModelRewrite(t.Context(), svc))

	svc.Spec.Router.Scheduler.TokenizerPool = nil
	require.NoError(t, r.reconcilePreciseModelRewrite(t.Context(), svc))

	_, err := getRewrite(t, r, svc)
	assert.True(t, apierrors.IsNotFound(err))
}

// An external pool is served by an EPP KServe does not run; handing it a
// rewrite would change routing for every service behind that pool.
func TestPreciseModelRewriteSkippedForExternalPool(t *testing.T) {
	svc := preciseRewriteService()
	svc.Spec.Router.Scheduler.Pool = &v1alpha2.InferencePoolSpec{Ref: &corev1.LocalObjectReference{Name: "shared-pool"}}
	r := rewriteReconciler(t, true)

	require.NoError(t, r.reconcilePreciseModelRewrite(t.Context(), svc))

	_, err := getRewrite(t, r, svc)
	assert.True(t, apierrors.IsNotFound(err))
}
