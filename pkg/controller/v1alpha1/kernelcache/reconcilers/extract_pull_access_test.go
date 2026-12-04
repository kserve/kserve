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
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	controllerfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/kernelcache/registryauth"
)

const extractPullTestSecret = "mcv-registry-consumer"

func extractPullTestConfigMap(authType string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace},
		Data: map[string]string{
			"kernelcache": `{"enabled":true,"registry":{"endpoint":"registry.example:5000","auth":{"type":"` + authType + `",` +
				`"pushRoleRef":{"kind":"ClusterRole","name":"registry-pusher"},"pullRoleRef":{"kind":"ClusterRole","name":"registry-puller"}}}}`,
		},
	}
}

func extractPullTestPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "consumer", Namespace: "team", UID: types.UID("consumer-uid"),
			Annotations: map[string]string{registryauth.AccessSecretAnnotation: extractPullTestSecret},
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "kernel-cache-extractor"}},
			Containers:     []corev1.Container{{Name: constants.InferenceServiceContainerName}},
		},
	}
}

func extractPullTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, addToScheme := range []func(*runtime.Scheme) error{corev1.AddToScheme, rbacv1.AddToScheme} {
		if err := addToScheme(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return scheme
}

func extractPullTokenReactor(t *testing.T, pod *corev1.Pod, bound *int) clienttesting.ReactionFunc {
	return func(action clienttesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "token" {
			return false, nil, nil
		}
		req := action.(clienttesting.CreateAction).GetObject().(*authenticationv1.TokenRequest)
		if action.(clienttesting.CreateActionImpl).Name != registryauth.ExtractPullServiceAccountName {
			t.Errorf("token requested for %q", action.(clienttesting.CreateActionImpl).Name)
		}
		if req.Spec.BoundObjectRef == nil || req.Spec.BoundObjectRef.Kind != "Pod" || req.Spec.BoundObjectRef.UID != pod.UID {
			t.Errorf("token is not bound to the extract Pod: %#v", req.Spec.BoundObjectRef)
		}
		if req.Spec.ExpirationSeconds == nil || *req.Spec.ExpirationSeconds != 600 {
			t.Errorf("unexpected token ttl: %v", req.Spec.ExpirationSeconds)
		}
		*bound++
		return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{
			Token: "pull-token", ExpirationTimestamp: metav1.NewTime(time.Now().Add(10 * time.Minute)),
		}}, nil
	}
}

func TestExtractPullAccessReconcilerCreatesPodScopedSecretAndIdentity(t *testing.T) {
	scheme := extractPullTestScheme(t)
	pod := extractPullTestPod()
	configMap := extractPullTestConfigMap("serviceAccountToken")
	k8sClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(pod, configMap).Build()
	clientset := fake.NewSimpleClientset(pod.DeepCopy())
	clientset.PrependReactor("create", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		action.(clienttesting.CreateAction).GetObject().(*corev1.Secret).UID = types.UID("extract-secret-uid")
		return false, nil, nil
	})
	tokens := 0
	clientset.PrependReactor("create", "serviceaccounts", extractPullTokenReactor(t, pod, &tokens))
	reconciler := &KernelCacheExtractPullAccessReconciler{
		Client: k8sClient, Clientset: clientset,
		OperatorNamespace: constants.KServeNamespace, OperatorServiceAccount: "kserve-localmodel-controller-manager",
	}

	result, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pod)})
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != 5*time.Minute {
		t.Fatalf("expected requeue after half the 600s ttl, got %s", result.RequeueAfter)
	}
	if tokens != 1 {
		t.Fatalf("expected one Pod-bound token request, got %d", tokens)
	}

	secret, err := clientset.CoreV1().Secrets(pod.Namespace).Get(t.Context(), extractPullTestSecret, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	owner := metav1.GetControllerOf(secret)
	if owner == nil || owner.Kind != "Pod" || owner.UID != pod.UID || owner.Name != pod.Name {
		t.Fatalf("access Secret is not owned by the extract Pod: %#v", secret.OwnerReferences)
	}
	if secret.Labels[registryauth.ExtractPullLabel] != "true" {
		t.Fatalf("access Secret is missing the extract pull label: %#v", secret.Labels)
	}

	serviceAccount := &corev1.ServiceAccount{}
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: "team", Name: registryauth.ExtractPullServiceAccountName}, serviceAccount); err != nil {
		t.Fatal(err)
	}
	pullBinding := &rbacv1.RoleBinding{}
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: "team", Name: registryauth.ExtractPullRoleBindingName}, pullBinding); err != nil {
		t.Fatal(err)
	}
	if pullBinding.RoleRef.Name != "registry-puller" || len(pullBinding.Subjects) != 1 ||
		pullBinding.Subjects[0].Name != registryauth.ExtractPullServiceAccountName || pullBinding.Subjects[0].Namespace != "team" {
		t.Fatalf("unexpected extract pull RoleBinding: %#v", pullBinding)
	}
	tokenRequester := &rbacv1.RoleBinding{}
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: "team", Name: registryauth.ExtractPullTokenRequesterBindingName}, tokenRequester); err != nil {
		t.Fatal(err)
	}
	if tokenRequester.RoleRef.Name != "kserve-kernelcache-token-requester" {
		t.Fatalf("unexpected token requester RoleBinding: %#v", tokenRequester)
	}
}

func extractPullOwnedSecret(pod *corev1.Pod) *corev1.Secret {
	owner := metav1.NewControllerRef(pod, corev1.SchemeGroupVersion.WithKind("Pod"))
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: extractPullTestSecret, Namespace: pod.Namespace,
		Labels:          map[string]string{registryauth.ManagedLabel: "true", registryauth.ExtractPullLabel: "true"},
		OwnerReferences: []metav1.OwnerReference{*owner},
	}}
}

func TestExtractPullAccessReconcilerRemovesSecretWhenPodIsGone(t *testing.T) {
	scheme := extractPullTestScheme(t)
	pod := extractPullTestPod()
	secret := extractPullOwnedSecret(pod)
	k8sClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, extractPullTestConfigMap("serviceAccountToken")).Build()
	reconciler := &KernelCacheExtractPullAccessReconciler{Client: k8sClient}

	if _, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pod)}); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(secret), &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected access Secret to be removed after Pod deletion, got %v", err)
	}
}

func TestExtractPullAccessReconcilerRemovesSecretWhenPodIsTerminating(t *testing.T) {
	scheme := extractPullTestScheme(t)
	pod := extractPullTestPod()
	now := metav1.Now()
	pod.DeletionTimestamp = &now
	pod.Finalizers = []string{"example.com/hold"}
	secret := extractPullOwnedSecret(pod)
	k8sClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(pod, secret, extractPullTestConfigMap("serviceAccountToken")).Build()
	reconciler := &KernelCacheExtractPullAccessReconciler{Client: k8sClient}

	if _, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pod)}); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(secret), &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected access Secret to be removed for a terminating Pod, got %v", err)
	}
}

func TestExtractPullAccessReconcilerIgnoresCapturePods(t *testing.T) {
	scheme := extractPullTestScheme(t)
	pod := extractPullTestPod()
	pod.Spec.InitContainers = nil
	pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: "mcv"})
	secret := extractPullOwnedSecret(pod)
	secret.Labels = map[string]string{registryauth.ManagedLabel: "true"}
	k8sClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(pod, extractPullTestConfigMap("serviceAccountToken")).Build()
	reconciler := &KernelCacheExtractPullAccessReconciler{Client: k8sClient}

	if isExtractPullPod(pod) {
		t.Fatal("capture Pod must not be treated as an extract pull Pod")
	}
	if _, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pod)}); err != nil {
		t.Fatal(err)
	}
	serviceAccounts := &corev1.ServiceAccountList{}
	if err := k8sClient.List(t.Context(), serviceAccounts); err != nil {
		t.Fatal(err)
	}
	if len(serviceAccounts.Items) != 0 {
		t.Fatalf("expected no extract pull identity for a capture Pod, got %d ServiceAccounts", len(serviceAccounts.Items))
	}
}
