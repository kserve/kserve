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

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/constants"
	kernelcacheutil "github.com/kserve/kserve/pkg/kernelcache"
)

func prepareCaptureForPod(ctx context.Context, c client.Client, reader client.Reader, capture *v1alpha1.KernelCacheCapture, pod *corev1.Pod) (*v1alpha1.KernelCacheCapture, error) {
	if !capture.DeletionTimestamp.IsZero() {
		return nil, nil
	}
	if _, retryable := retryableCaptureProducer(capture, pod); !retryable {
		if isTerminalCapture(capture) {
			return nil, nil
		}
		return capture, nil
	}
	if reader == nil {
		reader = c
	}
	var prepared *v1alpha1.KernelCacheCapture
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &v1alpha1.KernelCacheCapture{}
		if err := reader.Get(ctx, client.ObjectKeyFromObject(capture), current); err != nil {
			return client.IgnoreNotFound(err)
		}
		if current.UID != capture.UID || current.Spec.SourceRef != capture.Spec.SourceRef || !current.DeletionTimestamp.IsZero() {
			return nil
		}

		producer, retryable := retryableCaptureProducer(current, pod)
		if retryable && producer != "" {
			gone, err := captureProducerGone(ctx, reader, current.Namespace, producer)
			if err != nil {
				return err
			}
			retryable = gone
		}
		if retryable {
			current.Status.ActiveSession = nil
			current.Status.RuntimeResult = nil
			current.Status.CapturedAt = nil
			current.Status.CapturedCacheSizeBytes = nil
			current.Status.Signing = nil
			current.Status.Phase = v1alpha1.KernelCacheCapturePhasePending
			setCaptureCondition(&current.Status, metav1.ConditionFalse, kernelCacheCaptureReasonRetryingProducerGone, "retrying capture after the producer Pod disappeared", current.Generation)
			if err := c.Status().Update(ctx, current); err != nil {
				return err
			}
		}
		if !isTerminalCapture(current) {
			prepared = current
		}
		return nil
	})
	return prepared, err
}

// An empty producer name means ProducerGone is already recorded.
func retryableCaptureProducer(capture *v1alpha1.KernelCacheCapture, pod *corev1.Pod) (string, bool) {
	if capture.Labels[constants.KernelCacheCaptureGeneratedLabelKey] == "true" {
		return "", kernelcacheutil.IsRetryableProducerGoneCapture(capture)
	}
	if pod.Annotations[constants.KernelCacheCaptureAnnotationKey] != capture.Name {
		return "", false
	}

	producer := capture.Status.RuntimeResult[runtimeResultSourcePodNameKey]
	if active := capture.Status.ActiveSession; active != nil && active.PodName != "" {
		producer = active.PodName
	}
	if producer == pod.Name {
		return "", false
	}
	if kernelcacheutil.IsRetryableProducerGoneCapture(capture) {
		return "", true
	}
	phase := capture.Status.Phase
	if producer == "" || (phase != "" && !captureInProgress(phase)) ||
		capture.Status.Artifact != nil || capture.Status.KernelCacheRef != nil {
		return "", false
	}
	// Leave final reports to the result reconciler, even if the Pod has gone.
	switch capture.Status.RuntimeResult[runtimeResultStateKey] {
	case "", runtimeResultWaitingForWorkloadState, runtimeResultCapturingState, runtimeResultPushingState:
		return producer, true
	default:
		return "", false
	}
}

func captureProducerGone(ctx context.Context, reader client.Reader, namespace, name string) (bool, error) {
	pod := &corev1.Pod{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, pod); err != nil {
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	}
	return pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed, nil
}
