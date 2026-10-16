/*
Copyright 2021 The KServe Authors.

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

package v1beta1

import (
	"net/url"
	"testing"
	"time"

	"github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	"knative.dev/pkg/apis/duck"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	duckv1beta1 "knative.dev/pkg/apis/duck/v1beta1"
	knservingv1 "knative.dev/serving/pkg/apis/serving/v1"

	"github.com/kserve/kserve/pkg/constants"
)

func TestInferenceServiceDuckType(t *testing.T) {
	cases := []struct {
		name string
		t    duck.Implementable
	}{{
		name: "conditions",
		t:    &duckv1beta1.Conditions{},
	}}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			err := duck.VerifyType(&InferenceService{}, test.t)
			if err != nil {
				t.Errorf("VerifyType(InferenceService, %T) = %v", test.t, err)
			}
		})
	}
}

func TestPropagateRawStatus(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		deploymentConditions []appsv1.DeploymentCondition
		expectedReadyStatus  bool
	}{
		"Available true": {
			deploymentConditions: []appsv1.DeploymentCondition{
				{
					Type:    appsv1.DeploymentAvailable,
					Status:  corev1.ConditionTrue,
					Reason:  "MinimumReplicasAvailable",
					Message: "Deployment has minimum availability.",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
			},
			expectedReadyStatus: true,
		},
		"Available true, Progressing succeeded": {
			deploymentConditions: []appsv1.DeploymentCondition{
				{
					Type:    appsv1.DeploymentAvailable,
					Status:  corev1.ConditionTrue,
					Reason:  "MinimumReplicasAvailable",
					Message: "Deployment has minimum availability.",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
				{
					Type:    appsv1.DeploymentProgressing,
					Status:  corev1.ConditionTrue,
					Reason:  "NewReplicaSetAvailable",
					Message: "ReplicaSet has successfully progressed.",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
			},
			expectedReadyStatus: true,
		},
		"Available true, Progressing failed": {
			deploymentConditions: []appsv1.DeploymentCondition{
				{
					Type:    appsv1.DeploymentAvailable,
					Status:  corev1.ConditionTrue,
					Reason:  "MinimumReplicasAvailable",
					Message: "Deployment has minimum availability.",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
				{
					Type:    appsv1.DeploymentProgressing,
					Status:  corev1.ConditionFalse,
					Reason:  "",
					Message: "ProgressDeadlineExceeded",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
			},
			expectedReadyStatus: false,
		},
		"Available false, Progressing failed": {
			deploymentConditions: []appsv1.DeploymentCondition{
				{
					Type:    appsv1.DeploymentAvailable,
					Status:  corev1.ConditionFalse,
					Reason:  "MinimumReplicasUnavailable",
					Message: "Deployment does not have minimum availability.",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
				{
					Type:    appsv1.DeploymentProgressing,
					Status:  corev1.ConditionFalse,
					Reason:  "",
					Message: "Some error happened", // Deployment is deemed failed when Progressing is false with a message
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
			},
			expectedReadyStatus: false,
		},
		"Available false, Progressing completed": {
			deploymentConditions: []appsv1.DeploymentCondition{
				{
					Type:    appsv1.DeploymentAvailable,
					Status:  corev1.ConditionFalse,
					Reason:  "MinimumReplicasUnavailable",
					Message: "Deployment does not have minimum availability.",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
				{
					Type:    appsv1.DeploymentProgressing,
					Status:  corev1.ConditionTrue,
					Reason:  "NewReplicaSetAvailable",
					Message: "",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
			},
			expectedReadyStatus: false,
		},
		"Available false, Progressing ongoing": {
			deploymentConditions: []appsv1.DeploymentCondition{
				{
					Type:    appsv1.DeploymentAvailable,
					Status:  corev1.ConditionFalse,
					Reason:  "MinimumReplicasUnavailable",
					Message: "Deployment does not have minimum availability.",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
				{
					Type:    appsv1.DeploymentProgressing,
					Status:  corev1.ConditionTrue,
					Reason:  "NewReplicaSetCreated",
					Message: "",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
			},
			expectedReadyStatus: false,
		},
		"Available true, ReplicaFailure true": {
			deploymentConditions: []appsv1.DeploymentCondition{
				{
					Type:    appsv1.DeploymentAvailable,
					Status:  corev1.ConditionTrue,
					Reason:  "MinimumReplicasAvailable",
					Message: "Deployment has minimum availability.",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
				{
					Type:    appsv1.DeploymentReplicaFailure,
					Status:  corev1.ConditionTrue,
					Reason:  "replica failure",
					Message: "replica failure",
					LastTransitionTime: metav1.Time{
						Time: time.Now(),
					},
				},
			},
			expectedReadyStatus: false,
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			deployment := &appsv1.Deployment{
				TypeMeta: metav1.TypeMeta{},
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						"deployment.kubernetes.io/revision": "1",
					},
				},
				Spec: appsv1.DeploymentSpec{},
				Status: appsv1.DeploymentStatus{
					Conditions: scenario.deploymentConditions,
				},
			}
			status := &InferenceServiceStatus{
				Status:      duckv1.Status{},
				Address:     &duckv1.Addressable{},
				URL:         &apis.URL{},
				ModelStatus: ModelStatus{},
			}
			parsedUrl, _ := url.Parse("http://test-predictor-default.default.example.com")
			url := (*apis.URL)(parsedUrl)
			deploymentList := []*appsv1.Deployment{deployment}
			status.PropagateRawStatus(PredictorComponent, deploymentList, url)
			res := status.IsConditionReady(PredictorReady)

			g.Expect(res).To(gomega.Equal(scenario.expectedReadyStatus))
		})
	}
}

// TestPropagateRawStatus_EmptyDeploymentList verifies that PropagateRawStatus does not
// panic and still sets the condition when no deployments have been created yet.
// This is the safety guard added as part of the Bug 1 fix: before the fix,
// accessing deploymentList[0] on an empty slice would panic.
func TestPropagateRawStatus_EmptyDeploymentList(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	status := &InferenceServiceStatus{
		Status:      duckv1.Status{},
		Address:     &duckv1.Addressable{},
		URL:         &apis.URL{},
		ModelStatus: ModelStatus{},
	}

	parsedURL, _ := url.Parse("http://test-predictor-default.default.example.com")
	serviceURL := (*apis.URL)(parsedURL)

	// Must not panic on empty list.
	g.Expect(func() {
		status.PropagateRawStatus(PredictorComponent, []*appsv1.Deployment{}, serviceURL)
	}).ToNot(gomega.Panic())

	// The predictor condition should still be set (to False, since no deployment is available).
	g.Expect(status.IsConditionFalse(PredictorReady)).To(gomega.BeTrue())
	// ObservedGeneration must remain 0 — the guard must NOT access the empty slice.
	g.Expect(status.ObservedGeneration).To(gomega.Equal(int64(0)))
}

func TestPropagateRawStatusWithMessages(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	errorMsg := "test message"
	reason := "test reason"
	targetStatus := corev1.ConditionFalse

	status := &InferenceServiceStatus{
		Status:      duckv1.Status{},
		Address:     nil,
		URL:         nil,
		ModelStatus: ModelStatus{},
	}

	status.PropagateRawStatusWithMessages(PredictorComponent, reason, errorMsg, targetStatus)
	g.Expect(status.IsConditionFalse(PredictorReady)).To(gomega.BeTrue())
	g.Expect(status.Conditions[0].Message).To(gomega.Equal(errorMsg))
	g.Expect(status.Conditions[0].Reason).To(gomega.Equal(reason))
}

// TestPropagateRawStatusWithMessages_AllComponents verifies that
// PropagateRawStatusWithMessages correctly sets the component-specific ready
// condition for each of the three component types (Predictor, Transformer,
// Explainer). This is important because the Transformer and Explainer
// components now call this function on reconcile failure (Standard and Knative
// modes) just as the Predictor does.
func TestPropagateRawStatusWithMessages_AllComponents(t *testing.T) {
	tests := []struct {
		name          string
		component     ComponentType
		wantCondition apis.ConditionType
	}{
		{
			name:          "predictor component sets PredictorReady=False",
			component:     PredictorComponent,
			wantCondition: PredictorReady,
		},
		{
			name:          "transformer component sets TransformerReady=False",
			component:     TransformerComponent,
			wantCondition: TransformerReady,
		},
		{
			name:          "explainer component sets ExplainerReady=False",
			component:     ExplainerComponent,
			wantCondition: ExplainerReady,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)

			status := &InferenceServiceStatus{
				Status:      duckv1.Status{},
				ModelStatus: ModelStatus{},
			}

			const reason = "ReconcileFailed"
			const msg = "some reconcile error"

			status.PropagateRawStatusWithMessages(tt.component, reason, msg, corev1.ConditionFalse)

			cond := status.GetCondition(tt.wantCondition)
			g.Expect(cond).NotTo(gomega.BeNil(),
				"condition %s should be set", tt.wantCondition)
			g.Expect(cond.Status).To(gomega.Equal(corev1.ConditionFalse))
			g.Expect(cond.Reason).To(gomega.Equal(reason))
			g.Expect(cond.Message).To(gomega.Equal(msg))
		})
	}
}

func TestPropagateStatus(t *testing.T) {
	parsedUrl, _ := url.Parse("http://test-predictor-default.default.example.com")
	cases := []struct {
		name          string
		ServiceStatus knservingv1.ServiceStatus
		status        InferenceServiceStatus
		isReady       bool
	}{
		{
			name: "Status with Traffic Routing for Latest Revision",
			ServiceStatus: knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Foo",
							Status: corev1.ConditionTrue,
						},
						{
							Type:   "RoutesReady",
							Status: corev1.ConditionTrue,
						},
						{
							Type:   "ConfigurationsReady",
							Status: corev1.ConditionTrue,
						},
						{
							Type:   knservingv1.ServiceConditionReady,
							Status: corev1.ConditionTrue,
						},
					},
				},
				ConfigurationStatusFields: knservingv1.ConfigurationStatusFields{
					LatestReadyRevisionName: "test-predictor-default-0001",
				},
				RouteStatusFields: knservingv1.RouteStatusFields{
					Traffic: []knservingv1.TrafficTarget{
						{
							RevisionName:   "test-predictor-default-0001",
							Percent:        proto.Int64(100),
							LatestRevision: proto.Bool(true),
						},
					},
					Address: &duckv1.Addressable{},
					URL:     (*apis.URL)(parsedUrl),
				},
			},
			status:  InferenceServiceStatus{},
			isReady: true,
		},
		{
			name: "Status with Traffic Routing for Rolledout Revision",
			ServiceStatus: knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Foo",
							Status: corev1.ConditionTrue,
						},
						{
							Type:   "RoutesReady",
							Status: corev1.ConditionTrue,
						},
						{
							Type:   "ConfigurationsReady",
							Status: corev1.ConditionTrue,
						},
						{
							Type:   knservingv1.ServiceConditionReady,
							Status: corev1.ConditionTrue,
						},
					},
				},
				ConfigurationStatusFields: knservingv1.ConfigurationStatusFields{
					LatestReadyRevisionName:   "test-predictor-default-0001",
					LatestCreatedRevisionName: "test-predictor-default-0001",
				},
				RouteStatusFields: knservingv1.RouteStatusFields{
					Traffic: []knservingv1.TrafficTarget{
						{
							RevisionName:   "test-predictor-default-0001",
							Percent:        proto.Int64(90),
							LatestRevision: proto.Bool(true),
						},
					},
					Address: &duckv1.Addressable{},
					URL:     (*apis.URL)(parsedUrl),
				},
			},
			status: InferenceServiceStatus{
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
			},
			isReady: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.status.PropagateStatus(PredictorComponent, &tc.ServiceStatus)
			if e, a := tc.isReady, tc.status.IsConditionReady(PredictorReady); e != a {
				t.Errorf("%q expected: %v got: %v conditions: %v", tc.name, e, a, tc.status.Conditions)
			}
			if e, a := tc.status.Components[PredictorComponent].Traffic[0], tc.ServiceStatus.Traffic[0]; e != a {
				t.Errorf("%q expected: %v got: %v", tc.name, e, a)
			}
		})
	}
}

func TestInferenceServiceStatus_PropagateModelStatus(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		isvcStatus               *InferenceServiceStatus
		statusSpec               ComponentStatusSpec
		podList                  *corev1.PodList
		rawDeployment            bool
		serviceStatus            *knservingv1.ServiceStatus
		expectedRevisionStates   *ModelRevisionStates
		expectedTransitionStatus TransitionStatus
		expectedFailureInfo      *FailureInfo
		expectedReturnValue      bool
	}{
		"pod list is empty": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items:    []corev1.Pod{},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "True",
						},
					},
				},
			},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: "",
				TargetModelState: Pending,
			},
			expectedTransitionStatus: InProgress,
			expectedFailureInfo:      nil,
			expectedReturnValue:      true,
		},
		"pod list is empty but knative has an error": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{ // pod list is empty because the revision failed and scaled down to 0
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items:    []corev1.Pod{},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:    "Ready",
							Status:  "False",
							Reason:  "RevisionFailed",
							Message: "For testing",
						},
					},
				},
			},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: "",
				TargetModelState: FailedToLoad,
			},
			expectedTransitionStatus: BlockedByFailedLoad,
			expectedFailureInfo:      nil,
			expectedReturnValue:      true,
		},
		"kserve container in pending state": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: constants.InferenceServiceContainerName,
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{
									Name:                 constants.InferenceServiceContainerName,
									State:                corev1.ContainerState{},
									LastTerminationState: corev1.ContainerState{},
									Ready:                false,
									RestartCount:         0,
									Image:                "",
									ImageID:              "",
									ContainerID:          "",
									Started:              nil,
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "True",
						},
					},
				},
			},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: "",
				TargetModelState: Pending,
			},
			expectedTransitionStatus: InProgress,
			expectedFailureInfo:      nil,
			expectedReturnValue:      true,
		},
		"kserve container failed due to an error": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: constants.InferenceServiceContainerName,
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{
									Name: constants.InferenceServiceContainerName,
									State: corev1.ContainerState{
										Terminated: &corev1.ContainerStateTerminated{
											ExitCode: 1,
											Reason:   constants.StateReasonError,
											Message:  "For testing",
										},
									},
									LastTerminationState: corev1.ContainerState{},
									Ready:                false,
									RestartCount:         0,
									Image:                "",
									ImageID:              "",
									ContainerID:          "",
									Started:              nil,
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "True",
						},
					},
				},
			},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: "",
				TargetModelState: FailedToLoad,
			},
			expectedTransitionStatus: BlockedByFailedLoad,
			expectedFailureInfo: &FailureInfo{
				Reason:   ModelLoadFailed,
				Message:  "For testing",
				ExitCode: 1,
			},
			expectedReturnValue: true,
		},
		"kserve container failed due to crash loopBackOff": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: constants.InferenceServiceContainerName,
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{
									Name: constants.InferenceServiceContainerName,
									State: corev1.ContainerState{
										Waiting: &corev1.ContainerStateWaiting{
											Reason:  constants.StateReasonCrashLoopBackOff,
											Message: "For testing",
										},
									},
									LastTerminationState: corev1.ContainerState{
										Terminated: &corev1.ContainerStateTerminated{
											Reason:   constants.StateReasonCrashLoopBackOff,
											Message:  "For testing",
											ExitCode: 1,
										},
									},
									Ready:        false,
									RestartCount: 0,
									Image:        "",
									ImageID:      "",
									ContainerID:  "",
									Started:      nil,
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "True",
						},
					},
				},
			},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: "",
				TargetModelState: FailedToLoad,
			},
			expectedTransitionStatus: BlockedByFailedLoad,
			expectedFailureInfo: &FailureInfo{
				Reason:   ModelLoadFailed,
				Message:  "For testing",
				ExitCode: 1,
			},
			expectedReturnValue: true,
		},
		"storage initializer failed due to an error": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: constants.StorageInitializerContainerName,
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							InitContainerStatuses: []corev1.ContainerStatus{
								{
									Name: constants.StorageInitializerContainerName,
									State: corev1.ContainerState{
										Terminated: &corev1.ContainerStateTerminated{
											ExitCode: 1,
											Reason:   constants.StateReasonError,
											Message:  "For testing",
										},
									},
									LastTerminationState: corev1.ContainerState{},
									Ready:                false,
									RestartCount:         0,
									Image:                "",
									ImageID:              "",
									ContainerID:          "",
									Started:              nil,
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "True",
						},
					},
				},
			},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: "",
				TargetModelState: FailedToLoad,
			},
			expectedTransitionStatus: BlockedByFailedLoad,
			expectedFailureInfo: &FailureInfo{
				Reason:   ModelLoadFailed,
				Message:  "For testing",
				ExitCode: 1,
			},
			expectedReturnValue: true,
		},
		"storage initializer failed due to crash loopBackOff": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: constants.StorageInitializerContainerName,
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							InitContainerStatuses: []corev1.ContainerStatus{
								{
									Name: constants.StorageInitializerContainerName,
									State: corev1.ContainerState{
										Waiting: &corev1.ContainerStateWaiting{
											Reason:  constants.StateReasonCrashLoopBackOff,
											Message: "For testing",
										},
									},
									LastTerminationState: corev1.ContainerState{
										Terminated: &corev1.ContainerStateTerminated{
											Reason:   constants.StateReasonCrashLoopBackOff,
											Message:  "For testing",
											ExitCode: 1,
										},
									},
									Ready:        false,
									RestartCount: 0,
									Image:        "",
									ImageID:      "",
									ContainerID:  "",
									Started:      nil,
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "Unknown",
						},
					},
				},
			},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: "",
				TargetModelState: FailedToLoad,
			},
			expectedTransitionStatus: BlockedByFailedLoad,
			expectedFailureInfo: &FailureInfo{
				Reason:   ModelLoadFailed,
				Message:  "For testing",
				ExitCode: 1,
			},
			expectedReturnValue: true,
		},
		"storage initializer in running state": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: constants.StorageInitializerContainerName,
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							InitContainerStatuses: []corev1.ContainerStatus{
								{
									Name: constants.StorageInitializerContainerName,
									State: corev1.ContainerState{
										Running: &corev1.ContainerStateRunning{
											StartedAt: metav1.Time{},
										},
									},
									LastTerminationState: corev1.ContainerState{},
									Ready:                false,
									RestartCount:         0,
									Image:                "",
									ImageID:              "",
									ContainerID:          "",
									Started:              proto.Bool(true),
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "True",
						},
					},
				},
			},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: "",
				TargetModelState: Loading,
			},
			expectedTransitionStatus: InProgress,
			expectedFailureInfo:      nil,
			expectedReturnValue:      true,
		},
		"storage initializer in running state but it has a previous error": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: constants.StorageInitializerContainerName,
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							InitContainerStatuses: []corev1.ContainerStatus{
								{
									Name: constants.StorageInitializerContainerName,
									State: corev1.ContainerState{
										Running: &corev1.ContainerStateRunning{
											StartedAt: metav1.Time{},
										},
									},
									LastTerminationState: corev1.ContainerState{
										Terminated: &corev1.ContainerStateTerminated{
											Reason:   constants.StateReasonCrashLoopBackOff,
											Message:  "For testing",
											ExitCode: 1,
										},
									},
									Ready:        false,
									RestartCount: 0,
									Image:        "",
									ImageID:      "",
									ContainerID:  "",
									Started:      proto.Bool(true),
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:    "Ready",
							Status:  "False",
							Reason:  "RevisionFailed",
							Message: "For testing",
						},
					},
				},
			},
			expectedRevisionStates:   nil, // This field is not changed in this use case
			expectedTransitionStatus: "",  // This field is not changed in this use case
			expectedFailureInfo:      nil, // This field is not changed in this use case
			expectedReturnValue:      false,
		},
		"kserve container is ready": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionTrue,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "test-predictor-default-0001",
				LatestCreatedRevision:     "test-predictor-default-0001",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "test-predictor-default-0001",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: constants.InferenceServiceContainerName,
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{
									Name: constants.InferenceServiceContainerName,
									State: corev1.ContainerState{
										Running: &corev1.ContainerStateRunning{},
									},
									Ready:        true,
									RestartCount: 0,
									Image:        "",
									ImageID:      "",
									ContainerID:  "",
									Started:      proto.Bool(true),
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "True",
						},
					},
				},
			},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: Loaded,
				TargetModelState: Loaded,
			},
			expectedTransitionStatus: UpToDate,
			expectedFailureInfo:      nil,
			expectedReturnValue:      true,
		},
		"raw deployment is ready": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionTrue,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "test-predictor-default-0001",
				LatestCreatedRevision:     "test-predictor-default-0001",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "test-predictor-default-0001",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: constants.InferenceServiceContainerName,
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{
									Name: constants.InferenceServiceContainerName,
									State: corev1.ContainerState{
										Running: &corev1.ContainerStateRunning{},
									},
									Ready:        true,
									RestartCount: 0,
									Image:        "",
									ImageID:      "",
									ContainerID:  "",
									Started:      proto.Bool(true),
								},
							},
						},
					},
				},
			},
			rawDeployment: true,
			serviceStatus: &knservingv1.ServiceStatus{},
			expectedRevisionStates: &ModelRevisionStates{
				ActiveModelState: Loaded,
				TargetModelState: Loaded,
			},
			expectedTransitionStatus: UpToDate,
			expectedFailureInfo:      nil,
			expectedReturnValue:      true,
		},
		"skip containers other than kserve": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: "test-container",
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{
									Name:                 "test-container",
									State:                corev1.ContainerState{},
									LastTerminationState: corev1.ContainerState{},
									Ready:                false,
									RestartCount:         0,
									Image:                "",
									ImageID:              "",
									ContainerID:          "",
									Started:              nil,
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "True",
						},
					},
				},
			},
			expectedRevisionStates:   nil,
			expectedTransitionStatus: "",
			expectedFailureInfo:      nil,
			expectedReturnValue:      true,
		},
		"skip initcontainers other than storage initializer": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			statusSpec: ComponentStatusSpec{
				LatestReadyRevision:       "",
				LatestCreatedRevision:     "",
				PreviousRolledoutRevision: "",
				LatestRolledoutRevision:   "",
				Traffic:                   nil,
				URL:                       nil,
				RestURL:                   nil,
				GrpcURL:                   nil,
				Address:                   nil,
			},
			podList: &corev1.PodList{
				TypeMeta: metav1.TypeMeta{},
				ListMeta: metav1.ListMeta{},
				Items: []corev1.Pod{
					{
						TypeMeta: metav1.TypeMeta{},
						ObjectMeta: metav1.ObjectMeta{
							Name: "test-container",
						},
						Spec: corev1.PodSpec{},
						Status: corev1.PodStatus{
							InitContainerStatuses: []corev1.ContainerStatus{
								{
									Name:                 "test-container",
									State:                corev1.ContainerState{},
									LastTerminationState: corev1.ContainerState{},
									Ready:                false,
									RestartCount:         0,
									Image:                "",
									ImageID:              "",
									ContainerID:          "",
									Started:              nil,
								},
							},
						},
					},
				},
			},
			rawDeployment: false,
			serviceStatus: &knservingv1.ServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: "True",
						},
					},
				},
			},
			expectedRevisionStates:   nil,
			expectedTransitionStatus: "",
			expectedFailureInfo:      nil,
			expectedReturnValue:      true,
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			rstatus := scenario.isvcStatus.PropagateModelStatus(scenario.statusSpec, scenario.podList, scenario.rawDeployment, scenario.serviceStatus)

			g.Expect(rstatus).To(gomega.Equal(scenario.expectedReturnValue))
			g.Expect(scenario.isvcStatus.ModelStatus.ModelRevisionStates).To(gomega.Equal(scenario.expectedRevisionStates))
			g.Expect(scenario.isvcStatus.ModelStatus.TransitionStatus).To(gomega.Equal(scenario.expectedTransitionStatus))
			g.Expect(scenario.isvcStatus.ModelStatus.LastFailureInfo).To(gomega.Equal(scenario.expectedFailureInfo))
		})
	}
}

func TestPropagateModelStatus_ReadyPodsCountingOnly(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	// Test case that specifically verifies PropagateModelStatus only counts ready pods
	// regardless of model state transitions or other conditions
	scenarios := map[string]struct {
		name                    string
		initialModelState       ModelState
		initialTransitionStatus TransitionStatus
		podList                 *corev1.PodList
		rawDeployment           bool
		serviceStatus           *knservingv1.ServiceStatus
		statusSpec              ComponentStatusSpec
		expectedReadyCount      int
	}{
		"ready pods count independent of Loading state": {
			initialModelState:       Loading,
			initialTransitionStatus: InProgress,
			podList: &corev1.PodList{Items: []corev1.Pod{
				{Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}},  // Ready
				{Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}},  // Ready
				{Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}}}, // Unready
			}},
			rawDeployment:      true,
			serviceStatus:      &knservingv1.ServiceStatus{},
			statusSpec:         ComponentStatusSpec{LatestReadyRevision: "test", LatestCreatedRevision: "test"},
			expectedReadyCount: 2,
		},
		"ready pods count independent of FailedToLoad state": {
			initialModelState:       FailedToLoad,
			initialTransitionStatus: BlockedByFailedLoad,
			podList: &corev1.PodList{Items: []corev1.Pod{
				{Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}},  // Ready
				{Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}}}, // Unready
			}},
			rawDeployment:      true,
			serviceStatus:      &knservingv1.ServiceStatus{},
			statusSpec:         ComponentStatusSpec{LatestReadyRevision: "test", LatestCreatedRevision: "test"},
			expectedReadyCount: 1,
		},
		"ready pods count independent of Pending state": {
			initialModelState:       Pending,
			initialTransitionStatus: InProgress,
			podList: &corev1.PodList{Items: []corev1.Pod{
				{Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}, // Ready
				{Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{}}},                                                      // Unready (pending)
			}},
			rawDeployment:      true,
			serviceStatus:      &knservingv1.ServiceStatus{},
			statusSpec:         ComponentStatusSpec{LatestReadyRevision: "test", LatestCreatedRevision: "test"},
			expectedReadyCount: 1,
		},
		"no ready pods in any state": {
			initialModelState:       Loaded,
			initialTransitionStatus: UpToDate,
			podList: &corev1.PodList{Items: []corev1.Pod{
				{Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}}}, // Unready
				{Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{}}},                                                       // Unready (pending)
			}},
			rawDeployment:      true,
			serviceStatus:      &knservingv1.ServiceStatus{},
			statusSpec:         ComponentStatusSpec{LatestReadyRevision: "test", LatestCreatedRevision: "test"},
			expectedReadyCount: 0,
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			isvcStatus := &InferenceServiceStatus{
				ModelStatus: ModelStatus{
					TransitionStatus: scenario.initialTransitionStatus,
					ModelRevisionStates: &ModelRevisionStates{
						ActiveModelState: scenario.initialModelState,
						TargetModelState: scenario.initialModelState,
					},
				},
			}

			returnValue := isvcStatus.PropagateModelStatus(scenario.statusSpec, scenario.podList, scenario.rawDeployment, scenario.serviceStatus)

			g.Expect(returnValue).To(gomega.BeTrue())
			g.Expect(isvcStatus.ModelStatus.ModelCopies).ToNot(gomega.BeNil())
			g.Expect(isvcStatus.ModelStatus.ModelCopies.TotalCopies).To(gomega.Equal(scenario.expectedReadyCount))

			// Verify consistency with countReadyPods
			directCount := countReadyPods(scenario.podList)
			g.Expect(isvcStatus.ModelStatus.ModelCopies.TotalCopies).To(gomega.Equal(directCount))
		})
	}
}

func TestInferenceServiceStatus_UpdateModelRevisionStates(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		isvcStatus       *InferenceServiceStatus
		transitionStatus TransitionStatus
		failureInfo      *FailureInfo
		expected         ModelStatus
	}{
		"simple": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			transitionStatus: InProgress,
			failureInfo:      nil,
			expected: ModelStatus{
				TransitionStatus: InProgress,
				LastFailureInfo:  nil,
			},
		},
		"invalid spec with nil modelRevisionStates": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{},
			},
			transitionStatus: InvalidSpec,
			failureInfo: &FailureInfo{
				Reason:   ModelLoadFailed,
				Message:  "For testing",
				ExitCode: 1,
			},
			expected: ModelStatus{
				TransitionStatus:    InvalidSpec,
				ModelRevisionStates: &ModelRevisionStates{TargetModelState: FailedToLoad},
				LastFailureInfo: &FailureInfo{
					Reason:   ModelLoadFailed,
					Message:  "For testing",
					ExitCode: 1,
				},
			},
		},
		"invalid spec with modelRevisionStates": {
			isvcStatus: &InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   "Ready",
							Status: corev1.ConditionFalse,
						},
					},
				},
				Address: &duckv1.Addressable{},
				URL:     &apis.URL{},
				Components: map[ComponentType]ComponentStatusSpec{
					PredictorComponent: {
						LatestRolledoutRevision: "test-predictor-default-0001",
					},
				},
				ModelStatus: ModelStatus{
					ModelRevisionStates: &ModelRevisionStates{TargetModelState: Loading},
				},
			},
			transitionStatus: InvalidSpec,
			failureInfo: &FailureInfo{
				Reason:   ModelLoadFailed,
				Message:  "For testing",
				ExitCode: 1,
			},
			expected: ModelStatus{
				TransitionStatus:    InvalidSpec,
				ModelRevisionStates: &ModelRevisionStates{TargetModelState: FailedToLoad},
				LastFailureInfo: &FailureInfo{
					Reason:   ModelLoadFailed,
					Message:  "For testing",
					ExitCode: 1,
				},
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			scenario.isvcStatus.UpdateModelTransitionStatus(scenario.transitionStatus, scenario.failureInfo)

			g.Expect(scenario.isvcStatus.ModelStatus).To(gomega.Equal(scenario.expected))
		})
	}
}

func TestGetDeploymentCondition_SingleDeployment(t *testing.T) {
	now := metav1.Now()
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "predictor",
		},
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionTrue,
					Reason:             "MinimumReplicasAvailable",
					Message:            "Deployment has minimum availability.",
					LastTransitionTime: now,
				},
			},
		},
	}
	condition := getDeploymentCondition([]*appsv1.Deployment{deployment}, appsv1.DeploymentAvailable)
	if condition.Type != apis.ConditionType(appsv1.DeploymentAvailable) {
		t.Errorf("expected condition type %v, got %v", appsv1.DeploymentAvailable, condition.Type)
	}
	if condition.Status != corev1.ConditionTrue {
		t.Errorf("expected condition status %v, got %v", corev1.ConditionTrue, condition.Status)
	}
	if condition.Message != "Deployment has minimum availability." {
		t.Errorf("expected message %q, got %q", "Deployment has minimum availability.", condition.Message)
	}
	if condition.Reason != "MinimumReplicasAvailable" {
		t.Errorf("expected reason %q, got %q", "MinimumReplicasAvailable", condition.Reason)
	}
	if !condition.LastTransitionTime.Inner.Equal(&now) {
		t.Errorf("expected last transition time %v, got %v", now, condition.LastTransitionTime.Inner)
	}
}

func TestGetDeploymentCondition_MultiDeployment_AllTrue(t *testing.T) {
	now := metav1.Now()
	headDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "predictor",
		},
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionTrue,
					Reason:             "HeadReady",
					Message:            "Head node ready.",
					LastTransitionTime: now,
				},
			},
		},
	}
	workerDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "predictor-worker",
		},
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionTrue,
					Reason:             "WorkerReady",
					Message:            "Worker node ready.",
					LastTransitionTime: now,
				},
			},
		},
	}
	condition := getDeploymentCondition([]*appsv1.Deployment{headDeployment, workerDeployment}, appsv1.DeploymentAvailable)
	if condition.Type != apis.ConditionType(appsv1.DeploymentAvailable) {
		t.Errorf("expected condition type %v, got %v", appsv1.DeploymentAvailable, condition.Type)
	}
	if condition.Status != corev1.ConditionTrue {
		t.Errorf("expected condition status %v, got %v", corev1.ConditionTrue, condition.Status)
	}
	expectedMsg := "predictor-container: Head node ready., worker-container: Worker node ready."
	if condition.Message != expectedMsg {
		t.Errorf("expected message %q, got %q", expectedMsg, condition.Message)
	}
	expectedReason := "predictor-container: HeadReady, worker-container: WorkerReady"
	if condition.Reason != expectedReason {
		t.Errorf("expected reason %q, got %q", expectedReason, condition.Reason)
	}
	if !condition.LastTransitionTime.Inner.Equal(&now) {
		t.Errorf("expected last transition time %v, got %v", now, condition.LastTransitionTime.Inner)
	}
}

func TestGetDeploymentCondition_MultiDeployment_SameReason(t *testing.T) {
	now := metav1.Now()
	headDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "predictor",
		},
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentProgressing,
					Status:             corev1.ConditionTrue,
					Reason:             "NewReplicaSetAvailable",
					Message:            "Head progressed.",
					LastTransitionTime: now,
				},
			},
		},
	}
	workerDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "predictor-worker",
		},
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentProgressing,
					Status:             corev1.ConditionTrue,
					Reason:             "NewReplicaSetAvailable",
					Message:            "Worker progressed.",
					LastTransitionTime: now,
				},
			},
		},
	}
	condition := getDeploymentCondition([]*appsv1.Deployment{headDeployment, workerDeployment}, appsv1.DeploymentProgressing)
	if condition.Status != corev1.ConditionTrue {
		t.Errorf("expected condition status %v, got %v", corev1.ConditionTrue, condition.Status)
	}
	expectedReason := "NewReplicaSetAvailable"
	if condition.Reason != expectedReason {
		t.Errorf("expected reason %q, got %q", expectedReason, condition.Reason)
	}
}

func TestGetDeploymentCondition_MultiDeployment_OneFalse(t *testing.T) {
	now := metav1.Now()
	headDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "predictor",
		},
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionTrue,
					Reason:             "HeadReady",
					Message:            "Head node ready.",
					LastTransitionTime: now,
				},
			},
		},
	}
	workerDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "predictor-worker",
		},
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionFalse,
					Reason:             "WorkerNotReady",
					Message:            "Worker node not ready.",
					LastTransitionTime: now,
				},
			},
		},
	}
	condition := getDeploymentCondition([]*appsv1.Deployment{headDeployment, workerDeployment}, appsv1.DeploymentAvailable)
	if condition.Type != apis.ConditionType(appsv1.DeploymentAvailable) {
		t.Errorf("expected condition type %v, got %v", appsv1.DeploymentAvailable, condition.Type)
	}
	if condition.Status != corev1.ConditionFalse {
		t.Errorf("expected condition status %v, got %v", corev1.ConditionFalse, condition.Status)
	}
	expectedMsg := "predictor-container: Head node ready., worker-container: Worker node not ready."
	if condition.Message != expectedMsg {
		t.Errorf("expected message %q, got %q", expectedMsg, condition.Message)
	}
	expectedReason := "predictor-container: HeadReady, worker-container: WorkerNotReady"
	if condition.Reason != expectedReason {
		t.Errorf("expected reason %q, got %q", expectedReason, condition.Reason)
	}
	if !condition.LastTransitionTime.Inner.Equal(&now) {
		t.Errorf("expected last transition time %v, got %v", now, condition.LastTransitionTime.Inner)
	}
}

func TestPropagateRawStatus_MultiNode_AvailableTrueProgressingNonStandard(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		progressingReason   string
		expectedReadyStatus bool
	}{
		"Progressing reason MinimumReplicasAvailable (non-standard) with Available=True should be ready": {
			progressingReason:   "MinimumReplicasAvailable",
			expectedReadyStatus: true,
		},
		"Progressing reason ReplicaSetUpdated with Available=True should be ready": {
			progressingReason:   "ReplicaSetUpdated",
			expectedReadyStatus: true,
		},
		"Progressing reason NewReplicaSetAvailable with Available=True should be ready": {
			progressingReason:   "NewReplicaSetAvailable",
			expectedReadyStatus: true,
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			now := metav1.Now()
			headDeployment := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-predictor",
				},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{
							Type:               appsv1.DeploymentAvailable,
							Status:             corev1.ConditionTrue,
							Reason:             "MinimumReplicasAvailable",
							Message:            "Deployment has minimum availability.",
							LastTransitionTime: now,
						},
						{
							Type:               appsv1.DeploymentProgressing,
							Status:             corev1.ConditionTrue,
							Reason:             scenario.progressingReason,
							Message:            "progressing",
							LastTransitionTime: now,
						},
					},
				},
			}
			workerDeployment := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-predictor" + constants.WorkerNodeSuffix,
				},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{
							Type:               appsv1.DeploymentAvailable,
							Status:             corev1.ConditionTrue,
							Reason:             "MinimumReplicasAvailable",
							Message:            "Deployment has minimum availability.",
							LastTransitionTime: now,
						},
						{
							Type:               appsv1.DeploymentProgressing,
							Status:             corev1.ConditionTrue,
							Reason:             scenario.progressingReason,
							Message:            "progressing",
							LastTransitionTime: now,
						},
					},
				},
			}

			status := &InferenceServiceStatus{
				Status:      duckv1.Status{},
				Address:     &duckv1.Addressable{},
				URL:         &apis.URL{},
				ModelStatus: ModelStatus{},
			}
			parsedUrl, _ := url.Parse("http://test-predictor-default.default.example.com")
			testUrl := (*apis.URL)(parsedUrl)
			deploymentList := []*appsv1.Deployment{headDeployment, workerDeployment}
			status.PropagateRawStatus(PredictorComponent, deploymentList, testUrl)
			res := status.IsConditionReady(PredictorReady)

			g.Expect(res).To(gomega.Equal(scenario.expectedReadyStatus))
		})
	}
}

func TestPropagateRawStatus_MultiNode_PartialRollout_AvailableTrue(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	now := metav1.Now()
	headDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-predictor",
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1,
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionTrue,
					Reason:             "MinimumReplicasAvailable",
					Message:            "Deployment has minimum availability.",
					LastTransitionTime: now,
				},
				{
					Type:               appsv1.DeploymentProgressing,
					Status:             corev1.ConditionTrue,
					Reason:             "NewReplicaSetAvailable",
					Message:            "Head has progressed.",
					LastTransitionTime: now,
				},
			},
		},
	}
	workerDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-predictor" + constants.WorkerNodeSuffix,
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1,
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionTrue,
					Reason:             "MinimumReplicasAvailable",
					Message:            "Deployment has minimum availability.",
					LastTransitionTime: now,
				},
				{
					Type:               appsv1.DeploymentProgressing,
					Status:             corev1.ConditionTrue,
					Reason:             "ReplicaSetUpdated",
					Message:            "Worker still updating.",
					LastTransitionTime: now,
				},
			},
		},
	}

	status := &InferenceServiceStatus{
		Status:      duckv1.Status{},
		Address:     &duckv1.Addressable{},
		URL:         &apis.URL{},
		ModelStatus: ModelStatus{},
	}
	parsedUrl, _ := url.Parse("http://test-predictor-default.default.example.com")
	testUrl := (*apis.URL)(parsedUrl)
	deploymentList := []*appsv1.Deployment{headDeployment, workerDeployment}
	status.PropagateRawStatus(PredictorComponent, deploymentList, testUrl)

	condition := status.GetCondition(PredictorReady)
	g.Expect(condition).ToNot(gomega.BeNil())
	// Available=True for both, so even though not all segments have NewReplicaSetAvailable,
	// the Available guard prevents downgrade to Unknown. ISVC should still be ready.
	g.Expect(condition.Status).To(gomega.Equal(corev1.ConditionTrue))
}

func TestPropagateRawStatus_MultiNode_AvailableFalseProgressingOngoing(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	now := metav1.Now()
	headDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-predictor",
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1,
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionFalse,
					Reason:             "MinimumReplicasUnavailable",
					Message:            "Deployment does not have minimum availability.",
					LastTransitionTime: now,
				},
				{
					Type:               appsv1.DeploymentProgressing,
					Status:             corev1.ConditionTrue,
					Reason:             "ReplicaSetUpdated",
					Message:            "Updated to new replica set",
					LastTransitionTime: now,
				},
			},
		},
	}
	workerDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-predictor" + constants.WorkerNodeSuffix,
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1,
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionFalse,
					Reason:             "MinimumReplicasUnavailable",
					Message:            "Deployment does not have minimum availability.",
					LastTransitionTime: now,
				},
				{
					Type:               appsv1.DeploymentProgressing,
					Status:             corev1.ConditionTrue,
					Reason:             "ReplicaSetUpdated",
					Message:            "Updated to new replica set",
					LastTransitionTime: now,
				},
			},
		},
	}

	status := &InferenceServiceStatus{
		Status:      duckv1.Status{},
		Address:     &duckv1.Addressable{},
		URL:         &apis.URL{},
		ModelStatus: ModelStatus{},
	}
	parsedUrl, _ := url.Parse("http://test-predictor-default.default.example.com")
	testUrl := (*apis.URL)(parsedUrl)
	deploymentList := []*appsv1.Deployment{headDeployment, workerDeployment}
	status.PropagateRawStatus(PredictorComponent, deploymentList, testUrl)

	condition := status.GetCondition(PredictorReady)
	g.Expect(condition).ToNot(gomega.BeNil())
	g.Expect(condition.Status).To(gomega.Equal(corev1.ConditionFalse))
}

func TestGetDeploymentCondition_SingleDeployment_NoMatchingCondition(t *testing.T) {
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "predictor",
		},
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:    appsv1.DeploymentProgressing,
					Status:  corev1.ConditionTrue,
					Reason:  "NewReplicaSetAvailable",
					Message: "ReplicaSet \"predictor-xxx\" has successfully progressed.",
				},
			},
		},
	}
	condition := getDeploymentCondition([]*appsv1.Deployment{deployment}, appsv1.DeploymentAvailable)
	if condition.Type != "" {
		t.Errorf("expected empty condition type, got %v", condition.Type)
	}
	if condition.Status != "" {
		t.Errorf("expected empty condition status, got %v", condition.Status)
	}
	if condition.Message != "" {
		t.Errorf("expected empty message, got %q", condition.Message)
	}
	if condition.Reason != "" {
		t.Errorf("expected empty reason, got %q", condition.Reason)
	}
}

func TestPropagateCrossComponentStatus(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	// Helper to create a status with a given condition
	setComponentCondition := func(ss *InferenceServiceStatus, condType apis.ConditionType, status corev1.ConditionStatus) {
		cond := &apis.Condition{
			Type:   condType,
			Status: status,
		}
		ss.SetCondition(condType, cond)
	}

	t.Run("All components ready sets RoutesReady True", func(t *testing.T) {
		ss := &InferenceServiceStatus{}
		ss.InitializeConditions()
		setComponentCondition(ss, PredictorRouteReady, corev1.ConditionTrue)
		setComponentCondition(ss, ExplainerRoutesReady, corev1.ConditionTrue)
		setComponentCondition(ss, TransformerRouteReady, corev1.ConditionTrue)

		ss.PropagateCrossComponentStatus([]ComponentType{PredictorComponent, ExplainerComponent, TransformerComponent}, RoutesReady)
		cond := ss.GetCondition(RoutesReady)
		g.Expect(cond).NotTo(gomega.BeNil())
		g.Expect(cond.Status).To(gomega.Equal(corev1.ConditionTrue))
	})

	t.Run("One component not ready sets RoutesReady False", func(t *testing.T) {
		ss := &InferenceServiceStatus{}
		ss.InitializeConditions()
		setComponentCondition(ss, PredictorRouteReady, corev1.ConditionTrue)
		setComponentCondition(ss, ExplainerRoutesReady, corev1.ConditionFalse)
		setComponentCondition(ss, TransformerRouteReady, corev1.ConditionTrue)

		ss.PropagateCrossComponentStatus([]ComponentType{PredictorComponent, ExplainerComponent, TransformerComponent}, RoutesReady)
		cond := ss.GetCondition(RoutesReady)
		g.Expect(cond).NotTo(gomega.BeNil())
		g.Expect(cond.Status).To(gomega.Equal(corev1.ConditionFalse))
		g.Expect(cond.Reason).To(gomega.Equal("ExplainerRoutesReady not ready"))
	})

	t.Run("One component unknown sets RoutesReady Unknown", func(t *testing.T) {
		ss := &InferenceServiceStatus{}
		ss.InitializeConditions()
		setComponentCondition(ss, PredictorRouteReady, corev1.ConditionTrue)
		setComponentCondition(ss, ExplainerRoutesReady, corev1.ConditionUnknown)
		setComponentCondition(ss, TransformerRouteReady, corev1.ConditionTrue)

		ss.PropagateCrossComponentStatus([]ComponentType{PredictorComponent, ExplainerComponent, TransformerComponent}, RoutesReady)
		cond := ss.GetCondition(RoutesReady)
		g.Expect(cond).NotTo(gomega.BeNil())
		g.Expect(cond.Status).To(gomega.Equal(corev1.ConditionUnknown))
		g.Expect(cond.Reason).To(gomega.Equal("ExplainerRoutesReady not ready"))
	})

	t.Run("No components sets nothing", func(t *testing.T) {
		ss := &InferenceServiceStatus{}
		ss.InitializeConditions()
		ss.PropagateCrossComponentStatus([]ComponentType{}, RoutesReady)
		cond := ss.GetCondition(RoutesReady)
		// Should still be initialized, but True by default
		g.Expect(cond).NotTo(gomega.BeNil())
		g.Expect(cond.Status).To(gomega.Equal(corev1.ConditionTrue))
	})

	t.Run("Unknown conditionType does nothing", func(t *testing.T) {
		ss := &InferenceServiceStatus{}
		ss.InitializeConditions()
		ss.PropagateCrossComponentStatus([]ComponentType{PredictorComponent}, "UnknownConditionType")
		cond := ss.GetCondition("UnknownConditionType")
		g.Expect(cond).To(gomega.BeNil())
	})

	t.Run("All components ready sets LatestDeploymentReady True", func(t *testing.T) {
		ss := &InferenceServiceStatus{}
		ss.InitializeConditions()
		setComponentCondition(ss, PredictorConfigurationReady, corev1.ConditionTrue)
		setComponentCondition(ss, ExplainerConfigurationReady, corev1.ConditionTrue)
		setComponentCondition(ss, TransformerConfigurationReady, corev1.ConditionTrue)

		ss.PropagateCrossComponentStatus([]ComponentType{PredictorComponent, ExplainerComponent, TransformerComponent}, LatestDeploymentReady)
		cond := ss.GetCondition(LatestDeploymentReady)
		g.Expect(cond).NotTo(gomega.BeNil())
		g.Expect(cond.Status).To(gomega.Equal(corev1.ConditionTrue))
	})

	t.Run("One component not ready sets LatestDeploymentReady False", func(t *testing.T) {
		ss := &InferenceServiceStatus{}
		ss.InitializeConditions()
		setComponentCondition(ss, PredictorConfigurationReady, corev1.ConditionTrue)
		setComponentCondition(ss, ExplainerConfigurationReady, corev1.ConditionFalse)
		setComponentCondition(ss, TransformerConfigurationReady, corev1.ConditionTrue)

		ss.PropagateCrossComponentStatus([]ComponentType{PredictorComponent, ExplainerComponent, TransformerComponent}, LatestDeploymentReady)
		cond := ss.GetCondition(LatestDeploymentReady)
		g.Expect(cond).NotTo(gomega.BeNil())
		g.Expect(cond.Status).To(gomega.Equal(corev1.ConditionFalse))
		g.Expect(cond.Reason).To(gomega.Equal("ExplainerConfigurationReady not ready"))
	})
}

func TestInferenceServiceStatus_ClearCondition(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	status := &InferenceServiceStatus{}
	status.InitializeConditions()

	// Mark PredictorReady as True
	status.SetCondition(PredictorReady, &apis.Condition{
		Status: corev1.ConditionTrue,
	})
	g.Expect(status.GetCondition(PredictorReady)).NotTo(gomega.BeNil())
	g.Expect(status.IsConditionReady(PredictorReady)).To(gomega.BeTrue())

	// Clear PredictorReady
	status.ClearCondition(PredictorReady)
	cond := status.GetCondition(PredictorReady)
	g.Expect(cond).NotTo(gomega.BeNil())

	// Try clearing a condition that was never set
	status.ClearCondition(TransformerReady)
}

func TestEvaluateRawDeploymentConfigurationStatus(t *testing.T) {
	tests := []struct {
		name       string
		deployment *appsv1.Deployment
		wantStatus corev1.ConditionStatus
	}{
		{
			name:       "nil deployment",
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "stale generation",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 2},
				Status:     appsv1.DeploymentStatus{ObservedGeneration: 1},
			},
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "replica failure",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
						{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Reason: "FailedCreate", Message: "Failed to create replicas."},
					},
				},
			},
			wantStatus: corev1.ConditionFalse,
		},
		{
			name: "progressing condition missing",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
					},
				},
			},
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "progressing false",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded", Message: "Deployment exceeded deadline."},
					},
				},
			},
			wantStatus: corev1.ConditionFalse,
		},
		{
			name: "progressing unknown",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionUnknown, Reason: "ProgressUnknown", Message: "Rollout progress is unknown."},
					},
				},
			},
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "progressing true but rollout incomplete",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated", Message: "Waiting for rollout to finish."},
					},
				},
			},
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "available condition missing",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
					},
				},
			},
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "available false",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
						{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, Reason: "MinimumReplicasUnavailable", Message: "Deployment is not available."},
					},
				},
			},
			wantStatus: corev1.ConditionFalse,
		},
		{
			name: "available unknown",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
						{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionUnknown, Reason: "AvailabilityUnknown", Message: "Availability has not been determined."},
					},
				},
			},
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "updated replicas incomplete",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           1,
					UpdatedReplicas:    0,
					AvailableReplicas:  1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
						{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
					},
				},
			},
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "total replicas mismatch",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           0,
					UpdatedReplicas:    1,
					AvailableReplicas:  1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
						{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
					},
				},
			},
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "available replicas incomplete",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           1,
					UpdatedReplicas:    1,
					AvailableReplicas:  0,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
						{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
					},
				},
			},
			wantStatus: corev1.ConditionUnknown,
		},
		{
			name: "completed rollout",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           1,
					UpdatedReplicas:    1,
					AvailableReplicas:  1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable", Message: "Rollout complete."},
						{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
					},
				},
			},
			wantStatus: corev1.ConditionTrue,
		},
		{
			name: "replicas default to one when unset",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           1,
					UpdatedReplicas:    1,
					AvailableReplicas:  1,
					Conditions: []appsv1.DeploymentCondition{
						{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable", Message: "Rollout complete."},
						{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
					},
				},
			},
			wantStatus: corev1.ConditionTrue,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			condition := evaluateRawDeploymentConfigurationStatus(tt.deployment, PredictorConfigurationReady)
			if condition == nil {
				t.Fatal("expected a condition, got nil")
			}
			if condition.Type != PredictorConfigurationReady {
				t.Errorf("expected condition type %q, got %q", PredictorConfigurationReady, condition.Type)
			}
			if condition.Status != tt.wantStatus {
				t.Errorf("expected status %q, got %q", tt.wantStatus, condition.Status)
			}
		})
	}
}

func TestPropagateRawConfigurationStatus(t *testing.T) {
	tests := []struct {
		name          string
		component     ComponentType
		deployments   []*appsv1.Deployment
		conditionType apis.ConditionType
		wantStatus    corev1.ConditionStatus
	}{
		{
			name:      "predictor ready",
			component: PredictorComponent,
			deployments: []*appsv1.Deployment{
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			conditionType: PredictorConfigurationReady,
			wantStatus:    corev1.ConditionTrue,
		},
		{
			name:      "transformer ready",
			component: TransformerComponent,
			deployments: []*appsv1.Deployment{
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			conditionType: TransformerConfigurationReady,
			wantStatus:    corev1.ConditionTrue,
		},
		{
			name:      "explainer ready",
			component: ExplainerComponent,
			deployments: []*appsv1.Deployment{
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			conditionType: ExplainerConfigurationReady,
			wantStatus:    corev1.ConditionTrue,
		},
		{
			name:          "empty deployment list",
			component:     PredictorComponent,
			conditionType: PredictorConfigurationReady,
			wantStatus:    corev1.ConditionUnknown,
		},
		{
			name:          "nil deployment",
			component:     PredictorComponent,
			deployments:   []*appsv1.Deployment{nil},
			conditionType: PredictorConfigurationReady,
			wantStatus:    corev1.ConditionUnknown,
		},
		{
			name:      "unknown takes precedence over ready",
			component: PredictorComponent,
			deployments: []*appsv1.Deployment{
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated", Message: "Waiting for rollout."},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			conditionType: PredictorConfigurationReady,
			wantStatus:    corev1.ConditionUnknown,
		},
		{
			name:      "failure takes precedence over ready",
			component: PredictorComponent,
			deployments: []*appsv1.Deployment{
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded", Message: "Rollout failed."},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			conditionType: PredictorConfigurationReady,
			wantStatus:    corev1.ConditionFalse,
		},
		{
			name:      "failure takes precedence over unknown",
			component: PredictorComponent,
			deployments: []*appsv1.Deployment{
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated", Message: "Waiting for rollout."},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded", Message: "Rollout failed."},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			conditionType: PredictorConfigurationReady,
			wantStatus:    corev1.ConditionFalse,
		},
		{
			name:      "all deployments ready",
			component: PredictorComponent,
			deployments: []*appsv1.Deployment{
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Generation: 1},
					Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
						Conditions: []appsv1.DeploymentCondition{
							{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
							{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			conditionType: PredictorConfigurationReady,
			wantStatus:    corev1.ConditionTrue,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status := &InferenceServiceStatus{}
			status.InitializeConditions()
			status.PropagateRawConfigurationStatus(tt.component, tt.deployments)

			condition := status.GetCondition(tt.conditionType)
			if condition == nil {
				t.Fatalf("expected condition %q, got nil", tt.conditionType)
			}
			if condition.Status != tt.wantStatus {
				t.Errorf("expected status %q, got %q", tt.wantStatus, condition.Status)
			}
		})
	}
}

func TestPropagateRawConfigurationStatusUnsupportedComponent(t *testing.T) {
	status := &InferenceServiceStatus{}
	status.InitializeConditions()
	status.SetCondition(PredictorConfigurationReady, &apis.Condition{
		Type: PredictorConfigurationReady, Status: corev1.ConditionTrue,
		Reason: "Existing", Message: "Existing condition.",
	})

	status.PropagateRawConfigurationStatus(ComponentType("unsupported"), nil)

	condition := status.GetCondition(PredictorConfigurationReady)
	if condition == nil {
		t.Fatal("expected existing predictor condition to remain")
	}
	if condition.Status != corev1.ConditionTrue || condition.Reason != "Existing" || condition.Message != "Existing condition." {
		t.Errorf("expected existing condition to remain unchanged, got status %q, reason %q, message %q", condition.Status, condition.Reason, condition.Message)
	}
}

func TestCrossComponentFailurePrecedesUnknown(t *testing.T) {
	for _, conditionType := range []apis.ConditionType{RoutesReady, LatestDeploymentReady} {
		for _, components := range [][]ComponentType{
			{PredictorComponent, TransformerComponent},
			{TransformerComponent, PredictorComponent},
		} {
			status := &InferenceServiceStatus{}
			conditions := conditionsMapIndex[conditionType]
			status.SetCondition(conditions[PredictorComponent], &apis.Condition{Status: corev1.ConditionFalse})
			status.SetCondition(conditions[TransformerComponent], &apis.Condition{Status: corev1.ConditionUnknown})
			status.PropagateCrossComponentStatus(components, conditionType)
			condition := status.GetCondition(conditionType)
			if condition == nil || condition.Status != corev1.ConditionFalse || condition.Reason != string(conditions[PredictorComponent])+" not ready" {
				t.Errorf("%s with %v: expected predictor failure, got %+v", conditionType, components, condition)
			}
		}
	}
}
