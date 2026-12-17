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

package llminferenceservice

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/localmodelcache"
)

func newLLMSvc(modelUri string) *v1alpha2.LLMInferenceService {
	uri, _ := apis.ParseURL(modelUri)
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-llm",
			Namespace: "default",
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{
				URI: *uri,
			},
		},
	}
	return llmSvc
}

func newLLMSvcWithLoRA(modelUri string, adapters ...v1alpha2.LLMModelSpec) *v1alpha2.LLMInferenceService {
	llmSvc := newLLMSvc(modelUri)
	llmSvc.Spec.Model.LoRA = &v1alpha2.LoRASpec{Adapters: adapters}
	return llmSvc
}

// newCacheRequiredLLMSvc returns a workload that opted into the
// local-model-cache-policy: CacheRequired policy.
func newCacheRequiredLLMSvc(modelUri string) *v1alpha2.LLMInferenceService {
	llmSvc := newLLMSvc(modelUri)
	llmSvc.Annotations = map[string]string{
		constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
	}
	return llmSvc
}

const testLoRAAdapterName = "my-adapter"

func newLoRAAdapter(uri string) v1alpha2.LLMModelSpec {
	parsed, _ := apis.ParseURL(uri)
	return v1alpha2.LLMModelSpec{
		Name: ptr.To(testLoRAAdapterName),
		URI:  *parsed,
	}
}

func parseLoRAAnnotation(t *testing.T, llmSvc *v1alpha2.LLMInferenceService) map[string]localmodelcache.CacheEntry {
	t.Helper()
	raw := llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey]
	entries, err := localmodelcache.ParseLoRACacheAnnotation(raw)
	require.NoError(t, err)
	return entries
}

func TestSetLocalModelLabel_ClusterScoped(t *testing.T) {
	llmSvc := newLLMSvc("s3://mybucket/mymodel")
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "my-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "s3://mybucket/mymodel",
					ModelSize:      resource.MustParse("10Gi"),
					NodeGroups:     []string{"gpu1"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nil)

	assert.Equal(t, "my-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.NotContains(t, llmSvc.Labels, constants.LocalModelNamespaceLabel)
	assert.Equal(t, "s3://mybucket/mymodel", llmSvc.Annotations[constants.LocalModelSourceUriAnnotationKey])
	assert.Equal(t, "my-cache-gpu1", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
}

func TestSetLocalModelLabel_NamespaceScoped(t *testing.T) {
	llmSvc := newLLMSvc("s3://mybucket/mymodel")
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "s3://mybucket/mymodel",
					ModelSize:      resource.MustParse("10Gi"),
					NodeGroups:     []string{"gpu1"},
				},
			},
		},
	}
	nsModels := &v1alpha1.LocalModelNamespaceCacheList{
		Items: []v1alpha1.LocalModelNamespaceCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "ns-cache", Namespace: "default"},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: "s3://mybucket/mymodel",
					ModelSize:      resource.MustParse("10Gi"),
					NodeGroups:     []string{"gpu2"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nsModels)

	// Namespace-scoped takes precedence
	assert.Equal(t, "ns-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "default", llmSvc.Labels[constants.LocalModelNamespaceLabel])
	assert.Equal(t, "s3://mybucket/mymodel", llmSvc.Annotations[constants.LocalModelSourceUriAnnotationKey])
	assert.Equal(t, "ns-cache-gpu2", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
}

func TestSetLocalModelLabel_NoMatch(t *testing.T) {
	llmSvc := newLLMSvc("s3://mybucket/othermodel")
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "my-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "s3://mybucket/mymodel",
					ModelSize:      resource.MustParse("10Gi"),
					NodeGroups:     []string{"gpu1"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nil)

	assert.NotContains(t, llmSvc.Labels, constants.LocalModelLabel)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelSourceUriAnnotationKey)
}

func TestSetLocalModelLabel_DisableAnnotation(t *testing.T) {
	llmSvc := newLLMSvc("s3://mybucket/mymodel")
	// Pre-set the disable annotation — the Default() method checks this before calling SetLocalModelLabel
	// Here we test that if labels were previously set, they get cleaned up when no match is found
	llmSvc.Labels = map[string]string{
		constants.LocalModelLabel: "old-cache",
	}
	llmSvc.Annotations = map[string]string{
		constants.LocalModelSourceUriAnnotationKey: "old-uri",
		constants.LocalModelPVCNameAnnotationKey:   "old-pvc",
	}

	// No matching models — simulates the disabled case
	SetLocalModelLabel(llmSvc, &v1alpha1.LocalModelCacheList{}, nil)

	assert.NotContains(t, llmSvc.Labels, constants.LocalModelLabel)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelSourceUriAnnotationKey)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelPVCNameAnnotationKey)
}

func llmSharedNSCache(name, pvcRef string, created metav1.Time, ready bool) v1alpha1.LocalModelNamespaceCache {
	ref := pvcRef
	c := v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         "default",
			CreationTimestamp: created,
			Generation:        1,
		},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: "s3://mybucket/mymodel",
			ModelSize:      resource.MustParse("10Gi"),
			PVCRef:         &ref,
		},
	}
	if ready {
		c.Status.MarkReady(1)
	} else {
		c.Status.MarkNotReady(v1alpha1.ReasonImportRunning, "Import Job is running", 1)
	}
	return c
}

// Default policy: an unbound workload is never routed to a not-ready shared-PVC
// cache (FallbackToSource keeps the #6590 behavior).
func TestSetLocalModelLabel_SharedPVCNotReadyDefaultPolicyNotSelected(t *testing.T) {
	llmSvc := newLLMSvc("s3://mybucket/mymodel")
	nsModels := &v1alpha1.LocalModelNamespaceCacheList{
		Items: []v1alpha1.LocalModelNamespaceCache{llmSharedNSCache("ns-cache", "shared-pvc", metav1.Now(), false)},
	}

	SetLocalModelLabel(llmSvc, nil, nsModels)

	assert.NotContains(t, llmSvc.Labels, constants.LocalModelLabel)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelPVCNameAnnotationKey)
	assert.Equal(t, constants.LocalModelCachePolicyFallbackToSource,
		llmSvc.Annotations[constants.LocalModelCachePolicyInternalAnnotationKey])
}

// CacheRequired: a not-ready shared-PVC cache is still selected for an unbound
// workload: the binding records the intent to serve from that cache, and
// reconciliation gates on the cache's import record for the current claim (fail
// closed) instead of downloading from the original source URI.
func TestSetLocalModelLabel_SharedPVCNotReadySelected(t *testing.T) {
	llmSvc := newCacheRequiredLLMSvc("s3://mybucket/mymodel")
	nsModels := &v1alpha1.LocalModelNamespaceCacheList{
		Items: []v1alpha1.LocalModelNamespaceCache{llmSharedNSCache("ns-cache", "shared-pvc", metav1.Now(), false)},
	}

	SetLocalModelLabel(llmSvc, nil, nsModels)

	assert.Equal(t, "ns-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "default", llmSvc.Labels[constants.LocalModelNamespaceLabel])
	assert.Equal(t, "s3://mybucket/mymodel", llmSvc.Annotations[constants.LocalModelSourceUriAnnotationKey])
	assert.Equal(t, "shared-pvc", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
	assert.Equal(t, constants.LocalModelCachePolicyCacheRequired,
		llmSvc.Annotations[constants.LocalModelCachePolicyInternalAnnotationKey])
}

// A workload already bound to a cache stays bound while the cache is transiently
// not Ready and a newer ready cache for the same source exists, instead of being
// reverted to its original source URI. Under the default policy that move to the
// ready cache is exactly the #6590 behavior (the not-ready cache without a
// record is released); only CacheRequired pins the binding.
func TestSetLocalModelLabel_SharedPVCStaysBoundWhenNotReady(t *testing.T) {
	newWorkload := func(cacheRequired bool) *v1alpha2.LLMInferenceService {
		var llmSvc *v1alpha2.LLMInferenceService
		if cacheRequired {
			llmSvc = newCacheRequiredLLMSvc("s3://mybucket/mymodel")
		} else {
			llmSvc = newLLMSvc("s3://mybucket/mymodel")
		}
		llmSvc.Labels = map[string]string{
			constants.LocalModelLabel:          "bound-cache",
			constants.LocalModelNamespaceLabel: "default",
		}
		return llmSvc
	}
	created := metav1.NewTime(metav1.Now().Add(-time.Hour))
	nsModels := &v1alpha1.LocalModelNamespaceCacheList{
		Items: []v1alpha1.LocalModelNamespaceCache{
			llmSharedNSCache("bound-cache", "bound-pvc", created, false),
			llmSharedNSCache("ready-cache", "ready-pvc", created, true),
		},
	}

	cacheRequired := newWorkload(true)
	SetLocalModelLabel(cacheRequired, nil, nsModels)
	assert.Equal(t, "bound-cache", cacheRequired.Labels[constants.LocalModelLabel])
	assert.Equal(t, "bound-pvc", cacheRequired.Annotations[constants.LocalModelPVCNameAnnotationKey])

	defaultPolicy := newWorkload(false)
	SetLocalModelLabel(defaultPolicy, nil, nsModels)
	assert.Equal(t, "ready-cache", defaultPolicy.Labels[constants.LocalModelLabel])
	assert.Equal(t, "ready-pvc", defaultPolicy.Annotations[constants.LocalModelPVCNameAnnotationKey])
}

// Two ready shared-PVC caches for the same source on different PVCs: defaulting
// selects the same (oldest) cache regardless of list order.
func TestSetLocalModelLabel_SharedPVCDeterministicAcrossListOrder(t *testing.T) {
	older := llmSharedNSCache("older-cache", "older-pvc", metav1.NewTime(metav1.Now().Add(-2*time.Hour)), true)
	newer := llmSharedNSCache("newer-cache", "newer-pvc", metav1.NewTime(metav1.Now().Add(-time.Hour)), true)

	for _, items := range [][]v1alpha1.LocalModelNamespaceCache{{older, newer}, {newer, older}} {
		llmSvc := newLLMSvc("s3://mybucket/mymodel")
		SetLocalModelLabel(llmSvc, nil, &v1alpha1.LocalModelNamespaceCacheList{Items: items})

		assert.Equal(t, "older-cache", llmSvc.Labels[constants.LocalModelLabel])
		assert.Equal(t, "older-pvc", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
	}
}

// A LoRA adapter stays bound to its cache while the cache is transiently not
// Ready under the CacheRequired policy, instead of dropping the cached adapter
// binding. Under the default policy the not-ready cache (no import record) does
// not match, so the adapter binding is dropped and the adapter is fetched from
// its original source URI.
func TestSetLocalModelLabel_LoRAAdapter_StaysBoundWhenNotReady(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/mymodel", newLoRAAdapter("s3://mybucket/adapter"))
	llmSvc.Annotations = map[string]string{
		constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
	}
	raw, err := localmodelcache.MarshalLoRACacheAnnotation(map[string]localmodelcache.CacheEntry{
		testLoRAAdapterName: {Cache: "adapter-cache", Namespace: "default"},
	})
	require.NoError(t, err)
	llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey] = raw
	adapterURI := "s3://mybucket/adapter"
	ref := "adapter-pvc"
	nsModels := &v1alpha1.LocalModelNamespaceCacheList{
		Items: []v1alpha1.LocalModelNamespaceCache{{
			ObjectMeta: metav1.ObjectMeta{Name: "adapter-cache", Namespace: "default", Generation: 1},
			Spec: v1alpha1.LocalModelNamespaceCacheSpec{
				SourceModelUri: adapterURI,
				ModelSize:      resource.MustParse("1Gi"),
				PVCRef:         &ref,
			},
		}},
	}

	SetLocalModelLabel(llmSvc, nil, nsModels)

	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Contains(t, entries, testLoRAAdapterName)
	assert.Equal(t, "adapter-cache", entries[testLoRAAdapterName].Cache)
	assert.Equal(t, "default", entries[testLoRAAdapterName].Namespace)

	defaultPolicy := newLLMSvcWithLoRA("s3://mybucket/mymodel", newLoRAAdapter("s3://mybucket/adapter"))
	defaultPolicy.Annotations = map[string]string{
		constants.LocalModelLoRAAnnotationKey: raw,
	}
	SetLocalModelLabel(defaultPolicy, nil, nsModels)
	assert.NotContains(t, parseLoRAAnnotation(t, defaultPolicy), testLoRAAdapterName)
	assert.NotContains(t, defaultPolicy.Annotations, constants.LocalModelLoRAAnnotationKey)
}

func TestDeleteLocalModelMetadata(t *testing.T) {
	llmSvc := newLLMSvc("s3://mybucket/mymodel")
	llmSvc.Labels = map[string]string{
		constants.LocalModelLabel:          "my-cache",
		constants.LocalModelNamespaceLabel: "default",
		"other-label":                      "value",
	}
	loraJSON, err := json.Marshal(map[string]localmodelcache.CacheEntry{
		"my-adapter": {Cache: "adapter-cache"},
	})
	require.NoError(t, err)
	llmSvc.Annotations = map[string]string{
		constants.LocalModelSourceUriAnnotationKey:           "s3://mybucket/mymodel",
		constants.LocalModelPVCNameAnnotationKey:             "my-cache-gpu1",
		constants.LocalModelLoRAAnnotationKey:                string(loraJSON),
		constants.LocalModelCachePolicyInternalAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
		"other-annotation":                                   "value",
	}

	DeleteLocalModelMetadata(llmSvc)

	assert.NotContains(t, llmSvc.Labels, constants.LocalModelLabel)
	assert.NotContains(t, llmSvc.Labels, constants.LocalModelNamespaceLabel)
	assert.Equal(t, "value", llmSvc.Labels["other-label"])
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelSourceUriAnnotationKey)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelPVCNameAnnotationKey)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelLoRAAnnotationKey)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelCachePolicyInternalAnnotationKey)
	assert.Equal(t, "value", llmSvc.Annotations["other-annotation"])
}

func TestSetLocalModelLabel_NodeGroupMatching(t *testing.T) {
	llmSvc := newLLMSvc("s3://mybucket/mymodel")
	llmSvc.Annotations = map[string]string{
		constants.NodeGroupAnnotationKey: "gpu2",
	}
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "my-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "s3://mybucket/mymodel",
					ModelSize:      resource.MustParse("10Gi"),
					NodeGroups:     []string{"gpu1", "gpu2"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nil)

	assert.Equal(t, "my-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "my-cache-gpu2", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
}

func TestSetLocalModelLabel_NodeGroupNotMatching(t *testing.T) {
	llmSvc := newLLMSvc("s3://mybucket/mymodel")
	llmSvc.Annotations = map[string]string{
		constants.NodeGroupAnnotationKey: "gpu3",
	}
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "my-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "s3://mybucket/mymodel",
					ModelSize:      resource.MustParse("10Gi"),
					NodeGroups:     []string{"gpu1", "gpu2"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nil)

	// Node group doesn't match — no labels set
	assert.NotContains(t, llmSvc.Labels, constants.LocalModelLabel)
}

func newLLMSvcV1(modelUri string) *v1alpha1.LLMInferenceService {
	uri, _ := apis.ParseURL(modelUri)
	return &v1alpha1.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-llm-v1",
			Namespace: "default",
		},
		Spec: v1alpha1.LLMInferenceServiceSpec{
			Model: v1alpha1.LLMModelSpec{
				URI: *uri,
			},
		},
	}
}

func newDefaulterForDefaultTests(t *testing.T, localModelEnabled bool, objects ...runtime.Object) *LLMInferenceServiceDefaulter {
	t.Helper()

	scheme := runtime.NewScheme()
	assert.NoError(t, v1alpha1.AddToScheme(scheme))
	assert.NoError(t, v1alpha2.AddToScheme(scheme))

	fakeClient := ctrlfake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...).Build()
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      constants.InferenceServiceConfigMapName,
			Namespace: constants.KServeNamespace,
		},
		Data: map[string]string{
			v1beta1.LocalModelConfigName: `{"enabled": ` + map[bool]string{true: "true", false: "false"}[localModelEnabled] + `}`,
		},
	}
	fakeClientset := k8sfake.NewSimpleClientset(configMap)

	return &LLMInferenceServiceDefaulter{
		Client:    fakeClient,
		Clientset: fakeClientset,
	}
}

func TestDefault_V1Alpha1Object_DoesNotErrorAndSetsMetadata(t *testing.T) {
	model := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "my-cache"},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "s3://mybucket/mymodel",
			ModelSize:      resource.MustParse("10Gi"),
			NodeGroups:     []string{"gpu1"},
		},
	}
	defaulter := newDefaulterForDefaultTests(t, true, model)
	llmSvc := newLLMSvcV1("s3://mybucket/mymodel")

	err := defaulter.Default(context.Background(), llmSvc)
	assert.NoError(t, err)
	assert.Equal(t, "my-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "s3://mybucket/mymodel", llmSvc.Annotations[constants.LocalModelSourceUriAnnotationKey])
	assert.Equal(t, "my-cache-gpu1", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
}

func TestSetLocalModelLabel_LoRAAdapter_ClusterScoped(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/base", newLoRAAdapter("hf://org/adapter"))
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "adapter-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "hf://org/adapter",
					ModelSize:      resource.MustParse("1Gi"),
					NodeGroups:     []string{"gpu1"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nil)

	assert.NotContains(t, llmSvc.Labels, constants.LocalModelLabel)
	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Equal(t, "adapter-cache", entries["my-adapter"].Cache)
	assert.Empty(t, entries["my-adapter"].Namespace)
	assert.Empty(t, entries["my-adapter"].SourceURI)
	assert.Empty(t, entries["my-adapter"].PVCName)
	raw := llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey]
	assert.NotContains(t, raw, "sourceUri")
	assert.NotContains(t, raw, "pvcName")
}

func TestSetLocalModelLabel_LoRAAdapter_NamespaceScoped(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/base", newLoRAAdapter("hf://org/adapter"))
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster-adapter-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "hf://org/adapter",
					ModelSize:      resource.MustParse("1Gi"),
					NodeGroups:     []string{"gpu1"},
				},
			},
		},
	}
	nsModels := &v1alpha1.LocalModelNamespaceCacheList{
		Items: []v1alpha1.LocalModelNamespaceCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "ns-adapter-cache", Namespace: "default"},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: "hf://org/adapter",
					ModelSize:      resource.MustParse("1Gi"),
					NodeGroups:     []string{"gpu2"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nsModels)

	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Equal(t, "ns-adapter-cache", entries["my-adapter"].Cache)
	assert.Equal(t, "default", entries["my-adapter"].Namespace)
	assert.Empty(t, entries["my-adapter"].PVCName)
	assert.Empty(t, entries["my-adapter"].SourceURI)
}

func TestSetLocalModelLabel_LoRAAdapter_NoMatch(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/base", newLoRAAdapter("hf://org/other"))
	llmSvc.Annotations = map[string]string{
		constants.LocalModelLoRAAnnotationKey: `{"stale":{"cache":"old"}}`,
	}
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "adapter-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "hf://org/adapter",
					ModelSize:      resource.MustParse("1Gi"),
					NodeGroups:     []string{"gpu1"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nil)

	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelLoRAAnnotationKey)
}

func TestSetLocalModelLabel_MixedBaseCachedAdapterRemote(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/base", newLoRAAdapter("hf://org/remote-adapter"))
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "base-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "s3://mybucket/base",
					ModelSize:      resource.MustParse("10Gi"),
					NodeGroups:     []string{"gpu1"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nil)

	assert.Equal(t, "base-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelLoRAAnnotationKey)
}

func TestSetLocalModelLabel_MixedBaseRemoteAdapterCached(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/remote-base", newLoRAAdapter("hf://org/adapter"))
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "adapter-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "hf://org/adapter",
					ModelSize:      resource.MustParse("1Gi"),
					NodeGroups:     []string{"gpu1"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nil)

	assert.NotContains(t, llmSvc.Labels, constants.LocalModelLabel)
	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Equal(t, "adapter-cache", entries["my-adapter"].Cache)
}

func TestSetLocalModelLabel_LoRAAdapter_NodeGroupNotMatching(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/base", newLoRAAdapter("hf://org/adapter"))
	llmSvc.Annotations = map[string]string{
		constants.NodeGroupAnnotationKey: "gpu3",
	}
	models := &v1alpha1.LocalModelCacheList{
		Items: []v1alpha1.LocalModelCache{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "adapter-cache"},
				Spec: v1alpha1.LocalModelCacheSpec{
					SourceModelUri: "hf://org/adapter",
					ModelSize:      resource.MustParse("1Gi"),
					NodeGroups:     []string{"gpu1", "gpu2"},
				},
			},
		},
	}

	SetLocalModelLabel(llmSvc, models, nil)

	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelLoRAAnnotationKey)
}

func sharedPVCNSCacheList(name, sourceURI string, ready bool) *v1alpha1.LocalModelNamespaceCacheList {
	cache := v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Generation: 1},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: sourceURI,
			ModelSize:      resource.MustParse("1Gi"),
			PVCRef:         ptr.To("shared-pvc"),
		},
	}
	if ready {
		cache.Status.MarkReady(1)
	}
	return &v1alpha1.LocalModelNamespaceCacheList{Items: []v1alpha1.LocalModelNamespaceCache{cache}}
}

// importedSharedPVCNSCacheList is a shared-PVC cache that imported successfully and then
// dropped to NotReady (re-import blocked, spec-generation bump): the record names the claim.
func importedSharedPVCNSCacheList(name, sourceURI string) *v1alpha1.LocalModelNamespaceCacheList {
	list := sharedPVCNSCacheList(name, sourceURI, false)
	list.Items[0].Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "claim-uid"}
	return list
}

func TestSetLocalModelLabel_SharedPVCReadyBindsBaseModel(t *testing.T) {
	llmSvc := newLLMSvc("hf://org/model")

	SetLocalModelLabel(llmSvc, nil, sharedPVCNSCacheList("shared-cache", "hf://org/model", true))

	assert.Equal(t, "shared-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "default", llmSvc.Labels[constants.LocalModelNamespaceLabel])
	assert.Equal(t, "shared-pvc", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
}

// The mutating webhook runs on every update. A base model already bound to a shared-PVC
// cache must keep its binding while the cache reports NotReady, mirroring the
// InferenceService rule: otherwise an unrelated update rolls pods back to downloading from
// source and drops the consumer out of the cache's re-import gate.
func TestSetLocalModelLabel_SharedPVCNotReadyKeepsBoundBaseModel(t *testing.T) {
	llmSvc := newLLMSvc("hf://org/model")
	llmSvc.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-cache",
		constants.LocalModelNamespaceLabel: "default",
	}

	SetLocalModelLabel(llmSvc, nil, importedSharedPVCNSCacheList("shared-cache", "hf://org/model"))

	assert.Equal(t, "shared-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "default", llmSvc.Labels[constants.LocalModelNamespaceLabel])
	assert.Equal(t, "shared-pvc", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
	assert.Equal(t, "hf://org/model", llmSvc.Annotations[constants.LocalModelSourceUriAnnotationKey])
}

// A recreated claim holds no data and the cache clears its import record when the fresh
// import starts. A CacheRequired base model updated during that import keeps its binding
// (fail closed) and waits for the fresh import to complete instead of being rolled back to
// downloading from its source URI; a default-policy base model is released (#6590/#6280
// behavior).
func TestSetLocalModelLabel_SharedPVCNotReadyKeepsBoundBaseModelWithoutRecord(t *testing.T) {
	llmSvc := newCacheRequiredLLMSvc("hf://org/model")
	llmSvc.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-cache",
		constants.LocalModelNamespaceLabel: "default",
	}

	SetLocalModelLabel(llmSvc, nil, sharedPVCNSCacheList("shared-cache", "hf://org/model", false))

	assert.Equal(t, "shared-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "default", llmSvc.Labels[constants.LocalModelNamespaceLabel])
	assert.Equal(t, "shared-pvc", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
	assert.Equal(t, "hf://org/model", llmSvc.Annotations[constants.LocalModelSourceUriAnnotationKey])

	defaultPolicy := newLLMSvc("hf://org/model")
	defaultPolicy.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	SetLocalModelLabel(defaultPolicy, nil, sharedPVCNSCacheList("shared-cache", "hf://org/model", false))
	assert.NotContains(t, defaultPolicy.Labels, constants.LocalModelLabel)
	assert.NotContains(t, defaultPolicy.Annotations, constants.LocalModelPVCNameAnnotationKey)
}

// While the claim is Terminating no pod is admitted onto it (the readiness gate fails
// closed), so a bound CacheRequired base model keeps its binding and an unbound one records
// the wait intent for the same cache; selection does not branch on the NotReady reason.
// Under the default policy a bound workload with a completed import on the claim also keeps
// its binding, while an unbound one is never bound to a not-ready cache.
func TestSetLocalModelLabel_SharedPVCTerminatingFailsClosed(t *testing.T) {
	terminating := importedSharedPVCNSCacheList("shared-cache", "hf://org/model")
	terminating.Items[0].Status.MarkNotReady(v1alpha1.ReasonPVCTerminating, "PersistentVolumeClaim \"shared-pvc\" is being deleted", 1)

	bound := newCacheRequiredLLMSvc("hf://org/model")
	bound.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	SetLocalModelLabel(bound, nil, terminating)
	assert.Equal(t, "shared-cache", bound.Labels[constants.LocalModelLabel])
	assert.Equal(t, "shared-pvc", bound.Annotations[constants.LocalModelPVCNameAnnotationKey])

	unbound := newCacheRequiredLLMSvc("hf://org/model")
	SetLocalModelLabel(unbound, nil, terminating)
	assert.Equal(t, "shared-cache", unbound.Labels[constants.LocalModelLabel])
	assert.Equal(t, "shared-pvc", unbound.Annotations[constants.LocalModelPVCNameAnnotationKey])

	defaultBound := newLLMSvc("hf://org/model")
	defaultBound.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	SetLocalModelLabel(defaultBound, nil, terminating)
	assert.Equal(t, "shared-cache", defaultBound.Labels[constants.LocalModelLabel])

	defaultUnbound := newLLMSvc("hf://org/model")
	SetLocalModelLabel(defaultUnbound, nil, terminating)
	assert.NotContains(t, defaultUnbound.Labels, constants.LocalModelLabel)
}

// The referenced claim was deleted: the cache reports PVCNotFound, and a bound CacheRequired
// base model keeps its binding and waits for the claim to be restored (or the cache removed)
// instead of silently falling back to downloading from its source URI. A default-policy
// workload without an import record is released, matching the #6590 behavior.
func TestSetLocalModelLabel_SharedPVCNotFoundKeepsBoundBaseModel(t *testing.T) {
	llmSvc := newCacheRequiredLLMSvc("hf://org/model")
	llmSvc.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	gone := sharedPVCNSCacheList("shared-cache", "hf://org/model", false)
	gone.Items[0].Status.MarkNotReady(v1alpha1.ReasonPVCNotFound, "PersistentVolumeClaim \"shared-pvc\" not found", 1)

	SetLocalModelLabel(llmSvc, nil, gone)

	assert.Equal(t, "shared-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "shared-pvc", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])

	defaultPolicy := newLLMSvc("hf://org/model")
	defaultPolicy.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	SetLocalModelLabel(defaultPolicy, nil, gone)
	assert.NotContains(t, defaultPolicy.Labels, constants.LocalModelLabel)
}

// A CacheRequired base model whose binding names a cache that no longer matches is re-bound
// to the deterministically selected cache, even while it is not Ready (wait intent), rather
// than being reverted to its original source URI. A default-policy workload stays unbound.
func TestSetLocalModelLabel_SharedPVCNotReadyRebindsBaseModelBoundElsewhere(t *testing.T) {
	llmSvc := newCacheRequiredLLMSvc("hf://org/model")
	llmSvc.Labels = map[string]string{constants.LocalModelLabel: "other-cache"}

	SetLocalModelLabel(llmSvc, nil, sharedPVCNSCacheList("shared-cache", "hf://org/model", false))

	assert.Equal(t, "shared-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "shared-pvc", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])

	defaultPolicy := newLLMSvc("hf://org/model")
	defaultPolicy.Labels = map[string]string{constants.LocalModelLabel: "other-cache"}
	SetLocalModelLabel(defaultPolicy, nil, sharedPVCNSCacheList("shared-cache", "hf://org/model", false))
	assert.NotContains(t, defaultPolicy.Labels, constants.LocalModelLabel)
}

func TestSetLocalModelLabel_SharedPVCNotReadyKeepsBoundLoRAAdapter(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/remote-base", newLoRAAdapter("hf://org/adapter"))
	llmSvc.Annotations = map[string]string{
		constants.LocalModelLoRAAnnotationKey: `{"my-adapter":{"cache":"shared-adapter-cache","namespace":"default"}}`,
	}

	SetLocalModelLabel(llmSvc, nil, importedSharedPVCNSCacheList("shared-adapter-cache", "hf://org/adapter"))

	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Equal(t, "shared-adapter-cache", entries["my-adapter"].Cache)
	assert.Equal(t, "default", entries["my-adapter"].Namespace)
}

// The import record is irrelevant to the CacheRequired binding: a bound LoRA adapter keeps
// its cache reference while the cache is NotReady without a record (fresh import underway)
// and waits, instead of dropping the cached adapter binding. A default-policy adapter is
// released to its original source URI instead (#6590 behavior).
func TestSetLocalModelLabel_SharedPVCNotReadyKeepsBoundLoRAAdapterWithoutRecord(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/remote-base", newLoRAAdapter("hf://org/adapter"))
	llmSvc.Annotations = map[string]string{
		constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
		constants.LocalModelLoRAAnnotationKey:        `{"my-adapter":{"cache":"shared-adapter-cache","namespace":"default"}}`,
	}

	SetLocalModelLabel(llmSvc, nil, sharedPVCNSCacheList("shared-adapter-cache", "hf://org/adapter", false))

	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Equal(t, "shared-adapter-cache", entries["my-adapter"].Cache)
	assert.Equal(t, "default", entries["my-adapter"].Namespace)

	defaultPolicy := newLLMSvcWithLoRA("s3://mybucket/remote-base", newLoRAAdapter("hf://org/adapter"))
	defaultPolicy.Annotations = map[string]string{
		constants.LocalModelLoRAAnnotationKey: `{"my-adapter":{"cache":"shared-adapter-cache","namespace":"default"}}`,
	}
	SetLocalModelLabel(defaultPolicy, nil, sharedPVCNSCacheList("shared-adapter-cache", "hf://org/adapter", false))
	assert.NotContains(t, defaultPolicy.Annotations, constants.LocalModelLoRAAnnotationKey)
}

// An unbound LoRA adapter of a CacheRequired workload is recorded against a not-ready
// shared-PVC cache as a wait intent (fail closed): the adapter binding waits for the import
// instead of the workload fetching the adapter from its original source URI. Under the
// default policy the adapter is not recorded.
func TestSetLocalModelLabel_SharedPVCNotReadyRecordsUnboundLoRAAdapter(t *testing.T) {
	llmSvc := newLLMSvcWithLoRA("s3://mybucket/remote-base", newLoRAAdapter("hf://org/adapter"))
	llmSvc.Annotations = map[string]string{
		constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
	}

	SetLocalModelLabel(llmSvc, nil, sharedPVCNSCacheList("shared-adapter-cache", "hf://org/adapter", false))

	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Equal(t, "shared-adapter-cache", entries["my-adapter"].Cache)
	assert.Equal(t, "default", entries["my-adapter"].Namespace)

	defaultPolicy := newLLMSvcWithLoRA("s3://mybucket/remote-base", newLoRAAdapter("hf://org/adapter"))
	SetLocalModelLabel(defaultPolicy, nil, sharedPVCNSCacheList("shared-adapter-cache", "hf://org/adapter", false))
	assert.NotContains(t, defaultPolicy.Annotations, constants.LocalModelLoRAAnnotationKey)
}

// A spec with baseRefs defers its model and adapters to
// LLMInferenceServiceConfig objects that only the controller renders. The
// mutating webhook also runs on the UPDATE triggered by the controller's
// metadata-only binding patch, with the stored (unmerged) spec: the bindings
// the reconciler persisted for inherited base model and adapters are
// preserved instead of being cleared, so the patch round does not undo them.
func TestSetLocalModelLabel_BaseRefsPreservesInheritedBindings(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "test-llm", Namespace: "default"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: "base-config"}},
		},
	}
	llmSvc.Labels = map[string]string{
		constants.LocalModelLabel:          "shared-cache",
		constants.LocalModelNamespaceLabel: "default",
	}
	llmSvc.Annotations = map[string]string{
		constants.LocalModelSourceUriAnnotationKey: "hf://org/inherited",
		constants.LocalModelPVCNameAnnotationKey:   "shared-pvc",
		constants.LocalModelLoRAAnnotationKey:      `{"inherited-adapter":{"cache":"shared-adapter-cache","namespace":"default"}}`,
	}

	SetLocalModelLabel(llmSvc, nil, sharedPVCNSCacheList("shared-adapter-cache", "hf://org/adapter", true))

	assert.Equal(t, "shared-cache", llmSvc.Labels[constants.LocalModelLabel])
	assert.Equal(t, "default", llmSvc.Labels[constants.LocalModelNamespaceLabel])
	assert.Equal(t, "hf://org/inherited", llmSvc.Annotations[constants.LocalModelSourceUriAnnotationKey])
	assert.Equal(t, "shared-pvc", llmSvc.Annotations[constants.LocalModelPVCNameAnnotationKey])
	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Equal(t, "shared-adapter-cache", entries["inherited-adapter"].Cache)
}

// On the stored spec of a baseRefs workload, adapters visible to the spec are
// still selected normally, while entries for adapters the spec does not name
// (inherited from base configs) are carried over untouched in the rewritten
// annotation instead of being dropped.
func TestSetLocalModelLabel_BaseRefsKeepsUnseenAdapterEntries(t *testing.T) {
	overrideAdapter, _ := apis.ParseURL("hf://org/adapter")
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "test-llm", Namespace: "default"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			BaseRefs: []corev1.LocalObjectReference{{Name: "base-config"}},
			Model: v1alpha2.LLMModelSpec{
				LoRA: &v1alpha2.LoRASpec{Adapters: []v1alpha2.LLMModelSpec{{
					Name: ptr.To("override-adapter"),
					URI:  *overrideAdapter,
				}}},
			},
		},
	}
	llmSvc.Annotations = map[string]string{
		constants.LocalModelLoRAAnnotationKey: `{"inherited-adapter":{"cache":"other-cache","namespace":"default"}}`,
	}

	SetLocalModelLabel(llmSvc, nil, sharedPVCNSCacheList("shared-adapter-cache", "hf://org/adapter", true))

	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Equal(t, "shared-adapter-cache", entries["override-adapter"].Cache)
	assert.Equal(t, "other-cache", entries["inherited-adapter"].Cache)
}

// The reconciler's selection runs on the rendered spec (base configs merged
// in): it owns the whole binding, so entries the rendered spec cannot explain
// are dropped there - an adapter removed from its base config stops being
// held against its cache - and inherited adapters, now visible, are rebound
// normally.
func TestSetLocalModelLabelFromRenderedSpec_DropsStaleAdapterEntries(t *testing.T) {
	myAdapter, _ := apis.ParseURL("hf://org/adapter")
	llmSvc := newLLMSvcWithLoRA("hf://org/inherited", v1alpha2.LLMModelSpec{
		Name: ptr.To("my-adapter"),
		URI:  *myAdapter,
	})
	llmSvc.Spec.BaseRefs = []corev1.LocalObjectReference{{Name: "base-config"}}
	llmSvc.Annotations = map[string]string{
		constants.LocalModelLoRAAnnotationKey: `{"removed-adapter":{"cache":"gone-cache","namespace":"default"}}`,
	}

	SetLocalModelLabelFromRenderedSpec(llmSvc, nil, sharedPVCNSCacheList("shared-adapter-cache", "hf://org/adapter", true))

	entries := parseLoRAAnnotation(t, llmSvc)
	assert.Equal(t, "shared-adapter-cache", entries["my-adapter"].Cache)
	assert.NotContains(t, entries, "removed-adapter")
}

func TestDefault_V1Alpha1Object_Disabled_CleansStaleMetadata(t *testing.T) {
	defaulter := newDefaulterForDefaultTests(t, true)
	llmSvc := newLLMSvcV1("s3://mybucket/mymodel")
	llmSvc.Annotations = map[string]string{
		constants.DisableLocalModelKey:             "true",
		constants.LocalModelSourceUriAnnotationKey: "s3://mybucket/old",
		constants.LocalModelPVCNameAnnotationKey:   "old-pvc",
	}
	llmSvc.Labels = map[string]string{
		constants.LocalModelLabel:          "old-cache",
		constants.LocalModelNamespaceLabel: "default",
	}

	llmSvc.Annotations[constants.LocalModelLoRAAnnotationKey] = `{"adapter":{"cache":"old"}}`

	err := defaulter.Default(context.Background(), llmSvc)
	assert.NoError(t, err)
	assert.NotContains(t, llmSvc.Labels, constants.LocalModelLabel)
	assert.NotContains(t, llmSvc.Labels, constants.LocalModelNamespaceLabel)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelSourceUriAnnotationKey)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelPVCNameAnnotationKey)
	assert.NotContains(t, llmSvc.Annotations, constants.LocalModelLoRAAnnotationKey)
}

func TestSetLocalModelLabel_ModelExpress(t *testing.T) {
	cache := func(name, uri string) v1alpha1.LocalModelCache {
		return v1alpha1.LocalModelCache{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: v1alpha1.LocalModelCacheSpec{
				SourceModelUri: uri,
				ModelSize:      resource.MustParse("1Gi"),
				NodeGroups:     []string{"gpu1"},
			},
		}
	}
	models := &v1alpha1.LocalModelCacheList{Items: []v1alpha1.LocalModelCache{
		cache("base-cache", "s3://mybucket/base"),
		cache("adapter-cache", "hf://org/adapter"),
	}}

	t.Run("native mode skips the base cache and keeps adapter caches", func(t *testing.T) {
		llmSvc := newLLMSvcWithLoRA("s3://mybucket/base", newLoRAAdapter("hf://org/adapter"))
		llmSvc.Annotations = map[string]string{
			constants.ModelExpressModeAnnotationKey:    "native",
			constants.LocalModelSourceUriAnnotationKey: "s3://mybucket/base",
			constants.LocalModelPVCNameAnnotationKey:   "base-cache-gpu1",
		}
		llmSvc.Labels = map[string]string{constants.LocalModelLabel: "base-cache"}

		SetLocalModelLabel(llmSvc, models, nil)

		assert.NotContains(t, llmSvc.Labels, constants.LocalModelLabel)
		assert.NotContains(t, llmSvc.Annotations, constants.LocalModelSourceUriAnnotationKey)
		assert.NotContains(t, llmSvc.Annotations, constants.LocalModelPVCNameAnnotationKey)
		assert.Equal(t, "adapter-cache", parseLoRAAnnotation(t, llmSvc)[testLoRAAdapterName].Cache)
	})

	t.Run("layered mode keeps the base cache", func(t *testing.T) {
		llmSvc := newLLMSvc("s3://mybucket/base")
		llmSvc.Annotations = map[string]string{constants.ModelExpressModeAnnotationKey: "layered"}

		SetLocalModelLabel(llmSvc, models, nil)

		assert.Equal(t, "base-cache", llmSvc.Labels[constants.LocalModelLabel])
	})
}

func TestSetLocalModelLabelSkipsOCIAdapters(t *testing.T) {
	for _, scheme := range []string{constants.OciURIPrefix, constants.OciNativeURIPrefix} {
		t.Run(scheme, func(t *testing.T) {
			uri := scheme + "registry.example.com/finance@sha256:" + strings.Repeat("a", 64)
			remote := newLoRAAdapter("hf://org/adapter")
			remote.Name = ptr.To("download")
			svc := newLLMSvcWithLoRA("s3://bucket/base", newLoRAAdapter(uri), remote)
			svc.Annotations = map[string]string{constants.LocalModelLoRAAnnotationKey: `{"my-adapter":{"cache":"oci-cache"}}`}
			models := &v1alpha1.LocalModelCacheList{Items: []v1alpha1.LocalModelCache{
				{ObjectMeta: metav1.ObjectMeta{Name: "oci-cache"}, Spec: v1alpha1.LocalModelCacheSpec{SourceModelUri: uri, NodeGroups: []string{"gpu1"}}},
				{ObjectMeta: metav1.ObjectMeta{Name: "hf-cache"}, Spec: v1alpha1.LocalModelCacheSpec{SourceModelUri: "hf://org/adapter", NodeGroups: []string{"gpu1"}}},
			}}
			SetLocalModelLabel(svc, models, nil)
			entries := parseLoRAAnnotation(t, svc)
			assert.NotContains(t, entries, testLoRAAdapterName)
			assert.Equal(t, "hf-cache", entries["download"].Cache)
		})
	}
}
