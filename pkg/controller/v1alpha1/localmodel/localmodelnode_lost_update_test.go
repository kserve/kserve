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

package localmodel

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/controller/v1alpha1/localmodel/reconcilers"
)

// The LocalModelCache and LocalModelNamespaceCache controllers both write
// spec.localModels of a shared LocalModelNode, often from an informer cache
// that has not yet seen the other controller's last write. A JSON merge patch
// replaces the whole list, so writing from a stale copy must fail with a
// conflict and be retried; otherwise it silently drops the other model, and
// the node agent then deletes that model's files from the node.
var _ = Describe("LocalModelNode spec updates from stale copies", func() {
	cache := func(name, uri string) *v1alpha1.LocalModelCache {
		return &v1alpha1.LocalModelCache{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       v1alpha1.LocalModelCacheSpec{SourceModelUri: uri, NodeGroups: []string{"gpu"}},
		}
	}
	modelNames := func(node *v1alpha1.LocalModelNode) []string {
		names := make([]string, 0, len(node.Spec.LocalModels))
		for _, m := range node.Spec.LocalModels {
			names = append(names, m.ModelName)
		}
		return names
	}
	logger := zap.New()

	It("does not drop a model another writer added", func(ctx SpecContext) {
		node := &v1alpha1.LocalModelNode{
			ObjectMeta: metav1.ObjectMeta{Name: "lost-update-add"},
			Spec: v1alpha1.LocalModelNodeSpec{LocalModels: []v1alpha1.LocalModelInfo{
				reconcilers.CreateLocalModelInfo(cache("model-a", "s3://bucket/a"), nil, "gpu"),
			}},
		}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) error { return client.IgnoreNotFound(k8sClient.Delete(ctx, node)) })

		// Two reconcilers read the node before either writes.
		first, second := &v1alpha1.LocalModelNode{}, &v1alpha1.LocalModelNode{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(node), first)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(node), second)).To(Succeed())

		Expect(reconcilers.UpdateLocalModelNode(ctx, k8sClient, logger, first, cache("model-b", "s3://bucket/b"), nil, "gpu")).To(Succeed())
		// The second writer still holds the list without model-b. Its write must not win.
		err := reconcilers.UpdateLocalModelNode(ctx, k8sClient, logger, second, cache("model-c", "s3://bucket/c"), nil, "gpu")
		Expect(errors.IsConflict(err)).To(BeTrue(), "expected a conflict, got %v", err)

		// The retried reconcile reads the node again and its write goes through.
		retry := &v1alpha1.LocalModelNode{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(node), retry)).To(Succeed())
		Expect(reconcilers.UpdateLocalModelNode(ctx, k8sClient, logger, retry, cache("model-c", "s3://bucket/c"), nil, "gpu")).To(Succeed())

		latest := &v1alpha1.LocalModelNode{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(node), latest)).To(Succeed())
		Expect(modelNames(latest)).To(ConsistOf("model-a", "model-b", "model-c"))
	})

	It("does not drop a model another writer added when deleting one", func(ctx SpecContext) {
		node := &v1alpha1.LocalModelNode{
			ObjectMeta: metav1.ObjectMeta{Name: "lost-update-delete"},
			Spec: v1alpha1.LocalModelNodeSpec{LocalModels: []v1alpha1.LocalModelInfo{
				reconcilers.CreateLocalModelInfo(cache("model-a", "s3://bucket/a"), nil, "gpu"),
			}},
		}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) error { return client.IgnoreNotFound(k8sClient.Delete(ctx, node)) })

		stale := &v1alpha1.LocalModelNode{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(node), stale)).To(Succeed())
		fresh := stale.DeepCopy()
		Expect(reconcilers.UpdateLocalModelNode(ctx, k8sClient, logger, fresh, cache("model-b", "s3://bucket/b"), nil, "gpu")).To(Succeed())

		// Deleting model-a from the stale copy must not also remove model-b.
		err := reconcilers.DeleteModelFromNode(ctx, k8sClient, logger, stale, "model-a", "")
		Expect(errors.IsConflict(err)).To(BeTrue(), "expected a conflict, got %v", err)

		// The retried reconcile reads the node again and the delete goes through.
		retry := &v1alpha1.LocalModelNode{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(node), retry)).To(Succeed())
		Expect(reconcilers.DeleteModelFromNode(ctx, k8sClient, logger, retry, "model-a", "")).To(Succeed())

		latest := &v1alpha1.LocalModelNode{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(node), latest)).To(Succeed())
		Expect(modelNames(latest)).To(ConsistOf("model-b"))
	})
})
