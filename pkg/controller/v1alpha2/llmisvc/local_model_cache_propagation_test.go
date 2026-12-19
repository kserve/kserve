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
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"knative.dev/pkg/apis"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

// cacheBoundTestService returns an LLMInferenceService carrying the metadata
// the defaulting webhook resolves once a matching local model cache is bound,
// plus unrelated top-level metadata that must stay off component pod
// templates.
func cacheBoundTestService(t *testing.T, modelName, modelURI string) *v1alpha2.LLMInferenceService {
	t.Helper()
	uri, err := apis.ParseURL(modelURI)
	requireNoError(t, err)
	return &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      modelName,
			Namespace: "default",
			Labels: map[string]string{
				constants.LocalModelLabel:          "bound-cache",
				constants.LocalModelNamespaceLabel: "default",
				"unapproved-label":                 "leaked",
			},
			Annotations: map[string]string{
				constants.LocalModelCachePolicyInternalAnnotationKey:     constants.LocalModelCachePolicyCacheRequired,
				constants.LocalModelCacheWaitIntentInternalAnnotationKey: constants.LocalModelCacheWaitIntentValue,
				constants.LocalModelPVCNameAnnotationKey:                 "bound-cache-gpu1",
				constants.LocalModelSourceUriAnnotationKey:               modelURI,
				constants.LocalModelLoRAAnnotationKey:                    `{"adapter-a":{"cache":"adapter-cache","namespace":"default"}}`,
				"unapproved-annotation":                                  "leaked",
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{URI: *uri},
		},
	}
}

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// cachePropagationReconciler builds a reconciler whose fake client serves the
// minimal inferenceservice-config ConfigMap the component builders load and a
// node-local cache matching cacheBoundTestService's binding.
func cachePropagationReconciler(t *testing.T, objs ...client.Object) *LLMISVCReconciler {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme, appsv1.AddToScheme, v1alpha1.AddToScheme, v1alpha2.AddToScheme, igwapi.Install,
	} {
		requireNoError(t, add(scheme))
	}
	cache := &v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{Name: "bound-cache", Namespace: "default"},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: "hf://org/model",
			NodeGroups:     []string{"gpu1"},
		},
	}
	r := &LLMISVCReconciler{
		Client:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(append([]client.Object{cache}, objs...)...).Build(),
		Clientset: k8sfake.NewSimpleClientset(),
	}
	requireNoError(t, r.Create(t.Context(), roleTestInferenceServiceConfigMap()))
	return r
}

// The pod mutator's shared-PVC cache gate keys off the pod's cache-policy and
// wait-intent annotations and the base-model cache label: a replacement
// tokenizer pod built by an existing ReplicaSet is held until the import
// completes. That only works while the tokenizer pod template carries them.
func TestExpectedTokenizerDeploymentPropagatesLocalModelCacheMetadata(t *testing.T) {
	g := NewGomegaWithT(t)
	r := cachePropagationReconciler(t)
	svc := cacheBoundTestService(t, "llama", "hf://org/model")
	svc.Spec.Router = &v1alpha2.RouterSpec{
		Scheduler: &v1alpha2.SchedulerSpec{
			Tokenizer: &v1alpha2.TokenizerSpec{
				Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "vllm:latest"}}},
			},
		},
	}

	d, err := r.expectedTokenizerDeployment(t.Context(), svc)

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(d.Spec.Template.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, "bound-cache"))
	g.Expect(d.Spec.Template.Labels).To(HaveKeyWithValue(constants.LocalModelNamespaceLabel, "default"))
	g.Expect(d.Spec.Template.Labels).NotTo(HaveKey("unapproved-label"),
		"only local-model-cache labels may reach the tokenizer pod template")
	g.Expect(d.Spec.Template.Annotations).To(HaveKeyWithValue(constants.LocalModelCachePolicyInternalAnnotationKey, constants.LocalModelCachePolicyCacheRequired))
	g.Expect(d.Spec.Template.Annotations).To(HaveKeyWithValue(constants.LocalModelCacheWaitIntentInternalAnnotationKey, constants.LocalModelCacheWaitIntentValue))
	g.Expect(d.Spec.Template.Annotations).To(HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, "bound-cache-gpu1"))
	// Tokenizer pods never mount adapters (LLMISVCSchedulerAttachesLoRA is
	// false), so the LoRA binding must not reach their template: the pod gate
	// would otherwise hold a replacement tokenizer pod on an adapter claim it
	// does not mount.
	g.Expect(d.Spec.Template.Annotations).NotTo(HaveKey(constants.LocalModelLoRAAnnotationKey))
	g.Expect(d.Spec.Template.Annotations).NotTo(HaveKey("unapproved-annotation"),
		"only local-model-cache annotations may reach the tokenizer pod template")
}

// Same contract for the scheduler: with a tokenizer sidecar it mounts the
// base-model cache, so its pod template must carry the gate metadata. Without
// the sidecar it never mounts the model and must not gain the annotations.
func TestExpectedSchedulerDeploymentLocalModelCacheMetadata(t *testing.T) {
	g := NewGomegaWithT(t)
	r := cachePropagationReconciler(t)
	svc := cacheBoundTestService(t, "llama", "hf://org/model")
	svc.Spec.Router = &v1alpha2.RouterSpec{
		Scheduler: &v1alpha2.SchedulerSpec{
			Template: &corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: "main", Image: "llm-d-window:latest"},
					{Name: tokenizerContainerName, Image: "vllm:latest"},
				},
			},
		},
	}

	d, err := r.expectedSchedulerDeployment(t.Context(), svc)

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(d.Spec.Template.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, "bound-cache"))
	g.Expect(d.Spec.Template.Labels).NotTo(HaveKey("unapproved-label"))
	g.Expect(d.Spec.Template.Annotations).To(HaveKeyWithValue(constants.LocalModelCachePolicyInternalAnnotationKey, constants.LocalModelCachePolicyCacheRequired))
	g.Expect(d.Spec.Template.Annotations).To(HaveKeyWithValue(constants.LocalModelCacheWaitIntentInternalAnnotationKey, constants.LocalModelCacheWaitIntentValue))
	g.Expect(d.Spec.Template.Annotations).NotTo(HaveKey(constants.LocalModelLoRAAnnotationKey),
		"the scheduler tokenizer sidecar never mounts adapters, so the LoRA binding must not gate its pods")
	g.Expect(d.Spec.Template.Annotations).NotTo(HaveKey("unapproved-annotation"))

	// No tokenizer sidecar: the scheduler does not mount the base-model cache,
	// so it must not carry gate metadata that would hold its pods.
	svc.Spec.Router.Scheduler.Template = &corev1.PodSpec{
		Containers: []corev1.Container{{Name: "main", Image: "llm-d-window:latest"}},
	}

	d, err = r.expectedSchedulerDeployment(t.Context(), svc)

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(d.Spec.Template.Labels).NotTo(HaveKey(constants.LocalModelLabel))
	g.Expect(d.Spec.Template.Annotations).NotTo(HaveKey(constants.LocalModelCachePolicyInternalAnnotationKey))
}
