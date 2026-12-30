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
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	v1alpha2 "github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

// updateStatus decides on readiness Events from the stored status against the new one,
// and the envtest specs can't tell when a reconcile that writes nothing has run.
func TestUpdateStatusReadinessEvents(t *testing.T) {
	readiness := func(ready corev1.ConditionStatus, observedGeneration int64) v1alpha2.LLMInferenceServiceStatus {
		return v1alpha2.LLMInferenceServiceStatus{Status: duckv1.Status{
			ObservedGeneration: observedGeneration,
			Conditions:         duckv1.Conditions{{Type: apis.ConditionReady, Status: ready}},
		}}
	}

	tests := []struct {
		name       string
		stored     v1alpha2.LLMInferenceServiceStatus
		desired    v1alpha2.LLMInferenceServiceStatus
		wantEvents []string
	}{
		{
			name:    "unchanged Ready status writes nothing and emits nothing",
			stored:  readiness(corev1.ConditionTrue, 1),
			desired: readiness(corev1.ConditionTrue, 1),
		},
		{
			name:    "unchanged NotReady status writes nothing and emits nothing",
			stored:  readiness(corev1.ConditionFalse, 1),
			desired: readiness(corev1.ConditionFalse, 1),
		},
		{
			name:    "a status write that leaves Ready True emits nothing",
			stored:  readiness(corev1.ConditionTrue, 1),
			desired: readiness(corev1.ConditionTrue, 2),
		},
		{
			name:    "a status write that leaves Ready False emits nothing",
			stored:  readiness(corev1.ConditionFalse, 1),
			desired: readiness(corev1.ConditionFalse, 2),
		},
		{
			name:       "Unknown to True emits Ready",
			stored:     readiness(corev1.ConditionUnknown, 1),
			desired:    readiness(corev1.ConditionTrue, 1),
			wantEvents: []string{string(LLMInferenceServiceReadyState)},
		},
		{
			name:       "False to True emits Ready",
			stored:     readiness(corev1.ConditionFalse, 1),
			desired:    readiness(corev1.ConditionTrue, 1),
			wantEvents: []string{string(LLMInferenceServiceReadyState)},
		},
		{
			name:       "True to False emits NotReady",
			stored:     readiness(corev1.ConditionTrue, 1),
			desired:    readiness(corev1.ConditionFalse, 1),
			wantEvents: []string{string(LLMInferenceServiceNotReadyState)},
		},
		{
			name:    "True to Unknown emits nothing",
			stored:  readiness(corev1.ConditionTrue, 1),
			desired: readiness(corev1.ConditionUnknown, 1),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// given
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha2.AddToScheme(scheme))
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
				Status:     tt.stored,
			}
			fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(llmSvc).WithStatusSubresource(llmSvc).Build()
			recorder := record.NewFakeRecorder(10)
			r := &LLMISVCReconciler{Client: fakeClient, EventRecorder: recorder}

			before := &v1alpha2.LLMInferenceService{}
			require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(llmSvc), before))
			desired := before.DeepCopy()
			desired.Status = tt.desired

			// when
			require.NoError(t, r.updateStatus(t.Context(), &before.Status, desired))

			// then
			close(recorder.Events)
			reasons := make([]string, 0, len(recorder.Events))
			for event := range recorder.Events {
				reasons = append(reasons, strings.Fields(event)[1])
			}
			assert.True(t, slices.Equal(tt.wantEvents, reasons), "want Events %v, got %v", tt.wantEvents, reasons)

			stored := &v1alpha2.LLMInferenceService{}
			require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(llmSvc), stored))
			assert.Equal(t, tt.desired.ObservedGeneration, stored.Status.ObservedGeneration)
			assert.Equal(t, tt.desired.GetCondition(apis.ConditionReady).Status, stored.Status.GetCondition(apis.ConditionReady).Status)
			// A write of an equal status still bumps resourceVersion and re-enqueues the service.
			wantWrite := !equality.Semantic.DeepEqual(tt.stored, tt.desired)
			assert.Equal(t, wantWrite, stored.ResourceVersion != before.ResourceVersion, "status written")
		})
	}
}

// A failed pass publishes what it read for everything it did not get to. That must not go
// over a status written in the meantime, and other writes must not hold it back.
func TestFailedPassPublishesOverUnchangedStatusOnly(t *testing.T) {
	tests := []struct {
		name          string
		statusWrite   bool
		outdatedReads int
		wantConflicts int
		wantPublished bool
	}{
		{name: "pass read the latest version", statusWrite: true, wantPublished: true},
		{name: "newer status", statusWrite: true, outdatedReads: 1},
		{name: "newer status, seen after a conflict", statusWrite: true, outdatedReads: 2, wantConflicts: 1},
		{name: "newer metadata", outdatedReads: 1, wantPublished: true},
		{name: "newer metadata, seen after a conflict", outdatedReads: 2, wantConflicts: 1, wantPublished: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// given a write that the first reads do not see yet
			scheme := newControllerHandlersScheme(t)
			llmSvc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{
				Name: "svc", Namespace: "ns", Generation: 1,
				Finalizers: []string{constants.KServeAPIGroupName + "/llmisvc-finalizer"},
			}}
			outdated := &v1alpha2.LLMInferenceService{}
			fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(llmSvc).WithStatusSubresource(llmSvc).Build()
			require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(llmSvc), outdated))

			newer := outdated.DeepCopy()
			if tt.statusWrite {
				newer.Status.Router = &v1alpha2.RouterStatus{Scheduler: &v1alpha2.ObservedSchedulerStatus{
					InferencePool: &gwapiv1.ObjectReference{Kind: "InferencePool", Name: "svc-inference-pool"},
				}}
				require.NoError(t, fakeClient.Status().Update(t.Context(), newer))
			} else {
				newer.Annotations = map[string]string{"example.com/touched": "true"}
				require.NoError(t, fakeClient.Update(t.Context(), newer))
			}

			outdatedReads := tt.outdatedReads
			cached := interceptor.NewClient(fakeClient, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if svc, ok := obj.(*v1alpha2.LLMInferenceService); ok && outdatedReads > 0 {
						outdatedReads--
						outdated.DeepCopyInto(svc)
						return nil
					}
					return c.Get(ctx, key, obj, opts...)
				},
			})
			invalidConfig := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace},
				Data:       map[string]string{"ingress": "{"},
			}
			recorder := record.NewFakeRecorder(10)
			r := &LLMISVCReconciler{Client: cached, Clientset: kubefake.NewClientset(invalidConfig), EventRecorder: recorder}

			// when
			_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(llmSvc)})

			// then
			require.ErrorContains(t, err, "failed to load ingress config")
			close(recorder.Events)
			conflicts := 0
			for event := range recorder.Events {
				if strings.Contains(event, "UpdateFailed") {
					conflicts++
				}
			}
			assert.Equal(t, tt.wantConflicts, conflicts, "conflicts")

			stored := &v1alpha2.LLMInferenceService{}
			require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(llmSvc), stored))
			assert.Equal(t, newer.Status.Router, stored.Status.Router)
			assert.Equal(t, newer.Annotations, stored.Annotations)
			assert.Equal(t, tt.wantPublished, stored.Status.ObservedGeneration == llmSvc.Generation, "status published")
		})
	}
}

// A member of a routing group waits in deletion until its peers stop routing to it. The
// reason is written into the object that the pass read, and has to reach the stored status.
func TestUnfinishedFinalizationIsPublished(t *testing.T) {
	// given
	scheme := newControllerHandlersScheme(t)
	require.NoError(t, gwapiv1.Install(scheme))
	spec := v1alpha2.LLMInferenceServiceSpec{
		Router: &v1alpha2.RouterSpec{Route: &v1alpha2.GatewayRoutesSpec{Group: ptr.To("group")}},
	}
	leaving := &v1alpha2.LLMInferenceService{Spec: spec, ObjectMeta: metav1.ObjectMeta{
		Name: "leaving", Namespace: "ns", DeletionTimestamp: ptr.To(metav1.Now()),
		Finalizers: []string{constants.KServeAPIGroupName + "/llmisvc-finalizer"},
	}}
	peer := &v1alpha2.LLMInferenceService{Spec: spec, ObjectMeta: metav1.ObjectMeta{Name: "peer", Namespace: "ns"}}
	peerRoute := &gwapiv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name: kmeta.ChildName(peer.Name, "-kserve-route"), Namespace: peer.Namespace,
			// Managed routes carry the service as controller; shard lookup only reads owned routes.
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(peer, v1alpha2.LLMInferenceServiceGVK)},
		},
		Spec: gwapiv1.HTTPRouteSpec{Rules: []gwapiv1.HTTPRouteRule{{BackendRefs: []gwapiv1.HTTPBackendRef{{
			BackendRef: gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{
				Name: gwapiv1.ObjectName(workloadServiceName(leaving)),
			}},
		}}}}},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(leaving, peer, peerRoute).WithStatusSubresource(leaving).
		WithIndex(&v1alpha2.LLMInferenceService{}, groupFieldIndex, groupIndexValue).Build()
	r := &LLMISVCReconciler{Client: fakeClient, EventRecorder: record.NewFakeRecorder(10)}

	// when
	_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(leaving)})

	// then
	require.NoError(t, err)
	stored := &v1alpha2.LLMInferenceService{}
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(leaving), stored))
	condition := stored.Status.GetCondition(v1alpha2.GroupReady)
	require.NotNil(t, condition)
	assert.Equal(t, reasonFinalizationPending, condition.Reason)
}
