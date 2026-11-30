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
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

var _ = Describe("LLMInferenceService adapter lifecycle", func() {
	It("reports when an adapter warm target is not met", func(ctx SpecContext) {
		testNs := NewTestNamespace(ctx, envTest)
		llmSvc := LLMInferenceService("adapter-warm-target",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithModelName("facebook/opt-125m"),
			WithLoRAAdapters("adapter-warm-target"),
		)
		llmSvc.Spec.Model.LoRA.Adapters[0].MinReplicas = ptr.To(int32(1))

		Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
		defer testNs.DeleteAndWait(ctx, llmSvc)

		Eventually(func(g Gomega, ctx context.Context) error {
			current := &v1alpha2.LLMInferenceService{}
			if err := envTest.Get(ctx, types.NamespacedName{Namespace: testNs.Name, Name: llmSvc.Name}, current); err != nil {
				return err
			}
			g.Expect(current.Status).To(HaveCondition(string(v1alpha2.LoRAAdaptersWarm), "False"))
			condition := current.Status.GetCondition(v1alpha2.LoRAAdaptersWarm)
			g.Expect(condition).NotTo(BeNil())
			g.Expect(condition.Reason).To(Equal("WarmTargetNotMet"))
			g.Expect(condition.Message).To(ContainSubstring("minReplicas is 1"))
			return nil
		}).WithContext(ctx).Should(Succeed())
	})

	It("clears the warm condition when minReplicas is unset", func(ctx SpecContext) {
		testNs := NewTestNamespace(ctx, envTest)
		llmSvc := LLMInferenceService("adapter-warm-target-cleared",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithModelName("facebook/opt-125m"),
			WithLoRAAdapters("adapter-warm-target-cleared"),
		)
		llmSvc.Spec.Model.LoRA.Adapters[0].MinReplicas = ptr.To(int32(1))

		Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
		defer testNs.DeleteAndWait(ctx, llmSvc)

		Eventually(func(g Gomega, ctx context.Context) error {
			current := &v1alpha2.LLMInferenceService{}
			if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
				return err
			}
			g.Expect(current.Status).To(HaveCondition(string(v1alpha2.LoRAAdaptersWarm), "False"))
			return nil
		}).WithContext(ctx).Should(Succeed())

		Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current := &v1alpha2.LLMInferenceService{}
			if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
				return err
			}
			current.Spec.Model.LoRA.Adapters[0].MinReplicas = nil
			return envTest.Client.Update(ctx, current)
		})).To(Succeed())

		Eventually(func(g Gomega, ctx context.Context) error {
			updated := &v1alpha2.LLMInferenceService{}
			if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), updated); err != nil {
				return err
			}
			g.Expect(updated.Status.GetCondition(v1alpha2.LoRAAdaptersWarm)).To(BeNil())
			return nil
		}).WithContext(ctx).Should(Succeed())
	})
})

var _ = Describe("LLMInferenceService warm-target TLS polling", func() {
	It("counts verified registrations and clears the copy after a redirect response", func(ctx SpecContext) {
		testNs := NewTestNamespace(ctx, envTest)
		llmSvc := LLMInferenceService("adapter-warm-tls",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithModelName("facebook/opt-125m"),
			WithLoRAAdapters("warm-adapter"),
		)
		llmSvc.Spec.Model.LoRA.Adapters[0].MinReplicas = ptr.To(int32(2))
		Expect(envTest.Create(ctx, llmSvc)).To(Succeed())
		defer testNs.DeleteAndWait(ctx, llmSvc)

		service := &corev1.Service{}
		serviceKey := types.NamespacedName{
			Namespace: testNs.Name,
			Name:      kmeta.ChildName(llmSvc.Name, "-kserve-workload-svc"),
		}
		Eventually(func(g Gomega, ctx context.Context) error {
			if err := envTest.Get(ctx, serviceKey, service); err != nil {
				return err
			}
			g.Expect(service.Spec.Ports).To(HaveLen(1))
			g.Expect(service.Spec.Ports[0].Name).To(Equal("https"))
			g.Expect(service.Spec.Ports[0].TargetPort.IntVal).To(Equal(int32(8000)))
			return nil
		}).WithContext(ctx).Should(Succeed())

		secret := &corev1.Secret{}
		secretKey := types.NamespacedName{
			Namespace: testNs.Name,
			Name:      kmeta.ChildName(llmSvc.Name, "-kserve-self-signed-certs"),
		}
		Eventually(func(ctx context.Context) error {
			return envTest.Get(ctx, secretKey, secret)
		}).WithContext(ctx).Should(Succeed())
		certificate, err := tls.X509KeyPair(secret.Data["tls.crt"], secret.Data["tls.key"])
		Expect(err).NotTo(HaveOccurred())
		leaf, err := x509.ParseCertificate(certificate.Certificate[0])
		Expect(err).NotTo(HaveOccurred())
		roots := x509.NewCertPool()
		roots.AddCert(leaf)
		_, err = leaf.Verify(x509.VerifyOptions{
			Roots:     roots,
			DNSName:   fmt.Sprintf("%s.%s.svc", serviceKey.Name, testNs.Name),
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
		Expect(err).NotTo(HaveOccurred(), "the generated workload certificate must be verifiable for the polled service DNS name")

		var redirectAfterInitial atomic.Bool
		var redirectRequests atomic.Int32
		var modelRequests atomic.Int32
		adapterID := fmt.Sprintf("publishers/%s/models/warm-adapter", testNs.Name)
		redirectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			redirectRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"data":[{"id":"facebook/opt-125m","parent":null},{"id":%q,"parent":"facebook/opt-125m"}]}`, adapterID)
		}))
		DeferCleanup(redirectServer.Close)

		listener, err := net.Listen("tcp", "127.0.0.1:8000")
		Expect(err).NotTo(HaveOccurred(), "port 8000 must be available for the serving pod listener")
		tlsServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			modelRequests.Add(1)
			if redirectAfterInitial.Load() {
				http.Redirect(w, r, redirectServer.URL+"/v1/models", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"data":[{"id":"facebook/opt-125m","parent":null},{"id":%q,"parent":"facebook/opt-125m"}]}`, adapterID)
		}))
		tlsServer.Listener = listener
		tlsServer.TLS = &tls.Config{
			MinVersion: tls.VersionTLS12,
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
				currentSecret := &corev1.Secret{}
				if err := envTest.Get(ctx, secretKey, currentSecret); err != nil {
					return nil, err
				}
				currentCertificate, err := tls.X509KeyPair(currentSecret.Data["tls.crt"], currentSecret.Data["tls.key"])
				if err != nil {
					return nil, err
				}
				return &currentCertificate, nil
			},
		}
		tlsServer.StartTLS()
		DeferCleanup(tlsServer.Close)

		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		transport.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    roots,
			ServerName: fmt.Sprintf("%s.%s.svc", serviceKey.Name, testNs.Name),
		}
		probeClient := &http.Client{Transport: transport}
		probeResponse, err := probeClient.Get("https://127.0.0.1:8000/v1/models")
		Expect(err).NotTo(HaveOccurred(), "a TLS client configured like the production poller must verify the serving certificate")
		Expect(probeResponse.StatusCode).To(Equal(http.StatusOK))
		Expect(probeResponse.Body.Close()).To(Succeed())
		probeClient.CloseIdleConnections()
		modelRequests.Store(0)

		labels := make(map[string]string, len(service.Spec.Selector))
		for key, value := range service.Spec.Selector {
			labels[key] = value
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: testNs.Name,
				Name:      "adapter-warm-listener",
				Labels:    labels,
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "model", Image: "example.invalid/model"}},
			},
		}
		Expect(envTest.Client.Create(ctx, pod)).To(Succeed())
		pod.Status.Phase = corev1.PodRunning
		pod.Status.PodIP = "127.0.0.1"
		Expect(envTest.Client.Status().Update(ctx, pod)).To(Succeed())

		updateMinReplicas := func(ctx context.Context, replicas int32) {
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
					return err
				}
				current.Spec.Model.LoRA.Adapters[0].MinReplicas = ptr.To(replicas)
				return envTest.Client.Update(ctx, current)
			})).To(Succeed())
		}
		updateMinReplicas(ctx, 1)

		Eventually(func(g Gomega, ctx context.Context) error {
			current := &v1alpha2.LLMInferenceService{}
			if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
				return err
			}
			condition := current.Status.GetCondition(v1alpha2.LoRAAdaptersWarm)
			g.Expect(condition).NotTo(BeNil())
			g.Expect(condition.Status).To(Equal(corev1.ConditionTrue), "serving pod requests: %d", modelRequests.Load())
			return nil
		}).WithContext(ctx).Should(Succeed())
		Expect(modelRequests.Load()).To(BeNumerically(">", int32(0)))

		requestsBeforeRedirect := modelRequests.Load()
		redirectAfterInitial.Store(true)
		updateMinReplicas(ctx, 2)
		Eventually(func(g Gomega, ctx context.Context) error {
			current := &v1alpha2.LLMInferenceService{}
			if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
				return err
			}
			condition := current.Status.GetCondition(v1alpha2.LoRAAdaptersWarm)
			g.Expect(condition).NotTo(BeNil())
			g.Expect(condition.Status).To(Equal(corev1.ConditionFalse))
			g.Expect(condition.Reason).To(Equal("AdapterRegistrationUnknown"))
			g.Expect(condition.Message).To(ContainSubstring("0 warm copies"))
			return nil
		}).WithContext(ctx).Should(Succeed())
		Expect(modelRequests.Load()).To(BeNumerically(">", requestsBeforeRedirect))
		Expect(redirectRequests.Load()).To(Equal(int32(0)))
	})
})
