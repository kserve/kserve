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

package llmisvc

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

type warningKey struct {
	uid    types.UID
	reason string
}

// warnOnChange sends a Warning event when message differs from the last one sent for this
// service and reason. Call it on every pass, with an empty message once the problem is gone.
// Repeating a steady warning can hide others: client-go limits Warning events per object,
// not per reason. A controller restart sends each current warning again.
func (r *LLMISVCReconciler) warnOnChange(llmSvc *v1alpha2.LLMInferenceService, reason, message string) {
	key := warningKey{uid: llmSvc.UID, reason: reason}
	if message == "" {
		r.sentWarnings.Delete(key)
		return
	}
	if last, sent := r.sentWarnings.Swap(key, message); sent && last == message {
		return
	}
	r.Event(llmSvc, corev1.EventTypeWarning, reason, message)
}

// forgetWarnings drops what warnOnChange remembers about a deleted service.
func (r *LLMISVCReconciler) forgetWarnings(uid types.UID) {
	r.sentWarnings.Range(func(key, _ any) bool {
		if key.(warningKey).uid == uid {
			r.sentWarnings.Delete(key)
		}
		return true
	})
}
