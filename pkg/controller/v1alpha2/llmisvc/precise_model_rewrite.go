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
	"fmt"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"knative.dev/pkg/kmeta"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

// inferenceModelRewriteGVK is llm-d's rewrite API. KServe has no Go types for
// it, so the object is handled as unstructured.
var inferenceModelRewriteGVK = schema.GroupVersionKind{
	Group:   constants.LLMDAIAPIGroupName,
	Version: "v1alpha2",
	Kind:    "InferenceModelRewrite",
}

func preciseModelRewriteName(llmSvc *v1alpha2.LLMInferenceService) string {
	return kmeta.ChildName(llmSvc.GetName(), "-publisher-alias")
}

// reconcilePreciseModelRewrite maps the publisher alias the gateway advertises
// to the served model name. The precise producer keys blocks by the request's
// target model while engines publish KV events under the served name, so
// without it a request made under the alias never hits the index.
func (r *LLMISVCReconciler) reconcilePreciseModelRewrite(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	if !r.modelRewriteAvailable {
		return nil
	}

	expected := r.expectedPreciseModelRewrite(llmSvc)
	if !wantsPreciseModelRewrite(llmSvc) {
		return Delete(ctx, r, llmSvc, expected)
	}

	if err := Reconcile(ctx, r, llmSvc, emptyModelRewrite(), expected, semanticModelRewriteIsEqual); err != nil {
		return fmt.Errorf("failed to reconcile InferenceModelRewrite %s/%s: %w", expected.GetNamespace(), expected.GetName(), err)
	}

	return nil
}

// wantsPreciseModelRewrite limits the rewrite to pools KServe manages: an
// external pool's EPP serves other services, whose routing it would change.
func wantsPreciseModelRewrite(llmSvc *v1alpha2.LLMInferenceService) bool {
	if !isPreciseRoutingEnabled(llmSvc.Spec) || resolveModelName(llmSvc) == "" {
		return false
	}

	return !llmSvc.Spec.Router.Scheduler.Pool.HasRef()
}

func (r *LLMISVCReconciler) expectedPreciseModelRewrite(llmSvc *v1alpha2.LLMInferenceService) *unstructured.Unstructured {
	modelName := resolveModelName(llmSvc)
	poolName := ""
	if llmSvc.Spec.Router != nil {
		poolName = llmSvc.Spec.Router.Scheduler.InferencePoolName(llmSvc)
	}

	rewrite := emptyModelRewrite()
	rewrite.SetName(preciseModelRewriteName(llmSvc))
	rewrite.SetNamespace(llmSvc.Namespace)
	rewrite.SetLabels(SchedulerLabels(llmSvc))
	rewrite.SetOwnerReferences([]metav1.OwnerReference{
		*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
	})
	rewrite.Object["spec"] = map[string]interface{}{
		"poolRef": map[string]interface{}{
			"group": igwapi.GroupVersion.Group,
			"name":  poolName,
		},
		"rules": []interface{}{
			map[string]interface{}{
				"matches": []interface{}{
					map[string]interface{}{"model": map[string]interface{}{
						"value": fullyQualifiedModelName(llmSvc.Namespace, modelName),
					}},
				},
				"targets": []interface{}{
					map[string]interface{}{"modelRewrite": modelName},
				},
			},
		},
	}

	return rewrite
}

func emptyModelRewrite() *unstructured.Unstructured {
	rewrite := &unstructured.Unstructured{}
	rewrite.SetGroupVersionKind(inferenceModelRewriteGVK)

	return rewrite
}

// semanticModelRewriteIsEqual ignores fields the API server defaults, such as
// the match type, by comparing only what the controller sets.
func semanticModelRewriteIsEqual(expected, current *unstructured.Unstructured) bool {
	return equality.Semantic.DeepDerivative(expected.Object["spec"], current.Object["spec"]) &&
		equality.Semantic.DeepDerivative(expected.GetLabels(), current.GetLabels())
}
