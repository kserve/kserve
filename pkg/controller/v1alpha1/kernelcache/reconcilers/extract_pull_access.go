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
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	kernelcacheconfig "github.com/kserve/kserve/pkg/kernelcache/config"
	"github.com/kserve/kserve/pkg/kernelcache/registryauth"
	"github.com/kserve/kserve/pkg/kernelcache/reporter"
)

const (
	extractPullRefreshInterval = time.Minute
	extractPullRetryDelay      = 10 * time.Second
	// extractPullRefreshFraction refreshes a pull token once this fraction of
	// its lifetime has elapsed, so the extractor still finds a valid token if
	// the Pod waits to be scheduled.
	extractPullRefreshFraction = 2
)

// KernelCacheExtractPullAccessReconciler mints and refreshes the Pod-scoped
// pull access Secret that the webhook mounts into the extractor init container
// of extract consumer Pods. The Secret is owned by the Pod, so Kubernetes
// garbage collection removes it with the Pod; the reconciler also removes it
// when it sees the Pod terminating or already gone.
type KernelCacheExtractPullAccessReconciler struct {
	client.Client
	Clientset              kubernetes.Interface
	Reader                 client.Reader
	OperatorNamespace      string
	OperatorServiceAccount string
}

func (r *KernelCacheExtractPullAccessReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pod := &corev1.Pod{}
	if err := r.reader().Get(ctx, req.NamespacedName, pod); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, registryauth.RevokeExtractPull(ctx, r.Client, req.Namespace, req.Name, "")
		}
		return ctrl.Result{}, err
	}
	if !isExtractPullPod(pod) {
		return ctrl.Result{}, nil
	}
	if pod.DeletionTimestamp != nil {
		return ctrl.Result{}, registryauth.RevokeExtractPull(ctx, r.Client, pod.Namespace, pod.Name, pod.UID)
	}

	cfg, err := kernelcacheconfig.Load(ctx, r.reader())
	if err != nil {
		return ctrl.Result{}, err
	}
	if !cfg.Enabled || cfg.Registry.Auth.Type != v1beta1.KernelCacheRegistryAuthTypeServiceAccountToken {
		// Without token auth the extractor pulls anonymously or with node
		// credentials, so no pull access Secret is needed.
		return ctrl.Result{}, registryauth.RevokeExtractPull(ctx, r.Client, pod.Namespace, pod.Name, pod.UID)
	}
	if r.Clientset == nil {
		return ctrl.Result{}, errors.New("kernelcache extract pull access requires a Kubernetes clientset")
	}
	if err := r.ensureExtractPullIdentity(ctx, pod.Namespace, cfg.Registry); err != nil {
		return ctrl.Result{RequeueAfter: extractPullRetryDelay}, fmt.Errorf("ensure extract pull identity: %w", err)
	}
	if _, err := (&registryauth.Credentials{Client: r.Clientset}).IssueForExtractPod(ctx, pod, cfg.Registry, extractPullRefreshBefore(cfg.Registry)); err != nil {
		if apierrors.IsNotFound(err) || apierrors.IsGone(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{RequeueAfter: extractPullRetryDelay}, fmt.Errorf("issue extract pull access: %w", err)
	}
	// Re-check well before the token expires so a Pod that waits for a node
	// still finds a valid pull token when its extractor starts.
	return ctrl.Result{RequeueAfter: extractPullRefreshBefore(cfg.Registry)}, nil
}

func (r *KernelCacheExtractPullAccessReconciler) reader() client.Reader {
	if r.Reader != nil {
		return r.Reader
	}
	return r.Client
}

func isExtractPullPod(pod *corev1.Pod) bool {
	return pod != nil && pod.Annotations[registryauth.AccessSecretAnnotation] != "" &&
		findInitContainer(pod.Spec.InitContainers, "kernel-cache-extractor")
}

func findInitContainer(containers []corev1.Container, name string) bool {
	for _, container := range containers {
		if container.Name == name {
			return true
		}
	}
	return false
}

func extractPullTokenTTL(cfg v1beta1.KernelCacheRegistryConfig) time.Duration {
	ttl := cfg.Auth.TokenTTLSeconds
	if ttl == 0 {
		ttl = v1beta1.DefaultKernelCacheRegistryTokenTTLSeconds
	}
	return time.Duration(ttl) * time.Second
}

func extractPullRefreshBefore(cfg v1beta1.KernelCacheRegistryConfig) time.Duration {
	return extractPullTokenTTL(cfg) / extractPullRefreshFraction
}

// ensureExtractPullIdentity creates the namespace pull ServiceAccount, binds it
// to the configured pull RoleRef, and grants the controller permission to
// request tokens for it in the workload namespace.
func (r *KernelCacheExtractPullAccessReconciler) ensureExtractPullIdentity(ctx context.Context, namespace string, cfg v1beta1.KernelCacheRegistryConfig) error {
	if cfg.Auth.PullRoleRef == nil {
		return errors.New("registry pull RoleRef is required for serviceAccountToken authentication")
	}
	if r.OperatorServiceAccount == "" || r.OperatorNamespace == "" {
		return errors.New("kernelcache extract pull access requires operator identity")
	}
	automount := false
	serviceAccount := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      registryauth.ExtractPullServiceAccountName,
			Namespace: namespace,
			Labels:    map[string]string{registryauth.ManagedLabel: "true", registryauth.ExtractPullLabel: "true"},
		},
		AutomountServiceAccountToken: &automount,
	}
	if err := r.ensureExtractPullServiceAccount(ctx, serviceAccount); err != nil {
		return err
	}
	pullBinding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      registryauth.ExtractPullRoleBindingName,
			Namespace: namespace,
			Labels:    map[string]string{registryauth.ManagedLabel: "true", registryauth.ExtractPullLabel: "true"},
		},
		RoleRef: kernelCacheRegistryRoleRef(cfg.Auth.PullRoleRef),
		Subjects: []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      registryauth.ExtractPullServiceAccountName,
			Namespace: namespace,
		}},
	}
	if err := r.ensureExtractPullRoleBinding(ctx, pullBinding); err != nil {
		return err
	}
	tokenRequester := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      registryauth.ExtractPullTokenRequesterBindingName,
			Namespace: namespace,
			Labels:    map[string]string{reporter.TokenRequesterManagedLabel: "true", registryauth.ExtractPullLabel: "true"},
		},
		RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: reporter.TokenRequesterRole},
		Subjects: []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      r.OperatorServiceAccount,
			Namespace: r.OperatorNamespace,
		}},
	}
	return r.ensureExtractPullRoleBinding(ctx, tokenRequester)
}

func (r *KernelCacheExtractPullAccessReconciler) ensureExtractPullServiceAccount(ctx context.Context, desired *corev1.ServiceAccount) error {
	current := &corev1.ServiceAccount{}
	err := r.reader().Get(ctx, client.ObjectKeyFromObject(desired), current)
	if apierrors.IsNotFound(err) {
		if err := r.Create(ctx, desired); err == nil || apierrors.IsAlreadyExists(err) {
			return nil
		} else {
			return err
		}
	}
	if err != nil {
		return err
	}
	if current.Labels[registryauth.ExtractPullLabel] != "true" {
		return fmt.Errorf("reserved ServiceAccount %s/%s already exists and is not managed by kernelcache extract pull access", desired.Namespace, desired.Name)
	}
	return nil
}

// ensureExtractPullRoleBinding creates the binding or replaces a managed one
// whose RoleRef changed. RoleRef is immutable, so a changed reference deletes
// and recreates the binding.
func (r *KernelCacheExtractPullAccessReconciler) ensureExtractPullRoleBinding(ctx context.Context, desired *rbacv1.RoleBinding) error {
	current := &rbacv1.RoleBinding{}
	err := r.reader().Get(ctx, client.ObjectKeyFromObject(desired), current)
	if apierrors.IsNotFound(err) {
		if err := r.Create(ctx, desired); err == nil || apierrors.IsAlreadyExists(err) {
			return nil
		} else {
			return err
		}
	}
	if err != nil {
		return err
	}
	if current.Labels[registryauth.ExtractPullLabel] != "true" {
		return fmt.Errorf("reserved RoleBinding %s/%s already exists and is not managed by kernelcache extract pull access", desired.Namespace, desired.Name)
	}
	if current.RoleRef != desired.RoleRef {
		if err := r.Delete(ctx, current, client.Preconditions{UID: &current.UID, ResourceVersion: &current.ResourceVersion}); err != nil {
			return client.IgnoreNotFound(err)
		}
		return r.Create(ctx, desired)
	}
	if len(current.Subjects) == len(desired.Subjects) {
		same := true
		for i := range desired.Subjects {
			if current.Subjects[i] != desired.Subjects[i] {
				same = false
			}
		}
		if same {
			return nil
		}
	}
	base := current.DeepCopy()
	current.Subjects = desired.Subjects
	return r.Patch(ctx, current, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

func (r *KernelCacheExtractPullAccessReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Reader == nil {
		r.Reader = mgr.GetAPIReader()
	}
	extractPodPredicate := predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			pod, ok := e.Object.(*corev1.Pod)
			return ok && isExtractPullPod(pod)
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			pod, ok := e.ObjectNew.(*corev1.Pod)
			return ok && isExtractPullPod(pod)
		},
		DeleteFunc: func(e event.DeleteEvent) bool {
			pod, ok := e.Object.(*corev1.Pod)
			return ok && isExtractPullPod(pod)
		},
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("kernelcache-extract-pull-access").
		For(&corev1.Pod{}, builder.WithPredicates(extractPodPredicate)).
		Complete(r)
}
