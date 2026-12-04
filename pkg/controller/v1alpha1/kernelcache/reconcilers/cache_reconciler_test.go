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
	"errors"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	securityfixture "github.com/kserve/kserve/pkg/kernelcache/security/fixture"
	kernelcachetypes "github.com/kserve/kserve/pkg/kernelcache/types"
)

func TestKernelCacheReconcilerCreatesPrefetchJobAndAggregatesStatus(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := rbacv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example/cache@sha256:" + strings.Repeat("a", 64),
				Identity: v1alpha1.KernelCacheIdentity{Factors: map[string]string{
					"runtimeImage": "registry.example/vllm@sha256:" + strings.Repeat("b", 64),
				}},
			},
			NodeGroupRef: &corev1.LocalObjectReference{Name: "gpu"},
		},
	}
	group := &v1alpha1.KernelCacheNodeGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu"},
		Spec:       v1alpha1.KernelCacheNodeGroupSpec{NodeSelector: map[string]string{"role": "gpu"}},
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a", Labels: map[string]string{"role": "gpu", "kubernetes.io/hostname": "node-a"}},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	}
	kernelCacheNode := &v1alpha1.KernelCacheNode{ObjectMeta: metav1.ObjectMeta{Name: node.Name}, Status: v1alpha1.KernelCacheNodeStatus{CacheStatus: map[string]v1alpha1.KernelCacheNodeCacheInfo{
		"team/cache": {State: v1alpha1.KernelCacheNodePreparationStatePending},
	}}}
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace}, Data: map[string]string{
		"kernelcache": `{"enabled":true,"jobNamespace":"jobs","prefetchImage":"example/prefetch:latest","runtimeImagePrefetch":{"enabled":true},"artifactSecurity":{"mode":"none"}}`,
	}}
	jobNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "jobs"}}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cache).WithObjects(cache, group, node, kernelCacheNode, configMap, jobNamespace).Build()
	reconciler := &KernelCacheReconciler{Client: k8sClient}

	if _, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cache)}); err != nil {
		t.Fatal(err)
	}

	updated := &v1alpha1.KernelCache{}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cache), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.State != v1alpha1.KernelCacheStatePreparing ||
		updated.Status.Counts == nil ||
		updated.Status.Counts.NodeCount != 1 ||
		updated.Status.Counts.NodesPreparing != 1 {
		t.Fatalf("unexpected KernelCache status: %#v", updated.Status)
	}

	serviceAccount := &corev1.ServiceAccount{}
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Name: kernelCachePrefetchServiceAccount, Namespace: "jobs"}, serviceAccount); err != nil {
		t.Fatalf("expected prefetch ServiceAccount: %v", err)
	}
	jobs := &batchv1.JobList{}
	if err := k8sClient.List(t.Context(), jobs, client.InNamespace("jobs")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 2 {
		t.Fatalf("expected OCI and runtime image prefetch Jobs, got %d", len(jobs.Items))
	}
	runtimeJobs := 0
	for i := range jobs.Items {
		if jobs.Items[i].Spec.Template.Spec.ServiceAccountName != kernelCachePrefetchServiceAccount {
			t.Fatalf("unexpected Job ServiceAccountName: %q", jobs.Items[i].Spec.Template.Spec.ServiceAccountName)
		}
		if jobs.Items[i].Labels[runtimeImagePrefetchJobLabel] == "true" {
			runtimeJobs++
			if jobs.Items[i].Spec.ActiveDeadlineSeconds == nil || *jobs.Items[i].Spec.ActiveDeadlineSeconds != runtimeImagePrefetchActiveDeadlineSeconds {
				t.Fatalf("unexpected runtime image prefetch deadline: %#v", jobs.Items[i].Spec.ActiveDeadlineSeconds)
			}
		} else if jobs.Items[i].Spec.ActiveDeadlineSeconds != nil {
			t.Fatalf("artifact prefetch Job must not have a deadline: %#v", jobs.Items[i].Spec.ActiveDeadlineSeconds)
		}
	}
	if runtimeJobs != 1 {
		t.Fatalf("expected one runtime image prefetch Job, got %d", runtimeJobs)
	}
}

func TestKernelCacheReconcilerAggregatesStatusDespiteRuntimePrefetchFailure(t *testing.T) {
	for _, ready := range []bool{true, false} {
		for _, operation := range []string{"deleting", "get", "create", "delete"} {
			stateName := "Preparing"
			if ready {
				stateName = "Ready"
			}
			t.Run(stateName+"/"+operation, func(t *testing.T) {
				scheme := runtime.NewScheme()
				if err := v1alpha1.AddToScheme(scheme); err != nil {
					t.Fatal(err)
				}
				if err := corev1.AddToScheme(scheme); err != nil {
					t.Fatal(err)
				}
				if err := rbacv1.AddToScheme(scheme); err != nil {
					t.Fatal(err)
				}
				if err := batchv1.AddToScheme(scheme); err != nil {
					t.Fatal(err)
				}

				runtimeImage := "registry.example/vllm@sha256:" + strings.Repeat("b", 64)
				cache := &v1alpha1.KernelCache{
					ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"},
					Spec: v1alpha1.KernelCacheSpec{
						Artifact: v1alpha1.KernelCacheArtifact{
							ImageReference: "registry.example/cache@sha256:" + strings.Repeat("a", 64),
							Identity:       v1alpha1.KernelCacheIdentity{Factors: map[string]string{"runtimeImage": runtimeImage}},
						},
						NodeGroupRef: &corev1.LocalObjectReference{Name: "gpu"},
					},
				}
				group := &v1alpha1.KernelCacheNodeGroup{
					ObjectMeta: metav1.ObjectMeta{Name: "gpu"},
					Spec:       v1alpha1.KernelCacheNodeGroupSpec{NodeSelector: map[string]string{"role": "gpu"}},
				}
				node := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{Name: "node-a", UID: "node-uid", Labels: map[string]string{"role": "gpu", "kubernetes.io/hostname": "node-a"}},
					Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
				}
				kernelCacheNode := &v1alpha1.KernelCacheNode{ObjectMeta: metav1.ObjectMeta{Name: node.Name}, Status: v1alpha1.KernelCacheNodeStatus{CacheStatus: map[string]v1alpha1.KernelCacheNodeCacheInfo{
					"team/cache": {State: v1alpha1.KernelCacheNodePreparationStateReady},
				}}}
				if !ready {
					kernelCacheNode.Status.CacheStatus["team/cache"] = v1alpha1.KernelCacheNodeCacheInfo{State: v1alpha1.KernelCacheNodePreparationStatePending}
				}
				configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace}, Data: map[string]string{
					"kernelcache": `{"enabled":true,"jobNamespace":"jobs","prefetchImage":"example/prefetch:latest","runtimeImagePrefetch":{"enabled":true},"artifactSecurity":{"mode":"none"}}`,
				}}
				jobNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "jobs"}}
				deletionTime := metav1.Now()
				deletingJob := buildImagePrefetchJob(imagePrefetchJobOptions{
					name: runtimeImagePrefetchJobName(runtimeImage, node, nil), namespace: "jobs",
					containerName: "runtime-image-prefetch", helperImage: "example/prefetch:latest",
					imageReference: runtimeImage, volumeName: runtimeImagePrefetchVolumeName,
					mountPath: runtimeImagePrefetchMountPath, node: node,
				})
				deletingJob.DeletionTimestamp = &deletionTime
				deletingJob.Finalizers = []string{"test.kserve.io/prefetch-job"}
				apiErr := errors.New("runtime prefetch API unavailable")
				runtimeJobName := deletingJob.Name
				builder := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cache).WithObjects(cache, group, node, kernelCacheNode, configMap, jobNamespace)
				if operation == "deleting" {
					builder.WithObjects(deletingJob)
				}
				if operation == "delete" {
					deletingJob.DeletionTimestamp = nil
					deletingJob.Finalizers = nil
					deletingJob.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
					builder.WithObjects(deletingJob)
				}
				k8sClient := builder.WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if _, ok := obj.(*batchv1.Job); ok && key.Name == runtimeJobName && operation == "get" {
							return apiErr
						}
						return c.Get(ctx, key, obj, opts...)
					},
					Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if _, ok := obj.(*batchv1.Job); ok && obj.GetName() == runtimeJobName && operation == "create" {
							return apiErr
						}
						return c.Create(ctx, obj, opts...)
					},
					Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
						if _, ok := obj.(*batchv1.Job); ok && obj.GetName() == runtimeJobName && operation == "delete" {
							return apiErr
						}
						return c.Delete(ctx, obj, opts...)
					},
				}).Build()
				reconciler := &KernelCacheReconciler{Client: k8sClient}

				result, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cache)})
				if operation == "deleting" {
					if err != nil || result.RequeueAfter != runtimeImagePrefetchRequeueDelay {
						t.Fatalf("expected deletion requeue without error, got %#v, %v", result, err)
					}
				} else if !errors.Is(err, apiErr) || result.RequeueAfter != 0 {
					t.Fatalf("expected API error for rate-limited retry, got %#v, %v", result, err)
				}
				updated := &v1alpha1.KernelCache{}
				if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cache), updated); err != nil {
					t.Fatal(err)
				}
				if string(updated.Status.State) != stateName {
					t.Fatalf("expected artifact status %s, got %#v", stateName, updated.Status)
				}
				if updated.Status.Counts == nil || updated.Status.Counts.NodeCount != 1 ||
					(ready && updated.Status.Counts.NodesReady != 1) ||
					(!ready && updated.Status.Counts.NodesPreparing != 1) {
					t.Fatalf("unexpected artifact counts: %#v", updated.Status.Counts)
				}
			})
		}
	}
}

func TestReconcileArtifactVerificationBlocksUnavailableTrustBundle(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{Artifact: v1alpha1.KernelCacheArtifact{
			ImageReference: "registry.example.com/cache@sha256:" + strings.Repeat("a", 64),
		}},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cache).WithStatusSubresource(cache).Build()
	reconciler := &KernelCacheReconciler{Client: k8sClient}
	config := &v1beta1.KernelCacheConfig{ArtifactSecurity: v1beta1.KernelCacheArtifactSecurityConfig{
		Mode:          string(kernelcachetypes.ModeCert),
		FailurePolicy: string(kernelcachetypes.FailurePolicyReject),
		Cert: v1beta1.KernelCacheArtifactCertConfig{
			TrustBundle:   "kserve/kernel-cache-ca",
			SubjectRegexp: "kernel-cache-signer",
		},
	}}

	verified, err := reconciler.reconcileArtifactVerification(t.Context(), cache, config)
	if err == nil || verified {
		t.Fatal("expected unavailable trust bundle to block verification")
	}
	updated := &v1alpha1.KernelCache{}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cache), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Verification == nil || updated.Status.Verification.State != v1alpha1.KernelCacheArtifactSecurityStateFailed {
		t.Fatalf("expected failed verification status, got %#v", updated.Status.Verification)
	}
}

func TestReconcileArtifactVerificationClearsStaleSuccessWhenRegistryIsUnavailable(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ca := securityfixture.NewCA(t)
	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{Artifact: v1alpha1.KernelCacheArtifact{
			ImageReference: "registry.example.com/cache@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		}},
		Status: v1alpha1.KernelCacheStatus{Verification: &v1alpha1.KernelCacheVerificationStatus{
			Mode:     string(kernelcachetypes.ModeCert),
			State:    v1alpha1.KernelCacheArtifactSecurityStateSucceeded,
			Verified: true,
		}},
	}
	trustBundle := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kernel-cache-ca", Namespace: "kserve"},
		Data:       map[string][]byte{"ca.crt": ca.CertPEM},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cache, trustBundle).WithStatusSubresource(cache).Build()
	reconciler := &KernelCacheReconciler{Client: k8sClient}
	config := &v1beta1.KernelCacheConfig{
		ArtifactSecurity: v1beta1.KernelCacheArtifactSecurityConfig{
			Mode:          string(kernelcachetypes.ModeCert),
			FailurePolicy: string(kernelcachetypes.FailurePolicyReject),
			Cert: v1beta1.KernelCacheArtifactCertConfig{
				TrustBundle:   "kserve/kernel-cache-ca",
				SubjectRegexp: "kernel-cache-signer",
			},
		},
		Registry: v1beta1.KernelCacheRegistryConfig{
			CAConfigMapRef: &v1beta1.KernelCacheConfigMapKeyRef{Name: "missing-registry-ca", Key: "ca.crt"},
		},
	}

	verified, err := reconciler.reconcileArtifactVerification(t.Context(), cache, config)
	if err == nil || verified {
		t.Fatal("expected unavailable registry access to block verification")
	}
	updated := &v1alpha1.KernelCache{}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cache), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Verification == nil || updated.Status.Verification.State != v1alpha1.KernelCacheArtifactSecurityStateFailed || updated.Status.Verification.Reason != "RegistryUnavailable" {
		t.Fatalf("expected registry failure status, got %#v", updated.Status.Verification)
	}
}

func TestAggregateKernelCacheNodeStatuses(t *testing.T) {
	kernelCache := &v1alpha1.KernelCache{ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"}}
	kernelCacheNodes := &v1alpha1.KernelCacheNodeList{Items: []v1alpha1.KernelCacheNode{
		{ObjectMeta: metav1.ObjectMeta{Name: "ready"}, Status: v1alpha1.KernelCacheNodeStatus{CacheStatus: map[string]v1alpha1.KernelCacheNodeCacheInfo{
			"team/cache": {State: v1alpha1.KernelCacheNodePreparationStateReady},
		}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "preparing"}, Status: v1alpha1.KernelCacheNodeStatus{CacheStatus: map[string]v1alpha1.KernelCacheNodeCacheInfo{
			"team/cache": {State: v1alpha1.KernelCacheNodePreparationStatePulling},
		}}},
	}}
	aggregate := aggregateKernelCacheNodeStatuses(kernelCache, []string{"ready", "preparing"}, kernelCacheNodes)
	if aggregate.State != v1alpha1.KernelCacheStatePreparing || aggregate.NodesReady != 1 || aggregate.NodesPreparing != 1 {
		t.Fatalf("unexpected aggregate: %#v", aggregate)
	}
}

func TestKernelCacheNodeGroupNameUsesDefault(t *testing.T) {
	cache := &v1alpha1.KernelCache{}
	if got := kernelCacheNodeGroupName(cache, "default-group"); got != "default-group" {
		t.Fatalf("expected default group, got %q", got)
	}
	cache.Spec.NodeGroupRef = &corev1.LocalObjectReference{Name: "explicit-group"}
	if got := kernelCacheNodeGroupName(cache, "default-group"); got != "explicit-group" {
		t.Fatalf("expected explicit group, got %q", got)
	}
}

func TestKernelCacheReconcilerMarksExtractReadyWithoutNodePreparation(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := rbacv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			MountType: v1alpha1.KernelCacheMountTypeExtract,
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example/cache@sha256:" + strings.Repeat("a", 64),
				Identity: v1alpha1.KernelCacheIdentity{Factors: map[string]string{
					"runtimeImage": "registry.example/vllm@sha256:" + strings.Repeat("b", 64),
				}},
			},
		},
	}
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace}, Data: map[string]string{
		"kernelcache": `{"enabled":true,"jobNamespace":"jobs","prefetchImage":"example/prefetch:latest","artifactSecurity":{"mode":"none"}}`,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cache).WithObjects(cache, configMap).Build()
	reconciler := &KernelCacheReconciler{Client: k8sClient}

	if _, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cache)}); err != nil {
		t.Fatal(err)
	}

	updated := &v1alpha1.KernelCache{}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cache), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.State != v1alpha1.KernelCacheStateReady || updated.Status.MountType != v1alpha1.KernelCacheMountTypeExtract {
		t.Fatalf("unexpected KernelCache status: %#v", updated.Status)
	}
	if updated.Status.Counts == nil || updated.Status.Counts.NodeCount != 0 || updated.Status.Counts.NodesReady != 0 {
		t.Fatalf("unexpected KernelCache counts: %#v", updated.Status.Counts)
	}
	ready := false
	for _, condition := range updated.Status.Conditions {
		if condition.Type == kernelCacheReadyConditionType && condition.Status == metav1.ConditionTrue && condition.Reason == reasonCacheReady {
			ready = true
		}
	}
	if !ready {
		t.Fatalf("expected Ready condition, got %#v", updated.Status.Conditions)
	}

	jobs := &batchv1.JobList{}
	if err := k8sClient.List(t.Context(), jobs); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("expected no prefetch Jobs, got %d", len(jobs.Items))
	}
}

func TestKernelCacheReconcilerVerifiesExtractCacheBeforeReady(t *testing.T) {
	for _, tc := range []struct {
		name         string
		trusted      bool
		wantState    v1alpha1.KernelCacheState
		wantReason   string
		wantVerified v1alpha1.KernelCacheArtifactSecurityState
	}{
		{name: "trusted signature", trusted: true, wantState: v1alpha1.KernelCacheStateReady, wantReason: reasonCacheReady, wantVerified: v1alpha1.KernelCacheArtifactSecurityStateSucceeded},
		{name: "untrusted signature", trusted: false, wantState: v1alpha1.KernelCacheStateError, wantReason: reasonVerificationFailed, wantVerified: v1alpha1.KernelCacheArtifactSecurityStateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			if err := v1alpha1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			if err := batchv1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}

			trustedCA := securityfixture.NewCA(t)
			signingCA := trustedCA
			if !tc.trusted {
				signingCA = securityfixture.NewCA(t, securityfixture.WithCACommonName("kserve-kernelcache-untrusted-test-ca"))
			}
			leafKey, leafPEM := signingCA.IssueLeaf(t)
			host := securityfixture.StartRegistry(t)
			ref, digest := securityfixture.PushImage(t, host, "kc/extract")
			securityfixture.Sign(t, ref, digest, leafKey, leafPEM, signingCA.CertPEM)

			cache := &v1alpha1.KernelCache{
				ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"},
				Spec: v1alpha1.KernelCacheSpec{
					MountType: v1alpha1.KernelCacheMountTypeExtract,
					Artifact: v1alpha1.KernelCacheArtifact{
						ImageReference: host + "/kc/extract@" + digest,
						Identity: v1alpha1.KernelCacheIdentity{Factors: map[string]string{
							"runtimeImage": "registry.example/vllm@sha256:" + strings.Repeat("b", 64),
						}},
					},
				},
			}
			trustBundle := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "kernel-cache-ca", Namespace: "kserve"},
				Data:       map[string][]byte{"ca.crt": trustedCA.CertPEM},
			}
			configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace}, Data: map[string]string{
				"kernelcache": `{"enabled":true,"jobNamespace":"jobs","prefetchImage":"example/prefetch:latest","artifactSecurity":{"mode":"cert","cert":{"signingProfileRef":"kserve/kernel-cache-signer","trustBundle":"kserve/kernel-cache-ca","subjectRegexp":"^spiffe://kserve-test/.*$"}}}`,
			}}
			k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cache).WithObjects(cache, trustBundle, configMap).Build()
			reconciler := &KernelCacheReconciler{Client: k8sClient}

			if _, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cache)}); err != nil {
				t.Fatal(err)
			}

			updated := &v1alpha1.KernelCache{}
			if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cache), updated); err != nil {
				t.Fatal(err)
			}
			if updated.Status.State != tc.wantState || updated.Status.MountType != v1alpha1.KernelCacheMountTypeExtract {
				t.Fatalf("unexpected KernelCache status: %#v", updated.Status)
			}
			if updated.Status.Verification == nil || updated.Status.Verification.State != tc.wantVerified || updated.Status.Verification.Verified != tc.trusted {
				t.Fatalf("unexpected verification status: %#v", updated.Status.Verification)
			}
			foundReason := false
			for _, condition := range updated.Status.Conditions {
				if condition.Type == kernelCacheReadyConditionType && condition.Reason == tc.wantReason {
					foundReason = true
				}
			}
			if !foundReason {
				t.Fatalf("expected Ready condition reason %q, got %#v", tc.wantReason, updated.Status.Conditions)
			}

			jobs := &batchv1.JobList{}
			if err := k8sClient.List(t.Context(), jobs); err != nil {
				t.Fatal(err)
			}
			if len(jobs.Items) != 0 {
				t.Fatalf("expected no prefetch Jobs, got %d", len(jobs.Items))
			}
		})
	}
}

func TestKernelCacheReconcilerRejectsUnknownMountType(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			MountType: "hostPath",
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example/cache@sha256:" + strings.Repeat("a", 64),
			},
		},
	}
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace}, Data: map[string]string{
		"kernelcache": `{"enabled":true,"artifactSecurity":{"mode":"none"}}`,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cache).WithObjects(cache, configMap).Build()
	reconciler := &KernelCacheReconciler{Client: k8sClient}

	if _, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cache)}); err != nil {
		t.Fatal(err)
	}

	updated := &v1alpha1.KernelCache{}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cache), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.State != v1alpha1.KernelCacheStateError || updated.Status.MountType != "hostPath" {
		t.Fatalf("unexpected KernelCache status: %#v", updated.Status)
	}
}

func TestKernelCacheReconcilerRejectsExtractWithMultipleOCIPaths(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			MountType: v1alpha1.KernelCacheMountTypeExtract,
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example/cache@sha256:" + strings.Repeat("a", 64),
				CachePaths: []v1alpha1.KernelCachePath{
					{ContainerPath: "/cache/vllm", OCIPath: "io.vllm.cache"},
					{ContainerPath: "/cache/triton", OCIPath: "io.triton.cache"},
				},
				Identity: v1alpha1.KernelCacheIdentity{Factors: map[string]string{
					"runtimeImage": "registry.example/vllm@sha256:" + strings.Repeat("b", 64),
				}},
			},
		},
	}
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace}, Data: map[string]string{
		"kernelcache": `{"enabled":true,"jobNamespace":"jobs","prefetchImage":"example/prefetch:latest","artifactSecurity":{"mode":"none"}}`,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cache).WithObjects(cache, configMap).Build()
	reconciler := &KernelCacheReconciler{Client: k8sClient}

	if _, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cache)}); err != nil {
		t.Fatal(err)
	}

	updated := &v1alpha1.KernelCache{}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cache), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.State != v1alpha1.KernelCacheStateError {
		t.Fatalf("expected Error state, got %#v", updated.Status)
	}
	found := false
	for _, condition := range updated.Status.Conditions {
		if condition.Reason == reasonConfigError && strings.Contains(condition.Message, "single ociPath") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected ConfigError condition naming the ociPath limit, got %#v", updated.Status.Conditions)
	}
}

func TestKernelCacheReconcilerRejectsExtractWithServiceAccountTokenRegistry(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "team"},
		Spec: v1alpha1.KernelCacheSpec{
			MountType: v1alpha1.KernelCacheMountTypeExtract,
			Artifact: v1alpha1.KernelCacheArtifact{
				ImageReference: "registry.example:5000/cache@sha256:" + strings.Repeat("a", 64),
				Identity: v1alpha1.KernelCacheIdentity{Factors: map[string]string{
					"runtimeImage": "registry.example/vllm@sha256:" + strings.Repeat("b", 64),
				}},
			},
		},
	}
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace}, Data: map[string]string{
		"kernelcache": `{"enabled":true,"jobNamespace":"jobs","prefetchImage":"example/prefetch:latest","artifactSecurity":{"mode":"none"},` +
			`"registry":{"endpoint":"registry.example:5000","auth":{"type":"serviceAccountToken",` +
			`"pushRoleRef":{"kind":"ClusterRole","name":"registry-pusher"},"pullRoleRef":{"kind":"ClusterRole","name":"registry-puller"}}}}`,
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cache).WithObjects(cache, configMap).Build()
	reconciler := &KernelCacheReconciler{Client: k8sClient}

	if _, err := reconciler.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cache)}); err != nil {
		t.Fatal(err)
	}

	updated := &v1alpha1.KernelCache{}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cache), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.State != v1alpha1.KernelCacheStateError || updated.Status.MountType != v1alpha1.KernelCacheMountTypeExtract {
		t.Fatalf("expected Error state for extract mount type, got %#v", updated.Status)
	}
	found := false
	for _, condition := range updated.Status.Conditions {
		if condition.Reason == reasonConfigError && strings.Contains(condition.Message, "serviceAccountToken") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected ConfigError condition naming serviceAccountToken, got %#v", updated.Status.Conditions)
	}

	jobs := &batchv1.JobList{}
	if err := k8sClient.List(t.Context(), jobs); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("expected no prefetch Jobs, got %d", len(jobs.Items))
	}
}
