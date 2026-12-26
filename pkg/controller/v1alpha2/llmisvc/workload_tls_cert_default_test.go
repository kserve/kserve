//go:build !distro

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
	"crypto/fips140"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"testing"

	. "github.com/onsi/gomega"
)

func TestCreateWorkloadCertificateKey(t *testing.T) {
	injected, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(injected)
	if err != nil {
		t.Fatalf("failed to marshal key: %v", err)
	}
	injectedPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	// Strict FIPS mode forbids generating weak keys, but a Secret may already contain one.
	shortPEM, err := os.ReadFile("testdata/test-only-rsa-1024.pem")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		generate  func() (*rsa.PrivateKey, error)
		reuseKey  []byte
		wantReuse bool
		verify    func(g Gomega, key *rsa.PrivateKey)
	}{
		{
			name: "defaults to a fresh RSA 4096 key",
			verify: func(g Gomega, key *rsa.PrivateKey) {
				g.Expect(key.N.BitLen()).To(Equal(4096))
			},
		},
		{
			name:     "uses the injected generator",
			generate: func() (*rsa.PrivateKey, error) { return injected, nil },
			verify: func(g Gomega, key *rsa.PrivateKey) {
				g.Expect(key.Equal(injected)).To(BeTrue())
			},
		},
		{
			name: "re-signs the existing key without generating",
			generate: func() (*rsa.PrivateKey, error) {
				return nil, errors.New("reissue must not generate a fresh key while the existing one is usable")
			},
			reuseKey:  injectedPEM,
			wantReuse: true,
			verify: func(g Gomega, key *rsa.PrivateKey) {
				g.Expect(key.Equal(injected)).To(BeTrue())
			},
		},
		{
			name:     "replaces a PKCS8 key mislabeled as a certificate",
			generate: func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) },
			reuseKey: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			verify: func(g Gomega, key *rsa.PrivateKey) {
				g.Expect(key.Equal(injected)).To(BeFalse())
			},
		},
		{
			name:     "replaces a parseable 1024-bit RSA key",
			generate: func() (*rsa.PrivateKey, error) { return injected, nil },
			reuseKey: shortPEM,
			verify: func(g Gomega, key *rsa.PrivateKey) {
				g.Expect(key.Equal(injected)).To(BeTrue())
			},
		},
		{
			name:     "falls back to a fresh key when the existing key is unusable",
			generate: func() (*rsa.PrivateKey, error) { return injected, nil },
			reuseKey: []byte("not a PEM private key"),
			verify: func(g Gomega, key *rsa.PrivateKey) {
				g.Expect(key.Equal(injected)).To(BeTrue())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			r := &LLMISVCReconciler{GenerateCertificateKey: tt.generate}

			bundle, err := r.createWorkloadCertificate(t.Context(), []string{"svc.ns.svc.cluster.local"}, []string{"10.0.0.1"}, tt.reuseKey)()
			g.Expect(err).ToNot(HaveOccurred())

			_, err = tls.X509KeyPair(bundle.Cert, bundle.Key)
			g.Expect(err).ToNot(HaveOccurred(), "TLS must be able to load the issued pair")
			keyBlock, _ := pem.Decode(bundle.Key)
			g.Expect(keyBlock).ToNot(BeNil())
			parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
			g.Expect(err).ToNot(HaveOccurred())
			key, ok := parsed.(*rsa.PrivateKey)
			g.Expect(ok).To(BeTrue())
			tt.verify(g, key)

			// A re-sign must keep the key bytes exactly as they were in the Secret.
			if tt.wantReuse {
				g.Expect(bytes.Equal(bundle.Key, tt.reuseKey)).To(BeTrue())
			}
		})
	}
}

func TestCreateWorkloadCertificateSigningFallback(t *testing.T) {
	oddPEM, err := os.ReadFile("testdata/test-only-rsa-2049.pem")
	if err != nil {
		t.Fatal(err)
	}
	// This key parses in both modes, but only the default policy permits signing with it.
	g := NewGomegaWithT(t)
	calls := 0
	r := &LLMISVCReconciler{GenerateCertificateKey: func() (*rsa.PrivateKey, error) {
		calls++
		return rsa.GenerateKey(rand.Reader, 2048)
	}}
	issue := r.createWorkloadCertificate(t.Context(), []string{"localhost"}, nil, oddPEM)
	bundle, err := issue()
	g.Expect(err).NotTo(HaveOccurred())
	if !fips140.Enforced() {
		g.Expect(calls).To(Equal(0))
		g.Expect(bundle.Key).To(Equal(oddPEM))
		return
	}
	g.Expect(calls).To(Equal(1))
	g.Expect(bundle.Key).NotTo(Equal(oddPEM))
	_, err = tls.X509KeyPair(bundle.Cert, bundle.Key)
	g.Expect(err).NotTo(HaveOccurred())

	// A replacement that also cannot sign must surface the error without another retry.
	block, _ := pem.Decode(oddPEM)
	g.Expect(block).NotTo(BeNil())
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	g.Expect(err).NotTo(HaveOccurred())
	rsaKey, ok := key.(*rsa.PrivateKey)
	g.Expect(ok).To(BeTrue())
	calls = 0
	r.GenerateCertificateKey = func() (*rsa.PrivateKey, error) {
		calls++
		return rsaKey, nil
	}
	_, err = issue()
	g.Expect(err).To(HaveOccurred())
	g.Expect(calls).To(Equal(1))
}
