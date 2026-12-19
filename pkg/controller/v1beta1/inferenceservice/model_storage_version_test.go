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

package inferenceservice

import (
	"errors"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
)

var _ = Describe("Model storage version prototype", func() {
	It("rejects the selector through the served CRD and accepts omitted versions", func(ctx SpecContext) {
		isvc := storageVersionService()
		err := k8sClient.Create(ctx, isvc, client.DryRunAll)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("storage.version requires a version-aware downloader"))

		isvc.Spec.Predictor.Model.Storage = nil
		Expect(k8sClient.Create(ctx, isvc, client.DryRunAll)).To(Succeed())
	})
})

func TestReconcileRejectsStorageVersionBeforeBuildingWorkload(t *testing.T) {
	isvc := storageVersionService()
	scheme := runtime.NewScheme()
	if err := v1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	// No clientset is wired. The selector must be rejected before ConfigMap
	// reads and before creating any workloads.
	r := InferenceServiceReconciler{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(isvc).Build(),
	}
	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(isvc)})
	if !errors.Is(err, reconcile.TerminalError(nil)) {
		t.Fatalf("expected a terminal error before reconciliation, got %v", err)
	}
}

func storageVersionService() *v1beta1.InferenceService {
	return &v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "storage-version-prototype", Namespace: "default"},
		Spec: v1beta1.InferenceServiceSpec{Predictor: v1beta1.PredictorSpec{Model: &v1beta1.ModelSpec{
			ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
			PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
				StorageURI: ptr.To("gs://models/iris/model.joblib"),
				Storage:    &v1beta1.ModelStorageSpec{Version: ptr.To("9007199254740993")},
			},
		}}},
	}
}
