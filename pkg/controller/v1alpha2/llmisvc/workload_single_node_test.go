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
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestPropagateWorkloadDeploymentStatus(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, appsv1.AddToScheme(scheme))

	availableCond := func(status corev1.ConditionStatus, reason, message string) appsv1.DeploymentCondition {
		return appsv1.DeploymentCondition{
			Type:    appsv1.DeploymentAvailable,
			Status:  status,
			Reason:  reason,
			Message: message,
		}
	}

	tests := []struct {
		name          string
		replicas      *int32
		readyReplicas int32
		conditions    []appsv1.DeploymentCondition
		wantReady     bool
		wantReason    string
		wantMessage   string
	}{
		{
			name:          "available with scaled to zero stays ready",
			replicas:      ptr.To[int32](0),
			readyReplicas: 0,
			conditions:    []appsv1.DeploymentCondition{availableCond(corev1.ConditionTrue, "MinimumReplicasAvailable", "Deployment has minimum availability.")},
			wantReady:     true,
		},
		{
			name:          "available with no ready replicas is not ready",
			replicas:      ptr.To[int32](1),
			readyReplicas: 0,
			conditions:    []appsv1.DeploymentCondition{availableCond(corev1.ConditionTrue, "MinimumReplicasAvailable", "Deployment has minimum availability.")},
			wantReady:     false,
			wantReason:    NoReadyReplicasReason,
			wantMessage:   "Deployment test-dep has no ready replicas",
		},
		{
			name:          "available with defaulted replicas and no ready replicas is not ready",
			replicas:      nil,
			readyReplicas: 0,
			conditions:    []appsv1.DeploymentCondition{availableCond(corev1.ConditionTrue, "MinimumReplicasAvailable", "Deployment has minimum availability.")},
			wantReady:     false,
			wantReason:    NoReadyReplicasReason,
			wantMessage:   "Deployment test-dep has no ready replicas",
		},
		{
			name:          "available with ready replica is ready",
			replicas:      ptr.To[int32](1),
			readyReplicas: 1,
			conditions:    []appsv1.DeploymentCondition{availableCond(corev1.ConditionTrue, "MinimumReplicasAvailable", "Deployment has minimum availability.")},
			wantReady:     true,
		},
		{
			name:          "available with partial ready replicas stays ready",
			replicas:      ptr.To[int32](3),
			readyReplicas: 1,
			conditions:    []appsv1.DeploymentCondition{availableCond(corev1.ConditionTrue, "MinimumReplicasAvailable", "Deployment has minimum availability.")},
			wantReady:     true,
		},
		{
			name:          "not available forwards deployment reason",
			replicas:      ptr.To[int32](1),
			readyReplicas: 0,
			conditions:    []appsv1.DeploymentCondition{availableCond(corev1.ConditionFalse, "MinimumReplicasUnavailable", "Deployment does not have minimum availability.")},
			wantReady:     false,
			wantReason:    "MinimumReplicasUnavailable",
			wantMessage:   "Deployment does not have minimum availability.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dep := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-dep",
					Namespace: "default",
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: tt.replicas,
				},
				Status: appsv1.DeploymentStatus{
					ReadyReplicas: tt.readyReplicas,
					Conditions:    tt.conditions,
				},
			}

			r := &LLMISVCReconciler{
				Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(dep).Build(),
			}

			var gotReady, gotNotReady bool
			var gotReason, gotMessage string
			ready := func() {
				gotReady = true
			}
			notReady := func(reason, messageFormat string, messageA ...interface{}) {
				gotNotReady = true
				gotReason = reason
				if len(messageA) > 0 {
					gotMessage = fmt.Sprintf(messageFormat, messageA...)
				} else {
					gotMessage = messageFormat
				}
			}

			err := r.propagateWorkloadDeploymentStatus(context.Background(), dep, ready, notReady)
			require.NoError(t, err)
			assert.Equal(t, tt.wantReady, gotReady)
			assert.Equal(t, !tt.wantReady, gotNotReady)
			assert.Equal(t, tt.wantReason, gotReason)
			assert.Equal(t, tt.wantMessage, gotMessage)
		})
	}
}
