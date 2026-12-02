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
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
)

var _ = Describe("LLMInferenceService adapter registration TLS polling", func() {
	It("polls registrations over verified TLS and rejects redirects", func(ctx SpecContext) {
		testNs := NewTestNamespace(ctx, envTest)
		llmSvc := LLMInferenceService("adapter-warm-tls",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithModelName("facebook/opt-125m"),
			WithLoRAAdapters("warm-adapter"),
		)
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

		Eventually(func(g Gomega, _ context.Context) error {
			g.Expect(modelRequests.Load()).To(BeNumerically(">", int32(0)))
			return nil
		}).WithContext(ctx).Should(Succeed())

		requestsBeforeRedirect := modelRequests.Load()
		redirectAfterInitial.Store(true)
		Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current := &v1alpha2.LLMInferenceService{}
			if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
				return err
			}
			if current.Annotations == nil {
				current.Annotations = make(map[string]string)
			}
			current.Annotations["adapter-registration-test"] = "redirect"
			return envTest.Client.Update(ctx, current)
		})).To(Succeed())
		Eventually(func(g Gomega, _ context.Context) error {
			g.Expect(modelRequests.Load()).To(BeNumerically(">", requestsBeforeRedirect))
			return nil
		}).WithContext(ctx).Should(Succeed())
		Expect(redirectRequests.Load()).To(Equal(int32(0)))
	})
})
