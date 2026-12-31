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

package inferenceservice

import (
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"knative.dev/pkg/apis"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
)

func TestComponentFailureRefreshesDeploymentReadiness(t *testing.T) {
	status := &v1beta1.InferenceServiceStatus{}
	status.SetCondition(v1beta1.PredictorConfigurationReady, &apis.Condition{Status: corev1.ConditionTrue})
	status.SetCondition(v1beta1.TransformerConfigurationReady, &apis.Condition{Status: corev1.ConditionTrue})
	status.SetCondition(v1beta1.LatestDeploymentReady, &apis.Condition{Status: corev1.ConditionTrue})

	refreshDeploymentReadinessOnFailure(status, v1beta1.TransformerComponent,
		[]v1beta1.ComponentType{v1beta1.PredictorComponent, v1beta1.TransformerComponent}, errors.New("quota exceeded"))

	for _, tc := range []struct {
		condition apis.ConditionType
		reason    string
	}{
		{v1beta1.TransformerConfigurationReady, "ReconcileFailed"},
		{v1beta1.LatestDeploymentReady, "TransformerConfigurationReady not ready"},
	} {
		condition := status.GetCondition(tc.condition)
		if condition == nil || condition.Status != corev1.ConditionFalse || condition.Reason != tc.reason {
			t.Errorf("%s: expected False with reason %q, got %+v", tc.condition, tc.reason, condition)
		}
	}
	if condition := status.GetCondition(v1beta1.TransformerConfigurationReady); condition != nil && condition.Message != "quota exceeded" {
		t.Errorf("unexpected failure message %q", condition.Message)
	}
}
