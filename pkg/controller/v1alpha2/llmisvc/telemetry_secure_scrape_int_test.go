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
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	kservemetrics "github.com/kserve/kserve/pkg/metrics"
	pkgtest "github.com/kserve/kserve/pkg/testing"
)

func TestInfoMetricsSecureScrapeContract(t *testing.T) {
	pkgtest.SetupTestLogger()
	sampleObjects := parseServiceMonitorSample(t)
	serviceAccount := sampleObject(sampleObjects, "ServiceAccount")
	clusterRole := sampleObject(sampleObjects, "ClusterRole")
	clusterRoleBinding := sampleObject(sampleObjects, "ClusterRoleBinding")
	serviceMonitor := sampleObject(sampleObjects, "ServiceMonitor")
	require.NotNil(t, serviceAccount)
	require.NotNil(t, clusterRole)
	require.NotNil(t, clusterRoleBinding)
	require.NotNil(t, serviceMonitor)
	for _, obj := range sampleObjects {
		require.True(t, strings.HasPrefix(obj.GetName(), "kserve-llmisvc-"),
			"sample resource %s must use the kserve-llmisvc- prefix", obj.GetKind())
	}

	// The ServiceMonitor itself cannot be applied without the Prometheus Operator
	// CRD. Parse its contract here, then exercise every part that the manager and
	// Kubernetes provide: Service selection, TLS, bearer authentication, and RBAC.
	endpoint := serviceMonitorEndpoint(t, serviceMonitor)
	const (
		serviceName = "llmisvc-controller-manager-service"
		namespace   = "kserve"
		serverName  = serviceName + "." + namespace + ".svc"
	)
	require.Equal(t, namespace, serviceAccount.GetNamespace())
	assertServiceMonitorContract(t, serviceMonitor, serviceName)

	caName, _, err := unstructured.NestedString(endpoint, "tlsConfig", "ca", "configMap", "name")
	require.NoError(t, err)
	secretName, _, err := unstructured.NestedString(endpoint, "authorization", "credentials", "name")
	require.NoError(t, err)
	caKey, _, err := unstructured.NestedString(endpoint, "tlsConfig", "ca", "configMap", "key")
	require.NoError(t, err)
	secretKey, _, err := unstructured.NestedString(endpoint, "authorization", "credentials", "key")
	require.NoError(t, err)
	require.NotEmpty(t, caName)
	require.NotEmpty(t, caKey)
	require.NotEmpty(t, secretName)
	require.NotEmpty(t, secretKey)

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	env := pkgtest.Configure(pkgtest.WithScheme(clientgoscheme.AddToScheme)).BuildEnvironment()
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, env.Stop()) })

	apiClient, err := client.New(cfg, client.Options{Scheme: scheme})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	require.NoError(t, apiClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))
	for _, obj := range []*unstructured.Unstructured{serviceAccount, clusterRole, clusterRoleBinding} {
		require.NoError(t, apiClient.Create(ctx, obj.DeepCopy()))
	}

	certDir := t.TempDir()
	caPEM := writeMetricsCertificate(t, certDir, serverName)
	caConfigMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: caName, Namespace: namespace},
		Data:       map[string]string{caKey: string(caPEM)},
	}
	require.NoError(t, apiClient.Create(ctx, caConfigMap))

	clientSet, err := kubernetes.NewForConfig(cfg)
	require.NoError(t, err)
	scraperToken := requestServiceAccountToken(t, ctx, clientSet, namespace, serviceAccount.GetName())
	tokenSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
		StringData: map[string]string{secretKey: scraperToken},
	}
	require.NoError(t, apiClient.Create(ctx, tokenSecret))

	// A second identity proves the sample's ClusterRoleBinding is what grants the
	// scrape; an unbound ServiceAccount must be authenticated but denied.
	unboundServiceAccount := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "unbound-metrics-scraper", Namespace: namespace}}
	require.NoError(t, apiClient.Create(ctx, unboundServiceAccount))
	unboundToken := requestServiceAccountToken(t, ctx, clientSet, namespace, unboundServiceAccount.Name)
	port := metricsPort(t)

	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      serviceName,
			Namespace: namespace,
			Labels:    map[string]string{"control-plane": "llmisvc-controller-manager"},
		},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"control-plane": "llmisvc-controller-manager"},
			Ports: []corev1.ServicePort{{
				Name:       "https",
				Port:       8443,
				TargetPort: intstr.FromString("metrics"),
			}},
		},
	}
	require.NoError(t, apiClient.Create(ctx, service))

	metricsOptions, err := kservemetrics.ConfigureServerOptions(metricsserver.Options{
		BindAddress:   "127.0.0.1:" + port,
		SecureServing: true,
		CertDir:       certDir,
	})
	require.NoError(t, err)
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme, Metrics: metricsOptions})
	require.NoError(t, err)
	collector := &secureScrapeMetricsCollector{collector: NewInfoMetricsCollector(infoMetricsScrapeFixture(t))}
	require.NoError(t, ctrlmetrics.Registry.Register(collector))
	t.Cleanup(func() { require.True(t, ctrlmetrics.Registry.Unregister(collector)) })

	managerErr := make(chan error, 1)
	go func() { managerErr <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-managerErr)
	})

	scrapeURL := fmt.Sprintf("https://127.0.0.1:%s/metrics", port)
	httpClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    certPool(t, caPEM),
				ServerName: serverName,
			},
		},
	}
	var body []byte
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, scrapeURL, nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+scraperToken)
		resp, err := httpClient.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		body, err = io.ReadAll(resp.Body)
		return err == nil && resp.StatusCode == http.StatusOK
	}, 30*time.Second, 100*time.Millisecond, "authorized secure scrape should succeed")

	assertSecureScrapeMetrics(t, body)

	unauthenticated, err := httpClient.Get(scrapeURL)
	require.NoError(t, err)
	defer unauthenticated.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, unauthenticated.StatusCode)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scrapeURL, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+unboundToken)
	unauthorized, err := httpClient.Do(req)
	require.NoError(t, err)
	defer unauthorized.Body.Close()
	assert.Equal(t, http.StatusForbidden, unauthorized.StatusCode)
}

func parseServiceMonitorSample(t *testing.T) []*unstructured.Unstructured {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(pkgtest.ProjectRoot(),
		"docs", "samples", "metrics-and-monitoring", "llmisvc-controller-servicemonitor.yaml"))
	require.NoError(t, err)
	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	var objects []*unstructured.Unstructured
	for {
		var document map[string]interface{}
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if document == nil {
			continue
		}
		objects = append(objects, &unstructured.Unstructured{Object: document})
	}
	require.Len(t, objects, 4)
	return objects
}

func sampleObject(objects []*unstructured.Unstructured, kind string) *unstructured.Unstructured {
	for _, obj := range objects {
		if obj.GetKind() == kind {
			return obj
		}
	}
	return nil
}

func assertServiceMonitorContract(t *testing.T, serviceMonitor *unstructured.Unstructured, serviceName string) {
	t.Helper()
	endpoint := serviceMonitorEndpoint(t, serviceMonitor)
	selector, _, err := unstructured.NestedString(serviceMonitor.Object, "spec", "selector", "matchLabels", "control-plane")
	require.NoError(t, err)
	require.Equal(t, "llmisvc-controller-manager", selector)

	port, _, err := unstructured.NestedString(endpoint, "port")
	require.NoError(t, err)
	require.Equal(t, "https", port)
	scheme, _, err := unstructured.NestedString(endpoint, "scheme")
	require.NoError(t, err)
	require.Equal(t, "https", scheme)
	honorLabels, _, err := unstructured.NestedBool(endpoint, "honorLabels")
	require.NoError(t, err)
	require.True(t, honorLabels)
	serverName, _, err := unstructured.NestedString(endpoint, "tlsConfig", "serverName")
	require.NoError(t, err)
	require.Equal(t, serviceName+".kserve.svc", serverName)
	relabelings, _, err := unstructured.NestedSlice(endpoint, "relabelings")
	require.NoError(t, err)
	require.Len(t, relabelings, 1)
	relabeling, ok := relabelings[0].(map[string]interface{})
	require.True(t, ok)
	regex, _, err := unstructured.NestedString(relabeling, "regex")
	require.NoError(t, err)
	require.Equal(t, serviceName, regex)
	authorizationType, _, err := unstructured.NestedString(endpoint, "authorization", "type")
	require.NoError(t, err)
	require.Equal(t, "Bearer", authorizationType)
}

func serviceMonitorEndpoint(t *testing.T, serviceMonitor *unstructured.Unstructured) map[string]interface{} {
	t.Helper()
	endpoints, _, err := unstructured.NestedSlice(serviceMonitor.Object, "spec", "endpoints")
	require.NoError(t, err)
	require.Len(t, endpoints, 1)
	endpoint, ok := endpoints[0].(map[string]interface{})
	require.True(t, ok)
	return endpoint
}

func metricsPort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	require.NoError(t, listener.Close())
	return port
}

func requestServiceAccountToken(t *testing.T, ctx context.Context, clientSet *kubernetes.Clientset, namespace, name string) string {
	t.Helper()
	expiration := int64(3600)
	token, err := clientSet.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, name,
		&authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{
			ExpirationSeconds: &expiration,
		}}, metav1.CreateOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, token.Status.Token)
	return token.Status.Token
}

func writeMetricsCertificate(t *testing.T, dir, serverName string) []byte {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	serialNumberLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serialNumber, err := rand.Int(rand.Reader, serialNumberLimit)
	require.NoError(t, err)
	template := x509.Certificate{
		SerialNumber: serialNumber,
		Subject:      pkix.Name{Organization: []string{"KServe Tests"}},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{serverName},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, publicKey, privateKey)
	require.NoError(t, err)
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	require.NoError(t, err)
	privateKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.crt"), certificate, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.key"), privateKeyPEM, 0o600))
	return certificate
}

func certPool(t *testing.T, certificate []byte) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(certificate))
	return pool
}

func infoMetricsScrapeFixture(t *testing.T) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	service := cpuLLMInferenceService("secure-scrape", "kserve")
	service.UID = "secure-scrape-uid"
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "secure-scrape-pod",
			Namespace: service.Namespace,
			UID:       "secure-scrape-pod-uid",
			Labels:    ChildResourcesLabelSelector.MatchLabels,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(service, v1alpha2.LLMInferenceServiceGVK),
			},
		},
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(service, pod).Build()
}

// The fixture has no dynamic observability labels, so the wrapper can describe
// the exact metric contract and be unregistered from the manager registry.
type secureScrapeMetricsCollector struct {
	collector *InfoMetricsCollector
}

func (c *secureScrapeMetricsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- prometheus.NewDesc(
		"kserve_llminferenceservice_info",
		"Info metric (value=1) for each active LLMInferenceService, labeled by identity, accelerator type and model.",
		infoLabels,
		nil,
	)
	ch <- prometheus.NewDesc(
		"kserve_llminferenceservice_pod_info",
		"Info metric (value=1) for each Pod owned by an LLMInferenceService.",
		podInfoLabels,
		nil,
	)
	ch <- podInventoryUpDesc
	ch <- podInventoryOwnerAvailableDesc
}

func (c *secureScrapeMetricsCollector) Collect(ch chan<- prometheus.Metric) {
	c.collector.Collect(ch)
}

func assertSecureScrapeMetrics(t *testing.T, body []byte) {
	t.Helper()
	parser := expfmt.NewTextParser(model.LegacyValidation)
	parsed, err := parser.TextToMetricFamilies(bytes.NewReader(body))
	require.NoError(t, err)
	metrics := map[string][]*dto.Metric{}
	for _, family := range parsed {
		metrics[family.GetName()] = family.GetMetric()
	}

	for _, name := range []string{
		"kserve_llminferenceservice_info",
		"kserve_llminferenceservice_pod_info",
		"kserve_llminferenceservice_pod_inventory_up",
		"kserve_llminferenceservice_pod_inventory_owner_available",
	} {
		require.Contains(t, metrics, name)
	}

	require.Len(t, metrics["kserve_llminferenceservice_info"], 1)
	assert.Equal(t, float64(1), metrics["kserve_llminferenceservice_info"][0].GetGauge().GetValue())
	assert.Equal(t, map[string]string{
		"namespace":   "kserve",
		"name":        "secure-scrape",
		"llmisvc_uid": "secure-scrape-uid",
		"accelerator": "cpu",
		"model_name":  "secure-scrape",
		"model_uri":   "hf://facebook/opt-125m",
	}, metricLabels(t, metrics["kserve_llminferenceservice_info"][0]))

	require.Len(t, metrics["kserve_llminferenceservice_pod_info"], 1)
	assert.Equal(t, float64(1), metrics["kserve_llminferenceservice_pod_info"][0].GetGauge().GetValue())
	assert.Equal(t, map[string]string{
		"namespace":    "kserve",
		"llmisvc_name": "secure-scrape",
		"llmisvc_uid":  "secure-scrape-uid",
		"component":    "",
		"role":         "",
		"pod":          "secure-scrape-pod",
		"pod_uid":      "secure-scrape-pod-uid",
	}, metricLabels(t, metrics["kserve_llminferenceservice_pod_info"][0]))

	require.Len(t, metrics["kserve_llminferenceservice_pod_inventory_up"], 1)
	assert.Equal(t, float64(1), metrics["kserve_llminferenceservice_pod_inventory_up"][0].GetGauge().GetValue())
	assert.Empty(t, metrics["kserve_llminferenceservice_pod_inventory_up"][0].GetLabel())

	require.Len(t, metrics["kserve_llminferenceservice_pod_inventory_owner_available"], 2)
	owners := map[string]float64{}
	for _, metric := range metrics["kserve_llminferenceservice_pod_inventory_owner_available"] {
		labels := metricLabels(t, metric)
		assert.Equal(t, "available", labels["reason"])
		owners[labels["owner_kind"]] = metric.GetGauge().GetValue()
	}
	assert.Equal(t, map[string]float64{
		"LeaderWorkerSet":  1,
		"DisaggregatedSet": 1,
	}, owners)
}
