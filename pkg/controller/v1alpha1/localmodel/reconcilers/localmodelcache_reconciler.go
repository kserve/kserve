/*
Copyright 2024 The KServe Authors.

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

package reconcilers

import (
	"context"
	"errors"
	"reflect"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/localmodelcache"
	"github.com/kserve/kserve/pkg/utils"
)

// LocalModelReconciler reconciles cluster-scoped LocalModelCache resources
type LocalModelReconciler struct {
	client.Client
	Clientset                *kubernetes.Clientset
	Log                      logr.Logger
	Scheme                   *runtime.Scheme
	inferenceServiceCRDUp    bool
	llmInferenceServiceCRDUp bool
}

// Reconcile
// Step 1 - Checks if the CR is in the deletion process. Deletion completes when all LocalModelNodes have been updated
// Step 2 - Adds this model to LocalModelNode resources in the node group
// Step 3 - Creates PV & PVC for model download
// Step 4 - Creates PV & PVCs for namespaces with isvcs using this cached model
func (c *LocalModelReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c.Log.Info("Reconciling localmodel", "name", req.Name)
	isvcConfigMap, err := v1beta1.GetInferenceServiceConfigMap(ctx, c.Clientset)
	if err != nil {
		c.Log.Error(err, "unable to get configmap", "name", constants.InferenceServiceConfigMapName, "namespace", constants.KServeNamespace)
		return reconcile.Result{}, err
	}
	localModelConfig, err := v1beta1.NewLocalModelConfig(isvcConfigMap)
	if err != nil {
		c.Log.Error(err, "Failed to get local model config")
		return reconcile.Result{}, err
	}

	localModel := &v1alpha1.LocalModelCache{}
	if err := c.Get(ctx, req.NamespacedName, localModel); err != nil {
		// Ignore not-found errors, we can get them on deleted requests.
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}

	defaultNodeGroup := &v1alpha1.LocalModelNodeGroup{}
	nodeGroups := map[string]*v1alpha1.LocalModelNodeGroup{}
	for idx, nodeGroupName := range localModel.Spec.NodeGroups {
		nodeGroup := &v1alpha1.LocalModelNodeGroup{}
		nodeGroupNamespacedName := types.NamespacedName{Name: nodeGroupName}
		if err := c.Get(ctx, nodeGroupNamespacedName, nodeGroup); err != nil {
			return reconcile.Result{}, err
		}
		nodeGroups[nodeGroupName] = nodeGroup
		if idx == 0 {
			defaultNodeGroup = nodeGroup
		}
	}

	// Step 1 - Checks if the CR is in the deletion process
	if localModel.DeletionTimestamp.IsZero() {
		// The object is not being deleted, so if it does not have our finalizer,
		// then lets add the finalizer and update the object.
		if !utils.Includes(localModel.Finalizers, FinalizerName) {
			patch := client.MergeFrom(localModel.DeepCopy())
			localModel.Finalizers = append(localModel.Finalizers, FinalizerName)
			if err := c.Patch(ctx, localModel, patch); err != nil {
				return ctrl.Result{}, err
			}
		}
	} else {
		return DeleteModelFromNodes(ctx, c.Client, c.Clientset, c.Log, localModel, nil, nodeGroups)
	}

	// Re-bind CacheRequired InferenceServices that are still waiting for a
	// usable cache (bound as a wait intent or unbound): a cluster-scoped cache
	// may serve services in any namespace, so the search is cluster-wide.
	if c.inferenceServiceCRDUp {
		if err := bindWaitingInferenceServices(ctx, c.Client, ""); err != nil {
			return ctrl.Result{}, err
		}
	}

	consumers, err := collectCacheConsumers(ctx, c.Client, c.Log, localModel, nil, c.inferenceServiceCRDUp, c.llmInferenceServiceCRDUp)
	if err != nil {
		return reconcile.Result{}, err
	}
	previousNamespaces := consumerNamespaces(localModel.Status)

	// Step 2 - Adds this model to LocalModelNode resources in the node group
	// Kept from failing the whole reconcile, but returned at the end so a failed cleanup of a
	// deleted node's LocalModelNodes is retried instead of waiting for the next event.
	localModelNodeErr := ReconcileLocalModelNode(ctx, c.Client, c.Log, localModel, nil, nodeGroups, consumers)
	if localModelNodeErr != nil {
		c.Log.Error(localModelNodeErr, "failed to reconcile LocalModelNode")
	}

	// Step 3 - Creates PV & PVC for model download
	for _, nodeGroup := range nodeGroups {
		pvSpec := nodeGroup.Spec.PersistentVolumeSpec
		pv := corev1.PersistentVolume{Spec: pvSpec, ObjectMeta: metav1.ObjectMeta{
			Name: localModel.Name + "-" + nodeGroup.Name + "-download",
		}}
		if err := CreatePV(ctx, c.Clientset, c.Scheme, c.Log, pv, localModel, nil); err != nil {
			c.Log.Error(err, "Create PV err", "name", pv.Name)
		}

		pvc := corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name: localModel.Name + "-" + nodeGroup.Name,
			},
			Spec: nodeGroup.Spec.PersistentVolumeClaimSpec,
		}
		pvc.Spec.VolumeName = pv.Name

		if err := CreatePVC(ctx, c.Clientset, c.Scheme, c.Log, pvc, localModelConfig.JobNamespace, localModel, nil); err != nil {
			c.Log.Error(err, "Create PVC err", "name", pv.Name)
		}
	}

	if localModelConfig.DisableVolumeManagement {
		return ctrl.Result{}, localModelNodeErr
	}

	// Step 4 - Creates PV & PVCs for namespaces with isvcs using this model
	err = ReconcileForIsvcs(ctx, c.Client, c.Clientset, c.Scheme, c.Log, localModel, nil, nodeGroups, defaultNodeGroup, consumers, previousNamespaces)
	return ctrl.Result{}, errors.Join(err, localModelNodeErr)
}

// Reconciles corresponding model cache CR when we found an update on an isvc
func (c *LocalModelReconciler) isvcFunc(ctx context.Context, obj client.Object) []reconcile.Request {
	isvc := obj.(*v1beta1.InferenceService)
	if isvc.Labels == nil {
		return []reconcile.Request{}
	}
	var modelName string
	var ok bool
	if modelName, ok = isvc.Labels[constants.LocalModelLabel]; !ok {
		return []reconcile.Request{}
	}
	localModel := &v1alpha1.LocalModelCache{}
	if err := c.Get(ctx, types.NamespacedName{Name: modelName}, localModel); err != nil {
		c.Log.Error(err, "error getting localModel", "name", modelName)
		return []reconcile.Request{}
	}

	c.Log.Info("Reconcile localModel from inference services", "name", modelName)

	return []reconcile.Request{{
		NamespacedName: types.NamespacedName{
			Name: modelName,
		},
	}}
}

// Reconciles corresponding model cache CR when we found an update on an LLMInferenceService
func (c *LocalModelReconciler) llmIsvcFunc(ctx context.Context, obj client.Object) []reconcile.Request {
	llmSvc := obj.(*v1alpha2.LLMInferenceService)
	cacheNames := localmodelcache.LLMISVCClusterCacheNames(llmSvc.Labels, llmSvc.Annotations)
	if len(cacheNames) == 0 {
		return []reconcile.Request{}
	}

	requests := make([]reconcile.Request, 0, len(cacheNames))
	for _, modelName := range cacheNames {
		localModel := &v1alpha1.LocalModelCache{}
		if err := c.Get(ctx, types.NamespacedName{Name: modelName}, localModel); err != nil {
			c.Log.Error(err, "error getting localModel", "name", modelName)
			continue
		}
		c.Log.Info("Reconcile localModel from LLM inference services", "name", modelName)
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{Name: modelName},
		})
	}
	return requests
}

// Given a node object, checks if it matches any node group CR, then reconcile all local models that has this node group to create download jobs.
func (c *LocalModelReconciler) nodeFunc(ctx context.Context, obj client.Object) []reconcile.Request {
	node := obj.(*corev1.Node)
	models := &v1alpha1.LocalModelCacheList{}
	if err := c.List(ctx, models); err != nil {
		c.Log.Error(err, "list models error when reconciling nodes")
		return []reconcile.Request{}
	}

	// A cache that still holds this node's record is reconciled even when the node matches none of
	// its node groups, which is what a node de-labelled before deletion looks like. The reconcile
	// prunes the record and, with it, the download Jobs of the node that is gone.
	nodeRecord := modelsOfNodeRecord(ctx, c.Client, c.Log, node.Name)
	requests := make([]reconcile.Request, 0, len(models.Items))
	for _, model := range models.Items {
		key := types.NamespacedName{Name: model.Name}
		if _, recorded := nodeRecord[key]; !recorded &&
			!nodeMatchesAnyNodeGroup(ctx, c.Client, c.Log, model.Spec.NodeGroups, node) {
			continue
		}
		c.Log.Info("new node for model", "name", model.Name)
		requests = append(requests, reconcile.Request{NamespacedName: key})
	}
	return requests
}

// Given a LocalModelNode object, reconcile all cluster-scoped LocalModelCache CRs that are referenced in it.
func (c *LocalModelReconciler) localmodelNodeFunc(ctx context.Context, obj client.Object) []reconcile.Request {
	localmodelNode := obj.(*v1alpha1.LocalModelNode)
	requests := []reconcile.Request{}
	for _, modelInfo := range localmodelNode.Spec.LocalModels {
		// Only handle cluster-scoped LocalModelCache (empty namespace)
		if modelInfo.Namespace == "" {
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Name: modelInfo.ModelName,
				},
			})
		}
	}
	return requests
}

func (c *LocalModelReconciler) SetupWithManager(mgr ctrl.Manager) error {
	isvcConfigMap, err := v1beta1.GetInferenceServiceConfigMap(context.Background(), c.Clientset)
	if err != nil {
		c.Log.Error(err, "unable to get configmap", "name", constants.InferenceServiceConfigMapName, "namespace", constants.KServeNamespace)
		return err
	}
	localModelConfig, err := v1beta1.NewLocalModelConfig(isvcConfigMap)
	if err != nil {
		c.Log.Error(err, "Failed to get local model config during controller manager setup")
		return err
	}
	hasISvcCRD, err := hasCRD(mgr, inferenceServiceGVK)
	if err != nil {
		return err
	}
	c.inferenceServiceCRDUp = hasISvcCRD
	if hasISvcCRD {
		if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1beta1.InferenceService{}, LocalModelKey, func(rawObj client.Object) []string {
			isvc := rawObj.(*v1beta1.InferenceService)
			if model, ok := isvc.GetLabels()[constants.LocalModelLabel]; ok {
				return []string{model}
			}
			return nil
		}); err != nil {
			return err
		}
	} else {
		c.Log.Info("InferenceService CRD not installed; skipping LocalModelCache InferenceService index and watch setup")
	}

	hasLLMISvcCRD, err := hasCRD(mgr, llmInferenceServiceGVK)
	if err != nil {
		return err
	}
	c.llmInferenceServiceCRDUp = hasLLMISvcCRD
	if hasLLMISvcCRD {
		if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha2.LLMInferenceService{}, LocalModelKey, func(rawObj client.Object) []string {
			llmSvc := rawObj.(*v1alpha2.LLMInferenceService)
			return localmodelcache.LLMISVCClusterCacheNames(llmSvc.Labels, llmSvc.Annotations)
		}); err != nil {
			return err
		}
	} else {
		c.Log.Info("LLMInferenceService CRD not installed; skipping LocalModelCache LLMInferenceService index and watch setup")
	}

	isvcPredicates := predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			return e.ObjectOld.GetLabels()[constants.LocalModelLabel] != e.ObjectNew.GetLabels()[constants.LocalModelLabel]
		},
		CreateFunc: func(e event.CreateEvent) bool {
			if _, ok := e.Object.GetLabels()[constants.LocalModelLabel]; !ok {
				return false
			}
			return true
		},
		DeleteFunc: func(e event.DeleteEvent) bool {
			if _, ok := e.Object.GetLabels()[constants.LocalModelLabel]; !ok {
				return false
			}
			return true
		},
	}

	nodePredicates := NodeReadyPredicate()

	localModelNodePredicates := predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldNode := e.ObjectOld.(*v1alpha1.LocalModelNode)
			newNode := e.ObjectNew.(*v1alpha1.LocalModelNode)
			return !reflect.DeepEqual(oldNode.Status, newNode.Status)
		},
		CreateFunc: func(e event.CreateEvent) bool {
			return false
		},
		DeleteFunc: func(e event.DeleteEvent) bool {
			return false
		},
		GenericFunc: func(e event.GenericEvent) bool {
			return false
		},
	}

	controllerBuilder := ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.LocalModelCache{}).
		Owns(&corev1.PersistentVolume{}, builder.OnlyMetadata).
		Owns(&corev1.PersistentVolumeClaim{}, builder.OnlyMetadata)

	llmIsvcPredicates := predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			old := e.ObjectOld.(*v1alpha2.LLMInferenceService)
			new := e.ObjectNew.(*v1alpha2.LLMInferenceService)
			return !localmodelcache.CacheNamesEqual(
				localmodelcache.LLMISVCClusterCacheNames(old.Labels, old.Annotations),
				localmodelcache.LLMISVCClusterCacheNames(new.Labels, new.Annotations),
			)
		},
		CreateFunc: func(e event.CreateEvent) bool {
			llmSvc := e.Object.(*v1alpha2.LLMInferenceService)
			return len(localmodelcache.LLMISVCClusterCacheNames(llmSvc.Labels, llmSvc.Annotations)) > 0
		},
		DeleteFunc: func(e event.DeleteEvent) bool {
			llmSvc := e.Object.(*v1alpha2.LLMInferenceService)
			return len(localmodelcache.LLMISVCClusterCacheNames(llmSvc.Labels, llmSvc.Annotations)) > 0
		},
	}

	if !localModelConfig.DisableVolumeManagement {
		if hasISvcCRD {
			controllerBuilder.Watches(&v1beta1.InferenceService{}, handler.EnqueueRequestsFromMapFunc(c.isvcFunc), builder.WithPredicates(isvcPredicates))
		}
		if hasLLMISvcCRD {
			controllerBuilder.Watches(&v1alpha2.LLMInferenceService{}, handler.EnqueueRequestsFromMapFunc(c.llmIsvcFunc), builder.WithPredicates(llmIsvcPredicates))
		}
	}

	// nodeFunc reads node groups on every Node event (once per cache, per
	// node). Register the shared informer explicitly so those reads hit the
	// cache instead of the API server under Node churn at scale.
	if _, err := mgr.GetCache().GetInformer(context.Background(), &v1alpha1.LocalModelNodeGroup{}); err != nil {
		return err
	}

	return controllerBuilder.
		Watches(&corev1.Node{}, handler.EnqueueRequestsFromMapFunc(c.nodeFunc), builder.WithPredicates(nodePredicates)).
		// Updates model status when localmodelnode status changes
		Watches(&v1alpha1.LocalModelNode{}, handler.EnqueueRequestsFromMapFunc(c.localmodelNodeFunc), builder.WithPredicates(localModelNodePredicates)).
		Complete(c)
}
