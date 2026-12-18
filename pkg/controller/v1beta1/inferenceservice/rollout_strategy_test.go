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
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

var _ = Describe("Standard mode rollout strategy from the configmap", func() {
	It("creates the predictor Deployment when maxSurge and maxUnavailable are absolute numbers", func(ctx SpecContext) {
		// The shipped configmap documents absolute numbers such as "1". The API server
		// rejects them unless they reach the Deployment as integers.
		configs := getRawKubeTestConfigs()
		configs["deploy"] = `{
				"defaultDeploymentMode": "Standard",
				"deploymentRolloutStrategy": {
					"defaultRollout": {"maxSurge": "1", "maxUnavailable": "0"}
				}
			}`
		configMap := createInferenceServiceConfigMap(configs)
		Expect(k8sClient.Create(ctx, configMap)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) error {
			return client.IgnoreNotFound(k8sClient.Delete(ctx, configMap))
		})

		servingRuntime := getServingRuntime("tf-serving-rollout", "default")
		Expect(k8sClient.Create(ctx, &servingRuntime)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) error {
			return client.IgnoreNotFound(k8sClient.Delete(ctx, &servingRuntime))
		})

		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "rollout-absolute",
				Namespace:   "default",
				Annotations: getDefaultAnnotations(constants.AutoscalerClassHPA),
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{
					ComponentExtensionSpec: v1beta1.ComponentExtensionSpec{
						MinReplicas: ptr.To(int32(1)),
						MaxReplicas: 3,
					},
					Tensorflow: &v1beta1.TFServingSpec{
						PredictorExtensionSpec: getCommonPredictorExtensionSpec(),
					},
				},
			},
		}
		isvc.DefaultInferenceService(nil, nil, &v1beta1.SecurityConfig{AutoMountServiceAccountToken: false}, nil, nil)
		Expect(k8sClient.Create(context.Background(), isvc)).To(Succeed())
		DeferCleanup(deleteAndWaitGone, isvc)

		deployment := &appsv1.Deployment{}
		deploymentKey := types.NamespacedName{
			Name:      constants.PredictorServiceName(isvc.Name),
			Namespace: isvc.Namespace,
		}
		Eventually(func() error {
			return k8sClient.Get(ctx, deploymentKey, deployment)
		}, timeout, interval).Should(Succeed())

		rollingUpdate := deployment.Spec.Strategy.RollingUpdate
		Expect(rollingUpdate).NotTo(BeNil())
		Expect(rollingUpdate.MaxSurge).To(Equal(ptr.To(intstr.FromInt32(1))))
		Expect(rollingUpdate.MaxUnavailable).To(Equal(ptr.To(intstr.FromInt32(0))))
	})
})
