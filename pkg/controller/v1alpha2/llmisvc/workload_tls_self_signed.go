/*
Copyright 2025 The KServe Authors.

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
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net"
	"slices"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/util/sets"
	"knative.dev/pkg/kmeta"
	"knative.dev/pkg/network"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

const (
	// Certificate validity period and renewal settings
	certificateDuration                      = time.Hour * 24 * 365 * 10 // 10 years
	certificateExpirationRenewBufferDuration = certificateDuration / 5
)

// reconcileSelfSignedCertsSecret reconciles the secret containing self-signed certs used by the server to serve TLS.
// These self-signed certs are used for cluster internal communication encryption by the workload and the scheduler.
// The certificates are automatically renewed before expiration to ensure continuous secure communication.
// Renewal rotates the private key. Address changes alone reuse a usable key from the Secret.
func (r *LLMISVCReconciler) reconcileSelfSignedCertsSecret(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, schedulerConfig *SchedulerConfig) error {
	log.FromContext(ctx).Info("Reconciling self-signed certificates secret")

	if utils.GetForceStopRuntime(llmSvc) {
		return Delete(ctx, r, llmSvc, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: selfSignedCertsSecretName(llmSvc), Namespace: llmSvc.Namespace,
		}})
	}

	ips, err := r.collectIPAddresses(ctx, llmSvc)
	if err != nil {
		return fmt.Errorf("failed to collect IP addresses: %w", err)
	}
	dnsNames := r.collectDNSNames(ctx, llmSvc)

	curr := r.getExistingSelfSignedCertificate(ctx, llmSvc)
	var certFunc createCertFunc
	action, renewAt := certificateActionFor(curr, dnsNames, ips, schedulerConfig.ExpirationAnnotations)
	switch action {
	case issueWithNewKey:
		certFunc = r.createWorkloadCertificate(ctx, dnsNames, ips, nil)
	case reissueForAddresses:
		certFunc = r.createWorkloadCertificate(ctx, dnsNames, ips, curr.Data["tls.key"])
	case keepCertificate:
		certFunc = func() (*certBundle, error) {
			return &certBundle{Key: curr.Data["tls.key"], Cert: curr.Data["tls.crt"], CACert: curr.Data["ca.crt"]}, nil
		}
	}

	expected, err := r.expectedSelfSignedCertsSecret(llmSvc, certFunc, schedulerConfig)
	if err != nil {
		return fmt.Errorf("failed to get expected self-signed certificate secret: %w", err)
	}
	// Keep the original rotation deadline only if the issued bundle actually kept the key.
	// A signing fallback replaces the key and starts a new renewal period.
	if !renewAt.IsZero() && bytes.Equal(curr.Data["tls.key"], expected.Data["tls.key"]) {
		expected.Annotations[schedulerConfig.ExpirationAnnotations[0]] = renewAt.UTC().Format(time.RFC3339)
	}

	if err := Reconcile(ctx, r, llmSvc, &corev1.Secret{}, expected, NewSemanticCertificateSecretIsEqual(schedulerConfig.ExpirationAnnotations)); err != nil {
		return fmt.Errorf("failed to reconcile self-signed TLS certificate: %w", err)
	}
	return nil
}

// certBundle holds TLS certificate material.
// CACert holds the CA certificate. For self-signed certs it equals Cert (the cert is its own CA).
// Distro hooks may supply a separate CA cert.
type certBundle struct {
	Key    []byte
	Cert   []byte
	CACert []byte
}

func (b *certBundle) Validate() error {
	if len(b.Key) == 0 {
		return errors.New("certificate bundle is missing private key")
	}
	if len(b.Cert) == 0 {
		return errors.New("certificate bundle is missing certificate")
	}
	return nil
}

type createCertFunc func() (*certBundle, error)

func selfSignedCertsSecretName(llmSvc *v1alpha2.LLMInferenceService) string {
	return kmeta.ChildName(llmSvc.GetName(), "-kserve-self-signed-certs")
}

func (r *LLMISVCReconciler) expectedSelfSignedCertsSecret(llmSvc *v1alpha2.LLMInferenceService, certFunc createCertFunc, schedulerConfig *SchedulerConfig) (*corev1.Secret, error) {
	bundle, err := certFunc()
	if err != nil {
		return nil, fmt.Errorf("failed to create self-signed TLS certificate: %w", err)
	}
	if err := bundle.Validate(); err != nil {
		return nil, err
	}

	secretData := map[string][]byte{
		"tls.key": bundle.Key,
		"tls.crt": bundle.Cert,
	}
	if len(bundle.CACert) > 0 {
		secretData["ca.crt"] = bundle.CACert
	}

	expected := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      selfSignedCertsSecretName(llmSvc),
			Namespace: llmSvc.GetNamespace(),
			Labels: map[string]string{
				constants.KubernetesComponentLabelKey: constants.LLMComponentWorkload,
				constants.KubernetesAppNameLabelKey:   llmSvc.GetName(),
				constants.KubernetesPartOfLabelKey:    constants.LLMInferenceServicePartOfValue,
			},
			Annotations: map[string]string{
				schedulerConfig.ExpirationAnnotations[0]: time.Now().
					Add(certificateDuration - certificateExpirationRenewBufferDuration).
					Format(time.RFC3339),
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
		},
		Data: secretData,
		Type: corev1.SecretTypeTLS,
	}
	return expected, nil
}

// generateCertificateKey creates the private key of a workload serving certificate.
func (r *LLMISVCReconciler) generateCertificateKey() (*rsa.PrivateKey, error) {
	if r.GenerateCertificateKey != nil {
		return r.GenerateCertificateKey()
	}
	return rsa.GenerateKey(rand.Reader, 4096)
}

// createSelfSignedTLSCertificate creates a self-signed cert the server can use to serve TLS.
// An address change costs only a signature when the caller supplies a usable key.
func createSelfSignedTLSCertificate(dnsNames []string, ipStrings []string, generateKey func() (*rsa.PrivateKey, error), existingKey []byte) ([]byte, []byte, error) {
	serialNumberLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serialNumber, err := rand.Int(rand.Reader, serialNumberLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("error creating serial number: %w", err)
	}
	ipAddresses := make([]net.IP, 0, len(ipStrings))
	for _, ip := range ipStrings {
		if p := net.ParseIP(ip); p != nil {
			ipAddresses = append(ipAddresses, p)
		}
	}

	now := time.Now()
	notBefore := now.UTC()
	template := x509.Certificate{
		SerialNumber: serialNumber,
		Subject: pkix.Name{
			Organization: []string{"Kserve Self Signed"},
		},
		NotBefore:             notBefore,
		NotAfter:              now.Add(certificateDuration + certificateExpirationRenewBufferDuration).UTC(),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ipAddresses,
	}

	sign := func(priv *rsa.PrivateKey) ([]byte, error) {
		der, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
		if err != nil {
			return nil, fmt.Errorf("failed to create TLS certificate: %w", err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
	}
	if stored := parseServingCertificateKey(existingKey); stored != nil {
		if cert, err := sign(stored); err == nil {
			return existingKey, cert, nil
		}
		// A parsed key can still be unusable under the active signing policy (e.g. FIPS).
	}
	priv, err := generateKey()
	if err != nil {
		return nil, nil, fmt.Errorf("error generating key: %w", err)
	}
	certBytes, err := sign(priv)
	if err != nil {
		return nil, nil, err
	}

	privBytes, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshall TLS private key: %w", err)
	}
	keyBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privBytes})

	return keyBytes, certBytes, nil
}

func parseServingCertificateKey(existingKey []byte) *rsa.PrivateKey {
	if keyBlock, _ := pem.Decode(existingKey); keyBlock != nil && keyBlock.Type == "PRIVATE KEY" {
		if parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes); err == nil {
			if key, ok := parsed.(*rsa.PrivateKey); ok && key.N.BitLen() >= 2048 {
				return key
			}
		}
	}
	return nil
}

func (r *LLMISVCReconciler) getExistingSelfSignedCertificate(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) *corev1.Secret {
	curr := &corev1.Secret{}
	key := client.ObjectKey{Namespace: llmSvc.GetNamespace(), Name: selfSignedCertsSecretName(llmSvc)}
	err := r.Get(ctx, key, curr)
	if err != nil {
		return nil
	}
	return curr
}

// annotatedRenewalTime reads the first configured annotation present, including legacy keys.
func annotatedRenewalTime(curr *corev1.Secret, expirationAnnotations []string) (time.Time, bool) {
	for _, key := range expirationAnnotations {
		if expires, ok := curr.Annotations[key]; ok {
			t, err := time.Parse(time.RFC3339, expires)
			return t, err == nil
		}
	}
	return time.Time{}, false
}

func ShouldRecreateCertificate(curr *corev1.Secret, expectedDNSNames []string, expectedIPs []string, expirationAnnotations []string) bool {
	action, _ := certificateActionFor(curr, expectedDNSNames, expectedIPs, expirationAnnotations)
	return action != keepCertificate
}

type certificateAction int

const (
	keepCertificate certificateAction = iota
	reissueForAddresses
	issueWithNewKey
)

// certificateActionFor also returns the deadline to carry forward if the key stays the same.
func certificateActionFor(curr *corev1.Secret, expectedDNSNames []string, expectedIPs []string, expirationAnnotations []string) (certificateAction, time.Time) {
	if curr == nil || len(curr.Data["tls.key"]) == 0 || len(curr.Data["tls.crt"]) == 0 {
		return issueWithNewKey, time.Time{}
	}

	// Decode PEM-encoded certificate
	certBlock, _ := pem.Decode(curr.Data["tls.crt"])
	if certBlock == nil {
		return issueWithNewKey, time.Time{}
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return issueWithNewKey, time.Time{}
	}
	renewAt := cert.NotAfter
	if annotated, ok := annotatedRenewalTime(curr, expirationAnnotations); ok && annotated.Before(renewAt) {
		renewAt = annotated
	}
	// Renewal takes precedence even if the certificate is also missing an address.
	if time.Now().After(renewAt) {
		return issueWithNewKey, time.Time{}
	}

	// Decode PEM-encoded private key
	keyBlock, _ := pem.Decode(curr.Data["tls.key"])
	if keyBlock == nil {
		return issueWithNewKey, time.Time{}
	}
	if _, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes); err != nil {
		return issueWithNewKey, time.Time{}
	}

	expectedDnsNamesSet := sets.NewString(expectedDNSNames...)
	currDnsNames := sets.NewString(cert.DNSNames...)
	if !currDnsNames.IsSuperset(expectedDnsNamesSet) {
		return reissueForAddresses, renewAt
	}

	// Only recreate certificates when the current IPs are not covering all possible IPs to account for temporary
	// changes and avoid too frequent changes [current.IsSuperset(expected)].

	expectedIpSet := sets.NewString(expectedIPs...)
	currIps := sets.NewString()
	for _, ip := range cert.IPAddresses {
		if len(ip) > 0 {
			currIps.Insert(ip.String())
		}
	}

	if !currIps.IsSuperset(expectedIpSet) {
		return reissueForAddresses, renewAt
	}

	return keepCertificate, renewAt
}

func (r *LLMISVCReconciler) collectDNSNames(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) []string {
	dnsNames := []string{
		"localhost", // P/D sidecar sends requests for decode over localhost
		network.GetServiceHostname(kmeta.ChildName(llmSvc.GetName(), "-kserve-workload-svc"), llmSvc.GetNamespace()),
		fmt.Sprintf("%s.%s.svc", kmeta.ChildName(llmSvc.GetName(), "-kserve-workload-svc"), llmSvc.GetNamespace()),
	}

	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Pool != nil {
		infPoolSpec := llmSvc.Spec.Router.Scheduler.Pool.Spec
		if llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
			infPool := &igwapi.InferencePool{
				ObjectMeta: metav1.ObjectMeta{Namespace: llmSvc.GetNamespace(), Name: llmSvc.Spec.Router.Scheduler.Pool.Ref.Name},
			}

			// If there is an error, this will be reported properly as part of the Router reconciliation.
			if err := r.Get(ctx, client.ObjectKeyFromObject(infPool), infPool); err == nil {
				infPoolSpec = &infPool.Spec
			}
		}

		if infPoolSpec != nil && infPoolSpec.EndpointPickerRef != nil {
			dnsNames = append(dnsNames, network.GetServiceHostname(string(infPoolSpec.EndpointPickerRef.Name), llmSvc.GetNamespace()))
			dnsNames = append(dnsNames, fmt.Sprintf("%s.%s.svc", string(infPoolSpec.EndpointPickerRef.Name), llmSvc.GetNamespace()))
		}
	}

	eppName := llmSvc.Spec.Router.EPPServiceName(llmSvc)
	dnsNames = append(dnsNames,
		network.GetServiceHostname(eppName, llmSvc.GetNamespace()),
		fmt.Sprintf("%s.%s.svc", eppName, llmSvc.GetNamespace()),
	)

	if isTokenizerEnabled(llmSvc.Spec) {
		tokSvcName := tokenizerServiceName(llmSvc)
		dnsNames = append(dnsNames,
			network.GetServiceHostname(tokSvcName, llmSvc.GetNamespace()),
			fmt.Sprintf("%s.%s.svc", tokSvcName, llmSvc.GetNamespace()),
		)
	}

	sort.Strings(dnsNames)
	return slices.Compact(dnsNames)
}

func (r *LLMISVCReconciler) collectIPAddresses(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) ([]string, error) {
	pods := &corev1.PodList{}

	// Exclude scheduler pods from IP collection. Scheduler pods connect via
	// Service DNS (already covered by collectDNSNames), so their pod IPs are
	// not needed in the certificate SANs.
	excludeScheduler, errReq := labels.NewRequirement(
		constants.KubernetesComponentLabelKey,
		selection.NotIn,
		[]string{constants.LLMComponentRouterScheduler},
	)
	if errReq != nil {
		return nil, errReq
	}

	listOptions := &client.ListOptions{
		Namespace: llmSvc.Namespace,
		LabelSelector: labels.SelectorFromSet(map[string]string{
			constants.KubernetesAppNameLabelKey: llmSvc.Name,
			constants.KubernetesPartOfLabelKey:  constants.LLMInferenceServicePartOfValue,
		}).Add(*excludeScheduler),
	}

	if err := r.List(ctx, pods, listOptions); err != nil {
		return nil, fmt.Errorf("failed to list pods associated with LLM inference service: %w", err)
	}

	ips := sets.NewString("127.0.0.1") // P/D sidecar sends requests for decode over local host
	// Keep only addresses a certificate can hold, in the form ShouldRecreateCertificate reads back
	// from it. Pods without an IP yet report "" and headless Services report "None"; expecting
	// those would recreate the certificate on every reconcile.
	insertIP := func(ip string) {
		if parsed := net.ParseIP(ip); parsed != nil {
			ips.Insert(parsed.String())
		}
	}
	for _, pod := range pods.Items {
		insertIP(pod.Status.PodIP)
		for _, ip := range pod.Status.PodIPs {
			insertIP(ip.IP)
		}
	}

	services := &corev1.ServiceList{}
	if err := r.List(ctx, services, listOptions); err != nil {
		return nil, fmt.Errorf("failed to list services associated with LLM inference service: %w", err)
	}

	for _, svc := range services.Items {
		insertIP(svc.Spec.ClusterIP)
		for _, ip := range svc.Spec.ClusterIPs {
			insertIP(ip)
		}
	}

	// List sorts IPs, so that the resulting list is always the same regardless of the order of the IPs.
	return ips.List(), nil
}

// NewSemanticCertificateSecretIsEqual returns a SemanticEqual[*corev1.Secret] closure that
// excludes all configured expiration annotation keys from the comparison. This prevents a
// hot reconcile loop when the expected secret always carries a fresh timestamp.
func NewSemanticCertificateSecretIsEqual(expirationAnnotations []string) SemanticEqual[*corev1.Secret] {
	return func(expected *corev1.Secret, curr *corev1.Secret) bool {
		if deadline, ok := annotatedRenewalTime(curr, expirationAnnotations); ok && time.Now().After(deadline) {
			return false
		}

		expectedAnnotations := maps.Clone(expected.Annotations)
		for _, key := range expirationAnnotations {
			delete(expectedAnnotations, key)
		}

		// DeepDerivative checks expectedAnnotations ⊆ curr.Annotations. This means
		// extra keys on curr (e.g. a legacy expiration key from a previous version)
		// are tolerated and do NOT trigger a spurious update.
		return equality.Semantic.DeepDerivative(expected.Immutable, curr.Immutable) &&
			equality.Semantic.DeepDerivative(expected.Labels, curr.Labels) &&
			equality.Semantic.DeepDerivative(expectedAnnotations, curr.Annotations) &&
			equality.Semantic.DeepDerivative(expected.Type, curr.Type) &&
			equality.Semantic.DeepDerivative(expected.Data, curr.Data)
	}
}

// SemanticCertificateSecretIsEqual is a convenience wrapper that uses the default expiration
// annotation keys. Useful in tests and contexts where no custom config is available.
func SemanticCertificateSecretIsEqual(expected *corev1.Secret, curr *corev1.Secret) bool {
	return NewSemanticCertificateSecretIsEqual(DefaultExpirationAnnotations)(expected, curr)
}
