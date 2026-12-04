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
	"runtime"
	"slices"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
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
//
// Generating a certificate requires an RSA key generation which can take well over a minute on
// constrained nodes. Doing that inline would stall the controller worker for the whole duration,
// so new certificates are generated in the background: this method dispatches the generation and
// returns errCertGenerationInProgress until the certificate Secret has been written. Reconciliations
// that can reuse an existing certificate take the fast path below and never block.
func (r *LLMISVCReconciler) reconcileSelfSignedCertsSecret(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, schedulerConfig *SchedulerConfig) error {
	log.FromContext(ctx).Info("Reconciling self-signed certificates secret")

	ips, err := r.collectIPAddresses(ctx, llmSvc)
	if err != nil {
		return fmt.Errorf("failed to collect IP addresses: %w", err)
	}
	dnsNames := r.collectDNSNames(ctx, llmSvc)

	// Generating a new certificate is quite slow and expensive as it generates a new certificate, check if the current
	// self-signed certificate (if any) is expired before creating a new one.
	curr := r.getExistingSelfSignedCertificate(ctx, llmSvc)
	if curr != nil && !ShouldRecreateCertificate(curr, dnsNames, ips, schedulerConfig.ExpirationAnnotations) {
		// A valid certificate also clears any failure history: the service has
		// recovered, and a later reissue must not inherit its backoff.
		r.clearCertGenerationFailure(types.NamespacedName{Namespace: llmSvc.GetNamespace(), Name: llmSvc.GetName()})
		expected, err := r.expectedSelfSignedCertsSecret(llmSvc, func() (*certBundle, error) {
			return &certBundle{Key: curr.Data["tls.key"], Cert: curr.Data["tls.crt"], CACert: curr.Data["ca.crt"]}, nil
		}, schedulerConfig)
		if err != nil {
			return fmt.Errorf("failed to get expected self-signed certificate secret: %w", err)
		}

		if utils.GetForceStopRuntime(llmSvc) {
			return Delete(ctx, r, llmSvc, expected)
		}

		if err := Reconcile(ctx, r, llmSvc, &corev1.Secret{}, expected, NewSemanticCertificateSecretIsEqual(schedulerConfig.ExpirationAnnotations)); err != nil {
			return fmt.Errorf("failed to reconcile self-signed TLS certificate: %w", err)
		}
		return nil
	}

	if utils.GetForceStopRuntime(llmSvc) {
		// A force-stopped runtime must not get a new certificate. A stale secret
		// that failed the reuse check above (e.g. expired) is deleted by name;
		// Delete only needs the object key, so a metadata-only stub suffices.
		return Delete(ctx, r, llmSvc, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      kmeta.ChildName(llmSvc.GetName(), "-kserve-self-signed-certs"),
				Namespace: llmSvc.GetNamespace(),
			},
		})
	}

	r.startCertGeneration(ctx, llmSvc.DeepCopy(), dnsNames, ips, schedulerConfig)
	return errCertGenerationInProgress
}

// certGenerationTimeout bounds the API writes of a single background
// certificate generation, starting once a generation slot is held: queued work
// must not burn its budget while it waits. RSA key generation itself cannot be
// interrupted (rsa.GenerateKey takes no context), so an exceptionally slow key
// outlives the budget and only the subsequent Secret write fails on the
// expired context.
const certGenerationTimeout = 10 * time.Minute

// certGenerationRetryAfter returns how long to wait before re-checking a
// background certificate generation for a service. Consecutive failures grow
// the delay exponentially up to DefaultCertGenerationRetryCap, so a persistent
// failure (for example a Secret quota) cannot burn a fresh RSA-4096 key
// generation on every requeue: each failed attempt discards its key when the
// Secret write fails again.
func (r *LLMISVCReconciler) certGenerationRetryAfter(key types.NamespacedName) time.Duration {
	r.certGenMu.Lock()
	defer r.certGenMu.Unlock()
	failures := r.certGenFailures[key]
	if failures == 0 {
		return DefaultCertGenerationRequeueAfter
	}
	// Long outages would overflow the shift; cap them at the maximum delay.
	shift := min(failures, 30)
	if backoff := DefaultCertGenerationRequeueAfter << shift; backoff > 0 && backoff < DefaultCertGenerationRetryCap {
		return backoff
	}
	return DefaultCertGenerationRetryCap
}

// recordCertGenerationFailure counts a consecutive background certificate
// generation failure for a service; certGenerationRetryAfter grows with the
// count. A success clears it via clearCertGenerationFailure.
func (r *LLMISVCReconciler) recordCertGenerationFailure(key types.NamespacedName) {
	r.certGenMu.Lock()
	defer r.certGenMu.Unlock()
	if r.certGenFailures == nil {
		r.certGenFailures = make(map[types.NamespacedName]int)
	}
	r.certGenFailures[key]++
}

// clearCertGenerationFailure forgets the failure history of a service whose
// certificate generation succeeded (or whose certificate is valid again).
func (r *LLMISVCReconciler) clearCertGenerationFailure(key types.NamespacedName) {
	r.certGenMu.Lock()
	defer r.certGenMu.Unlock()
	delete(r.certGenFailures, key)
}

// emitCertGenerationWarning surfaces a background certificate generation
// failure on the service. The goroutine runs outside controller-runtime's
// panic recovery, so a reconciler without an event recorder must not crash
// the manager on top of the certificate failure.
func (r *LLMISVCReconciler) emitCertGenerationWarning(llmSvc *v1alpha2.LLMInferenceService, reason, messageFmt string, args ...any) {
	if r.EventRecorder == nil {
		return
	}
	r.Eventf(llmSvc, corev1.EventTypeWarning, reason, messageFmt, args...)
}

// startCertGeneration kicks off background generation of the self-signed serving
// certificate for llmSvc, unless one is already running for it. At most one
// generation per CPU available to the controller runs at any time across all
// services; the rest queue off the reconcile path instead of blocking a worker.
// When generation succeeds the goroutine writes the certificate Secret, which
// is owned by llmSvc and therefore re-enqueues its reconciliation through the
// Owns(&Secret{}) watch. Failures are logged, emit a Warning event on llmSvc
// (the dispatching reconcile already returned, so nothing else would surface
// them) and clear the in-flight entry so that the next reconciliation retries
// the generation.
func (r *LLMISVCReconciler) startCertGeneration(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, dnsNames []string, ips []string, schedulerConfig *SchedulerConfig) {
	key := types.NamespacedName{Namespace: llmSvc.GetNamespace(), Name: llmSvc.GetName()}

	r.certGenMu.Lock()
	defer r.certGenMu.Unlock()
	if r.certGenInProgress == nil {
		r.certGenInProgress = make(map[types.NamespacedName]struct{})
	}
	if r.certGenSlots == nil {
		slots := runtime.GOMAXPROCS(0)
		if slots < 1 {
			slots = 1
		}
		r.certGenSlots = make(chan struct{}, slots)
	}
	if _, running := r.certGenInProgress[key]; running {
		return
	}
	r.certGenInProgress[key] = struct{}{}
	slots := r.certGenSlots

	go func() {
		defer func() {
			r.certGenMu.Lock()
			delete(r.certGenInProgress, key)
			r.certGenMu.Unlock()
		}()

		// Wait here, off the reconcile workers, for a generation slot: key
		// generation is CPU-bound, and bulk service creation must not stack
		// unbounded parallel work on the controller.
		slots <- struct{}{}
		defer func() { <-slots }()

		// The reconciliation context is cancelled as soon as this round
		// returns; keep its values (logging) but detach its cancellation, and
		// bound the generation itself.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), certGenerationTimeout)
		defer cancel()

		logger := log.Log.WithValues("llmisvc", key.String())
		logger.Info("Generating self-signed certificate in the background")

		certFunc := r.createWorkloadCertificate(ctx, dnsNames, ips)
		expected, err := r.expectedSelfSignedCertsSecret(llmSvc, certFunc, schedulerConfig)
		if err != nil {
			logger.Error(err, "Failed to generate self-signed TLS certificate")
			r.recordCertGenerationFailure(key)
			r.emitCertGenerationWarning(llmSvc, "SelfSignedCertGenerationFailed",
				"Failed to generate self-signed TLS certificate: %v", err)
			return
		}

		if err := Reconcile(ctx, r, llmSvc, &corev1.Secret{}, expected, NewSemanticCertificateSecretIsEqual(schedulerConfig.ExpirationAnnotations)); err != nil {
			logger.Error(err, "Failed to reconcile self-signed TLS certificate")
			r.recordCertGenerationFailure(key)
			r.emitCertGenerationWarning(llmSvc, "SelfSignedCertReconcileFailed",
				"Failed to reconcile self-signed TLS certificate: %v", err)
			return
		}
		r.clearCertGenerationFailure(key)
	}()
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
			Name:      kmeta.ChildName(llmSvc.GetName(), "-kserve-self-signed-certs"),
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
func createSelfSignedTLSCertificate(dnsNames []string, ipStrings []string, generateKey func() (*rsa.PrivateKey, error)) ([]byte, []byte, error) {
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

	priv, err := generateKey()
	if err != nil {
		return nil, nil, fmt.Errorf("error generating key: %w", err)
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create TLS certificate: %w", err)
	}
	certBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})

	privBytes, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshall TLS private key: %w", err)
	}
	keyBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privBytes})

	return keyBytes, certBytes, nil
}

func (r *LLMISVCReconciler) getExistingSelfSignedCertificate(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) *corev1.Secret {
	curr := &corev1.Secret{}
	key := client.ObjectKey{Namespace: llmSvc.GetNamespace(), Name: kmeta.ChildName(llmSvc.GetName(), "-kserve-self-signed-certs")}
	err := r.Get(ctx, key, curr)
	if err != nil {
		return nil
	}
	return curr
}

// isCertificateExpired checks all configured expiration annotation keys (first match wins).
// Returns false when no annotation is found (the x509 NotAfter fallback is handled by
// ShouldRecreateCertificate).
func isCertificateExpired(curr *corev1.Secret, expirationAnnotations []string) bool {
	for _, key := range expirationAnnotations {
		if expires, ok := curr.Annotations[key]; ok {
			t, err := time.Parse(time.RFC3339, expires)
			return err == nil && time.Now().UTC().After(t.UTC())
		}
	}
	return false
}

func ShouldRecreateCertificate(curr *corev1.Secret, expectedDNSNames []string, expectedIPs []string, expirationAnnotations []string) bool {
	if curr == nil || isCertificateExpired(curr, expirationAnnotations) || len(curr.Data["tls.key"]) == 0 || len(curr.Data["tls.crt"]) == 0 {
		return true
	}

	// Decode PEM-encoded certificate
	certBlock, _ := pem.Decode(curr.Data["tls.crt"])
	if certBlock == nil {
		return true
	}
	cert, certErr := x509.ParseCertificate(certBlock.Bytes)

	// Decode PEM-encoded private key
	keyBlock, _ := pem.Decode(curr.Data["tls.key"])
	if keyBlock == nil {
		return true
	}
	_, keyErr := x509.ParsePKCS8PrivateKey(keyBlock.Bytes) // Must match createSelfSignedTLSCertificate form.

	if certErr != nil || keyErr != nil {
		return true
	}

	expectedDnsNamesSet := sets.NewString(expectedDNSNames...)
	currDnsNames := sets.NewString(cert.DNSNames...)
	if !currDnsNames.IsSuperset(expectedDnsNamesSet) {
		return true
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
		return true
	}

	return time.Now().UTC().After(cert.NotAfter.UTC())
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
		if isCertificateExpired(curr, expirationAnnotations) {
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
