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

package llmisvc_test

import (
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
)

// TestRouterlessStatusAddressIncludesWorkloadServicePort verifies that, without
// a managed route, status.addresses points at the workload Service including its
// port, so the address can be dialed as-is.
func TestRouterlessStatusAddressIncludesWorkloadServicePort(t *testing.T) {
	tests := []struct {
		name        string
		router      *v1alpha2.RouterSpec
		annotations map[string]string
		enableTLS   bool
		expectedURL string
	}{
		{
			name:        "no router, TLS enabled",
			router:      nil,
			enableTLS:   true,
			expectedURL: "https://test-svc-kserve-workload-svc.test-ns.svc.cluster.local:8000",
		},
		{
			name:        "no router, TLS disabled",
			router:      nil,
			enableTLS:   false,
			expectedURL: "http://test-svc-kserve-workload-svc.test-ns.svc.cluster.local:8000",
		},
		{
			name:        "router without route",
			router:      &v1alpha2.RouterSpec{},
			enableTLS:   true,
			expectedURL: "https://test-svc-kserve-workload-svc.test-ns.svc.cluster.local:8000",
		},
		{
			name:        "no router, TLS turned off for the service",
			annotations: map[string]string{llmisvc.AnnotationDisableModelServerTLS: "true"},
			enableTLS:   true,
			expectedURL: "http://test-svc-kserve-workload-svc.test-ns.svc.cluster.local:8000",
		},
		{
			name:        "no router, the annotation does not turn TLS on",
			annotations: map[string]string{llmisvc.AnnotationDisableModelServerTLS: "false"},
			enableTLS:   false,
			expectedURL: "http://test-svc-kserve-workload-svc.test-ns.svc.cluster.local:8000",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()

			s := runtime.NewScheme()
			g.Expect(corev1.AddToScheme(s)).To(Succeed())
			g.Expect(v1alpha2.AddToScheme(s)).To(Succeed())

			cm := inferenceServiceConfigMap("")
			if !tt.enableTLS {
				cm.Data["ingress"] = strings.Replace(cm.Data["ingress"],
					`"enableLLMInferenceServiceTLS": true`, `"enableLLMInferenceServiceTLS": false`, 1)
			}

			reconciler := &llmisvc.LLMISVCReconciler{
				Client: fake.NewClientBuilder().WithScheme(s).WithObjects(cm).Build(),
			}

			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-svc",
					Namespace: "test-ns",
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: tt.router,
				},
			}
			llmSvc.Spec.Annotations = tt.annotations

			_, err := llmisvc.UpdateRoutingStatusForTest(ctx, reconciler, llmSvc)
			g.Expect(err).ToNot(HaveOccurred())

			g.Expect(llmSvc.Status.Addresses).To(HaveLen(1))
			g.Expect(llmSvc.Status.Addresses[0].URL).ToNot(BeNil())
			g.Expect(llmSvc.Status.Addresses[0].URL.String()).To(Equal(tt.expectedURL))
		})
	}
}
