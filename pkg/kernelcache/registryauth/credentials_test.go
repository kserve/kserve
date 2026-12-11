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

package registryauth

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	controllerclient "sigs.k8s.io/controller-runtime/pkg/client"
	controllerfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
)

func TestScopedPusherNamesUseSixByteDigest(t *testing.T) {
	const captureName = "model-kcc-abc123"
	const expected = "kernel-cache-pusher-model-kcc-abc123-691719c36ce8"

	require.Equal(t, expected, PusherServiceAccountName(captureName))
	require.Equal(t, expected, PusherRoleBindingName(captureName))
}

func TestServiceAccountTokenProviderRejectsExpirationBeyondRequestedTTL(t *testing.T) {
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "serviceaccounts", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{
			Token:               "test-token",
			ExpirationTimestamp: metav1.NewTime(time.Now().Add(50 * time.Minute)),
		}}, nil
	})
	provider := &ServiceAccountTokenProvider{Client: client, TTLSeconds: 600}

	_, err := provider.GetCredential(context.Background(), CredentialRequest{
		Registry:           "registry.example:5000",
		ServiceAccountName: "kernel-cache-pusher-test",
		Secret: corev1.ObjectReference{
			APIVersion: "v1",
			Kind:       "Secret",
			Namespace:  "team",
			Name:       "registry-access",
			UID:        types.UID("secret-uid"),
		},
	})
	require.ErrorContains(t, err, "unacceptable expiration")
}

func TestSecretBoundAccessLifecycle(t *testing.T) {
	ctx := context.Background()
	const captureName = "model-kcc-revision"
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "runtime", Namespace: "team", UID: types.UID("pod-uid"),
			Annotations: map[string]string{AccessSecretAnnotation: "mcv-registry-test"}, //nolint:gosec // G101: fake test credential
		},
		Spec: corev1.PodSpec{ServiceAccountName: "default"},
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: "mcv-registry-test", Namespace: "team", UID: types.UID("secret-uid"),
		Labels: map[string]string{ManagedLabel: "true"}, OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(pod, corev1.SchemeGroupVersion.WithKind("Pod"))},
	}}
	client := fake.NewSimpleClientset(pod, secret)
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	controllerClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(pod, secret).Build()
	requests := 0
	client.PrependReactor("create", "serviceaccounts", func(action clienttesting.Action) (bool, runtime.Object, error) {
		require.Equal(t, "token", action.GetSubresource())
		create := action.(clienttesting.CreateAction)
		req := create.GetObject().(*authenticationv1.TokenRequest)
		require.Equal(t, PusherServiceAccountName(captureName), action.(clienttesting.CreateActionImpl).Name)
		require.Equal(t, int64(600), *req.Spec.ExpirationSeconds)
		require.Equal(t, "Secret", req.Spec.BoundObjectRef.Kind)
		require.Equal(t, secret.UID, req.Spec.BoundObjectRef.UID)
		requests++
		return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{
			Token: "test-token", ExpirationTimestamp: metav1.NewTime(time.Now().Add(10 * time.Minute)),
		}}, nil
	})
	manager := &Credentials{Client: client}
	cfg := v1beta1.KernelCacheRegistryConfig{
		Endpoint: "registry.example:5000",
		Auth: v1beta1.KernelCacheRegistryAuth{
			Type:        v1beta1.KernelCacheRegistryAuthTypeServiceAccountToken,
			PushRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-pusher"},
			PullRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-puller"},
		},
	}
	result, err := manager.IssueForCapture(ctx, pod, captureName, cfg)
	require.NoError(t, err)
	var credential RegistryCredential
	require.NoError(t, json.Unmarshal(result.Data[AccessKey], &credential))
	require.Equal(t, "test-token", credential.Token)
	_, err = manager.IssueForCapture(ctx, pod, captureName, cfg)
	require.NoError(t, err)
	require.Equal(t, 1, requests)
	live, err := client.CoreV1().Pods("team").Get(ctx, "runtime", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "default", live.Spec.ServiceAccountName)
	other := pod.DeepCopy()
	other.UID = "different-pod"
	require.Error(t, Revoke(ctx, controllerClient, other))
	require.NoError(t, Revoke(ctx, controllerClient, pod))
	require.NoError(t, Revoke(ctx, controllerClient, pod))
}

func TestNoAuthDoesNotAccessKubernetes(t *testing.T) {
	client := fake.NewSimpleClientset()
	manager := &Credentials{Client: client}
	secret, err := manager.IssueForCapture(context.Background(), &corev1.Pod{}, "capture", v1beta1.KernelCacheRegistryConfig{})
	require.NoError(t, err)
	require.Nil(t, secret)
	require.Empty(t, client.Actions())
}

// extractAccessName is the access Secret name the webhook records on an
// extract Pod.
const extractAccessName = "mcv-registry-consumer"

func TestExtractPodAccessIsSecretBoundAndPodScoped(t *testing.T) {
	ctx := context.Background()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "consumer", Namespace: "team", UID: types.UID("consumer-uid"),
			Annotations: map[string]string{AccessSecretAnnotation: extractAccessName},
		},
		// The workload keeps its own ServiceAccount; the pull identity is separate.
		Spec: corev1.PodSpec{ServiceAccountName: "default"},
	}
	client := fake.NewSimpleClientset(pod)
	// The fake clientset does not assign UIDs on create.
	client.PrependReactor("create", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		action.(clienttesting.CreateAction).GetObject().(*corev1.Secret).UID = types.UID("extract-secret-uid")
		return false, nil, nil
	})
	requests := 0
	client.PrependReactor("create", "serviceaccounts", func(action clienttesting.Action) (bool, runtime.Object, error) {
		require.Equal(t, "token", action.GetSubresource())
		req := action.(clienttesting.CreateAction).GetObject().(*authenticationv1.TokenRequest)
		require.Equal(t, ExtractPullServiceAccountName, action.(clienttesting.CreateActionImpl).Name)
		require.Equal(t, int64(600), *req.Spec.ExpirationSeconds)
		// The API server rejects a token bound to a Pod that runs as a different
		// ServiceAccount, so the token must be bound to the Pod-owned Secret.
		require.NotNil(t, req.Spec.BoundObjectRef)
		require.Equal(t, "Secret", req.Spec.BoundObjectRef.Kind)
		require.Equal(t, extractAccessName, req.Spec.BoundObjectRef.Name)
		require.Equal(t, types.UID("extract-secret-uid"), req.Spec.BoundObjectRef.UID)
		requests++
		return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{
			Token: "pull-token", ExpirationTimestamp: metav1.NewTime(time.Now().Add(10 * time.Minute)),
		}}, nil
	})
	cfg := v1beta1.KernelCacheRegistryConfig{
		Endpoint: "registry.example:5000",
		Auth: v1beta1.KernelCacheRegistryAuth{
			Type:        v1beta1.KernelCacheRegistryAuthTypeServiceAccountToken,
			PushRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-pusher"},
			PullRoleRef: &v1beta1.KernelCacheRegistryRoleRef{Kind: "ClusterRole", Name: "registry-puller"},
		},
	}
	manager := &Credentials{Client: client}

	secret, err := manager.IssueForExtractPod(ctx, pod, cfg, 0)
	require.NoError(t, err)
	require.Equal(t, extractAccessName, secret.Name)
	require.Equal(t, "true", secret.Labels[ExtractPullLabel])
	owner := metav1.GetControllerOf(secret)
	require.NotNil(t, owner)
	require.Equal(t, "Pod", owner.Kind)
	require.Equal(t, pod.UID, owner.UID)
	var credential RegistryCredential
	require.NoError(t, json.Unmarshal(secret.Data[AccessKey], &credential))
	require.Equal(t, "pull-token", credential.Token)
	require.Equal(t, cfg.Endpoint, credential.Registry)

	_, err = manager.IssueForExtractPod(ctx, pod, cfg, 0)
	require.NoError(t, err)
	require.Equal(t, 1, requests)

	// Half of the lifetime has passed once the refresh window covers it.
	_, err = manager.IssueForExtractPod(ctx, pod, cfg, 11*time.Minute)
	require.NoError(t, err)
	require.Equal(t, 2, requests)

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	controllerClient := controllerfake.NewClientBuilder().WithScheme(scheme).WithObjects(secret).Build()
	require.NoError(t, RevokeExtractPull(ctx, controllerClient, "team", pod.Name, "other-uid"))
	require.NoError(t, controllerClient.Get(ctx, controllerclient.ObjectKeyFromObject(secret), &corev1.Secret{}))
	require.NoError(t, RevokeExtractPull(ctx, controllerClient, "team", pod.Name, pod.UID))
	require.True(t, apierrors.IsNotFound(controllerClient.Get(ctx, controllerclient.ObjectKeyFromObject(secret), &corev1.Secret{})))
	require.NoError(t, RevokeExtractPull(ctx, controllerClient, "team", pod.Name, ""))
}
