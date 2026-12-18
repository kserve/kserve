/*
Copyright 2021 The KServe Authors.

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
package localmodelnamespacecache

import (
	"fmt"
	"testing"

	"github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

var storageURI = "gs://testbucket/testmodel"

func makeTestInferenceService() v1beta1.InferenceService {
	inferenceservice := v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sklearn-iris",
			Namespace: "default",
			Labels: map[string]string{
				constants.LocalModelLabel: "iris",
			},
		},
		Spec: v1beta1.InferenceServiceSpec{
			Predictor: v1beta1.PredictorSpec{
				Model: &v1beta1.ModelSpec{
					ModelFormat: v1beta1.ModelFormat{
						Name: "sklearn",
					},
					PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{
						StorageURI: proto.String(storageURI),
					},
				},
			},
		},
	}
	return inferenceservice
}

func makeTestLocalModelNamespaceCache() v1alpha1.LocalModelNamespaceCache {
	return v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "iris",
			Namespace: "default",
		},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			ModelSize:      resource.MustParse("1Gi"),
			NodeGroups:     []string{"gpu1"},
			SourceModelUri: storageURI,
		},
		Status: v1alpha1.LocalModelCacheStatus{
			InferenceServices: []v1alpha1.NamespacedName{
				{
					Namespace: "default",
					Name:      "sklearn-iris",
				},
			},
		},
	}
}

func makeTestLocalModelNodeGroup(name string) v1alpha1.LocalModelNodeGroup {
	return v1alpha1.LocalModelNodeGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: v1alpha1.LocalModelNodeGroupSpec{
			StorageLimit:              resource.MustParse("10Gi"),
			PersistentVolumeSpec:      corev1.PersistentVolumeSpec{},
			PersistentVolumeClaimSpec: corev1.PersistentVolumeClaimSpec{},
		},
	}
}

func makeTestInferenceServiceForNamespaceCache() v1beta1.InferenceService {
	isvc := makeTestInferenceService()
	isvc.Labels[constants.LocalModelNamespaceLabel] = "default"
	return isvc
}

func TestUnableToDeleteLocalModelNamespaceCacheWithActiveIsvc(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	lmnc := makeTestLocalModelNamespaceCache()
	isvc := makeTestInferenceServiceForNamespaceCache()
	s := runtime.NewScheme()
	err := v1beta1.AddToScheme(s)
	if err != nil {
		t.Errorf("unable to add scheme : %v", err)
	}
	fakeClient := fake.NewClientBuilder().WithObjects(&isvc).WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}
	warnings, err := validator.ValidateDelete(t.Context(), &lmnc)
	g.Expect(warnings).NotTo(gomega.BeNil())
	g.Expect(err).To(gomega.MatchError(fmt.Errorf("LocalModelNamespaceCache %s/%s is being used by InferenceService %s/%s",
		lmnc.Namespace, lmnc.Name, isvc.Namespace, isvc.Name)))
}

func makeTestLLMInferenceServiceForNamespaceCache() v1alpha2.LLMInferenceService {
	return v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "llm-iris",
			Namespace: "default",
			Labels: map[string]string{
				constants.LocalModelLabel:          "iris",
				constants.LocalModelNamespaceLabel: "default",
			},
		},
	}
}

func makeTestLocalModelNamespaceCacheWithLLMIsvc() v1alpha1.LocalModelNamespaceCache {
	lmnc := makeTestLocalModelNamespaceCache()
	lmnc.Status.InferenceServices = nil
	lmnc.Status.LLMInferenceServices = []v1alpha1.NamespacedName{
		{
			Namespace: "default",
			Name:      "llm-iris",
		},
	}
	return lmnc
}

func TestUnableToDeleteLocalModelNamespaceCacheWithActiveLLMIsvc(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	lmnc := makeTestLocalModelNamespaceCacheWithLLMIsvc()
	llmIsvc := makeTestLLMInferenceServiceForNamespaceCache()
	s := runtime.NewScheme()
	err := v1alpha2.AddToScheme(s)
	if err != nil {
		t.Errorf("unable to add scheme : %v", err)
	}
	fakeClient := fake.NewClientBuilder().WithObjects(&llmIsvc).WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}
	warnings, err := validator.ValidateDelete(t.Context(), &lmnc)
	g.Expect(warnings).NotTo(gomega.BeNil())
	g.Expect(err).To(gomega.MatchError(fmt.Errorf("LocalModelNamespaceCache %s/%s is being used by LLMInferenceService %s/%s",
		lmnc.Namespace, lmnc.Name, llmIsvc.Namespace, llmIsvc.Name)))
}

func makeTestLLMInferenceServiceWithLoRAAdapterOnlyForNamespaceCache() v1alpha2.LLMInferenceService {
	return v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "llm-lora-only",
			Namespace: "default",
			Annotations: map[string]string{
				constants.LocalModelLoRAAnnotationKey: `{"my-adapter":{"cache":"iris","namespace":"default"}}`,
			},
		},
	}
}

func makeTestLocalModelNamespaceCacheWithLoRAOnlyLLMIsvc() v1alpha1.LocalModelNamespaceCache {
	lmnc := makeTestLocalModelNamespaceCache()
	lmnc.Status.InferenceServices = nil
	lmnc.Status.LLMInferenceServices = []v1alpha1.NamespacedName{
		{
			Namespace: "default",
			Name:      "llm-lora-only",
		},
	}
	return lmnc
}

func TestUnableToDeleteLocalModelNamespaceCacheWithActiveLLMIsvcLoRAAdapterOnly(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	lmnc := makeTestLocalModelNamespaceCacheWithLoRAOnlyLLMIsvc()
	llmIsvc := makeTestLLMInferenceServiceWithLoRAAdapterOnlyForNamespaceCache()
	s := runtime.NewScheme()
	err := v1alpha2.AddToScheme(s)
	if err != nil {
		t.Errorf("unable to add scheme : %v", err)
	}
	fakeClient := fake.NewClientBuilder().WithObjects(&llmIsvc).WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}
	warnings, err := validator.ValidateDelete(t.Context(), &lmnc)
	g.Expect(warnings).NotTo(gomega.BeNil())
	g.Expect(err).To(gomega.MatchError(fmt.Errorf("LocalModelNamespaceCache %s/%s is being used by LLMInferenceService %s/%s",
		lmnc.Namespace, lmnc.Name, llmIsvc.Namespace, llmIsvc.Name)))
}

func TestUnableToCreateLocalModelNamespaceCacheWithMissingNodeGroup(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	lmnc := makeTestLocalModelNamespaceCache()
	s := runtime.NewScheme()
	err := v1alpha1.AddToScheme(s)
	if err != nil {
		t.Errorf("unable to add scheme : %v", err)
	}
	// No NodeGroup exists in the fake client
	fakeClient := fake.NewClientBuilder().WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}
	warnings, err := validator.ValidateCreate(t.Context(), &lmnc)
	g.Expect(warnings).To(gomega.BeNil())
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("NodeGroup gpu1 not found"))
}

func TestValidateCreate_LocalModelNamespaceCacheWithValidNodeGroups(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	lmnc := makeTestLocalModelNamespaceCache()
	nodeGroup := makeTestLocalModelNodeGroup("gpu1")
	s := runtime.NewScheme()
	err := v1alpha1.AddToScheme(s)
	if err != nil {
		t.Errorf("unable to add scheme : %v", err)
	}
	fakeClient := fake.NewClientBuilder().WithObjects(&nodeGroup).WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}
	warnings, err := validator.ValidateCreate(t.Context(), &lmnc)
	g.Expect(warnings).To(gomega.BeNil())
	g.Expect(err).ToNot(gomega.HaveOccurred())
}

func TestValidateUpdate_LocalModelNamespaceCacheWithMissingNodeGroup(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	oldLmnc := makeTestLocalModelNamespaceCache()
	newLmnc := makeTestLocalModelNamespaceCache()
	newLmnc.Spec.NodeGroups = []string{"nonexistent-nodegroup"}
	s := runtime.NewScheme()
	err := v1alpha1.AddToScheme(s)
	if err != nil {
		t.Errorf("unable to add scheme : %v", err)
	}
	// Only gpu1 exists, not nonexistent-nodegroup
	nodeGroup := makeTestLocalModelNodeGroup("gpu1")
	fakeClient := fake.NewClientBuilder().WithObjects(&nodeGroup).WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}
	warnings, err := validator.ValidateUpdate(t.Context(), &oldLmnc, &newLmnc)
	g.Expect(warnings).To(gomega.BeNil())
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("NodeGroup nonexistent-nodegroup not found"))
}

func TestValidateUpdate_LocalModelNamespaceCacheWithValidNodeGroups(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	oldLmnc := makeTestLocalModelNamespaceCache()
	newLmnc := makeTestLocalModelNamespaceCache()
	nodeGroup := makeTestLocalModelNodeGroup("gpu1")
	s := runtime.NewScheme()
	err := v1alpha1.AddToScheme(s)
	if err != nil {
		t.Errorf("unable to add scheme : %v", err)
	}
	fakeClient := fake.NewClientBuilder().WithObjects(&nodeGroup).WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}
	warnings, err := validator.ValidateUpdate(t.Context(), &oldLmnc, &newLmnc)
	g.Expect(warnings).To(gomega.BeNil())
	g.Expect(err).ToNot(gomega.HaveOccurred())
}

func TestValidateUpdate_LocalModelNamespaceCacheDeletionBypass(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	oldLmnc := makeTestLocalModelNamespaceCache()
	newLmnc := makeTestLocalModelNamespaceCache()
	newLmnc.Spec.NodeGroups = []string{"nonexistent-nodegroup"}
	now := metav1.Now()
	newLmnc.DeletionTimestamp = &now
	s := runtime.NewScheme()
	err := v1alpha1.AddToScheme(s)
	if err != nil {
		t.Errorf("unable to add scheme : %v", err)
	}
	fakeClient := fake.NewClientBuilder().WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}
	warnings, err := validator.ValidateUpdate(t.Context(), &oldLmnc, &newLmnc)
	g.Expect(warnings).To(gomega.BeNil())
	g.Expect(err).ToNot(gomega.HaveOccurred())
}

func makeTestSharedPVCCache(pvcRef string) v1alpha1.LocalModelNamespaceCache {
	return v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "iris",
			Namespace: "default",
		},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			ModelSize:      resource.MustParse("1Gi"),
			SourceModelUri: storageURI,
			PVCRef:         &pvcRef,
		},
	}
}

func TestValidateStorageMode(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	pvcRef := "shared-pvc"
	empty := ""
	bad := "Bad_Name"

	cases := []struct {
		name    string
		mutate  func(*v1alpha1.LocalModelNamespaceCache)
		wantErr string
	}{
		{
			name:    "neither mode",
			mutate:  func(c *v1alpha1.LocalModelNamespaceCache) { c.Spec.NodeGroups = nil; c.Spec.PVCRef = nil },
			wantErr: "one of nodeGroups or pvcRef must be set",
		},
		{
			name: "both modes",
			mutate: func(c *v1alpha1.LocalModelNamespaceCache) {
				c.Spec.NodeGroups = []string{"gpu1"}
				c.Spec.PVCRef = &pvcRef
			},
			wantErr: "mutually exclusive",
		},
		{
			name:   "node groups only",
			mutate: func(c *v1alpha1.LocalModelNamespaceCache) { c.Spec.NodeGroups = []string{"gpu1"}; c.Spec.PVCRef = nil },
		},
		{
			name:   "pvcRef only",
			mutate: func(c *v1alpha1.LocalModelNamespaceCache) { c.Spec.NodeGroups = nil; c.Spec.PVCRef = &pvcRef },
		},
		{
			name:    "empty pvcRef",
			mutate:  func(c *v1alpha1.LocalModelNamespaceCache) { c.Spec.NodeGroups = nil; c.Spec.PVCRef = &empty },
			wantErr: "must not be empty",
		},
		{
			name:    "invalid pvcRef name",
			mutate:  func(c *v1alpha1.LocalModelNamespaceCache) { c.Spec.NodeGroups = nil; c.Spec.PVCRef = &bad },
			wantErr: "not a valid PersistentVolumeClaim name",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cache := makeTestLocalModelNamespaceCache()
			tc.mutate(&cache)
			err := validateStorageMode(&cache)
			if tc.wantErr == "" {
				g.Expect(err).ToNot(gomega.HaveOccurred())
			} else {
				g.Expect(err).To(gomega.HaveOccurred())
				g.Expect(err.Error()).To(gomega.ContainSubstring(tc.wantErr))
			}
		})
	}
}

func TestValidatePVCRefImmutable(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	oldCache := makeTestSharedPVCCache("pvc-a")
	newCache := makeTestSharedPVCCache("pvc-b")
	err := validatePVCRefImmutable(&oldCache, &newCache)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("pvcRef is immutable")))

	same := makeTestSharedPVCCache("pvc-a")
	g.Expect(validatePVCRefImmutable(&oldCache, &same)).ToNot(gomega.HaveOccurred())
}

func TestValidateCreate_SharedPVCDestinationConflict(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	s := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(s)).To(gomega.Succeed())

	existing := makeTestSharedPVCCache("shared-pvc")
	existing.Name = "other-cache"
	fakeClient := fake.NewClientBuilder().WithObjects(&existing).WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}

	// Same tuple (same pvc, same source URI => same storageKey) => conflict.
	conflict := makeTestSharedPVCCache("shared-pvc")
	warnings, err := validator.ValidateCreate(t.Context(), &conflict)
	g.Expect(warnings).To(gomega.BeNil())
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("already holds")))

	// Different source URI on same PVC => different storage key => allowed.
	differentModel := makeTestSharedPVCCache("shared-pvc")
	differentModel.Spec.SourceModelUri = "gs://testbucket/other-model"
	_, err = validator.ValidateCreate(t.Context(), &differentModel)
	g.Expect(err).ToNot(gomega.HaveOccurred())
}

func TestValidateUpdate_SharedPVCSkipsDestinationConflict(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	s := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(s)).To(gomega.Succeed())

	// A contender with the same (pvcRef, storageKey) exists, as after a create race. The
	// reconciler resolves ownership; the webhook must not block updates (e.g. finalizer
	// patches) on either side.
	existing := makeTestSharedPVCCache("shared-pvc")
	existing.Name = "other-cache"
	fakeClient := fake.NewClientBuilder().WithObjects(&existing).WithScheme(s).Build()
	validator := LocalModelNamespaceCacheValidator{Client: fakeClient}

	oldCache := makeTestSharedPVCCache("shared-pvc")
	newCache := makeTestSharedPVCCache("shared-pvc")
	newCache.Finalizers = []string{"serving.kserve.io/test-finalizer"}
	warnings, err := validator.ValidateUpdate(t.Context(), &oldCache, &newCache)
	g.Expect(warnings).To(gomega.BeNil())
	g.Expect(err).ToNot(gomega.HaveOccurred())
}

func TestLocalModelNamespaceCacheRejectsOciCsiSource(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	s := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(s)).To(gomega.Succeed())
	nodeGroup := makeTestLocalModelNodeGroup("gpu2")
	validator := LocalModelNamespaceCacheValidator{Client: fake.NewClientBuilder().WithObjects(&nodeGroup).WithScheme(s).Build()}
	lmnc := makeTestLocalModelNamespaceCache()
	lmnc.Spec.NodeGroups = []string{"gpu2"}
	lmnc.Spec.SourceModelUri = "oci+csi://registry.io/org/model:tag"

	_, err := validator.ValidateCreate(t.Context(), &lmnc)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("oci+csi:// is not supported for local model caches")))

	old := makeTestLocalModelNamespaceCache()
	_, err = validator.ValidateUpdate(t.Context(), &old, &lmnc)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("oci+csi:// is not supported for local model caches")))

	lmnc.Spec.SourceModelUri = "oci://registry.io/org/model:tag"
	_, err = validator.ValidateCreate(t.Context(), &lmnc)
	g.Expect(err).ToNot(gomega.HaveOccurred())
}
