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
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

// A pod that has no IP yet and a headless Service report values that can never be
// certificate SANs. They must not force a new certificate on every reconcile, while
// an IP assigned later still must.
func TestReconcileSelfSignedCertsSecretIgnoresUnassignedIPs(t *testing.T) {
	ctx := t.Context()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add corev1 to scheme: %v", err)
	}
	if err := v1alpha2.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add v1alpha2 to scheme: %v", err)
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)

	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "llm", Namespace: "test-ns", UID: "llm-uid"},
	}
	labels := map[string]string{
		constants.KubernetesAppNameLabelKey: llmSvc.Name,
		constants.KubernetesPartOfLabelKey:  constants.LLMInferenceServicePartOfValue,
	}
	// Dual-stack pod. The IPv6 address is deliberately non-canonical: the
	// certificate must carry it as fd00::7, the form read back from the SAN.
	runningPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "llm-running", Namespace: llmSvc.Namespace, Labels: labels},
		Status: corev1.PodStatus{
			PodIP:  "10.244.0.5",
			PodIPs: []corev1.PodIP{{IP: "10.244.0.5"}, {IP: "fd00:0000:0000:0000:0000:0000:0000:0007"}},
		},
	}
	pendingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "llm-pending", Namespace: llmSvc.Namespace, Labels: labels},
		Status:     corev1.PodStatus{Phase: corev1.PodPending},
	}
	workloadSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "llm-kserve-workload-svc", Namespace: llmSvc.Namespace, Labels: labels},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.10", ClusterIPs: []string{"10.96.0.10"}},
	}
	headlessSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "llm-headless", Namespace: llmSvc.Namespace, Labels: labels},
		Spec:       corev1.ServiceSpec{ClusterIP: corev1.ClusterIPNone, ClusterIPs: []string{corev1.ClusterIPNone}},
	}

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithRESTMapper(mapper).
		WithObjects(llmSvc, runningPod, pendingPod, workloadSvc, headlessSvc).
		Build()
	// One key for the whole test, like the envtest fixture does. Reissues stay
	// detectable: each certificate gets a fresh random serial number.
	key, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		t.Fatalf("failed to generate test key: %v", err)
	}
	r := &LLMISVCReconciler{
		Client:                 c,
		EventRecorder:          record.NewFakeRecorder(10),
		GenerateCertificateKey: func() (*rsa.PrivateKey, error) { return key, nil },
	}
	schedulerConfig := &SchedulerConfig{ExpirationAnnotations: DefaultExpirationAnnotations}

	reconcileCert := func() (certPEM []byte, resourceVersion string) {
		t.Helper()
		if err := r.reconcileSelfSignedCertsSecret(ctx, llmSvc, schedulerConfig); err != nil {
			t.Fatalf("reconcileSelfSignedCertsSecret() error = %v", err)
		}
		secret := &corev1.Secret{}
		key := client.ObjectKey{Namespace: llmSvc.Namespace, Name: kmeta.ChildName(llmSvc.Name, "-kserve-self-signed-certs")}
		if err := c.Get(ctx, key, secret); err != nil {
			t.Fatalf("failed to get certificate secret: %v", err)
		}
		return secret.Data["tls.crt"], secret.ResourceVersion
	}

	issued, issuedRV := reconcileCert()
	if got := certificateIPs(t, issued); !slices.Contains(got, "fd00::7") {
		t.Fatalf("certificate IPs = %v, want them to include the canonical form fd00::7", got)
	}
	if reissued, rv := reconcileCert(); !bytes.Equal(issued, reissued) {
		t.Fatal("certificate was reissued although no pod or service IP changed")
	} else if rv != issuedRV {
		t.Fatalf("certificate secret was rewritten although no pod or service IP changed: resourceVersion %s -> %s", issuedRV, rv)
	}

	pod := &corev1.Pod{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(pendingPod), pod); err != nil {
		t.Fatalf("failed to get pending pod: %v", err)
	}
	pod.Status.PodIP = "10.244.0.6"
	pod.Status.PodIPs = []corev1.PodIP{{IP: "10.244.0.6"}}
	if err := c.Status().Update(ctx, pod); err != nil {
		t.Fatalf("failed to assign pod IP: %v", err)
	}

	reissued, reissuedRV := reconcileCert()
	if bytes.Equal(issued, reissued) {
		t.Fatal("certificate was not reissued after a pod received an IP")
	}
	if got := certificateIPs(t, reissued); !slices.Contains(got, "10.244.0.6") {
		t.Fatalf("reissued certificate IPs = %v, want them to include 10.244.0.6", got)
	}
	if again, rv := reconcileCert(); !bytes.Equal(reissued, again) {
		t.Fatal("certificate was reissued although no pod or service IP changed")
	} else if rv != reissuedRV {
		t.Fatalf("certificate secret was rewritten although no pod or service IP changed: resourceVersion %s -> %s", reissuedRV, rv)
	}
}

func TestReconcileSelfSignedCertsSecretKeyRotation(t *testing.T) {
	ctx := t.Context()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add corev1 to scheme: %v", err)
	}
	if err := v1alpha2.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add v1alpha2 to scheme: %v", err)
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)

	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "llm", Namespace: "test-ns", UID: "llm-uid"},
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate test key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	now := time.Now()
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	for _, tt := range []struct {
		name            string
		renewAt         time.Time
		notAfter        time.Time
		missingDNS      bool
		wantGenerations int
	}{
		{"address change reuses key", future, future.Add(24 * time.Hour), true, 0},
		{"address change with no annotation keeps original certificate expiry", time.Time{}, future, true, 0},
		{"renewal annotation rotates key", past, future, false, 1},
		{"expired certificate rotates key despite address change", future, past, true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			generations := 0
			r := &LLMISVCReconciler{
				Client:        fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(llmSvc).Build(),
				EventRecorder: record.NewFakeRecorder(10),
				GenerateCertificateKey: func() (*rsa.PrivateKey, error) {
					generations++
					return rsa.GenerateKey(rand.Reader, 2048)
				},
			}
			dns := r.collectDNSNames(ctx, llmSvc)
			cert := &x509.Certificate{
				SerialNumber: big.NewInt(1),
				NotBefore:    now.Add(-24 * time.Hour),
				NotAfter:     tt.notAfter,
				DNSNames:     dns,
				IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
			}
			if tt.missingDNS {
				cert.DNSNames = []string{"localhost"}
			}
			certDER, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
			if err != nil {
				t.Fatal(err)
			}
			certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:            selfSignedCertsSecretName(llmSvc),
					Namespace:       llmSvc.Namespace,
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK)},
				},
				Data: map[string][]byte{"tls.key": keyPEM, "tls.crt": certPEM, "ca.crt": certPEM},
				Type: corev1.SecretTypeTLS,
			}
			config := &SchedulerConfig{ExpirationAnnotations: []string{DefaultExpirationAnnotations[0], "example.org/legacy-renewal"}}
			if !tt.renewAt.IsZero() {
				secret.Annotations = map[string]string{config.ExpirationAnnotations[1]: tt.renewAt.Format(time.RFC3339)}
			}
			if err := r.Create(ctx, secret); err != nil {
				t.Fatal(err)
			}
			if err := r.reconcileSelfSignedCertsSecret(ctx, llmSvc, config); err != nil {
				t.Fatal(err)
			}
			if err := r.Get(ctx, client.ObjectKeyFromObject(secret), secret); err != nil {
				t.Fatal(err)
			}
			if generations != tt.wantGenerations {
				t.Fatalf("generated %d keys, want %d", generations, tt.wantGenerations)
			}
			if reused := bytes.Equal(secret.Data["tls.key"], keyPEM); reused != (tt.wantGenerations == 0) {
				t.Fatalf("unexpected stored key: reused = %t", reused)
			}
			pair, err := tls.X509KeyPair(secret.Data["tls.crt"], secret.Data["tls.key"])
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(secret.Data["tls.crt"], certPEM) || !pair.Leaf.NotAfter.After(now) {
				t.Fatal("expected a new, unexpired certificate")
			}
			for _, name := range dns {
				if err := pair.Leaf.VerifyHostname(name); err != nil {
					t.Fatal(err)
				}
			}
			if tt.wantGenerations != 0 {
				deadline, err := time.Parse(time.RFC3339, secret.Annotations[config.ExpirationAnnotations[0]])
				if err != nil || !deadline.After(future) {
					t.Fatalf("fresh key did not get a new renewal deadline: %v (%v)", deadline, err)
				}
				return
			}
			wantDeadline := tt.renewAt
			if wantDeadline.IsZero() {
				wantDeadline = tt.notAfter
			}
			checkReuse := func() {
				t.Helper()
				got := secret.Annotations[config.ExpirationAnnotations[0]]
				if got != wantDeadline.UTC().Format(time.RFC3339) || !bytes.Equal(secret.Data["tls.key"], keyPEM) || generations != 0 {
					t.Fatalf("address change must keep the original key and deadline: got %s, want %s, generated %d keys", got, wantDeadline, generations)
				}
			}
			checkReuse()
			// A second address change must still respect the original key's deadline.
			const ip = "10.0.0.9"
			service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "workload", Namespace: llmSvc.Namespace, Labels: map[string]string{
				constants.KubernetesAppNameLabelKey: llmSvc.Name, constants.KubernetesPartOfLabelKey: constants.LLMInferenceServicePartOfValue,
			}}, Spec: corev1.ServiceSpec{ClusterIP: ip}}
			if err := r.Create(ctx, service); err != nil {
				t.Fatal(err)
			}
			if err := r.reconcileSelfSignedCertsSecret(ctx, llmSvc, config); err != nil {
				t.Fatal(err)
			}
			if err := r.Get(ctx, client.ObjectKeyFromObject(secret), secret); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(certificateIPs(t, secret.Data["tls.crt"]), ip) {
				t.Fatal("second reissue did not cover the new address")
			}
			checkReuse()
		})
	}
}

func TestReconcileSelfSignedCertsSecretForceStop(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{
		Name: "llm", Namespace: "test-ns", UID: "llm-uid",
		Annotations: map[string]string{constants.StopAnnotationKey: "true"},
	}}
	other := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: llmSvc.Namespace, UID: "other-uid"}}
	key := client.ObjectKey{Namespace: llmSvc.Namespace, Name: "llm-kserve-self-signed-certs"}
	for _, tt := range []struct {
		name  string
		owner *v1alpha2.LLMInferenceService
	}{
		{"missing Secret", nil},
		{"owned Secret", llmSvc},
		{"another service's Secret", other},
	} {
		t.Run(tt.name, func(t *testing.T) {
			builder := fake.NewClientBuilder()
			if tt.owner != nil {
				builder.WithObjects(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
					Name: key.Name, Namespace: key.Namespace,
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(tt.owner, v1alpha2.LLMInferenceServiceGVK)},
				}})
			}
			r := &LLMISVCReconciler{
				Client: builder.Build(), EventRecorder: record.NewFakeRecorder(1),
				GenerateCertificateKey: func() (*rsa.PrivateKey, error) {
					t.Fatal("force-stop must not generate a certificate key")
					return nil, nil
				},
			}
			err := r.reconcileSelfSignedCertsSecret(t.Context(), llmSvc, &SchedulerConfig{ExpirationAnnotations: DefaultExpirationAnnotations})
			getErr := r.Get(t.Context(), key, &corev1.Secret{})
			if tt.owner == other {
				if err == nil || !strings.Contains(err.Error(), "not owned by") || getErr != nil {
					t.Fatalf("expected ownership error and intact Secret, got reconcile=%v, get=%v", err, getErr)
				}
			} else if err != nil || !apierrors.IsNotFound(getErr) {
				t.Fatalf("expected successful cleanup and absent Secret, got reconcile=%v, get=%v", err, getErr)
			}
		})
	}
}

func certificateIPs(t *testing.T, certPEM []byte) []string {
	t.Helper()
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("failed to decode certificate PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("failed to parse certificate: %v", err)
	}
	ips := make([]string, 0, len(cert.IPAddresses))
	for _, ip := range cert.IPAddresses {
		ips = append(ips, ip.String())
	}
	return ips
}
