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
	"context"
	"fmt"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"knative.dev/pkg/apis"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

var _ = Describe("LocalModelNamespaceCache shared-PVC controller", func() {
	const (
		timeout        = time.Second * 10
		duration       = time.Second * 3
		interval       = time.Millisecond * 250
		sourceModelUri = "s3://mybucket/mymodel"
	)

	// makeRWXPVC returns a filesystem RWX PVC with a request larger than the model size.
	makeRWXPVC := func(name, namespace string) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
				VolumeMode:  ptr.To(corev1.PersistentVolumeFilesystem),
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("2Gi")},
				},
			},
		}
	}

	makeSharedCache := func(name, namespace, pvcRef string) *v1alpha1.LocalModelNamespaceCache {
		return &v1alpha1.LocalModelNamespaceCache{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: v1alpha1.LocalModelNamespaceCacheSpec{
				SourceModelUri: sourceModelUri,
				ModelSize:      resource.MustParse("1Gi"),
				PVCRef:         ptr.To(pvcRef),
			},
		}
	}

	markJobCondition := func(ctx context.Context, key types.NamespacedName, condType batchv1.JobConditionType) {
		job := &batchv1.Job{}
		Eventually(func() error { return k8sClient.Get(ctx, key, job) }, timeout, interval).Should(Succeed())
		now := metav1.Now()
		job.Status.StartTime = &now
		// Recent Kubernetes Job status validation requires the interim
		// SuccessCriteriaMet/FailureTarget condition before the terminal one.
		var interim batchv1.JobConditionType
		if condType == batchv1.JobComplete {
			job.Status.CompletionTime = &now
			interim = batchv1.JobSuccessCriteriaMet
		} else {
			interim = batchv1.JobFailureTarget
		}
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: interim, Status: corev1.ConditionTrue, LastTransitionTime: now},
			{Type: condType, Status: corev1.ConditionTrue, LastTransitionTime: now},
		}
		Expect(k8sClient.Status().Update(ctx, job)).Should(Succeed())
	}

	Context("When a LocalModelNamespaceCache sets pvcRef", func() {
		It("Should create one import Job, be a no-op on repeat, and not fan out to nodes", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-job-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("shared-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			cache := makeSharedCache("shared-iris", ns, "shared-pvc")
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			jobKey := types.NamespacedName{Name: "shared-iris-import", Namespace: ns}
			job := &batchv1.Job{}
			Eventually(func() error { return k8sClient.Get(ctx, jobKey, job) }, timeout, interval).Should(Succeed())

			// Import Job invariants.
			Expect(*job.Spec.Parallelism).To(Equal(int32(1)))
			Expect(*job.Spec.Completions).To(Equal(int32(1)))
			Expect(*job.Spec.BackoffLimit).To(Equal(int32(2)))
			Expect(job.Spec.TTLSecondsAfterFinished).To(BeNil())
			Expect(job.Spec.Template.Spec.NodeSelector).To(BeEmpty())
			// localModel.fsGroup is set to 1000 in the suite ConfigMap; it must not leak into the
			// import Job. The API server defaults an empty PodSecurityContext, so check the field.
			var fsGroup *int64
			if securityContext := job.Spec.Template.Spec.SecurityContext; securityContext != nil {
				fsGroup = securityContext.FSGroup
			}
			Expect(fsGroup).To(BeNil(), "namespace import Job must not inherit localModel.fsGroup")
			Expect(job.OwnerReferences).To(HaveLen(1))
			Expect(job.OwnerReferences[0].Name).To(Equal("shared-iris"))

			container := job.Spec.Template.Spec.Containers[0]
			Expect(container.Args).To(Equal([]string{sourceModelUri, "/mnt/models"}))
			Expect(container.VolumeMounts).To(HaveLen(1))
			storageKey := v1alpha1.GetStorageKey(sourceModelUri)
			Expect(container.VolumeMounts[0].SubPath).To(Equal(filepath.Join("models", storageKey)))
			Expect(container.VolumeMounts[0].ReadOnly).To(BeFalse())
			Expect(job.Spec.Template.Spec.Volumes[0].PersistentVolumeClaim.ClaimName).To(Equal("shared-pvc"))

			// No node fan-out: no LocalModelNode references this cache.
			Consistently(func() bool {
				nodes := &v1alpha1.LocalModelNodeList{}
				if err := k8sClient.List(ctx, nodes); err != nil {
					return false
				}
				for _, n := range nodes.Items {
					for _, m := range n.Spec.LocalModels {
						if m.ModelName == "shared-iris" {
							return false
						}
					}
				}
				return true
			}, duration, interval).Should(BeTrue(), "shared-PVC cache must not fan out to LocalModelNodes")

			// Only one import Job exists for this cache.
			Consistently(func() int {
				jobs := &batchv1.JobList{}
				_ = k8sClient.List(ctx, jobs, client.InNamespace(ns))
				return len(jobs.Items)
			}, duration, interval).Should(Equal(1))
		})

		It("Should track an InferenceService consumer", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-isvc-status-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("shared-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			cache := makeSharedCache("shared-status", ns, pvc.Name)
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			isvc := &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "shared-consumer",
					Namespace: ns,
					Labels: map[string]string{
						constants.LocalModelLabel:          cache.Name,
						constants.LocalModelNamespaceLabel: ns,
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: ptr.To(sourceModelUri)},
							ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
				},
			}
			Expect(k8sClient.Create(ctx, isvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, isvc)

			cacheKey := types.NamespacedName{Name: cache.Name, Namespace: ns}
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil || len(current.Status.InferenceServices) != 1 {
					return false
				}
				return current.Status.InferenceServices[0] == (v1alpha1.NamespacedName{Name: isvc.Name, Namespace: ns})
			}, timeout, interval).Should(BeTrue(), "shared cache status should track ISVC consumer")

			Expect(k8sClient.Delete(ctx, isvc)).Should(Succeed())
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				return len(current.Status.InferenceServices) == 0
			}, timeout, interval).Should(BeTrue(), "shared cache status should clear removed ISVC consumer")
		})

		It("Should bind a CacheRequired InferenceService created before its shared cache, then release the wait intent once Ready", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-bind-waiting-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("bind-waiting-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			// The CacheRequired InferenceService is admitted before any cache
			// exists: defaulting found no match, preserved the opt-in through
			// the internal policy mirror, and the pod mutator holds its pods.
			// No defaulting webhook runs in this suite, so the state defaulting
			// persists is created directly.
			isvc := &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "bind-waiting",
					Namespace: ns,
					Annotations: map[string]string{
						constants.LocalModelCachePolicyAnnotationKey:         constants.LocalModelCachePolicyCacheRequired,
						constants.LocalModelCachePolicyInternalAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: ptr.To(sourceModelUri)},
							ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
				},
			}
			Expect(k8sClient.Create(ctx, isvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, isvc)

			// When the matching cache appears, the cache reconciler re-runs the
			// selection and binds the waiting service without any edit to it.
			cache := makeSharedCache("bind-waiting-cache", ns, pvc.Name)
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			isvcKey := types.NamespacedName{Name: isvc.Name, Namespace: ns}
			Eventually(func(g Gomega) {
				current := &v1beta1.InferenceService{}
				g.Expect(k8sClient.Get(ctx, isvcKey, current)).Should(Succeed())
				g.Expect(current.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, cache.Name))
				g.Expect(current.Labels).To(HaveKeyWithValue(constants.LocalModelNamespaceLabel, ns))
				g.Expect(current.Annotations).To(HaveKeyWithValue(constants.LocalModelPVCNameAnnotationKey, pvc.Name))
				// The cache is not Ready yet: the binding is a wait intent.
				g.Expect(current.Annotations).To(HaveKeyWithValue(
					constants.LocalModelCacheWaitIntentInternalAnnotationKey, constants.LocalModelCacheWaitIntentValue))
			}, timeout, interval).Should(Succeed(), "cache reconciler should bind the waiting CacheRequired InferenceService")

			// When the import completes and the cache turns Ready, the wait
			// intent is cleared so the held pods are released.
			jobKey := types.NamespacedName{Name: cache.Name + "-import", Namespace: ns}
			markJobCondition(ctx, jobKey, batchv1.JobComplete)

			Eventually(func(g Gomega) {
				current := &v1beta1.InferenceService{}
				g.Expect(k8sClient.Get(ctx, isvcKey, current)).Should(Succeed())
				g.Expect(current.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, cache.Name))
				g.Expect(current.Annotations).ToNot(HaveKey(constants.LocalModelCacheWaitIntentInternalAnnotationKey))
			}, timeout, interval).Should(Succeed(), "wait intent should be cleared once the cache is Ready")
		})

		It("Should keep a CacheRequired InferenceService's wait intent while its ReimportBlocked cache holds the import record, then release it once Ready", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-reimport-waiting-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("reimport-waiting-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			cache := makeSharedCache("reimport-waiting-cache", ns, pvc.Name)
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			// The import completes, so the cache turns Ready and records the
			// import onto the live claim.
			jobKey := types.NamespacedName{Name: cache.Name + "-import", Namespace: ns}
			markJobCondition(ctx, jobKey, batchv1.JobComplete)
			cacheKey := types.NamespacedName{Name: cache.Name, Namespace: ns}
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				return current.IsReady()
			}, timeout, interval).Should(BeTrue(), "cache should turn Ready after the import completes")

			// A consumer bound to the Ready cache (no wait intent: it serves
			// from the recorded claim) is created directly, mirroring the
			// metadata defaulting persists.
			consumer := &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "reimport-servicing",
					Namespace: ns,
					Labels: map[string]string{
						constants.LocalModelLabel:          cache.Name,
						constants.LocalModelNamespaceLabel: ns,
					},
					Annotations: map[string]string{constants.LocalModelPVCNameAnnotationKey: pvc.Name},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: ptr.To(sourceModelUri)},
							ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
				},
			}
			Expect(k8sClient.Create(ctx, consumer)).Should(Succeed())
			defer k8sClient.Delete(ctx, consumer)

			// Wait for the reconciler's informer cache to reflect the consumer
			// before dropping the Job: otherwise the re-import gate can run
			// before the InferenceService is indexed and start the replacement
			// import the test means to block.
			Eventually(func(g Gomega) {
				current := &v1alpha1.LocalModelNamespaceCache{}
				g.Expect(k8sClient.Get(ctx, cacheKey, current)).Should(Succeed())
				g.Expect(current.Status.InferenceServices).To(ContainElement(
					v1alpha1.NamespacedName{Name: consumer.Name, Namespace: ns}))
			}, timeout, interval).Should(Succeed(), "cache status should list the servicing consumer")

			// The import Job disappears (evicted, namespace drained) while the
			// record still attests the claim: with a consumer still reading
			// the destination the cache goes ReimportBlocked instead of
			// starting a replacement import. Jobs default to foreground
			// cascading deletion and envtest runs no garbage collector, so the
			// delete uses background policy to make the Job vanish outright.
			goneJob := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: jobKey.Name, Namespace: jobKey.Namespace}}
			Expect(k8sClient.Delete(ctx, goneJob, client.PropagationPolicy(metav1.DeletePropagationBackground))).Should(Succeed())
			Eventually(func() bool {
				return errors.IsNotFound(k8sClient.Get(ctx, jobKey, goneJob))
			}, timeout, interval).Should(BeTrue(), "import Job should be gone")
			Eventually(func(g Gomega) {
				current := &v1alpha1.LocalModelNamespaceCache{}
				g.Expect(k8sClient.Get(ctx, cacheKey, current)).Should(Succeed())
				cond := current.Status.GetCondition(v1alpha1.LocalModelCacheReady)
				g.Expect(cond).NotTo(BeNil(), "ready condition should exist")
				g.Expect(fmt.Sprintf("%s: %s", cond.Reason, cond.Message)).
					To(ContainSubstring(string(v1alpha1.ReasonReimportBlocked)))
			}, timeout, interval).Should(Succeed(), "cache should report ReimportBlocked")

			// A CacheRequired InferenceService created during the degraded
			// window is bound with a wait intent: it has never served from
			// the claim, so it must not count as a consumer.
			waiting := &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "reimport-waiting",
					Namespace: ns,
					Annotations: map[string]string{
						constants.LocalModelCachePolicyAnnotationKey:         constants.LocalModelCachePolicyCacheRequired,
						constants.LocalModelCachePolicyInternalAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: ptr.To(sourceModelUri)},
							ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
				},
			}
			Expect(k8sClient.Create(ctx, waiting)).Should(Succeed())
			defer k8sClient.Delete(ctx, waiting)
			waitingKey := types.NamespacedName{Name: waiting.Name, Namespace: ns}

			// No defaulting webhook runs in this suite (in a cluster the wait
			// intent is written at admission), and an unbound InferenceService
			// does not enqueue the cache, so wake the reconciler: any cache
			// update re-runs bindWaitingInferenceServices for the namespace.
			wakeCache := &v1alpha1.LocalModelNamespaceCache{}
			Expect(k8sClient.Get(ctx, cacheKey, wakeCache)).Should(Succeed())
			wakePatch := client.MergeFrom(wakeCache.DeepCopy())
			if wakeCache.Annotations == nil {
				wakeCache.Annotations = map[string]string{}
			}
			wakeCache.Annotations["test.kserve.io/bind-wakeup"] = "1"
			Expect(k8sClient.Patch(ctx, wakeCache, wakePatch)).Should(Succeed())

			Eventually(func(g Gomega) {
				current := &v1beta1.InferenceService{}
				g.Expect(k8sClient.Get(ctx, waitingKey, current)).Should(Succeed())
				g.Expect(current.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, cache.Name))
				g.Expect(current.Labels).To(HaveKeyWithValue(constants.LocalModelNamespaceLabel, ns))
				g.Expect(current.Annotations).To(HaveKeyWithValue(
					constants.LocalModelCacheWaitIntentInternalAnnotationKey, constants.LocalModelCacheWaitIntentValue))
			}, timeout, interval).Should(Succeed(), "cache reconciler should bind the waiting CacheRequired InferenceService")

			// The wait intent must survive the cache reconciler's re-runs: the
			// import record still exists, so without the sticky intent the
			// waiting service would become a consumer and permanently block
			// the replacement import it is waiting for.
			Consistently(func(g Gomega) {
				current := &v1beta1.InferenceService{}
				g.Expect(k8sClient.Get(ctx, waitingKey, current)).Should(Succeed())
				g.Expect(current.Annotations).To(HaveKeyWithValue(
					constants.LocalModelCacheWaitIntentInternalAnnotationKey, constants.LocalModelCacheWaitIntentValue))
				cond := func() metav1.ConditionStatus {
					cache := &v1alpha1.LocalModelNamespaceCache{}
					if err := k8sClient.Get(ctx, cacheKey, cache); err != nil {
						return ""
					}
					c := cache.Status.GetCondition(v1alpha1.LocalModelCacheReady)
					if c == nil {
						return ""
					}
					return c.Status
				}
				g.Expect(cond()).To(Equal(metav1.ConditionFalse), "cache should stay ReimportBlocked while the wait intent holds")
			}, duration, interval).Should(Succeed(), "wait intent should persist while the re-import is blocked")

			// Once the last true consumer is gone the replacement import
			// starts; when it completes and the cache turns Ready the wait
			// intent is released.
			Expect(k8sClient.Delete(ctx, consumer)).Should(Succeed())
			Eventually(func() error {
				job := &batchv1.Job{}
				return k8sClient.Get(ctx, jobKey, job)
			}, timeout, interval).Should(Succeed(), "replacement import Job should be created")
			markJobCondition(ctx, jobKey, batchv1.JobComplete)

			Eventually(func(g Gomega) {
				current := &v1beta1.InferenceService{}
				g.Expect(k8sClient.Get(ctx, waitingKey, current)).Should(Succeed())
				g.Expect(current.Labels).To(HaveKeyWithValue(constants.LocalModelLabel, cache.Name))
				g.Expect(current.Annotations).ToNot(HaveKey(constants.LocalModelCacheWaitIntentInternalAnnotationKey))
			}, timeout, interval).Should(Succeed(), "wait intent should be cleared once the cache is Ready again")
		})

		It("Should track a LLMInferenceService referenced only through LoRA", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-lora-status-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("shared-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			adapterURI := "hf://org/shared-lora-adapter"
			baseURI := "hf://org/shared-remote-base"
			cache := makeSharedCache("shared-lora-status", ns, pvc.Name)
			cache.Spec.SourceModelUri = adapterURI
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			baseModelURI, err := apis.ParseURL(baseURI)
			Expect(err).NotTo(HaveOccurred())
			adapterModelURI, err := apis.ParseURL(adapterURI)
			Expect(err).NotTo(HaveOccurred())
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "shared-lora-consumer",
					Namespace: ns,
					Annotations: map[string]string{
						constants.LocalModelLoRAAnnotationKey: fmt.Sprintf(
							`{"my-adapter":{"cache":%q,"namespace":%q}}`, cache.Name, ns),
					},
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						URI: *baseModelURI,
						LoRA: &v1alpha2.LoRASpec{Adapters: []v1alpha2.LoRAAdapterSpec{{
							Name: ptr.To("my-adapter"),
							URI:  *adapterModelURI,
						}}},
					},
				},
			}
			Expect(k8sClient.Create(ctx, llmSvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, llmSvc)

			cacheKey := types.NamespacedName{Name: cache.Name, Namespace: ns}
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil || len(current.Status.LLMInferenceServices) != 1 {
					return false
				}
				return current.Status.LLMInferenceServices[0] == (v1alpha1.NamespacedName{Name: llmSvc.Name, Namespace: ns})
			}, timeout, interval).Should(BeTrue(), "shared cache status should track LoRA-only LLM consumer")
		})

		It("Should not trust a foreign Job with the deterministic import name", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-job-collision-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("shared-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			jobKey := types.NamespacedName{Name: "shared-collision-import", Namespace: ns}
			foreignJob := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{Name: jobKey.Name, Namespace: jobKey.Namespace},
				Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					Containers:    []corev1.Container{{Name: "foreign", Image: "busybox"}},
					RestartPolicy: corev1.RestartPolicyNever,
				}}},
			}
			Expect(k8sClient.Create(ctx, foreignJob)).Should(Succeed())
			defer k8sClient.Delete(ctx, foreignJob)
			markJobCondition(ctx, jobKey, batchv1.JobComplete)

			cache := makeSharedCache("shared-collision", ns, pvc.Name)
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)
			cacheKey := types.NamespacedName{Name: cache.Name, Namespace: ns}
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return err
				}
				current.Status.MarkReady(current.Generation)
				return k8sClient.Status().Update(ctx, current)
			})).Should(Succeed())

			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				condition := current.Status.GetCondition(v1alpha1.LocalModelCacheReady)
				return condition != nil && !current.IsReady()
			}, timeout, interval).Should(BeTrue())

			currentJob := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, currentJob)).Should(Succeed())
			Expect(currentJob.OwnerReferences).To(BeEmpty())
		})

		It("Should report PVCNotFound, then progress once the referenced PVC is created", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-pvcwatch-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			cache := makeSharedCache("shared-late-pvc", ns, "late-pvc")
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			cacheKey := types.NamespacedName{Name: "shared-late-pvc", Namespace: ns}
			Eventually(func() string {
				c := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, c); err != nil {
					return ""
				}
				if cond := c.Status.GetCondition(v1alpha1.LocalModelCacheReady); cond != nil {
					return cond.Reason
				}
				return ""
			}, timeout, interval).Should(Equal(v1alpha1.ReasonPVCNotFound))

			// Creating the referenced PVC must enqueue the cache and let it create the Job.
			pvc := makeRWXPVC("late-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			jobKey := types.NamespacedName{Name: "shared-late-pvc-import", Namespace: ns}
			Eventually(func() error { return k8sClient.Get(ctx, jobKey, &batchv1.Job{}) }, timeout, interval).Should(Succeed())
		})

		It("Should become Ready with observedGeneration when the import Job completes", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-ready-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("ready-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			cache := makeSharedCache("shared-ready", ns, "ready-pvc")
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			cacheKey := types.NamespacedName{Name: "shared-ready", Namespace: ns}
			jobKey := types.NamespacedName{Name: "shared-ready-import", Namespace: ns}

			// Before completion: not Ready, total copy still reported.
			Eventually(func() bool {
				c := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, c); err != nil {
					return false
				}
				return c.Status.ModelCopies != nil && c.Status.ModelCopies.Total == 1 && !c.IsReady()
			}, timeout, interval).Should(BeTrue())

			markJobCondition(ctx, jobKey, batchv1.JobComplete)

			Eventually(func() bool {
				c := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, c); err != nil {
					return false
				}
				cond := c.Status.GetCondition(v1alpha1.LocalModelCacheReady)
				if cond == nil || !c.IsReady() {
					return false
				}
				return cond.ObservedGeneration == c.Generation &&
					c.Status.ModelCopies != nil &&
					c.Status.ModelCopies.Available == 1 &&
					len(c.Status.NodeStatus) == 0
			}, timeout, interval).Should(BeTrue(), "cache should be Ready with observedGeneration and one available copy")
		})

		It("Should re-import when the referenced PVC is recreated with the same name", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-pvc-identity-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("replace-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())

			cache := makeSharedCache("shared-replace", ns, pvc.Name)
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			cacheKey := types.NamespacedName{Name: cache.Name, Namespace: ns}
			jobKey := types.NamespacedName{Name: "shared-replace-import", Namespace: ns}
			originalJob := &batchv1.Job{}
			Eventually(func() error {
				return k8sClient.Get(ctx, jobKey, originalJob)
			}, timeout, interval).Should(Succeed())
			markJobCondition(ctx, jobKey, batchv1.JobComplete)
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				return k8sClient.Get(ctx, cacheKey, current) == nil && current.IsReady() && current.Status.SharedPVCImport != nil
			}, timeout, interval).Should(BeTrue())

			// An LLMInferenceService bound while the cache was Ready.
			baseModelURI, err := apis.ParseURL(sourceModelUri)
			Expect(err).NotTo(HaveOccurred())
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "replace-llm-consumer",
					Namespace: ns,
					Labels: map[string]string{
						constants.LocalModelLabel:          cache.Name,
						constants.LocalModelNamespaceLabel: ns,
					},
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{URI: *baseModelURI}},
			}
			Expect(k8sClient.Create(ctx, llmSvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, llmSvc)

			// Delete the claim. envtest has no pvc-protection controller, so the admission-added
			// finalizer holds it Terminating the way draining Pods would in a real cluster. The
			// cache must stop binding new consumers while keeping the record for the bound one.
			Expect(k8sClient.Delete(ctx, pvc)).Should(Succeed())
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				condition := current.Status.GetCondition(v1alpha1.LocalModelCacheReady)
				return condition != nil && condition.Reason == v1alpha1.ReasonPVCTerminating && current.Status.SharedPVCImport != nil
			}, timeout, interval).Should(BeTrue(), "a terminating claim reports PVCTerminating and keeps the import record")

			// Release the finalizer: the last reader is gone and so is the claim.
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				currentPVC := &corev1.PersistentVolumeClaim{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvc.Name, Namespace: ns}, currentPVC); err != nil {
					return err
				}
				currentPVC.Finalizers = nil
				return k8sClient.Update(ctx, currentPVC)
			})).Should(Succeed())
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: pvc.Name, Namespace: ns}, &corev1.PersistentVolumeClaim{})
				return errors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())

			// The claim is gone and the data with it: PVCNotFound, record cleared, so the bound
			// LLMInferenceService is released on its next admission. The completed Job is
			// retained as before; nothing is created without a claim.
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				condition := current.Status.GetCondition(v1alpha1.LocalModelCacheReady)
				return condition != nil && condition.Reason == v1alpha1.ReasonPVCNotFound && current.Status.SharedPVCImport == nil
			}, timeout, interval).Should(BeTrue(), "a deleted claim must report PVCNotFound and clear the import record")
			Consistently(func() string {
				current := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, current); err != nil {
					return ""
				}
				return string(current.UID)
			}, duration, interval).Should(Equal(string(originalJob.UID)), "no replacement Job without a claim")

			replacementPVC := makeRWXPVC(pvc.Name, ns)
			Expect(k8sClient.Create(ctx, replacementPVC)).Should(Succeed())
			defer k8sClient.Delete(ctx, replacementPVC)
			Expect(replacementPVC.UID).NotTo(Equal(pvc.UID))

			deletingJob := &batchv1.Job{}
			Eventually(func() bool {
				if err := k8sClient.Get(ctx, jobKey, deletingJob); err != nil {
					return false
				}
				return deletingJob.DeletionTimestamp != nil
			}, timeout, interval).Should(BeTrue(), "stale import Job must be foreground-deleted")
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, current); err != nil {
					return err
				}
				current.Finalizers = nil
				return k8sClient.Update(ctx, current)
			})).Should(Succeed())

			Eventually(func() bool {
				replacementJob := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, replacementJob); err != nil {
					return false
				}
				return replacementJob.UID != originalJob.UID
			}, timeout, interval).Should(BeTrue(), "a new PVC identity must trigger a new import Job")
		})

		It("Should wait for a stale import Job to terminate before creating its replacement", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-stale-job-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("stale-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			cache := makeSharedCache("shared-stale", ns, pvc.Name)
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			jobKey := types.NamespacedName{Name: "shared-stale-import", Namespace: ns}
			oldJob := &batchv1.Job{}
			Eventually(func() error { return k8sClient.Get(ctx, jobKey, oldJob) }, timeout, interval).Should(Succeed())

			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, current); err != nil {
					return err
				}
				current.Annotations["serving.kserve.io/import-storage-key"] = "stale-key"
				return k8sClient.Update(ctx, current)
			})).Should(Succeed())

			controller := true
			blockOwnerDeletion := true
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "stale-import-pod",
					Namespace: ns,
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion:         batchv1.SchemeGroupVersion.String(),
						Kind:               "Job",
						Name:               oldJob.Name,
						UID:                oldJob.UID,
						Controller:         &controller,
						BlockOwnerDeletion: &blockOwnerDeletion,
					}},
				},
				Spec: corev1.PodSpec{
					Containers:    []corev1.Container{{Name: "import", Image: "busybox"}},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			}
			Expect(k8sClient.Create(ctx, pod)).Should(Succeed())
			defer k8sClient.Delete(ctx, pod)

			deletingJob := &batchv1.Job{}
			Eventually(func() bool {
				if err := k8sClient.Get(ctx, jobKey, deletingJob); err != nil {
					return false
				}
				return deletingJob.DeletionTimestamp != nil
			}, timeout, interval).Should(BeTrue())
			Expect(deletingJob.Finalizers).To(ContainElement(metav1.FinalizerDeleteDependents))
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: cache.Name, Namespace: ns}, current); err != nil {
					return false
				}
				condition := current.Status.GetCondition(v1alpha1.LocalModelCacheReady)
				return condition != nil && condition.Reason == v1alpha1.ReasonImportPending
			}, timeout, interval).Should(BeTrue())

			oldUID := deletingJob.UID

			Consistently(func() string {
				current := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, current); err != nil {
					return ""
				}
				return string(current.UID)
			}, duration, interval).Should(Equal(string(oldUID)))

			Expect(k8sClient.Delete(ctx, pod)).Should(Succeed())
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, current); err != nil {
					return err
				}
				current.Finalizers = nil
				return k8sClient.Update(ctx, current)
			})).Should(Succeed())

			Eventually(func() bool {
				current := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, current); err != nil {
					return false
				}
				return current.UID != oldUID
			}, timeout, interval).Should(BeTrue(), "replacement Job should start only after old Job and Pod are gone")
			Consistently(func() int {
				jobs := &batchv1.JobList{}
				_ = k8sClient.List(ctx, jobs, client.InNamespace(ns))
				return len(jobs.Items)
			}, duration, interval).Should(Equal(1))
		})

		It("Should keep the oldest cache as the sole destination owner", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-owner-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			owner := makeSharedCache("a-owner", ns, "shared-pvc")
			Expect(k8sClient.Create(ctx, owner)).Should(Succeed())
			defer k8sClient.Delete(ctx, owner)

			contender := makeSharedCache("b-contender", ns, "shared-pvc")
			Expect(k8sClient.Create(ctx, contender)).Should(Succeed())
			defer k8sClient.Delete(ctx, contender)

			// Ensure both caches are visible before the PVC event reconciles the destination.
			for _, name := range []string{owner.Name, contender.Name} {
				key := types.NamespacedName{Name: name, Namespace: ns}
				Eventually(func() string {
					cache := &v1alpha1.LocalModelNamespaceCache{}
					if err := k8sClient.Get(ctx, key, cache); err != nil {
						return ""
					}
					condition := cache.Status.GetCondition(v1alpha1.LocalModelCacheReady)
					if condition == nil {
						return ""
					}
					return condition.Reason
				}, timeout, interval).Should(Equal(v1alpha1.ReasonPVCNotFound))
			}

			pvc := makeRWXPVC("shared-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			ownerJobKey := types.NamespacedName{Name: "a-owner-import", Namespace: ns}
			ownerJob := &batchv1.Job{}
			Eventually(func() error {
				return k8sClient.Get(ctx, ownerJobKey, ownerJob)
			}, timeout, interval).Should(Succeed())
			ownerJob.Finalizers = []string{"test.kserve.io/hold-deletion"}
			Expect(k8sClient.Update(ctx, ownerJob)).Should(Succeed())

			Eventually(func() string {
				cache := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: contender.Name, Namespace: ns}, cache); err != nil {
					return ""
				}
				condition := cache.Status.GetCondition(v1alpha1.LocalModelCacheReady)
				if condition == nil {
					return ""
				}
				return condition.Reason
			}, timeout, interval).Should(Equal(v1alpha1.ReasonDestinationConflict))

			Consistently(func() int {
				jobs := &batchv1.JobList{}
				_ = k8sClient.List(ctx, jobs, client.InNamespace(ns))
				return len(jobs.Items)
			}, duration, interval).Should(Equal(1))

			Expect(k8sClient.Delete(ctx, owner)).Should(Succeed())
			contenderJobKey := types.NamespacedName{Name: "b-contender-import", Namespace: ns}
			Consistently(func() bool {
				oldJob := &batchv1.Job{}
				if err := k8sClient.Get(ctx, ownerJobKey, oldJob); err != nil {
					return false
				}
				err := k8sClient.Get(ctx, contenderJobKey, &batchv1.Job{})
				return errors.IsNotFound(err)
			}, duration, interval).Should(BeTrue(), "the contender must wait while the old import Job is deleting")

			deletingOwnerJob := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, ownerJobKey, deletingOwnerJob)).Should(Succeed())
			deletingOwnerJob.Finalizers = nil
			Expect(k8sClient.Update(ctx, deletingOwnerJob)).Should(Succeed())
			Eventually(func() error {
				return k8sClient.Get(ctx, contenderJobKey, &batchv1.Job{})
			}, timeout, interval).Should(Succeed(), "the contender should take ownership after the owner is deleted")
			markJobCondition(ctx, contenderJobKey, batchv1.JobComplete)

			Eventually(func() bool {
				cache := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: contender.Name, Namespace: ns}, cache); err != nil {
					return false
				}
				return cache.IsReady()
			}, timeout, interval).Should(BeTrue())
		})

		It("Should retain a failed Job and create one replacement when it is deleted", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-retry-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("retry-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			cache := makeSharedCache("shared-retry", ns, "retry-pvc")
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			cacheKey := types.NamespacedName{Name: "shared-retry", Namespace: ns}
			jobKey := types.NamespacedName{Name: "shared-retry-import", Namespace: ns}

			originalJob := &batchv1.Job{}
			Eventually(func() error { return k8sClient.Get(ctx, jobKey, originalJob) }, timeout, interval).Should(Succeed())

			markJobCondition(ctx, jobKey, batchv1.JobFailed)

			Eventually(func() bool {
				c := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, c); err != nil {
					return false
				}
				cond := c.Status.GetCondition(v1alpha1.LocalModelCacheReady)
				return cond != nil && cond.Reason == v1alpha1.ReasonImportFailed &&
					c.Status.ModelCopies != nil && c.Status.ModelCopies.Failed == 1
			}, timeout, interval).Should(BeTrue())

			// Failed Job is retained (no auto-recreate while it exists).
			Consistently(func() string {
				j := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, j); err != nil {
					return ""
				}
				return string(j.UID)
			}, duration, interval).Should(Equal(string(originalJob.UID)))

			// Explicit retry: delete the failed Job; controller creates exactly one replacement.
			// Background propagation removes the Job object immediately; envtest runs no GC
			// controller, so foreground deletion would leave it terminating forever.
			Expect(k8sClient.Delete(ctx, originalJob, client.PropagationPolicy(metav1.DeletePropagationBackground))).Should(Succeed())
			Eventually(func() bool {
				j := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, j); err != nil {
					return false
				}
				return j.UID != originalJob.UID
			}, timeout, interval).Should(BeTrue(), "a single replacement Job should be created")

			Consistently(func() int {
				jobs := &batchv1.JobList{}
				_ = k8sClient.List(ctx, jobs, client.InNamespace(ns))
				return len(jobs.Items)
			}, duration, interval).Should(Equal(1), "never concurrent import Jobs")
		})

		It("Should not re-import after success while consumers remain, then create one replacement once they are gone", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-reimport-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("reimport-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			cache := makeSharedCache("shared-reimport", ns, "reimport-pvc")
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			cacheKey := types.NamespacedName{Name: "shared-reimport", Namespace: ns}
			jobKey := types.NamespacedName{Name: "shared-reimport-import", Namespace: ns}

			originalJob := &batchv1.Job{}
			Eventually(func() error { return k8sClient.Get(ctx, jobKey, originalJob) }, timeout, interval).Should(Succeed())
			markJobCondition(ctx, jobKey, batchv1.JobComplete)

			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				return current.IsReady() &&
					current.Status.SharedPVCImport != nil &&
					current.Status.SharedPVCImport.PVCUID == pvc.UID &&
					current.Status.SharedPVCImport.CompletionTime != nil
			}, timeout, interval).Should(BeTrue(), "a completed import must be recorded against the claim UID")

			isvc := &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "reimport-consumer",
					Namespace: ns,
					Labels: map[string]string{
						constants.LocalModelLabel:          cache.Name,
						constants.LocalModelNamespaceLabel: ns,
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: ptr.To(sourceModelUri)},
							ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
				},
			}
			Expect(k8sClient.Create(ctx, isvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, isvc)
			baseModelURI, err := apis.ParseURL(sourceModelUri)
			Expect(err).NotTo(HaveOccurred())
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "reimport-llm-consumer",
					Namespace: ns,
					Labels: map[string]string{
						constants.LocalModelLabel:          cache.Name,
						constants.LocalModelNamespaceLabel: ns,
					},
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{URI: *baseModelURI},
				},
			}
			Expect(k8sClient.Create(ctx, llmSvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, llmSvc)
			Eventually(func() [2]int {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return [2]int{-1, -1}
				}
				return [2]int{len(current.Status.InferenceServices), len(current.Status.LLMInferenceServices)}
			}, timeout, interval).Should(Equal([2]int{1, 1}), "both consumer kinds are tracked")

			// The retained Job disappears while the consumers still read the destination.
			Expect(k8sClient.Delete(ctx, originalJob, client.PropagationPolicy(metav1.DeletePropagationBackground))).Should(Succeed())

			blockedReason := func() string {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return ""
				}
				if condition := current.Status.GetCondition(v1alpha1.LocalModelCacheReady); condition != nil {
					return condition.Reason
				}
				return ""
			}
			importJobCount := func() int {
				jobs := &batchv1.JobList{}
				_ = k8sClient.List(ctx, jobs, client.InNamespace(ns))
				return len(jobs.Items)
			}
			Eventually(blockedReason, timeout, interval).Should(Equal(v1alpha1.ReasonReimportBlocked))
			Consistently(importJobCount, duration, interval).Should(Equal(0), "no replacement Job while consumers reference the cache")
			current := &v1alpha1.LocalModelNamespaceCache{}
			Expect(k8sClient.Get(ctx, cacheKey, current)).Should(Succeed())
			Expect(current.Status.SharedPVCImport).NotTo(BeNil(), "the import record must survive the blocked state")
			Expect(current.Status.GetCondition(v1alpha1.LocalModelCacheReady).Message).To(ContainSubstring("1 InferenceService and 1 LLMInferenceService"))

			// An LLMInferenceService alone keeps the re-import blocked.
			Expect(k8sClient.Delete(ctx, isvc)).Should(Succeed())
			Eventually(func() string {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return ""
				}
				if condition := current.Status.GetCondition(v1alpha1.LocalModelCacheReady); condition != nil {
					return condition.Message
				}
				return ""
			}, timeout, interval).Should(ContainSubstring("0 InferenceService and 1 LLMInferenceService"))
			Consistently(importJobCount, duration, interval).Should(Equal(0), "no replacement Job while an LLMInferenceService references the cache")
			Expect(blockedReason()).To(Equal(v1alpha1.ReasonReimportBlocked))

			// A consumer's Pod outlives the consumer object while it terminates. The gate
			// waits for it: envtest runs no kubelet, so the Pod stays Pending until deleted.
			readerPod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "reimport-reader", Namespace: ns},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "server", Image: "server"}},
					Volumes: []corev1.Volume{{
						Name:         "model",
						VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvc.Name}},
					}},
				},
			}
			Expect(k8sClient.Create(ctx, readerPod)).Should(Succeed())
			defer k8sClient.Delete(ctx, readerPod, client.GracePeriodSeconds(0))

			// Removing the last consumer object is not enough while its Pod mounts the claim.
			Expect(k8sClient.Delete(ctx, llmSvc)).Should(Succeed())
			Eventually(func() string {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return ""
				}
				if condition := current.Status.GetCondition(v1alpha1.LocalModelCacheReady); condition != nil {
					return condition.Message
				}
				return ""
			}, timeout, interval).Should(ContainSubstring("1 Pod(s) still mount the claim"))
			Consistently(importJobCount, duration, interval).Should(Equal(0), "no replacement Job while a Pod mounts the claim")
			Expect(blockedReason()).To(Equal(v1alpha1.ReasonReimportBlocked))

			// Once the Pod is gone, exactly one replacement import is created. No watch fires
			// for the Pod's exit; the blocked state's timed requeue (one minute) covers it in
			// production, and the unit tests pin that. Here the cache is nudged instead of
			// waiting out the timer.
			Expect(k8sClient.Delete(ctx, readerPod, client.GracePeriodSeconds(0))).Should(Succeed())
			Eventually(func() bool {
				return errors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(readerPod), &corev1.Pod{}))
			}, timeout, interval).Should(BeTrue())
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return err
				}
				if current.Annotations == nil {
					current.Annotations = map[string]string{}
				}
				current.Annotations["test.kserve.io/nudge"] = "pods-gone"
				return k8sClient.Update(ctx, current)
			})).Should(Succeed())
			Eventually(func() bool {
				replacement := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, replacement); err != nil {
					return false
				}
				return replacement.UID != originalJob.UID
			}, timeout, interval).Should(BeTrue(), "one replacement Job once consumers and their Pods are gone")
			Consistently(func() int {
				jobs := &batchv1.JobList{}
				_ = k8sClient.List(ctx, jobs, client.InNamespace(ns))
				return len(jobs.Items)
			}, duration, interval).Should(Equal(1), "never concurrent import Jobs")
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				return current.Status.SharedPVCImport == nil
			}, timeout, interval).Should(BeTrue(), "a fresh import clears the previous record")
		})

		It("Should re-import onto a recreated PVC even while consumers reference the cache", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-reimport-pvc-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("recreated-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())

			cache := makeSharedCache("shared-recreated", ns, "recreated-pvc")
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())
			defer k8sClient.Delete(ctx, cache)

			cacheKey := types.NamespacedName{Name: "shared-recreated", Namespace: ns}
			jobKey := types.NamespacedName{Name: "shared-recreated-import", Namespace: ns}

			originalJob := &batchv1.Job{}
			Eventually(func() error { return k8sClient.Get(ctx, jobKey, originalJob) }, timeout, interval).Should(Succeed())
			markJobCondition(ctx, jobKey, batchv1.JobComplete)
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				return current.Status.SharedPVCImport != nil && current.Status.SharedPVCImport.PVCUID == pvc.UID
			}, timeout, interval).Should(BeTrue())

			isvc := &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "recreated-consumer",
					Namespace: ns,
					Labels: map[string]string{
						constants.LocalModelLabel:          cache.Name,
						constants.LocalModelNamespaceLabel: ns,
					},
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{
						Model: &v1beta1.ModelSpec{
							PredictorExtensionSpec: v1beta1.PredictorExtensionSpec{StorageURI: ptr.To(sourceModelUri)},
							ModelFormat:            v1beta1.ModelFormat{Name: "sklearn"},
						},
					},
				},
			}
			Expect(k8sClient.Create(ctx, isvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, isvc)
			Eventually(func() int {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return -1
				}
				return len(current.Status.InferenceServices)
			}, timeout, interval).Should(Equal(1))

			// Recreate the claim under the same name: a new UID and no data. envtest has no
			// PVC-protection controller to clear the admission-added finalizer.
			currentPVC := &corev1.PersistentVolumeClaim{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pvc), currentPVC)).Should(Succeed())
			currentPVC.Finalizers = nil
			Expect(k8sClient.Update(ctx, currentPVC)).Should(Succeed())
			Expect(k8sClient.Delete(ctx, currentPVC)).Should(Succeed())
			Eventually(func() bool {
				return errors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(pvc), &corev1.PersistentVolumeClaim{}))
			}, timeout, interval).Should(BeTrue())
			recreated := makeRWXPVC("recreated-pvc", ns)
			Expect(k8sClient.Create(ctx, recreated)).Should(Succeed())
			defer k8sClient.Delete(ctx, recreated)
			Expect(recreated.UID).NotTo(Equal(pvc.UID))

			// The stale Job is replaced despite the consumer: the old record names the old claim.
			Eventually(func() bool {
				current := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, current); err != nil {
					return false
				}
				return !current.DeletionTimestamp.IsZero() || current.UID != originalJob.UID
			}, timeout, interval).Should(BeTrue())
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, current); err != nil {
					return client.IgnoreNotFound(err)
				}
				if current.UID != originalJob.UID {
					return nil
				}
				current.Finalizers = nil
				return k8sClient.Update(ctx, current)
			})).Should(Succeed())
			Eventually(func() bool {
				replacement := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, replacement); err != nil {
					return false
				}
				return replacement.UID != originalJob.UID && replacement.Annotations["serving.kserve.io/import-pvc-uid"] == string(recreated.UID)
			}, timeout, interval).Should(BeTrue(), "a recreated claim must be imported again even with consumers")
			// The record is what holds a bound consumer's binding through NotReady. Clearing it
			// as soon as the fresh import starts is what releases the consumer, on its next
			// admission, from a claim that holds no data yet.
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				return current.Status.SharedPVCImport == nil && !current.IsReady()
			}, timeout, interval).Should(BeTrue(), "the stale record for the old claim must be cleared while the fresh import runs")
		})

		It("Should delete the cache cleanly and preserve the referenced PVC", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-delete-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			pvc := makeRWXPVC("keep-pvc", ns)
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())
			defer k8sClient.Delete(ctx, pvc)

			cache := makeSharedCache("shared-delete", ns, "keep-pvc")
			Expect(k8sClient.Create(ctx, cache)).Should(Succeed())

			cacheKey := types.NamespacedName{Name: "shared-delete", Namespace: ns}
			jobKey := types.NamespacedName{Name: "shared-delete-import", Namespace: ns}
			Eventually(func() error { return k8sClient.Get(ctx, jobKey, &batchv1.Job{}) }, timeout, interval).Should(Succeed())

			Expect(k8sClient.Delete(ctx, cache)).Should(Succeed())
			Eventually(func() bool {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, cacheKey, current); err != nil {
					return false
				}
				if current.DeletionTimestamp == nil {
					return false
				}
				for _, finalizer := range current.Finalizers {
					if finalizer == "localmodelnamespacecache.kserve.io/finalizer" {
						return true
					}
				}
				return false
			}, timeout, interval).Should(BeTrue(), "cache finalizer must remain while import Job exists")

			deletingJob := &batchv1.Job{}
			Eventually(func() bool {
				if err := k8sClient.Get(ctx, jobKey, deletingJob); err != nil {
					return false
				}
				return deletingJob.DeletionTimestamp != nil
			}, timeout, interval).Should(BeTrue(), "controller must foreground-delete the import Job")
			Expect(deletingJob.Finalizers).To(ContainElement(metav1.FinalizerDeleteDependents))

			// envtest does not run garbage collection; explicitly release foreground deletion.
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &batchv1.Job{}
				if err := k8sClient.Get(ctx, jobKey, current); err != nil {
					return err
				}
				current.Finalizers = nil
				return k8sClient.Update(ctx, current)
			})).Should(Succeed())
			Eventually(func() bool {
				err := k8sClient.Get(ctx, cacheKey, &v1alpha1.LocalModelNamespaceCache{})
				return errors.IsNotFound(err)
			}, timeout, interval).Should(BeTrue())

			// The user-provided PVC is never owned or deleted by the controller.
			Consistently(func() error {
				return k8sClient.Get(ctx, types.NamespacedName{Name: "keep-pvc", Namespace: ns}, &corev1.PersistentVolumeClaim{})
			}, duration, interval).Should(Succeed())
		})

		It("Should reject switching storage mode on a live cache", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)

			ns := fmt.Sprintf("test-shared-mode-flip-%d", time.Now().UnixNano())
			defer k8sClient.Delete(ctx, createTestNamespace(ctx, ns))

			// Shared-PVC -> node-local is rejected by the CRD transition rule.
			shared := makeSharedCache("shared-flip", ns, "any-pvc")
			Expect(k8sClient.Create(ctx, shared)).Should(Succeed())
			defer k8sClient.Delete(ctx, shared)
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: shared.Name, Namespace: ns}, current); err != nil {
					return err
				}
				current.Spec.PVCRef = nil
				current.Spec.NodeGroups = []string{"gpu"}
				return k8sClient.Update(ctx, current)
			})).To(MatchError(ContainSubstring("storage mode is immutable")))

			// Node-local -> shared-PVC is rejected as well, so DeleteModelFromNodes is never skipped.
			nodeLocal := &v1alpha1.LocalModelNamespaceCache{
				ObjectMeta: metav1.ObjectMeta{Name: "node-flip", Namespace: ns},
				Spec: v1alpha1.LocalModelNamespaceCacheSpec{
					SourceModelUri: sourceModelUri,
					ModelSize:      resource.MustParse("1Gi"),
					NodeGroups:     []string{"gpu"},
				},
			}
			Expect(k8sClient.Create(ctx, nodeLocal)).Should(Succeed())
			defer k8sClient.Delete(ctx, nodeLocal)
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: nodeLocal.Name, Namespace: ns}, current); err != nil {
					return err
				}
				current.Spec.NodeGroups = nil
				current.Spec.PVCRef = ptr.To("any-pvc")
				return k8sClient.Update(ctx, current)
			})).To(MatchError(ContainSubstring("storage mode is immutable")))

			// Edits that keep the mode remain allowed.
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha1.LocalModelNamespaceCache{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: shared.Name, Namespace: ns}, current); err != nil {
					return err
				}
				current.Spec.ModelSize = resource.MustParse("2Gi")
				return k8sClient.Update(ctx, current)
			})).To(Succeed())
		})
	})
})
