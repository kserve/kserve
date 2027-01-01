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

package reconcilers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/controller/v1alpha1/localmodel/jobs"
	"github.com/kserve/kserve/pkg/credentials"
	"github.com/kserve/kserve/pkg/utils"
)

const (
	importJobNameSuffix        = "-import"
	importPVCUIDAnnotation     = "serving.kserve.io/import-pvc-uid"
	importStorageKeyAnnotation = "serving.kserve.io/import-storage-key"
	importSpecHashAnnotation   = "serving.kserve.io/import-spec-hash"

	// reimportBlockedRequeueInterval is the fallback poll while a re-import is blocked by
	// consumers. Consumer removal normally re-enqueues the cache through the
	// InferenceService/LLMInferenceService watches, but those are not registered under
	// disableVolumeManagement.
	reimportBlockedRequeueInterval = time.Minute
)

var (
	errImportJobConflict = errors.New("import Job name conflict")
	// errImportCredentials marks a failure to resolve the credentials the import Job needs
	// (serviceAccountName or storage spec). No Job is created in that case; the reconcile is
	// retried with backoff so the import starts once the referenced secret/SA exists.
	errImportCredentials = errors.New("import credential resolution failed")
	errReimportBlocked   = errors.New("re-import blocked")
)

// sharedState is the derived readiness/copies outcome for a shared-PVC cache.
type sharedState struct {
	status    metav1.ConditionStatus
	reason    string
	message   string
	available int
	failed    int
	// imported, when set, records a completed import in status. clearImported drops a stale
	// record once a fresh import Job is underway. When neither is set the existing record is
	// preserved, so transient or blocked states never lose the evidence of prior success.
	imported      *v1alpha1.SharedPVCImportStatus
	clearImported bool
}

// reconcileSharedPVC handles a LocalModelNamespaceCache in shared-PVC mode (spec.pvcRef set).
// It skips node fan-out and per-node PV/PVC creation entirely: it validates the referenced
// PVC, ensures a single deterministic import Job, and derives copies/Ready from PVC and Job
// state. The referenced PVC and the imported model data are user-owned and never mutated or
// deleted by the controller. The owned Job is deleted before the cache finalizer is removed,
// preventing a successor cache from importing into the same destination concurrently.
func (c *LocalModelNamespaceCacheReconciler) reconcileSharedPVC(ctx context.Context, localModel *v1alpha1.LocalModelNamespaceCache, isvcConfigMap *corev1.ConfigMap, localModelConfig *v1beta1.LocalModelConfig, consumers cacheConsumers) (ctrl.Result, error) {
	log := c.Log.WithValues("name", localModel.Name, "namespace", localModel.Namespace, "pvcRef", *localModel.Spec.PVCRef)

	if !localModel.DeletionTimestamp.IsZero() {
		return c.finalizeSharedPVC(ctx, localModel)
	}
	if !utils.Includes(localModel.Finalizers, NamespaceCacheFinalizerName) {
		patch := client.MergeFrom(localModel.DeepCopy())
		localModel.Finalizers = append(localModel.Finalizers, NamespaceCacheFinalizerName)
		if err := c.Patch(ctx, localModel, patch); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	pvcName := *localModel.Spec.PVCRef
	storageKey := v1alpha1.GetStorageKey(localModel.Spec.SourceModelUri)

	// Fetch the referenced PVC from the cache namespace.
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.getReferencedPVC(ctx, localModel, pvc); err != nil {
		if apierr.IsNotFound(err) {
			// The claim is gone and the data with it. pvc-protection keeps the object alive
			// while any scheduled Pod mounts it, so NotFound means nothing reads it any more.
			// Clear the import record: it holds bound consumers on the claim, and a consumer
			// kept bound here would point at a claim that no longer exists instead of falling
			// back to its source URI. A replacement claim has a new UID and is imported
			// regardless, so the re-import gate loses nothing.
			log.Info("Referenced PVC not found")
			return c.applySharedStatus(ctx, localModel, sharedState{
				status:        metav1.ConditionFalse,
				reason:        v1alpha1.ReasonPVCNotFound,
				message:       fmt.Sprintf("PersistentVolumeClaim %q not found in namespace %q", pvcName, localModel.Namespace),
				clearImported: true,
			}, consumers)
		}
		return ctrl.Result{}, err
	}

	if !pvc.DeletionTimestamp.IsZero() {
		// A Terminating claim never returns to service; pvc-protection holds it only while
		// scheduled Pods still mount it. Report NotReady so no new consumer is bound to a dying
		// claim and no import Job is started onto it. The import record is kept: the data is
		// still there for the Pods draining from it, so bound consumers are held until the
		// claim is gone and PVCNotFound clears the record.
		log.Info("Referenced PVC is terminating")
		return c.applySharedStatus(ctx, localModel, sharedState{
			status:  metav1.ConditionFalse,
			reason:  v1alpha1.ReasonPVCTerminating,
			message: fmt.Sprintf("PersistentVolumeClaim %q is being deleted", pvcName),
		}, consumers)
	}

	// PVC preflight: volume mode, access mode, and capacity.
	if state, ok := checkPVCPreflight(pvc, localModel.Spec.ModelSize); !ok {
		log.Info("PVC preflight failed", "reason", state.reason, "message", state.message)
		return c.applySharedStatus(ctx, localModel, state, consumers)
	}

	// Destination ownership: only one cache may own (namespace, pvcRef, storageKey).
	if conflict, err := c.destinationConflict(ctx, localModel, storageKey); err != nil {
		return ctrl.Result{}, err
	} else if conflict != "" {
		log.Info("Destination conflict", "message", conflict)
		return c.applySharedStatus(ctx, localModel, sharedState{
			status:  metav1.ConditionFalse,
			reason:  v1alpha1.ReasonDestinationConflict,
			message: conflict,
		}, consumers)
	}

	// Get or create the single deterministic import Job.
	job, requeue, err := c.getOrCreateImportJob(ctx, localModel, pvc, storageKey, isvcConfigMap, localModelConfig, consumers)
	if err != nil {
		if errors.Is(err, errReimportBlocked) {
			// Not an error to retry: removing a consumer enqueues this cache via the
			// InferenceService/LLMInferenceService watches. Those watches are not registered
			// under disableVolumeManagement, and nothing enqueues the cache when the last Pod
			// mounting the claim exits, so the blocked state also re-checks on a timer.
			log.Info("Re-import blocked", "message", err.Error())
			result, statusErr := c.applySharedStatus(ctx, localModel, sharedState{
				status:  metav1.ConditionFalse,
				reason:  v1alpha1.ReasonReimportBlocked,
				message: err.Error(),
			}, consumers)
			if statusErr != nil {
				return ctrl.Result{}, statusErr
			}
			result.RequeueAfter = reimportBlockedRequeueInterval
			return result, nil
		}
		if errors.Is(err, errImportJobConflict) {
			if _, statusErr := c.applySharedStatus(ctx, localModel, sharedState{
				status:  metav1.ConditionFalse,
				reason:  v1alpha1.ReasonImportJobConflict,
				message: err.Error(),
			}, consumers); statusErr != nil {
				return ctrl.Result{}, statusErr
			}
		} else if errors.Is(err, errImportCredentials) {
			if _, statusErr := c.applySharedStatus(ctx, localModel, sharedState{
				status:  metav1.ConditionFalse,
				reason:  v1alpha1.ReasonImportCredentialError,
				message: err.Error(),
			}, consumers); statusErr != nil {
				return ctrl.Result{}, statusErr
			}
		} else if _, statusErr := c.applySharedStatus(ctx, localModel, importPendingState("Unable to inspect or create the import Job"), consumers); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
		return ctrl.Result{}, err
	}
	if requeue {
		// The owned Job's deletion event triggers the next reconciliation.
		message := "Referenced PVC identity changed; replacing the import Job"
		if job != nil {
			message = "Previous import Job is terminating; waiting before replacement"
		}
		return c.applySharedStatus(ctx, localModel, importPendingState(message), consumers)
	}

	return c.applySharedStatus(ctx, localModel, stateFromJob(job, pvc), consumers)
}

func (c *LocalModelNamespaceCacheReconciler) finalizeSharedPVC(ctx context.Context, localModel *v1alpha1.LocalModelNamespaceCache) (ctrl.Result, error) {
	job := &batchv1.Job{}
	reader := c.authoritativeReader()
	// Finalizer release is a correctness decision: use an authoritative read so a newly
	// created Job cannot be missed because the informer cache has not observed it yet.
	err := reader.Get(ctx, types.NamespacedName{Name: importJobName(localModel.Name), Namespace: localModel.Namespace}, job)
	if err == nil && metav1.IsControlledBy(job, localModel) {
		if job.DeletionTimestamp.IsZero() {
			if deleteErr := c.deleteImportJob(ctx, job); deleteErr != nil {
				if !apierr.IsNotFound(deleteErr) {
					if _, statusErr := c.applySharedStatus(ctx, localModel, importPendingState("Unable to delete the import Job")); statusErr != nil {
						return ctrl.Result{}, statusErr
					}
					return ctrl.Result{}, deleteErr
				}
				// The Job disappeared during deletion; finalizer can be released below.
			} else {
				return c.applySharedStatus(ctx, localModel, importPendingState("Import Job is terminating"))
			}
		} else {
			return c.applySharedStatus(ctx, localModel, importPendingState("Import Job is terminating"))
		}
	}
	if err != nil && !apierr.IsNotFound(err) {
		if _, statusErr := c.applySharedStatus(ctx, localModel, importPendingState("Unable to inspect the import Job")); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
		return ctrl.Result{}, err
	}

	patch := client.MergeFrom(localModel.DeepCopy())
	localModel.Finalizers = utils.RemoveString(localModel.Finalizers, NamespaceCacheFinalizerName)
	if err := c.Patch(ctx, localModel, patch); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (c *LocalModelNamespaceCacheReconciler) deleteImportJob(ctx context.Context, job *batchv1.Job) error {
	return c.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationForeground))
}

// getReferencedPVC reads the claim named by spec.pvcRef. The informer cache serves the common
// path. A NotFound from the cache is confirmed against the apiserver when an import record is
// present: that NotFound clears the record, which is the only evidence that data was published
// onto the claim and what holds bound consumers on it. Trusting a stale cached miss would drop
// that evidence for a claim that still exists, and a later Job deletion would then be treated
// as a first import. Without a record there is nothing to protect, so the cached miss stands.
func (c *LocalModelNamespaceCacheReconciler) getReferencedPVC(ctx context.Context, localModel *v1alpha1.LocalModelNamespaceCache, pvc *corev1.PersistentVolumeClaim) error {
	key := types.NamespacedName{Name: *localModel.Spec.PVCRef, Namespace: localModel.Namespace}
	err := c.Get(ctx, key, pvc)
	if !apierr.IsNotFound(err) || localModel.Status.SharedPVCImport == nil {
		return err
	}
	return c.authoritativeReader().Get(ctx, key, pvc)
}

// checkPVCPreflight validates the referenced PVC. It returns ok=false with a populated
// sharedState (status False, reason, message) when the PVC cannot be used, and ok=true when
// Job creation may proceed. An unbound PVC with a sufficient request is allowed to proceed so
// provisioning and binding can occur.
func checkPVCPreflight(pvc *corev1.PersistentVolumeClaim, modelSize resource.Quantity) (sharedState, bool) {
	// Require filesystem volume mode (nil defaults to Filesystem).
	if pvc.Spec.VolumeMode != nil && *pvc.Spec.VolumeMode == corev1.PersistentVolumeBlock {
		return sharedState{
			status:  metav1.ConditionFalse,
			reason:  v1alpha1.ReasonUnsupportedVolumeMode,
			message: "referenced PVC must use Filesystem volume mode",
		}, false
	}

	// Require ReadWriteMany so the import Job can write shared storage.
	hasRWX := false
	for _, mode := range pvc.Spec.AccessModes {
		if mode == corev1.ReadWriteMany {
			hasRWX = true
			break
		}
	}
	if !hasRWX {
		return sharedState{
			status:  metav1.ConditionFalse,
			reason:  v1alpha1.ReasonUnsupportedAccessMode,
			message: "referenced PVC must include the ReadWriteMany access mode",
		}, false
	}

	// Compare modelSize against the requested storage.
	if req, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
		if req.Cmp(modelSize) < 0 {
			return sharedState{
				status:  metav1.ConditionFalse,
				reason:  v1alpha1.ReasonInsufficientCapacity,
				message: fmt.Sprintf("PVC requested storage %s is smaller than model size %s", req.String(), modelSize.String()),
			}, false
		}
	}

	// If bound, also verify the actual capacity.
	if pvc.Status.Phase == corev1.ClaimBound {
		if capacity, ok := pvc.Status.Capacity[corev1.ResourceStorage]; ok {
			if capacity.Cmp(modelSize) < 0 {
				return sharedState{
					status:  metav1.ConditionFalse,
					reason:  v1alpha1.ReasonInsufficientCapacity,
					message: fmt.Sprintf("PVC bound capacity %s is smaller than model size %s", capacity.String(), modelSize.String()),
				}, false
			}
		}
	}

	return sharedState{}, true
}

// destinationConflict returns a non-empty message when another shared-PVC cache in the same
// namespace already owns the (namespace, pvcRef, storageKey) tuple. Different storage keys on
// the same claim are allowed.
func (c *LocalModelNamespaceCacheReconciler) destinationConflict(ctx context.Context, localModel *v1alpha1.LocalModelNamespaceCache, storageKey string) (string, error) {
	caches := &v1alpha1.LocalModelNamespaceCacheList{}
	reader := c.authoritativeReader()
	// Destination ownership is a correctness decision, so bypass the informer cache to make
	// concurrent admissions visible before either cache can create its import Job.
	if err := reader.List(ctx, caches, client.InNamespace(localModel.Namespace)); err != nil {
		return "", err
	}
	for i := range caches.Items {
		other := &caches.Items[i]
		if other.Name == localModel.Name {
			continue
		}
		if !other.Spec.SharedPVCMode() {
			continue
		}
		if *other.Spec.PVCRef != *localModel.Spec.PVCRef {
			continue
		}
		if v1alpha1.GetStorageKey(other.Spec.SourceModelUri) == storageKey && cachePrecedes(other, localModel) {
			return fmt.Sprintf("destination pvc %q already holds this model via cache %s/%s",
				*localModel.Spec.PVCRef, other.Namespace, other.Name), nil
		}
	}
	return "", nil
}

// cachePrecedes reports whether candidate is the deterministic owner ahead of current.
// Creation time preserves first-writer ownership; name and UID make ties deterministic.
func cachePrecedes(candidate, current *v1alpha1.LocalModelNamespaceCache) bool {
	if !candidate.CreationTimestamp.Equal(&current.CreationTimestamp) {
		return candidate.CreationTimestamp.Time.Before(current.CreationTimestamp.Time)
	}
	if candidate.Name != current.Name {
		return candidate.Name < current.Name
	}
	return string(candidate.UID) < string(current.UID)
}

// getOrCreateImportJob returns the existing deterministic import Job, or creates it. A retained
// succeeded/failed Job is returned as-is; a second Job is never created while one exists.
// When the Job is gone after a successful import onto the current claim, no replacement is
// created while consumers still reference the cache: the Job writes straight into the model
// destination their pods read.
func (c *LocalModelNamespaceCacheReconciler) getOrCreateImportJob(ctx context.Context, localModel *v1alpha1.LocalModelNamespaceCache, pvc *corev1.PersistentVolumeClaim, storageKey string, isvcConfigMap *corev1.ConfigMap, localModelConfig *v1beta1.LocalModelConfig, consumers cacheConsumers) (*batchv1.Job, bool, error) {
	jobName := importJobName(localModel.Name)
	job := &batchv1.Job{}
	err := c.Get(ctx, types.NamespacedName{Name: jobName, Namespace: localModel.Namespace}, job)
	if err == nil {
		return c.validateExistingImportJob(ctx, job, localModel, pvc, storageKey)
	}
	if !apierr.IsNotFound(err) {
		return nil, false, err
	}
	if err := c.reimportGate(ctx, localModel, pvc, consumers); err != nil {
		return nil, false, err
	}

	job, err = c.buildImportJob(ctx, localModel, jobName, pvc, storageKey, isvcConfigMap, localModelConfig)
	if err != nil {
		return nil, false, err
	}
	if err := controllerutil.SetControllerReference(localModel, job, c.Scheme); err != nil {
		return nil, false, err
	}
	if err := c.Create(ctx, job); err != nil {
		if apierr.IsAlreadyExists(err) {
			// Lost a create race; fetch and return the existing Job.
			if getErr := c.Get(ctx, types.NamespacedName{Name: jobName, Namespace: localModel.Namespace}, job); getErr != nil {
				return nil, false, getErr
			}
			return c.validateExistingImportJob(ctx, job, localModel, pvc, storageKey)
		}
		return nil, false, err
	}
	c.Log.Info("Created shared-PVC import job", "name", jobName, "namespace", localModel.Namespace, "storageKey", storageKey)
	return job, false, nil
}

func (c *LocalModelNamespaceCacheReconciler) validateExistingImportJob(ctx context.Context, job *batchv1.Job, localModel *v1alpha1.LocalModelNamespaceCache, pvc *corev1.PersistentVolumeClaim, storageKey string) (*batchv1.Job, bool, error) {
	if !metav1.IsControlledBy(job, localModel) {
		return nil, false, fmt.Errorf("%w: Job %s/%s already exists and is not controlled by LocalModelNamespaceCache %s/%s",
			errImportJobConflict,
			job.Namespace, job.Name, localModel.Namespace, localModel.Name)
	}
	if !job.DeletionTimestamp.IsZero() {
		return job, true, nil
	}
	destinationMatches := job.Annotations[importPVCUIDAnnotation] == string(pvc.UID) &&
		job.Annotations[importStorageKeyAnnotation] == storageKey
	// A completed import is kept even if the credential spec has since changed: the data is
	// already on the claim and a re-import would only churn Ready. A pending, running, or
	// failed Job is replaced so a credential fix (serviceAccountName/storage) takes effect
	// without the user having to find and delete the Job by hand.
	specMatches := jobHasCondition(job, batchv1.JobComplete) ||
		job.Annotations[importSpecHashAnnotation] == importSpecHash(localModel)
	if destinationMatches && specMatches {
		return job, false, nil
	}

	c.Log.Info("Replacing stale shared-PVC import job", "name", job.Name, "namespace", job.Namespace,
		"pvcUID", pvc.UID, "storageKey", storageKey, "specHash", importSpecHash(localModel))
	if err := c.deleteImportJob(ctx, job); err != nil && !apierr.IsNotFound(err) {
		return nil, false, err
	}
	return nil, true, nil
}

// reimportGate decides whether a replacement import Job may be created. The cached object is
// checked first so a block already visible there costs no apiserver round trip. Otherwise the
// record is confirmed against the apiserver before any Job is created: this controller writes
// the record itself and the informer cache gives no read-your-write guarantee, so a Job deleted
// shortly after completion can look missing while the record is still in flight. Trusting the
// cached read would start the second writer this gate exists to prevent, whether consumer
// objects remain or only their terminating Pods do. The gate runs only when the Job is
// missing, so the extra read is paid once per Job creation. A missing cache is reported as an
// error rather than treated as unblocked; the next reconcile observes the deletion and stops.
// With the record confirmed and no consumer object left, the gate additionally waits for every
// Pod still mounting the claim to exit.
func (c *LocalModelNamespaceCacheReconciler) reimportGate(ctx context.Context, localModel *v1alpha1.LocalModelNamespaceCache, pvc *corev1.PersistentVolumeClaim, consumers cacheConsumers) error {
	if err := reimportBlocked(localModel, pvc, consumers); err != nil {
		return err
	}
	fresh := &v1alpha1.LocalModelNamespaceCache{}
	if err := c.authoritativeReader().Get(ctx, client.ObjectKeyFromObject(localModel), fresh); err != nil {
		return err
	}
	if err := reimportBlocked(fresh, pvc, consumers); err != nil {
		return err
	}
	if !importedOnto(fresh, pvc) {
		return nil
	}
	return c.podsBlockReimport(ctx, localModel, pvc)
}

// podsBlockReimport returns errReimportBlocked while any Pod in the cache namespace still
// mounts the claim. Consumer objects are deleted before their Pods finish terminating, and a
// Pod that mounts the claim outside any InferenceService (a debug Pod, a user's own workload)
// is never a consumer object at all, so the object count alone would start the replacement
// writer while the destination is still being read. The rule is the one pvc-protection uses:
// a Pod that references the claim and has not reached Succeeded or Failed is using it,
// terminating Pods included. This runs only on the path that would otherwise create a
// replacement Job, so the list goes to the apiserver rather than through a Pod informer.
func (c *LocalModelNamespaceCacheReconciler) podsBlockReimport(ctx context.Context, localModel *v1alpha1.LocalModelNamespaceCache, pvc *corev1.PersistentVolumeClaim) error {
	pods := &corev1.PodList{}
	if err := c.authoritativeReader().List(ctx, pods, client.InNamespace(localModel.Namespace)); err != nil {
		return fmt.Errorf("list Pods in namespace %s: %w", localModel.Namespace, err)
	}
	mounting := 0
	for i := range pods.Items {
		if podMountsClaim(&pods.Items[i], pvc.Name) {
			mounting++
		}
	}
	if mounting == 0 {
		return nil
	}
	return fmt.Errorf("%w: import Job %s/%s is missing after a successful import onto PVC %q; "+
		"%d Pod(s) still mount the claim; waiting for them to exit before one replacement import",
		errReimportBlocked, localModel.Namespace, importJobName(localModel.Name), pvc.Name, mounting)
}

// podMountsClaim reports whether pod references claimName and may still read it.
func podMountsClaim(pod *corev1.Pod, claimName string) bool {
	if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return false
	}
	for i := range pod.Spec.Volumes {
		if pvcSource := pod.Spec.Volumes[i].PersistentVolumeClaim; pvcSource != nil && pvcSource.ClaimName == claimName {
			return true
		}
	}
	return false
}

// importedOnto reports whether the cache's import record names this exact claim (same UID). A
// claim recreated under the same name has a new UID and holds no data.
func importedOnto(localModel *v1alpha1.LocalModelNamespaceCache, pvc *corev1.PersistentVolumeClaim) bool {
	imported := localModel.Status.SharedPVCImport
	return imported != nil && imported.PVCUID == pvc.UID
}

// authoritativeReader returns a reader that bypasses the informer cache, falling back to the
// cached client when the manager supplied no APIReader (unit tests).
func (c *LocalModelNamespaceCacheReconciler) authoritativeReader() client.Reader {
	if c.APIReader != nil {
		return c.APIReader
	}
	return c.Client
}

// reimportBlocked returns errReimportBlocked when the cache previously imported onto this
// exact claim (same UID) and consumers still reference it. A claim recreated under the same
// name has a new UID and holds no data, so it is imported again regardless of consumers. An
// import that never succeeded leaves no record and is retried as before.
func reimportBlocked(localModel *v1alpha1.LocalModelNamespaceCache, pvc *corev1.PersistentVolumeClaim, consumers cacheConsumers) error {
	if !importedOnto(localModel, pvc) {
		return nil
	}
	// LLMInferenceServices bound only as a wait intent (LocalModelCacheReady=False,
	// SharedPVCImportIncomplete reason: reconciliation fails closed and no pod of
	// the workload mounts the claim) do not count: a consumer waiting for the
	// import is the reason to run it, and counting it would deadlock the cache
	// once the original consumers leave. Workloads still serving from the import
	// record (SharedPVCServingFromImportRecord reason) and workloads without the
	// condition keep counting, as do their Pods through podsBlockReimport.
	// InferenceServices bound while the shared-PVC cache was not yet Ready carry
	// the internal wait-intent annotation (written by defaulting together with
	// the binding): their pods are held by the pod mutator and mount nothing, so
	// they wait for the import like their LLMInferenceService counterparts.
	// Only services that actually used the claim keep counting.
	isvcCount := 0
	for i := range consumers.isvcs {
		if !waitsForSharedPVCImportISVC(&consumers.isvcs[i]) {
			isvcCount++
		}
	}
	llmSvcCount := 0
	for i := range consumers.llmSvcs {
		if !waitsForSharedPVCImport(&consumers.llmSvcs[i]) {
			llmSvcCount++
		}
	}
	if isvcCount == 0 && llmSvcCount == 0 {
		return nil
	}
	return fmt.Errorf("%w: import Job %s/%s is missing after a successful import onto PVC %q; "+
		"%d InferenceService and %d LLMInferenceService consumer(s) still read the destination; "+
		"remove them to allow one replacement import",
		errReimportBlocked, localModel.Namespace, importJobName(localModel.Name), pvc.Name, isvcCount, llmSvcCount)
}

// waitsForSharedPVCImport reports whether an LLMInferenceService is bound to a
// shared-PVC cache only as a wait intent: its LocalModelCacheReady condition is
// False with the SharedPVCImportIncomplete reason, which the llmisvc
// controller sets while reconciliation fails closed waiting for the import
// record to attest the claim. Such a workload mounts nothing (the pod webhook
// rejects its pods in the same state), so it cannot be reading the
// destination, and it keeps re-queueing on its own instead.
func waitsForSharedPVCImport(llmSvc *v1alpha2.LLMInferenceService) bool {
	cond := llmSvc.Status.GetCondition(v1alpha2.LocalModelCacheReady)
	if cond == nil {
		return false
	}
	return cond.Status == corev1.ConditionFalse && cond.Reason == v1alpha2.SharedPVCImportIncompleteReason
}

// waitsForSharedPVCImportISVC reports whether an InferenceService is bound to
// a shared-PVC cache only as a wait intent: defaulting wrote the internal
// wait-intent annotation together with its binding, which happens exactly when
// the matched cache was not Ready to serve the service yet. InferenceServices
// have no status condition for this (their state lives in the pod mutator's
// gate), so the annotation is the marker; the pod mutator rejects the pods of
// such a service, so it cannot be reading the destination, and the cache
// reconciler re-runs its selection (clearing the annotation once the cache can
// serve it, re-queueing the service) instead of it holding up the import.
func waitsForSharedPVCImportISVC(isvc *v1beta1.InferenceService) bool {
	return isvc.Annotations[constants.LocalModelCacheWaitIntentInternalAnnotationKey] == constants.LocalModelCacheWaitIntentValue
}

// buildImportJob constructs the single import Job for a shared-PVC cache.
func (c *LocalModelNamespaceCacheReconciler) buildImportJob(ctx context.Context, localModel *v1alpha1.LocalModelNamespaceCache, jobName string, pvc *corev1.PersistentVolumeClaim, storageKey string, isvcConfigMap *corev1.ConfigMap, localModelConfig *v1beta1.LocalModelConfig) (*batchv1.Job, error) {
	storageInitializerConfig, err := v1beta1.GetStorageInitializerConfigs(isvcConfigMap)
	if err != nil {
		c.Log.Error(err, "Failed to get storage initializer config, using defaults")
	}

	if err := utils.ValidateLocalModelSourceUri(localModel.Spec.SourceModelUri); err != nil {
		return nil, err
	}
	container, podMeta, err := jobs.ResolveDownloadContainerWithMetadata(ctx, c.Client, storageInitializerConfig, localModel.Spec.SourceModelUri)
	if err != nil {
		return nil, err
	}
	storageUri := localModel.Spec.SourceModelUri
	if _, normalized, isOci := utils.ParseOciScheme(storageUri); isOci {
		storageUri = normalized
	}
	container.Args = []string{storageUri, constants.DefaultModelLocalMountPath}
	container.VolumeMounts = []corev1.VolumeMount{
		{
			MountPath: constants.DefaultModelLocalMountPath,
			Name:      constants.PvcSourceMountName,
			ReadOnly:  false,
			SubPath:   filepath.Join("models", storageKey),
		},
	}

	volumes := []corev1.Volume{
		{
			Name: constants.PvcSourceMountName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: pvc.Name,
				},
			},
		},
	}

	if secretName, ok := credentials.FirstNamedImagePullSecret(localModel.Spec.ImagePullSecrets); ok {
		reader := c.APIReader
		if reader == nil {
			reader = c.Client
		}
		if err := credentials.FetchAndValidateDockerConfigJSONSecret(ctx, reader, localModel.Namespace, secretName); err != nil {
			return nil, fmt.Errorf("%w: %w", errImportCredentials, err)
		}
		credentials.MountImagePullSecretsAsDockerConfig(localModel.Spec.ImagePullSecrets, container, &volumes)
	}

	if localModel.Spec.ServiceAccountName != "" || localModel.Spec.Storage != nil {
		if c.CredentialBuilder == nil {
			c.CredentialBuilder = credentials.NewCredentialBuilder(c.Client, c.Clientset, isvcConfigMap)
		}
		if err := jobs.InjectCredentials(ctx, c.CredentialBuilder, c.Log, container, &volumes,
			localModel.Spec.ServiceAccountName, localModel.Spec.Storage, localModel.Namespace); err != nil {
			// Do not create a credential-less Job: it would fail with an auth error, and since
			// the spec hash is unchanged validateExistingImportJob would keep it, hiding the
			// real cause behind ImportFailed.
			return nil, fmt.Errorf("%w: %w", errImportCredentials, err)
		}
	}

	if _, _, isOci := utils.ParseOciScheme(localModel.Spec.SourceModelUri); isOci {
		if storageInitializerConfig != nil && storageInitializerConfig.OciInsecureRegistry {
			credentials.SetOciInsecureRegistryEnv(container)
		}
		credentials.MountOciCaBundle(storageInitializerConfig, localModel.Namespace, container, &volumes)
	}

	// Only the shared-PVC specific key is honored here. The global localModel.fsGroup is
	// sized for the admin-controlled job namespace; the import Job runs in the user's
	// namespace, where a fixed group can be rejected by admission. localModelConfig is
	// parsed once in Reconcile, which returns on a parse error before reaching here.
	var podSecurityContext *corev1.PodSecurityContext
	if localModelConfig.SharedPVCImportFSGroup != nil {
		podSecurityContext = &corev1.PodSecurityContext{FSGroup: localModelConfig.SharedPVCImportFSGroup}
	}

	parallelism := int32(1)
	completions := int32(1)
	backoffLimit := int32(2)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: localModel.Namespace,
			Annotations: map[string]string{
				importPVCUIDAnnotation:     string(pvc.UID),
				importStorageKeyAnnotation: storageKey,
				importSpecHashAnnotation:   importSpecHash(localModel),
			},
			Labels: map[string]string{
				"model":          localModel.Name,
				"modelNamespace": localModel.Namespace,
			},
		},
		Spec: batchv1.JobSpec{
			Parallelism:  &parallelism,
			Completions:  &completions,
			BackoffLimit: &backoffLimit,
			// No ttlSecondsAfterFinished: succeeded and failed Jobs are retained as durable
			// evidence and to gate re-import.
			Template: corev1.PodTemplateSpec{
				ObjectMeta: podMeta,
				Spec: corev1.PodSpec{
					// No node selector: the import runs on any node that can mount the RWX claim.
					Containers:      []corev1.Container{*container},
					RestartPolicy:   corev1.RestartPolicyNever,
					Volumes:         volumes,
					SecurityContext: podSecurityContext,
				},
			},
		},
	}
	return job, nil
}

// stateFromJob maps import Job state to copies, the Ready condition, and the import record.
// A completed Job records the claim it imported onto; any other Job is a fresh import in
// progress, so a record from an earlier import is dropped.
func stateFromJob(job *batchv1.Job, pvc *corev1.PersistentVolumeClaim) sharedState {
	switch {
	case jobHasCondition(job, batchv1.JobComplete):
		return sharedState{
			status: metav1.ConditionTrue, reason: v1alpha1.ReasonImportSucceeded, message: "Model import completed", available: 1,
			imported: &v1alpha1.SharedPVCImportStatus{PVCUID: pvc.UID, CompletionTime: job.Status.CompletionTime},
		}
	case jobHasCondition(job, batchv1.JobFailed):
		return sharedState{status: metav1.ConditionFalse, reason: v1alpha1.ReasonImportFailed, message: "Model import job failed; delete the job to retry", failed: 1, clearImported: true}
	case job.Status.Active > 0 || (job.Status.Ready != nil && *job.Status.Ready > 0):
		return sharedState{status: metav1.ConditionFalse, reason: v1alpha1.ReasonImportRunning, message: "Model import job is running", clearImported: true}
	default:
		return sharedState{status: metav1.ConditionFalse, reason: v1alpha1.ReasonImportPending, message: "Model import job is pending", clearImported: true}
	}
}

func jobHasCondition(job *batchv1.Job, condType batchv1.JobConditionType) bool {
	for _, cond := range job.Status.Conditions {
		if cond.Type == condType && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// applySharedStatus writes copies and the Ready condition for a shared-PVC cache, only when
// something changed. It clears node-keyed status which does not apply in shared-PVC mode.
func (c *LocalModelNamespaceCacheReconciler) applySharedStatus(ctx context.Context, localModel *v1alpha1.LocalModelNamespaceCache, state sharedState, consumers ...cacheConsumers) (ctrl.Result, error) {
	desired := localModel.DeepCopy()
	desired.Status.NodeStatus = nil
	desired.Status.ModelCopies = &v1alpha1.ModelCopies{Total: 1, Available: state.available, Failed: state.failed}
	if len(consumers) > 0 {
		setConsumerReferences(&desired.Status, consumers[0])
	}
	switch {
	case state.imported != nil:
		desired.Status.SharedPVCImport = state.imported
	case state.clearImported:
		desired.Status.SharedPVCImport = nil
	}
	switch state.status {
	case metav1.ConditionTrue:
		desired.Status.MarkReady(localModel.Generation)
	case metav1.ConditionUnknown:
		desired.Status.MarkReadyUnknown(state.reason, state.message, localModel.Generation)
	default:
		desired.Status.MarkNotReady(state.reason, state.message, localModel.Generation)
	}

	if reflect.DeepEqual(localModel.Status, desired.Status) {
		return ctrl.Result{}, nil
	}
	localModel.Status = desired.Status
	if err := c.Status().Update(ctx, localModel); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func importPendingState(message string) sharedState {
	return sharedState{
		status:  metav1.ConditionFalse,
		reason:  v1alpha1.ReasonImportPending,
		message: message,
	}
}

// importSpecHash returns a stable hash of the spec fields that shape the import Job's
// credentials (serviceAccountName, storage, and imagePullSecrets). It is stamped on the Job
// so a credential fix invalidates a non-completed Job and triggers a fresh import.
func importSpecHash(localModel *v1alpha1.LocalModelNamespaceCache) string {
	// Marshal a fixed-shape struct so the hash is stable across field ordering and nil vs
	// empty; json.Marshal of a *string / *struct is deterministic for this input.
	payload, err := json.Marshal(struct {
		ServiceAccountName string                          `json:"serviceAccountName"`
		Storage            *v1alpha1.LocalModelStorageSpec `json:"storage"`
		ImagePullSecrets   []corev1.LocalObjectReference   `json:"imagePullSecrets,omitempty"`
	}{
		ServiceAccountName: localModel.Spec.ServiceAccountName,
		Storage:            localModel.Spec.Storage,
		ImagePullSecrets:   localModel.Spec.ImagePullSecrets,
	})
	if err != nil {
		// Marshalling plain strings and maps cannot fail; fall back to a constant so a
		// hypothetical error never causes perpetual Job replacement.
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// importJobName returns a deterministic, DNS-1123 (<=63 char) Job name derived from the cache
// name. A hash suffix keeps the name unique when the cache name is too long to fit.
func importJobName(cacheName string) string {
	name := cacheName + importJobNameSuffix
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(cacheName))
	hash := hex.EncodeToString(sum[:])[:8]
	keep := 63 - len(importJobNameSuffix) - 1 - len(hash) // room for '-' + hash
	prefix := strings.TrimRight(cacheName[:keep], "-")
	return prefix + "-" + hash + importJobNameSuffix
}
