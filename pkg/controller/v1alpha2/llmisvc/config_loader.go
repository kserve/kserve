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
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/credentials"
	kservetls "github.com/kserve/kserve/pkg/tls"
	"github.com/kserve/kserve/pkg/types"
)

const (
	// schedulerConfigMapKey is the key in the inferenceservice-config ConfigMap
	// that holds scheduler-specific configuration (annotation keys, etc.).
	schedulerConfigMapKey = "scheduler"

	// llmISVCConfigMapKey is the key in the inferenceservice-config ConfigMap that
	// holds LLMInferenceService controller settings, currently the feature gates.
	// The key is optional and absent from the kustomize manifests. See LLMISVCConfig.
	llmISVCConfigMapKey = "llmisvc"
)

// DefaultExpirationAnnotations is the default list of annotation keys
// checked for certificate secret expiration. The first entry is the write key.
var DefaultExpirationAnnotations = []string{"certificates.kserve.io/expiration"}

// SchedulerConfig holds configurable settings for the scheduler component,
// parsed from the "scheduler" key in the inferenceservice-config ConfigMap.
//
// Certificate annotation keys control the self-signed TLS certificate lifecycle:
//
//   - ExpirationAnnotations: first entry is the write key (set on new secrets),
//     all entries are read keys (checked for expiration, first match wins).
//
// Defaults (upstream - no ConfigMap override needed, can default to values shown below):
//
//	{"expirationAnnotations": ["certificates.kserve.io/expiration"]}
//
// Override example (reads both old and new keys during upgrade):
//
//	{"expirationAnnotations": ["certificates.kserve.io/expiration-v2", "certificates.kserve.io/expiration"]}
//
// During a rolling upgrade, existing secrets carrying the old annotation key are
// recognized via the read list; no unnecessary cert regeneration or secret updates.
// A one-time scheduler restart on upgrade is expected (Recreate strategy).
type SchedulerConfig struct {
	// ExpirationAnnotations is the ordered list of annotation keys checked when
	// determining whether a certificate secret has expired. The first entry is the
	// write key (set on newly created secrets); all entries are read keys.
	ExpirationAnnotations []string `json:"expirationAnnotations,omitempty"`
}

// NewSchedulerConfig parses the "scheduler" key from the inferenceservice-config
// ConfigMap, applying defaults for any missing fields.
func NewSchedulerConfig(isvcConfigMap *corev1.ConfigMap) (*SchedulerConfig, error) {
	cfg := &SchedulerConfig{}
	if raw, ok := isvcConfigMap.Data[schedulerConfigMapKey]; ok {
		if err := json.Unmarshal([]byte(raw), cfg); err != nil {
			return nil, fmt.Errorf("unable to parse scheduler config json: %w", err)
		}
	}

	if len(cfg.ExpirationAnnotations) == 0 {
		cfg.ExpirationAnnotations = DefaultExpirationAnnotations
	}

	return cfg, nil
}

// FeatureGates holds opt-in switches for LLMInferenceService controller behaviour that
// is not yet on by default. Every gate is off unless explicitly enabled, so the zero
// value is the supported production configuration.
type FeatureGates struct {
	// DisaggregatedSet enables the DisaggregatedSet workload backend for disaggregated
	// (prefill/decode) services, which upgrades both roles as one coordinated unit
	// instead of letting them roll independently.
	//
	// The P/D presets set serving.kserve.io/enable-disaggregated-set to "true" in
	// spec.annotations, so turning the gate on moves every P/D service that does not set
	// it to "false" onto a DisaggregatedSet, provided the LWS DisaggregatedSet CRD is
	// installed. A running service that moves is unavailable until its new pods are
	// ready, and gets a MigratingToDisaggregatedSet warning event. Services pinned to
	// presets from an earlier release (see LLM_INFERENCE_SERVICE_CONFIG_PREFIX) do not
	// carry the default and keep their workloads unless they set the annotation.
	DisaggregatedSet bool `json:"disaggregatedSet,omitempty"`

	// RecursiveConfigRender renders LLMInferenceServiceConfig templates by walking the
	// merged config and executing each string field as its own template, instead of
	// marshaling the whole config to JSON and executing that as one template. Values a
	// template emits are taken literally, so quotes, backslashes and newlines in them no
	// longer corrupt the JSON document. See replaceVariablesUsingWalk.
	//
	// The shipped presets render the same under both renderers, so turning the gate on
	// does not restart services that use them.
	//
	// The presets from v0.21.0 and earlier do not work under this gate. Those from
	// v0.20.0 and v0.21.0 call a deprecatedTemplateFuncs entry, which does not exist
	// here, so they fail to render. The service keeps its current workloads and reports
	// the error in its PresetsCombined condition. The webhook still admits such a
	// config, as it renders under the JSON renderer, which a service can select with
	// AnnotationConfigRenderer. Earlier data-parallel presets render a different command
	// with no error, and their workloads restart with it. Services stay pinned to old
	// presets only where preset names are versioned (see
	// LLM_INFERENCE_SERVICE_CONFIG_PREFIX).
	//
	// Custom templates can render differently under this gate, so validate them against
	// it before turning it on.
	RecursiveConfigRender bool `json:"recursiveConfigRender,omitempty"`
}

// LLMISVCConfig holds LLMInferenceService controller settings read from the "llmisvc"
// key of the inferenceservice-config ConfigMap.
//
// The key is optional and every gate is off when it is unset. The Helm charts render it
// from kserve.llmisvc.featureGates only when a gate is on, so an upgrade with every gate
// off leaves a hand-set key alone. The kustomize manifests do not ship it. To enable a
// gate without Helm, add for example:
//
//	llmisvc: |-
//	  {"featureGates": {"disaggregatedSet": true}}
type LLMISVCConfig struct {
	FeatureGates FeatureGates `json:"featureGates,omitempty"`
}

// NewLLMISVCConfig parses the "llmisvc" key from the inferenceservice-config ConfigMap.
//
// A missing key yields the zero value, which leaves every feature gate off. Syntactically
// invalid JSON is an error rather than a silent fallback, so a broken block cannot be
// mistaken for "gates off".
//
// An unrecognised field name is deliberately tolerated and ignored, which means a typo in
// a gate name reads as that gate being off. Decoding is intentionally not strict: this key
// lives in a ConfigMap shared by every controller and is re-read on every reconcile, and a
// parse error here aborts reconciliation for all LLMInferenceServices, not only the ones
// using the feature. Failing closed on an unknown field would let a typo in an optional
// key, or a downgrade to a binary that predates a gate, stall the whole controller. The
// cost of tolerance is a gate that silently stays off, which surfaces as soon as the
// feature is exercised; the cost of strictness is an outage. See TestNewLLMISVCConfig,
// which pins this behaviour.
func NewLLMISVCConfig(isvcConfigMap *corev1.ConfigMap) (*LLMISVCConfig, error) {
	cfg := &LLMISVCConfig{}
	if raw, ok := isvcConfigMap.Data[llmISVCConfigMapKey]; ok {
		if err := json.Unmarshal([]byte(raw), cfg); err != nil {
			return nil, fmt.Errorf("unable to parse %s config json: %w", llmISVCConfigMapKey, err)
		}
	}
	return cfg, nil
}

// Config holds configuration needed for LLM inference services.
// It aggregates ingress, storage, credential, and autoscaling settings from the KServe configmap.
type Config struct {
	SystemNamespace         string `json:"systemNamespace,omitempty"`
	IngressGatewayName      string `json:"ingressGatewayName,omitempty"`
	IngressGatewayNamespace string `json:"ingressGatewayNamespace,omitempty"`
	UrlScheme               string `json:"urlScheme,omitempty"`
	EnableTLS               bool   `json:"enableTLS,omitempty"`
	TLSMinVersion           string `json:"tlsMinVersion,omitempty"`
	TLSCipherSuites         string `json:"tlsCipherSuites,omitempty"`
	TLSCipherSuitesOpenSSL  string `json:"tlsCipherSuitesOpenSSL,omitempty"`
	EPPMaxRequestBodySize   string `json:"eppMaxRequestBodySize,omitempty"`

	ModelBasedRoutingHeaderName string                `json:"modelBasedRoutingHeaderName,omitempty"`
	ModelBasedRoutingMode       ModelBasedRoutingMode `json:"modelBasedRoutingMode,omitempty"`

	// LoRAModelRoutingStrategy is the cluster-wide strategy for LoRA adapter
	// expansion in generated HTTPRoutes. NewIngressConfig defaults and validates
	// the ConfigMap value, so a loaded Config always carries a supported,
	// lowercase value; a service overrides it with
	// AnnotationLoRAModelRoutingStrategy. The zero value behaves as Exact so
	// directly constructed Configs keep the byte-compatible default.
	LoRAModelRoutingStrategy LoRAModelRoutingStrategy `json:"loraModelRoutingStrategy,omitempty"`

	// RouteRuleNaming is not validated at load; applyRouteRuleNaming rejects an
	// unknown value per service.
	RouteRuleNaming RouteRuleNaming `json:"routeRuleNaming,omitempty"`

	// FeatureGates holds the opt-in behaviour switches from the "llmisvc" key of
	// inferenceservice-config. The zero value leaves every gate off, so a directly
	// constructed Config behaves as it did before any gate existed.
	FeatureGates FeatureGates `json:"featureGates,omitempty"`

	// Storage and credential configs are excluded from JSON serialization
	// as they contain sensitive information
	StorageConfig    *types.StorageInitializerConfig `json:"-"`
	CredentialConfig *credentials.CredentialConfig   `json:"-"`
	SchedulerConfig  *SchedulerConfig                `json:"-"`

	// ResolvedLoRAAdapters holds the resolved LoRA adapter list derived from the final merged spec.
	// Populated inside combineBaseRefsConfig (after all spec overlays and variable substitution)
	// so that resolution is tied to the config-merge step and all downstream workload functions
	// share a single consistent result.
	ResolvedLoRAAdapters []resolvedLoRAAdapter `json:"-"`

	// ModelExpress is the ModelExpress setup resolved for this reconcile, or nil
	// when the service does not use ModelExpress.
	ModelExpress *modelExpressConfig `json:"-"`

	// WorkloadRevision is the generated compatibility boundary shared by all
	// prefill and decode Pod templates. It is populated per reconciliation.
	WorkloadRevision string `json:"-"`
}

// NewConfig creates an instance of llm-specific config based on predefined values
// in IngressConfig struct
func NewConfig(ingressConfig *v1beta1.IngressConfig, storageConfig *types.StorageInitializerConfig, credentialConfig *credentials.CredentialConfig, schedulerConfig *SchedulerConfig) (*Config, error) {
	igwNs := constants.KServeNamespace
	igwName := ingressConfig.KserveIngressGateway
	// Parse gateway name to extract namespace and name components
	// Format can be either "gateway-name" or "namespace/gateway-name"
	igw := strings.Split(igwName, "/")
	if len(igw) == 2 {
		igwNs = igw[0]
		igwName = igw[1]
	}

	openSSLCiphers, err := openSSLCipherSuites(ingressConfig.LLMInferenceServiceTLSCipherSuites)
	if err != nil {
		return nil, err
	}

	return &Config{
		SystemNamespace:             constants.KServeNamespace,
		IngressGatewayNamespace:     igwNs,
		IngressGatewayName:          igwName,
		UrlScheme:                   ingressConfig.UrlScheme,
		EnableTLS:                   ingressConfig.EnableLLMInferenceServiceTLS,
		TLSMinVersion:               ingressConfig.LLMInferenceServiceTLSMinVersion,
		TLSCipherSuites:             ingressConfig.LLMInferenceServiceTLSCipherSuites,
		TLSCipherSuitesOpenSSL:      openSSLCiphers,
		EPPMaxRequestBodySize:       ingressConfig.LLMInferenceServiceEPPMaxRequestBodySize,
		ModelBasedRoutingHeaderName: ingressConfig.ModelBasedRoutingHeaderName,
		ModelBasedRoutingMode:       parseModelBasedRoutingMode(ingressConfig.ModelBasedRoutingMode),
		LoRAModelRoutingStrategy:    LoRAModelRoutingStrategy(ingressConfig.LoRAModelRoutingStrategy),
		RouteRuleNaming:             RouteRuleNaming(ingressConfig.RouteRuleNaming),
		StorageConfig:               storageConfig,
		CredentialConfig:            credentialConfig,
		SchedulerConfig:             schedulerConfig,
	}, nil
}

var openSSLCipherSuiteNames = map[string]string{
	"TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA":          "ECDHE-ECDSA-AES128-SHA",
	"TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA":          "ECDHE-ECDSA-AES256-SHA",
	"TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA":            "ECDHE-RSA-AES128-SHA",
	"TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA":            "ECDHE-RSA-AES256-SHA",
	"TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256":       "ECDHE-ECDSA-AES128-GCM-SHA256",
	"TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384":       "ECDHE-ECDSA-AES256-GCM-SHA384",
	"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256":         "ECDHE-RSA-AES128-GCM-SHA256",
	"TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384":         "ECDHE-RSA-AES256-GCM-SHA384",
	"TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256":   "ECDHE-RSA-CHACHA20-POLY1305",
	"TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256": "ECDHE-ECDSA-CHACHA20-POLY1305",
}

func openSSLCipherSuites(cipherSuites string) (string, error) {
	if strings.TrimSpace(cipherSuites) == "" {
		return "", nil
	}

	converted := make([]string, 0)
	for _, cipherSuite := range strings.Split(cipherSuites, ",") {
		cipherSuite = strings.TrimSpace(cipherSuite)
		openSSLName, ok := openSSLCipherSuiteNames[cipherSuite]
		if !ok {
			return "", fmt.Errorf("no OpenSSL name is defined for TLS cipher suite %q", cipherSuite)
		}
		converted = append(converted, openSSLName)
	}
	return strings.Join(converted, ":"), nil
}

// LoadConfig loads configuration from the supplied Kubernetes object reader.
func LoadConfig(ctx context.Context, reader client.Reader) (*Config, error) {
	isvcConfigMap := &corev1.ConfigMap{}
	if err := reader.Get(ctx, k8stypes.NamespacedName{
		Namespace: constants.KServeNamespace,
		Name:      constants.InferenceServiceConfigMapName,
	}, isvcConfigMap); err != nil {
		return nil, fmt.Errorf("failed to load InferenceServiceConfigMap: %w", err)
	}

	return toConfig(isvcConfigMap)
}

func (r *LLMISVCReconciler) loadConfig(ctx context.Context) (*Config, error) {
	configMap, fallbackErr := Get(
		ctx,
		r.Client,
		client.ObjectKey{Namespace: constants.KServeNamespace, Name: constants.InferenceServiceConfigMapName},
		&corev1.ConfigMap{},
		WithGetFallbackAPIServerConfigMap(r.Clientset),
	)
	if fallbackErr != nil {
		return nil, fmt.Errorf("failed to load InferenceServiceConfigMap: %w", fallbackErr)
	}
	return toConfig(configMap)
}

func toConfig(isvcConfigMap *corev1.ConfigMap) (*Config, error) {
	ingressConfig, errConvert := v1beta1.NewIngressConfig(isvcConfigMap)
	if errConvert != nil {
		return nil, fmt.Errorf("failed to convert InferenceServiceConfigMap to IngressConfig: %w", errConvert)
	}
	ingressConfig.LLMInferenceServiceTLSMinVersion = strings.TrimSpace(ingressConfig.LLMInferenceServiceTLSMinVersion)
	ingressConfig.LLMInferenceServiceTLSCipherSuites = normalizeCipherSuites(ingressConfig.LLMInferenceServiceTLSCipherSuites)
	ingressConfig.LLMInferenceServiceEPPMaxRequestBodySize = strings.TrimSpace(ingressConfig.LLMInferenceServiceEPPMaxRequestBodySize)
	if err := kservetls.Validate(ingressConfig.LLMInferenceServiceTLSMinVersion, ingressConfig.LLMInferenceServiceTLSCipherSuites); err != nil {
		return nil, fmt.Errorf("invalid LLMInferenceService TLS configuration: %w", err)
	}
	if err := validateEPPMaxRequestBodySize(ingressConfig.LLMInferenceServiceEPPMaxRequestBodySize); err != nil {
		return nil, fmt.Errorf("invalid LLMInferenceServiceEPPMaxRequestBodySize: %w", err)
	}

	storageInitializerConfig, errConvert := v1beta1.GetStorageInitializerConfigs(isvcConfigMap)
	if errConvert != nil {
		return nil, fmt.Errorf("failed to convert InferenceServiceConfigMap to StorageInitializerConfig: %w", errConvert)
	}

	credentialConfig, errConvert := credentials.GetCredentialConfig(isvcConfigMap)
	if errConvert != nil {
		return nil, fmt.Errorf("failed to convert InferenceServiceConfigMap to CredentialConfig: %w", errConvert)
	}

	schedulerConfig, errConvert := NewSchedulerConfig(isvcConfigMap)
	if errConvert != nil {
		return nil, fmt.Errorf("failed to parse scheduler config: %w", errConvert)
	}

	config, errConvert := NewConfig(ingressConfig, storageInitializerConfig, &credentialConfig, schedulerConfig)
	if errConvert != nil {
		return nil, fmt.Errorf("failed to convert TLS cipher suites for OpenSSL: %w", errConvert)
	}

	llmISVCConfig, errConvert := NewLLMISVCConfig(isvcConfigMap)
	if errConvert != nil {
		return nil, fmt.Errorf("failed to parse %s config: %w", llmISVCConfigMapKey, errConvert)
	}
	config.FeatureGates = llmISVCConfig.FeatureGates

	return config, nil
}

func normalizeCipherSuites(cipherSuites string) string {
	if strings.TrimSpace(cipherSuites) == "" {
		return ""
	}

	normalized := make([]string, 0)
	for _, cipherSuite := range strings.Split(cipherSuites, ",") {
		normalized = append(normalized, strings.TrimSpace(cipherSuite))
	}
	return strings.Join(normalized, ",")
}

func validateEPPMaxRequestBodySize(value string) error {
	if value == "" {
		return nil
	}

	quantityValue := value
	if len(quantityValue) > 1 && (quantityValue[len(quantityValue)-1] == 'B' || quantityValue[len(quantityValue)-1] == 'b') {
		quantityValue = quantityValue[:len(quantityValue)-1]
	}
	quantity, err := resource.ParseQuantity(quantityValue)
	if err != nil {
		return fmt.Errorf("%q must be a non-negative whole-byte Kubernetes quantity, such as 64Mi or 0: %w", value, err)
	}
	if quantity.Sign() < 0 {
		return fmt.Errorf("%q must be a non-negative whole-byte Kubernetes quantity, such as 64Mi or 0", value)
	}
	if _, ok := quantity.AsInt64(); !ok {
		return fmt.Errorf("%q must be a non-negative whole-byte Kubernetes quantity, such as 64Mi or 0", value)
	}
	return nil
}
