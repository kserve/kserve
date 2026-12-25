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

package v1beta1_test

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	pkgtest "github.com/kserve/kserve/pkg/testing"
)

func TestModelStorageVersionSerialization(t *testing.T) {
	for _, version := range []string{"9007199254740993", "opaque-provider-version"} {
		t.Run(version, func(t *testing.T) {
			original := v1beta1.ModelStorageSpec{Version: ptr.To(version)}
			data, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			var decoded v1beta1.ModelStorageSpec
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Version == nil || *decoded.Version != version {
				t.Fatalf("version did not round-trip as a string: %s", data)
			}
			copy := decoded.DeepCopy()
			*copy.Version = "other"
			if *decoded.Version != version {
				t.Fatal("deep copy shares the version pointer")
			}
		})
	}
	data, err := json.Marshal(v1beta1.ModelStorageSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "{}" {
		t.Fatalf("an omitted version changed serialization: %s", data)
	}
}

func TestModelStorageVersionCRD(t *testing.T) {
	env := pkgtest.NewEnvTest().BuildEnvironment()
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stop envtest: %v", err)
		}
	})
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: env.Scheme})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "storage-version-"}}
	if err := c.Create(ctx, ns); err != nil {
		t.Fatal(err)
	}
	newService := func() *v1beta1.InferenceService {
		return &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "model-", Namespace: ns.Name},
			Spec: v1beta1.InferenceServiceSpec{Predictor: v1beta1.PredictorSpec{Model: &v1beta1.ModelSpec{
				ModelFormat: v1beta1.ModelFormat{Name: "sklearn"},
				PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
					StorageURI: ptr.To("gs://models/iris/model.joblib"),
				},
			}}},
		}
	}
	for _, tt := range []struct {
		name    string
		version string
		mutate  func(*v1beta1.InferenceService, *v1beta1.ModelStorageSpec)
	}{
		{name: "model", version: "9007199254740993"},
		{name: "empty string"},
		{name: "opaque string", version: "opaque-provider-version"},
		{name: "legacy predictor", version: "v1", mutate: func(isvc *v1beta1.InferenceService, storage *v1beta1.ModelStorageSpec) {
			isvc.Spec.Predictor.SKLearn = &v1beta1.SKLearnSpec{PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
				StorageURI: ptr.To("s3://models/model.joblib"), Storage: storage,
			}}
			isvc.Spec.Predictor.Model = nil
		}},
		{name: "canary", version: "v1", mutate: func(isvc *v1beta1.InferenceService, storage *v1beta1.ModelStorageSpec) {
			predictor := isvc.Spec.Predictor.DeepCopy()
			predictor.Name = "canary"
			predictor.Model.Storage = storage
			isvc.Spec.Canary = []v1beta1.CanarySpec{{Predictor: *predictor}}
		}},
		{name: "explainer", version: "v1", mutate: func(isvc *v1beta1.InferenceService, storage *v1beta1.ModelStorageSpec) {
			isvc.Spec.Explainer = &v1beta1.ExplainerSpec{ART: &v1beta1.ARTExplainerSpec{
				ExplainerExtensionSpec: v1beta1.ExplainerExtensionSpec{
					StorageURI: "gs://models/explainer", Storage: storage,
				},
			}}
		}},
	} {
		t.Run("rejects "+tt.name, func(t *testing.T) {
			isvc := newService()
			storage := &v1beta1.ModelStorageSpec{Version: ptr.To(tt.version)}
			if tt.mutate == nil {
				isvc.Spec.Predictor.Model.Storage = storage
			} else {
				tt.mutate(isvc, storage)
			}
			err := c.Create(ctx, isvc, client.DryRunAll)
			if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "storage.version") {
				t.Fatalf("expected CRD rejection for storage.version, got %v", err)
			}
		})
	}
	t.Run("existing storage settings without version retain CRUD behavior", func(t *testing.T) {
		isvc := newService()
		isvc.Spec.Predictor.Model.Storage = &v1beta1.ModelStorageSpec{
			StorageSpec: v1beta1.StorageSpec{StorageKey: ptr.To("model-credentials"), Parameters: ptr.To(map[string]string{"region": "us-east-1"})},
		}
		if err := c.Create(ctx, isvc); err != nil {
			t.Fatal(err)
		}
		key := client.ObjectKeyFromObject(isvc)
		if err := c.Get(ctx, key, isvc); err != nil {
			t.Fatal(err)
		}
		storage := isvc.Spec.Predictor.Model.Storage
		if storage.Version != nil || ptr.Deref(storage.StorageKey, "") != "model-credentials" || (*storage.Parameters)["region"] != "us-east-1" {
			t.Fatalf("existing storage settings changed: %#v", storage)
		}
		isvc.Spec.Predictor.Model.Storage.Version = ptr.To("v1")
		if err := c.Update(ctx, isvc); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "storage.version") {
			t.Fatalf("expected CRD rejection when adding version on update, got %v", err)
		}
		if err := c.Get(ctx, key, isvc); err != nil {
			t.Fatal(err)
		}
		if isvc.Spec.Predictor.Model.Storage.Version != nil {
			t.Fatal("rejected update persisted the selector")
		}
		(*isvc.Spec.Predictor.Model.Storage.Parameters)["region"] = "us-west-2"
		if err := c.Update(ctx, isvc); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, key, isvc); err != nil {
			t.Fatal(err)
		}
		if (*isvc.Spec.Predictor.Model.Storage.Parameters)["region"] != "us-west-2" {
			t.Fatal("storage update was not persisted")
		}
		if err := c.Delete(ctx, isvc); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, key, isvc); !apierrors.IsNotFound(err) {
			t.Fatalf("expected deletion, got %v", err)
		}
	})
	t.Run("omitted storage is accepted", func(t *testing.T) {
		if err := c.Create(ctx, newService(), client.DryRunAll); err != nil {
			t.Fatal(err)
		}
	})
}
