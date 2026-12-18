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
	"strconv"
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

var _ = Describe("LLMInferenceService adapter registration TLS polling", func() {
	It("polls registrations over verified TLS, reports warm status, and rejects redirects", func(ctx SpecContext) {
		testNs := NewTestNamespace(ctx, envTest)
		llmSvc := LLMInferenceService("adapter-warm-tls",
			InNamespace[*v1alpha2.LLMInferenceService](testNs.Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithModelName("facebook/opt-125m"),
			WithLoRAAdapters("warm-adapter"),
			WithLoRALifecycleEnabled(true),
			WithLoRAAdapterMinReplicas("warm-adapter", 1),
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
		var adapterRegistered atomic.Bool
		var redirectRequests atomic.Int32
		var modelRequests atomic.Int32
		var observedPass atomic.Int32
		forceAdapterLifecyclePass := func() {
			Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current := &v1alpha2.LLMInferenceService{}
				if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
					return err
				}
				if current.Annotations == nil {
					current.Annotations = make(map[string]string)
				}
				current.Annotations["adapter-lifecycle-test-pass"] = strconv.FormatInt(int64(observedPass.Add(1)), 10)
				return envTest.Update(ctx, current)
			})).To(Succeed())
		}
		waitForWarmStatus := func(status string) {
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status).To(HaveCondition(string(v1alpha2.LoRAAdaptersWarm), status))
			}).WithContext(ctx).Should(Succeed())
		}
		waitForWarmCleared := func() {
			Eventually(func(g Gomega, ctx context.Context) {
				current := &v1alpha2.LLMInferenceService{}
				g.Expect(envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current)).To(Succeed())
				g.Expect(current.Status.GetCondition(v1alpha2.LoRAAdaptersWarm)).To(BeNil())
			}).WithContext(ctx).Should(Succeed())
		}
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
			if adapterRegistered.Load() {
				_, _ = fmt.Fprintf(w, `{"data":[{"id":"facebook/opt-125m","parent":null},{"id":%q,"parent":"facebook/opt-125m"}]}`, adapterID)
				return
			}
			_, _ = fmt.Fprintf(w, `{"data":[{"id":"facebook/opt-125m","parent":null}]}`)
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

		// The first complete observation establishes the event baseline. It must
		// not emit registration or warm events for an already-running workload.
		forceAdapterLifecyclePass()
		waitForWarmStatus("False")
		warmEvents := func(ctx context.Context) int32 {
			return eventCount(ctx, envTest.Client, llmSvc, "AdapterWarm", "")
		}
		registeredEvents := func(ctx context.Context) int32 {
			return eventCount(ctx, envTest.Client, llmSvc, "AdapterRegistered", "")
		}
		Expect(warmEvents(ctx)).To(Equal(int32(0)))
		Expect(registeredEvents(ctx)).To(Equal(int32(0)))

		adapterRegistered.Store(true)
		forceAdapterLifecyclePass()
		waitForWarmStatus("True")
		Eventually(warmEvents).WithContext(ctx).Should(BeNumerically(">=", int32(1)))
		Eventually(registeredEvents).WithContext(ctx).Should(BeNumerically(">=", int32(1)))
		warmCount := warmEvents(ctx)
		registeredCount := registeredEvents(ctx)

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

		// A failed observation reports Unknown and must not add transition events.
		forceAdapterLifecyclePass()
		waitForWarmStatus("Unknown")
		Expect(warmEvents(ctx)).To(Equal(warmCount))
		Expect(registeredEvents(ctx)).To(Equal(registeredCount))

		// A recovered observation must not replay the previous warm transition.
		redirectAfterInitial.Store(false)
		forceAdapterLifecyclePass()
		waitForWarmStatus("True")
		Expect(warmEvents(ctx)).To(Equal(warmCount))
		Expect(registeredEvents(ctx)).To(Equal(registeredCount))

		// Disabling lifecycle clears the informational condition.
		Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current := &v1alpha2.LLMInferenceService{}
			if err := envTest.Get(ctx, client.ObjectKeyFromObject(llmSvc), current); err != nil {
				return err
			}
			current.Spec.Model.LoRA.LifecycleEnabled = ptr.To(false)
			return envTest.Update(ctx, current)
		})).To(Succeed())
		forceAdapterLifecyclePass()
		waitForWarmCleared()
		Expect(warmEvents(ctx)).To(Equal(warmCount))
		Expect(registeredEvents(ctx)).To(Equal(registeredCount))
	})
})
