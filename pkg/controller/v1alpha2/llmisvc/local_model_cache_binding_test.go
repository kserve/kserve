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

	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/localmodelcache"
)

// fakeClientsetWithLocalModel builds a clientset serving the
// inferenceservice-config configmap with local models enabled or disabled.
func fakeClientsetWithLocalModel(enabled bool) *k8sfake.Clientset {
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      constants.InferenceServiceConfigMapName,
			Namespace: constants.KServeNamespace,
		},
		Data: map[string]string{
			v1beta1.LocalModelConfigName: `{"enabled": ` + map[bool]string{true: "true", false: "false"}[enabled] + `}`,
		},
	}
	return k8sfake.NewSimpleClientset(configMap)
}

// A CacheRequired workload that was created before its matching cache existed
// has no binding from defaulting: the reconciler must re-run the selection and
// persist it, without writing back the rendered spec it carries mid-reconcile.
func TestEnsureLocalModelCacheBindingBindsWaitingWorkload(t *testing.T) {
	g := NewGomegaWithT(t)

	uri, err := apis.ParseURL("hf://model-a")
	require.NoError(t, err)
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "waiting",
			Namespace: "ns-a",
			Annotations: map[string]string{
				constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
			},
		},
		// The merged spec the reconciler works with once base refs resolved.
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{URI: *uri},
		},
	}
	sharedCache := &v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{Name: "late-cache", Namespace: "ns-a"},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: "hf://model-a",
			PVCRef:         ptr.To("shared-pvc"),
		},
	}

	scheme := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(v1alpha2.AddToScheme(scheme)).To(Succeed())
	r := &LLMISVCReconciler{
		Client:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(llmSvc, sharedCache).Build(),
		Clientset: fakeClientsetWithLocalModel(true),
	}

	// The reconciler calls this with the merged (rendered) spec already in
	// place; simulate that by adding a field only the render would produce.
	rendered := llmSvc.DeepCopy()
	rendered.Spec.Runtime = ptr.To("rendered-runtime")

	g.Expect(r.ensureLocalModelCacheBinding(t.Context(), rendered)).To(Succeed())

	bound := &v1alpha2.LLMInferenceService{}
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(llmSvc), bound)).To(Succeed())
	g.Expect(bound.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, sharedCache.Name))
	g.Expect(bound.Labels).To(HaveKeyWithValue(constants.LocalModelNamespaceLabel, "ns-a"))
	g.Expect(bound.Annotations).To(HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "shared-pvc"))
	g.Expect(bound.Annotations).To(HaveKeyWithValue(constants.LocalModelCachePolicyInternalAnnotationKey, constants.LocalModelCachePolicyCacheRequired))
	// The rendered spec was never persisted: only the metadata changed.
	g.Expect(bound.Spec.Runtime).To(BeNil())
}

func TestEnsureLocalModelCacheBindingSkipsBoundWorkload(t *testing.T) {
	g := NewGomegaWithT(t)

	uri, err := apis.ParseURL("hf://model-a")
	require.NoError(t, err)
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "bound",
			Namespace: "ns-a",
			Labels: map[string]string{
				constants.LocalModelLabel:          "late-cache",
				constants.LocalModelNamespaceLabel: "ns-a",
			},
			Annotations: map[string]string{
				constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{URI: *uri},
		},
	}

	// The bound cache really exists (matching the model URI) and nothing
	// changed, so the workload stays bound without re-selection.
	lateCache := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "late-cache"},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "hf://model-a",
			NodeGroups:     []string{"gpu1"},
		},
	}

	scheme := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(v1alpha2.AddToScheme(scheme)).To(Succeed())
	r := &LLMISVCReconciler{
		Client:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(llmSvc, lateCache).Build(),
		Clientset: fakeClientsetWithLocalModel(true),
	}

	g.Expect(r.ensureLocalModelCacheBinding(t.Context(), llmSvc)).To(Succeed())
	g.Expect(llmSvc.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, "late-cache"))
}

// A fully-bound workload whose cache was deleted while it kept serving must
// not have the binding trusted forever: the stale-probe triggers the
// re-selection so the workload rebinds to a surviving matching cache (or the
// binding is released under the default policy).
func TestEnsureLocalModelCacheBindingRebindsBoundWorkloadToSurvivingCache(t *testing.T) {
	g := NewGomegaWithT(t)

	uri, err := apis.ParseURL("hf://model-a")
	require.NoError(t, err)
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "bound",
			Namespace: "ns-a",
			Labels: map[string]string{
				constants.LocalModelLabel:          "deleted-cache",
				constants.LocalModelNamespaceLabel: "ns-a",
			},
			Annotations: map[string]string{
				constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{URI: *uri},
		},
	}

	survivor := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "late-cache"},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "hf://model-a",
			NodeGroups:     []string{"gpu1"},
		},
	}

	scheme := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(v1alpha2.AddToScheme(scheme)).To(Succeed())
	r := &LLMISVCReconciler{
		Client:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(llmSvc, survivor).Build(),
		Clientset: fakeClientsetWithLocalModel(true),
	}

	g.Expect(r.ensureLocalModelCacheBinding(t.Context(), llmSvc)).To(Succeed())
	g.Expect(llmSvc.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, "late-cache"))
}

// When local models are globally disabled, the re-selection must not read the
// cache CRDs at all — a cluster without them installed can still reconcile
// CacheRequired workloads, including pvc:// ones that never need a cache.
func TestEnsureLocalModelCacheBindingSkipsWhenLocalModelsGloballyDisabled(t *testing.T) {
	g := NewGomegaWithT(t)

	uri, err := apis.ParseURL("pvc://some-pvc/model")
	require.NoError(t, err)
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pvc-workload",
			Namespace: "ns-a",
			Annotations: map[string]string{
				constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{URI: *uri}},
	}

	scheme := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(v1alpha2.AddToScheme(scheme)).To(Succeed())
	r := &LLMISVCReconciler{
		Client:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(llmSvc).Build(),
		Clientset: fakeClientsetWithLocalModel(false),
	}

	g.Expect(r.ensureLocalModelCacheBinding(t.Context(), llmSvc)).To(Succeed())
	g.Expect(llmSvc.Labels).ToNot(HaveKey(constants.LocalModelLabel))
}

// A baseRefs workload's UPDATE admission preserves cache metadata the stored
// (unmerged) spec cannot explain, so a binding left stale by a model change
// survives defaulting: here the user replaced the inherited model URI with an
// explicit uncached one. The reconciler's selection must run even though the
// workload is fully bound (and FallbackToSource): running it on the rendered
// spec releases the stale binding, before the workload reconcile could trust
// it and rewrite the new URI under the old cache's PVC. The persisted change
// is metadata-only.
func TestEnsureLocalModelCacheBindingReleasesStaleBaseRefsBinding(t *testing.T) {
	g := NewGomegaWithT(t)

	uri, err := apis.ParseURL("hf://uncached-model")
	require.NoError(t, err)
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "stale-binding",
			Namespace: "ns-a",
			Labels: map[string]string{
				constants.LocalModelLabel:          "old-cache",
				constants.LocalModelNamespaceLabel: "ns-a",
			},
			Annotations: map[string]string{
				constants.LocalModelPVCNameAnnotationKey:             "old-pvc",
				constants.LocalModelCachePolicyInternalAnnotationKey: constants.LocalModelCachePolicyFallbackToSource,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: "base-config"}},
			Model:    v1alpha2.LLMModelSpec{URI: *uri},
		},
	}

	scheme := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(v1alpha2.AddToScheme(scheme)).To(Succeed())
	// No cache matches the new URI.
	r := &LLMISVCReconciler{
		Client:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(llmSvc).Build(),
		Clientset: fakeClientsetWithLocalModel(true),
	}

	g.Expect(r.ensureLocalModelCacheBinding(t.Context(), llmSvc)).To(Succeed())

	g.Expect(llmSvc.Labels).ToNot(HaveKey(constants.LocalModelLabel))
	g.Expect(llmSvc.Labels).ToNot(HaveKey(constants.LocalModelNamespaceLabel))
	g.Expect(llmSvc.Annotations).ToNot(HaveKey(constants.LocalModelPVCNameAnnotationKey))

	// The release is persisted; nothing else (the spec in particular) is.
	bound := &v1alpha2.LLMInferenceService{}
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(llmSvc), bound)).To(Succeed())
	g.Expect(bound.Labels).ToNot(HaveKey(constants.LocalModelLabel))
	g.Expect(bound.Spec.BaseRefs).To(HaveLen(1))
}

// A baseRefs workload's UPDATE admission also carries LoRA annotation entries
// for adapters the stored spec cannot name, so an adapter removed from a base
// config keeps counting as a cache consumer. The reconciler's selection on
// the rendered spec recomputes the annotation from the adapters that are
// actually there and drops the removed one.
func TestEnsureLocalModelCacheBindingDropsRemovedAdapterFromBaseRefs(t *testing.T) {
	g := NewGomegaWithT(t)

	baseURI, err := apis.ParseURL("hf://model-a")
	require.NoError(t, err)
	adapterURI, err := apis.ParseURL("hf://adapter-a")
	require.NoError(t, err)
	kept := "kept"
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "stale-adapter",
			Namespace: "ns-a",
			Labels: map[string]string{
				constants.LocalModelLabel:          "late-cache",
				constants.LocalModelNamespaceLabel: "ns-a",
			},
			Annotations: map[string]string{
				constants.LocalModelPVCNameAnnotationKey:             "shared-pvc",
				constants.LocalModelCachePolicyInternalAnnotationKey: constants.LocalModelCachePolicyFallbackToSource,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: "base-config"}},
			Model: v1alpha2.LLMModelSpec{
				URI:  *baseURI,
				LoRA: &v1alpha2.LoRASpec{Adapters: []v1alpha2.LLMModelSpec{{Name: &kept, URI: *adapterURI}}},
			},
		},
	}
	sharedCache := &v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{Name: "late-cache", Namespace: "ns-a", Generation: 1},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: "hf://model-a",
			PVCRef:         ptr.To("shared-pvc"),
		},
	}
	sharedCache.Status.MarkReady(1)
	adapterCache := &v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{Name: "adapter-cache", Namespace: "ns-a", Generation: 1},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: "hf://adapter-a",
			PVCRef:         ptr.To("adapter-pvc"),
		},
	}
	adapterCache.Status.MarkReady(1)
	// The stored annotation still carries the binding for an adapter the
	// rendered spec no longer names, exactly as admission preserved it.
	stale, err := localmodelcache.MarshalLoRACacheAnnotation(map[string]localmodelcache.CacheEntry{
		"kept":    {Cache: "adapter-cache", Namespace: "ns-a"},
		"removed": {Cache: "adapter-cache", Namespace: "ns-a"},
	})
	require.NoError(t, err)
	llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey] = stale

	scheme := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(v1alpha2.AddToScheme(scheme)).To(Succeed())
	r := &LLMISVCReconciler{
		Client:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(llmSvc, sharedCache, adapterCache).Build(),
		Clientset: fakeClientsetWithLocalModel(true),
	}

	g.Expect(r.ensureLocalModelCacheBinding(t.Context(), llmSvc)).To(Succeed())

	entries, err := localmodelcache.ParseLoRACacheAnnotation(llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey])
	require.NoError(t, err)
	g.Expect(entries).To(HaveLen(1))
	g.Expect(entries).To(HaveKey("kept"))
	g.Expect(entries["kept"].Cache).To(Equal("adapter-cache"))

	// The base binding is still valid and stays; the change is persisted.
	bound := &v1alpha2.LLMInferenceService{}
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(llmSvc), bound)).To(Succeed())
	g.Expect(bound.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, "late-cache"))
	persisted, err := localmodelcache.ParseLoRACacheAnnotation(bound.Annotations[constants.LocalModelLoRAAnnotationKey])
	require.NoError(t, err)
	g.Expect(persisted).To(HaveLen(1))
}
