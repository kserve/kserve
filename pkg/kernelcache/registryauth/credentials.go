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
	"errors"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	controllerclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
)

// Credentials is called only after the registry reconciler verifies the Pod owner chain.
// No callback endpoint is registered by this package.
type Credentials struct {
	Client kubernetes.Interface
}

// IssueForCapture publishes a Secret-bound token using the registry identity
// scoped to one KernelCacheCapture.
func (c *Credentials) IssueForCapture(ctx context.Context, pod *corev1.Pod, captureName string, cfg v1beta1.KernelCacheRegistryConfig) (*corev1.Secret, error) {
	if captureName == "" {
		return nil, errors.New("registry credential requires a capture name")
	}
	if cfg.Auth.Type == "" || cfg.Auth.Type == v1beta1.KernelCacheRegistryAuthTypeNone {
		return nil, nil
	}
	provider, err := NewProvider(c.Client, cfg)
	if err != nil {
		return nil, err
	}
	live, err := c.Client.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if live.UID != pod.UID || live.UID == "" || live.DeletionTimestamp != nil {
		return nil, apierrors.NewResourceExpired("capture Pod is no longer active")
	}
	name := accessSecretName(live)
	if !strings.HasPrefix(name, AccessNamePrefix) {
		return nil, errors.New("capture Pod has no registry access Secret reference")
	}
	secrets := c.Client.CoreV1().Secrets(live.Namespace)
	secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		owner := metav1.NewControllerRef(live, corev1.SchemeGroupVersion.WithKind("Pod"))
		// Access cleanup must not block runtime Pod deletion.
		blockOwnerDeletion := false
		owner.BlockOwnerDeletion = &blockOwnerDeletion
		secret, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: live.Namespace,
				Labels:          map[string]string{ManagedLabel: "true"},
				OwnerReferences: []metav1.OwnerReference{*owner},
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{AccessKey: []byte("{}")},
		}, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			secret, err = secrets.Get(ctx, name, metav1.GetOptions{})
		}
	}
	if err != nil {
		return nil, err
	}
	var updated *corev1.Secret
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if !ownedByPod(current, live) || current.UID != secret.UID || current.DeletionTimestamp != nil {
			return errors.New("registry access Secret does not belong to this capture Pod")
		}
		var existing RegistryCredential
		if json.Unmarshal(current.Data[AccessKey], &existing) == nil &&
			existing.Token != "" && existing.Registry == cfg.Endpoint && existing.ExpiresAt.After(time.Now().Add(time.Minute)) {
			updated = current
			return nil
		}
		credential, err := provider.GetCredential(ctx, CredentialRequest{
			Registry:           cfg.Endpoint,
			ServiceAccountName: PusherServiceAccountName(captureName),
			Secret:             corev1.ObjectReference{APIVersion: "v1", Kind: "Secret", Namespace: current.Namespace, Name: current.Name, UID: current.UID},
		})
		if err != nil {
			return err
		}
		data, err := json.Marshal(credential)
		if err != nil {
			return err
		}
		if current.Data == nil {
			current.Data = map[string][]byte{}
		}
		current.Data[AccessKey] = data
		updated, err = secrets.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
	return updated, err
}

// IssueForExtractPod publishes a Pod-bound pull token in the Pod-scoped access
// Secret that the webhook referenced on an extract consumer Pod. The token uses
// the managed pull identity of the Pod's namespace. refreshBefore controls how
// early an existing token is replaced; a zero value uses one minute.
func (c *Credentials) IssueForExtractPod(ctx context.Context, pod *corev1.Pod, cfg v1beta1.KernelCacheRegistryConfig, refreshBefore time.Duration) (*corev1.Secret, error) {
	if cfg.Auth.Type == "" || cfg.Auth.Type == v1beta1.KernelCacheRegistryAuthTypeNone {
		return nil, nil
	}
	if refreshBefore <= 0 {
		refreshBefore = time.Minute
	}
	provider, err := NewProvider(c.Client, cfg)
	if err != nil {
		return nil, err
	}
	live, err := c.Client.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if live.UID != pod.UID || live.UID == "" || live.DeletionTimestamp != nil {
		return nil, apierrors.NewResourceExpired("extract Pod is no longer active")
	}
	name := accessSecretName(live)
	if !strings.HasPrefix(name, AccessNamePrefix) {
		return nil, errors.New("extract Pod has no registry access Secret reference")
	}
	secrets := c.Client.CoreV1().Secrets(live.Namespace)
	secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		owner := metav1.NewControllerRef(live, corev1.SchemeGroupVersion.WithKind("Pod"))
		// Access cleanup must not block workload Pod deletion.
		blockOwnerDeletion := false
		owner.BlockOwnerDeletion = &blockOwnerDeletion
		secret, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: live.Namespace,
				Labels:          map[string]string{ManagedLabel: "true", ExtractPullLabel: "true"},
				OwnerReferences: []metav1.OwnerReference{*owner},
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{AccessKey: []byte("{}")},
		}, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			secret, err = secrets.Get(ctx, name, metav1.GetOptions{})
		}
	}
	if err != nil {
		return nil, err
	}
	var updated *corev1.Secret
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if !ownedByPod(current, live) || current.Labels[ExtractPullLabel] != "true" || current.UID != secret.UID || current.DeletionTimestamp != nil {
			return errors.New("registry access Secret does not belong to this extract Pod")
		}
		var existing RegistryCredential
		if json.Unmarshal(current.Data[AccessKey], &existing) == nil &&
			existing.Token != "" && existing.Registry == cfg.Endpoint && existing.ExpiresAt.After(time.Now().Add(refreshBefore)) {
			updated = current
			return nil
		}
		credential, err := provider.GetCredential(ctx, CredentialRequest{
			Registry:           cfg.Endpoint,
			ServiceAccountName: ExtractPullServiceAccountName,
			// Bind the token to the Pod-owned Secret, as capture does. The API
			// server rejects a Pod-bound token for a ServiceAccount the Pod does
			// not run as, and the workload keeps its own ServiceAccount. Deleting
			// the Secret, which happens with the Pod, invalidates the token.
			Secret: corev1.ObjectReference{APIVersion: "v1", Kind: "Secret", Namespace: current.Namespace, Name: current.Name, UID: current.UID},
		})
		if err != nil {
			return err
		}
		data, err := json.Marshal(credential)
		if err != nil {
			return err
		}
		if current.Data == nil {
			current.Data = map[string][]byte{}
		}
		current.Data[AccessKey] = data
		updated, err = secrets.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
	return updated, err
}

// RevokeExtractPull deletes the extract pull access Secrets owned by a Pod. The
// token inside is bound to the Pod, so it also stops working once the Pod is
// gone. When podUID is empty the Pod no longer exists, and a Secret is kept
// only if a live Pod with the same name and a different UID owns it, which
// happens when a Pod is recreated under a reused name.
func RevokeExtractPull(ctx context.Context, c controllerclient.Client, namespace, podName string, podUID types.UID) error {
	secrets := &corev1.SecretList{}
	if err := c.List(ctx, secrets, controllerclient.InNamespace(namespace), controllerclient.MatchingLabels{ExtractPullLabel: "true"}); err != nil {
		return err
	}
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		owner := metav1.GetControllerOf(secret)
		if secret.Labels[ManagedLabel] != "true" || owner == nil || owner.APIVersion != "v1" || owner.Kind != "Pod" || owner.Name != podName {
			continue
		}
		if podUID != "" && owner.UID != podUID {
			continue
		}
		if podUID == "" {
			live := &corev1.Pod{}
			err := c.Get(ctx, controllerclient.ObjectKey{Namespace: namespace, Name: podName}, live)
			if err == nil && live.UID == owner.UID && live.DeletionTimestamp == nil {
				continue
			}
			if err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
		uid := secret.UID
		resourceVersion := secret.ResourceVersion
		if err := controllerclient.IgnoreNotFound(c.Delete(ctx, secret, controllerclient.Preconditions{
			UID:             &uid,
			ResourceVersion: &resourceVersion,
		})); err != nil {
			return err
		}
	}
	return nil
}

// Revoke deletes the bound object; clearing data alone does not revoke a token.
func Revoke(ctx context.Context, c controllerclient.Client, pod *corev1.Pod) error {
	name := accessSecretName(pod)
	if name == "" {
		return nil
	}
	secret := &corev1.Secret{}
	err := c.Get(ctx, controllerclient.ObjectKey{Namespace: pod.Namespace, Name: name}, secret)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !ownedByPod(secret, pod) {
		return errors.New("registry access Secret does not belong to this capture Pod")
	}
	uid := secret.UID
	resourceVersion := secret.ResourceVersion
	return controllerclient.IgnoreNotFound(c.Delete(ctx, secret, controllerclient.Preconditions{
		UID:             &uid,
		ResourceVersion: &resourceVersion,
	}))
}

func accessSecretName(pod *corev1.Pod) string {
	return pod.Annotations[AccessSecretAnnotation]
}

func ownedByPod(secret *corev1.Secret, pod *corev1.Pod) bool {
	owner := metav1.GetControllerOf(secret)
	return pod.UID != "" && secret.Labels[ManagedLabel] == "true" &&
		owner != nil && owner.APIVersion == "v1" && owner.Kind == "Pod" && owner.Name == pod.Name && owner.UID == pod.UID
}
