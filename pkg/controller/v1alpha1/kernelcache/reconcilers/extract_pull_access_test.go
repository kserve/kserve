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

	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	knservingv1 "knative.dev/serving/pkg/apis/serving/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	controllerfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/kernelcache/registryauth"
)

const extractPullTestAccessName = "mcv-registry-consumer"

func extractPullTestConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: constants.InferenceServiceConfigMapName, Namespace: constants.KServeNamespace},
		Data: map[string]string{
			"kernelcache": `{"enabled":true,"registry":{"endpoint":"registry.example:5000","auth":{"type":"serviceAccountToken",` +
				`"pushRoleRef":{"kind":"ClusterRole","name":"registry-pusher"},"pullRoleRef":{"kind":"ClusterRole","name":"registry-puller"}}}}`,
		},
	}
}

func extractPullTestPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "consumer", Namespace: "team", UID: types.UID("consumer-uid"),
			Annotations: map[string]string{
				registryauth.AccessSecretAnnotation:     extractPullTestAccessName,
				constants.KernelCacheUsageAnnotationKey: "team/consumer-cache",
			},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(
				&metav1.ObjectMeta{Name: "consumer-predictor-abc", UID: "rs-uid"}, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "kernel-cache-extractor"}},
			Containers:     []corev1.Container{{Name: constants.InferenceServiceContainerName}},
		},
	}
}

// extractPullTestWorkload returns the extract KernelCache the Pod records and
// the InferenceService -> Deployment -> ReplicaSet chain that controls it.
func extractPullTestWorkload() []client.Object {
	isvc := &v1beta1.InferenceService{ObjectMeta: metav1.ObjectMeta{Name: "consumer", Namespace: "team", UID: "isvc-uid"}}
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: "consumer-predictor", Namespace: "team", UID: "deployment-uid",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(isvc, v1beta1.SchemeGroupVersion.WithKind("InferenceService"))},
	}}
	replicaSet := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Name: "consumer-predictor-abc", Namespace: "team", UID: "rs-uid",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(deployment, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
	}}
	cache := &v1alpha1.KernelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "consumer-cache", Namespace: "team"},
		Spec:       v1alpha1.KernelCacheSpec{MountType: v1alpha1.KernelCacheMountTypeExtract},
	}
	return []client.Object{isvc, deployment, replicaSet, cache}
}

// extractPullTestKnativeWorkload returns the extract KernelCache and the
// InferenceService -> Knative Service -> Configuration -> Revision ->
// Deployment -> ReplicaSet chain of a Knative-backed InferenceService.
func extractPullTestKnativeWorkload() []client.Object {
	isvc := &v1beta1.InferenceService{ObjectMeta: metav1.ObjectMeta{Name: "consumer", Namespace: "team", UID: "isvc-uid"}}
	service := &knservingv1.Service{ObjectMeta: metav1.ObjectMeta{
		Name: "consumer-predictor", Namespace: "team", UID: "ksvc-uid",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(isvc, v1beta1.SchemeGroupVersion.WithKind("InferenceService"))},
	}}
	configuration := &knservingv1.Configuration{ObjectMeta: metav1.ObjectMeta{
		Name: "consumer-predictor", Namespace: "team", UID: "configuration-uid",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(service, knservingv1.SchemeGroupVersion.WithKind("Service"))},
	}}
	revision := &knservingv1.Revision{ObjectMeta: metav1.ObjectMeta{
		Name: "consumer-predictor-00001", Namespace: "team", UID: "revision-uid",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(configuration, knservingv1.SchemeGroupVersion.WithKind("Configuration"))},
	}}
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: "consumer-predictor", Namespace: "team", UID: "deployment-uid",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(revision, knservingv1.SchemeGroupVersion.WithKind("Revision"))},
	}}
	objects := extractPullTestWorkload()
	// Keep the ReplicaSet and KernelCache; the Deployment is owned by the Revision.
	return []client.Object{isvc, deployment, objects[2], objects[3], service, configuration, revision}
}

func extractPullTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := extractPullTestSchemeWithoutKnative(t)
	if err := knservingv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func extractPullTestSchemeWithoutKnative(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, addToScheme := range []func(*runtime.Scheme) error{corev1.AddToScheme, rbacv1.AddToScheme, appsv1.AddToScheme, v1alpha1.AddToScheme, v1beta1.AddToScheme} {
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
		// The API server rejects a token bound to a Pod running as another
		// ServiceAccount, so the token is bound to the Pod-owned access Secret.
		if req.Spec.BoundObjectRef == nil || req.Spec.BoundObjectRef.Kind != "Secret" ||
			req.Spec.BoundObjectRef.Name != extractPullTestAccessName || req.Spec.BoundObjectRef.UID != "extract-secret-uid" {
			t.Errorf("token is not bound to the access Secret of Pod %s: %#v", pod.Name, req.Spec.BoundObjectRef)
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
	for name, workload := range map[string]func() []client.Object{
		"deployment-backed": extractPullTestWorkload,
		"knative-backed":    extractPullTestKnativeWorkload,
	} {
		t.Run(name, func(t *testing.T) {
			testExtractPullAccessReconcilerCreatesPodScopedSecretAndIdentity(t, workload())
		})
	}
}

func testExtractPullAccessReconcilerCreatesPodScopedSecretAndIdentity(t *testing.T, workload []client.Object) {
	t.Helper()
	scheme := extractPullTestScheme(t)
	pod := extractPullTestPod()
	configMap := extractPullTestConfigMap()
	k8sClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(pod, configMap).WithObjects(workload...).Build()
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
		t.Fatalf("expected one Secret-bound token request, got %d", tokens)
	}

	secret, err := clientset.CoreV1().Secrets(pod.Namespace).Get(t.Context(), extractPullTestAccessName, metav1.GetOptions{})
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
		Name: extractPullTestAccessName, Namespace: pod.Namespace,
		Labels:          map[string]string{registryauth.ManagedLabel: "true", registryauth.ExtractPullLabel: "true"},
		OwnerReferences: []metav1.OwnerReference{*owner},
	}}
}

func TestExtractPullAccessReconcilerRemovesSecretWhenPodIsGone(t *testing.T) {
	scheme := extractPullTestScheme(t)
	pod := extractPullTestPod()
	secret := extractPullOwnedSecret(pod)
	k8sClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, extractPullTestConfigMap()).Build()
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
	k8sClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(pod, secret, extractPullTestConfigMap()).Build()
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
	k8sClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(pod, extractPullTestConfigMap()).Build()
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

// An ordinary Pod can carry the access annotation and an init container named
// kernel-cache-extractor. Without a verified serving workload and a recorded
// extract KernelCache, it must not get the namespace pull identity or a token.
func TestExtractPullAccessReconcilerIgnoresUntrustedPods(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate  func(pod *corev1.Pod, objects []client.Object) []client.Object
		removes bool
		// knative uses the Knative-backed chain; noKnative also leaves the
		// Knative types out of the scheme, as on a cluster without Knative.
		knative   bool
		noKnative bool
	}{
		"knative revision uid mismatch": {knative: true, mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			objects[1].GetOwnerReferences()[0].UID = "other-revision-uid"
			return objects
		}},
		"knative service not owned by an inference service": {knative: true, mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			objects[4].SetOwnerReferences(nil)
			return objects
		}},
		"knative configuration gone": {knative: true, mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			return append(objects[:5], objects[6])
		}},
		"knative revision owned by a configuration of another group": {knative: true, mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			objects[6].GetOwnerReferences()[0].APIVersion = "example.com/v1"
			return objects
		}},
		"knative service owned by an llm inference service": {knative: true, mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			objects[4].GetOwnerReferences()[0].Kind = "LLMInferenceService"
			return objects
		}},
		"knative not installed": {knative: true, noKnative: true, mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			return objects[:4]
		}},
		"no controller": {mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			pod.OwnerReferences = nil
			return objects
		}},
		"replicaset uid mismatch": {mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			pod.OwnerReferences[0].UID = "other-rs-uid"
			return objects
		}},
		"deployment not owned by a serving workload": {mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			objects[1].SetOwnerReferences(nil)
			return objects
		}},
		"inference service gone": {mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			return objects[1:]
		}},
		"no kernel cache usage": {mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			delete(pod.Annotations, constants.KernelCacheUsageAnnotationKey)
			return objects
		}},
		"kernel cache in another namespace": {mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			pod.Annotations[constants.KernelCacheUsageAnnotationKey] = "other/consumer-cache"
			return objects
		}},
		"kernel cache uses the oci mount type": {mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			objects[3].(*v1alpha1.KernelCache).Spec.MountType = v1alpha1.KernelCacheMountTypeOCI
			return objects
		}},
		"leftover access secret is removed": {removes: true, mutate: func(pod *corev1.Pod, objects []client.Object) []client.Object {
			pod.OwnerReferences = nil
			return append(objects, extractPullOwnedSecret(pod))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			scheme := extractPullTestScheme(t)
			if tc.noKnative {
				scheme = extractPullTestSchemeWithoutKnative(t)
			}
			pod := extractPullTestPod()
			workload := extractPullTestWorkload()
			if tc.knative {
				workload = extractPullTestKnativeWorkload()
			}
			objects := tc.mutate(pod, workload)
			k8sClient := controllerfake.NewClientBuilder().WithScheme(scheme).
				WithObjects(pod, extractPullTestConfigMap()).WithObjects(objects...).Build()
			clientset := fake.NewSimpleClientset(pod.DeepCopy())
			tokens := 0
			clientset.PrependReactor("create", "serviceaccounts", extractPullTokenReactor(t, pod, &tokens))
			reconciler := &KernelCacheExtractPullAccessReconciler{
				Client: k8sClient, Clientset: clientset,
				OperatorNamespace: constants.KServeNamespace, OperatorServiceAccount: "kserve-localmodel-controller-manager",
			}

			if _, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pod)}); err != nil {
				t.Fatal(err)
			}
			if tokens != 0 {
				t.Fatalf("expected no token request for an untrusted Pod, got %d", tokens)
			}
			serviceAccounts := &corev1.ServiceAccountList{}
			if err := k8sClient.List(t.Context(), serviceAccounts); err != nil {
				t.Fatal(err)
			}
			bindings := &rbacv1.RoleBindingList{}
			if err := k8sClient.List(t.Context(), bindings); err != nil {
				t.Fatal(err)
			}
			if len(serviceAccounts.Items) != 0 || len(bindings.Items) != 0 {
				t.Fatalf("expected no extract pull identity, got %d ServiceAccounts and %d RoleBindings", len(serviceAccounts.Items), len(bindings.Items))
			}
			if _, err := clientset.CoreV1().Secrets(pod.Namespace).Get(t.Context(), extractPullTestAccessName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Fatalf("expected no access Secret to be minted, got %v", err)
			}
			if tc.removes {
				if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: pod.Namespace, Name: extractPullTestAccessName}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
					t.Fatalf("expected the leftover access Secret to be removed, got %v", err)
				}
			}
		})
	}
}
