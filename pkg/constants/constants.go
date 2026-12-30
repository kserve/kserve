/*
Copyright 2021 The KServe Authors.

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

package constants

import (
	"crypto/sha256"
	"fmt"
	"os"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"knative.dev/pkg/network"
	"knative.dev/serving/pkg/apis/autoscaling"
)

// KServe Constants
const (
	KServeName                       = "kserve"
	KServeAPIGroupName               = "serving.kserve.io"
	KnativeAutoscalingAPIGroupName   = "autoscaling.knative.dev"
	KnativeServingAPIGroupNamePrefix = "serving.knative"
	KnativeServingAPIGroupName       = KnativeServingAPIGroupNamePrefix + ".dev"
)

var (
	KServeNamespace              = GetEnvOrDefault("POD_NAMESPACE", "kserve")
	AutoscalerConfigmapNamespace = GetEnvOrDefault("KNATIVE_CONFIG_AUTOSCALER_NAMESPACE", DefaultKnServingNamespace)
)

// Kueue Constants
const (
	KueueAPIGroupName = "kueue.x-k8s.io"
)

// GIE InferencePool API Group Constants
const (
	InferencePoolV1APIGroupName       = "inference.networking.k8s.io"
	InferencePoolV1Alpha2APIGroupName = "inference.networking.x-k8s.io"
	LLMDAIAPIGroupName                = "llm-d.ai"
)

// InferenceService Constants
const (
	KServeManagedLabelKey   = "serving.kserve.io/managed-by"
	KServeManagedLabelValue = "kserve-controller-manager"
)

var (
	InferenceServiceName                  = "inferenceservice"
	InferenceServiceAPIName               = "inferenceservices"
	InferenceServicePodLabelKey           = KServeAPIGroupName + "/" + InferenceServiceName
	InferenceServiceGenerationPodLabelKey = "isvc.generation"
	InferenceServiceConfigMapName         = "inferenceservice-config"
)

// InferenceGraph Constants
const (
	RouterHeadersPropagateEnvVar = "PROPAGATE_HEADERS"
	InferenceGraphLabel          = "serving.kserve.io/inferencegraph"
	RouterReadinessEndpoint      = "/readyz"
	RouterPort                   = 8080
	RouterTimeoutsServerRead     = 60
	RouterTimeoutServerWrite     = 60
	RouterTimeoutServerIdle      = 180
)

// TrainedModel Constants
var (
	TrainedModelAllocated = KServeAPIGroupName + "/" + "trainedmodel-allocated"
)

// InferenceService MultiModel Constants
var (
	ModelConfigFileName = "models.json"
)

// Remote Storage URI
const (
	RemoteStorageEnvVarName = "REMOTE_STORAGE_URI"
)

// Model agent Constants
const (
	AgentContainerName        = "agent"
	AgentConfigMapKeyName     = "agent"
	AgentEnableFlag           = "--enable-puller"
	AgentConfigDirArgName     = "--config-dir"
	AgentModelDirArgName      = "--model-dir"
	AgentComponentPortArgName = "--component-port"
)

// InferenceLogger Constants
const (
	LoggerCaBundleVolume            = "agent-ca-bundle"
	LoggerCaCertMountPath           = "/etc/tls/logger"
	LoggerDefaultFormat             = "json"
	LoggerFormatKey                 = "format"
	LoggerDefaultStorageKey         = "credentials"
	LoggerDefaultServiceAccountName = "logger-sa"
)

// InferenceService Annotations
var (
	InferenceServiceGKEAcceleratorAnnotationKey = KServeAPIGroupName + "/gke-accelerator"
	DeploymentMode                              = KServeAPIGroupName + "/deploymentMode"
	EnableRoutingTagAnnotationKey               = KServeAPIGroupName + "/enable-tag-routing"
	DisableLocalModelKey                        = KServeAPIGroupName + "/disable-localmodel"
	AutoscalerClass                             = KServeAPIGroupName + "/autoscalerClass"
	AutoscalerMetrics                           = KServeAPIGroupName + "/metrics"
	TargetUtilizationPercentage                 = KServeAPIGroupName + "/targetUtilizationPercentage"
	StopAnnotationKey                           = KServeAPIGroupName + "/stop"
	RollOutDurationAnnotationKey                = KnativeServingAPIGroupName + "/rollout-duration"
	KnativeOpenshiftEnablePassthroughKey        = "serving.knative.openshift.io/enablePassthrough"
	EnableMetricAggregation                     = KServeAPIGroupName + "/enable-metric-aggregation"
	// LocalModelCachePolicyAnnotationKey is the per-workload policy for a
	// shared-PVC LocalModelNamespaceCache matching the workload's storage URI.
	//
	// Unset (or empty) means FallbackToSource, the default: the workload is bound
	// to a matching cache only once the cache is Ready (its import completed and
	// the node agents propagated it); before that, and while a bound cache's
	// import record for the current claim is gone, the workload downloads its
	// own copy from the original storage URI.
	//
	// CacheRequired opts into fail-closed serving: a matching shared-PVC cache is
	// selected even while it is not Ready, and serving gates on the cache's
	// import record for the current claim instead of its Ready condition: pods
	// are only admitted onto the claim after an import completed onto it, and an
	// already-bound workload keeps serving from the claim while the record holds
	// (through ReimportBlocked or node-agent propagation failures), with the
	// degraded cache reported on the workload's LocalModelCacheReady condition.
	//
	// Comparison is case-insensitive after trimming, matching StopAnnotationKey;
	// any other non-empty value is rejected at admission. When reading it at
	// runtime, a malformed non-empty value fails closed (treated as
	// CacheRequired) rather than silently falling back to a source download.
	LocalModelCachePolicyAnnotationKey       = KServeAPIGroupName + "/local-model-cache-policy"
	SetPrometheusAnnotation                  = KServeAPIGroupName + "/enable-prometheus-scraping"
	KserveContainerPrometheusPortKey         = "prometheus.kserve.io/port"
	KServeContainerPrometheusPathKey         = "prometheus.kserve.io/path"
	PrometheusPortAnnotationKey              = "prometheus.io/port"
	PrometheusPathAnnotationKey              = "prometheus.io/path"
	StorageReadonlyAnnotationKey             = "storage.kserve.io/readonly"
	DefaultPrometheusPath                    = "/metrics"
	QueueProxyAggregatePrometheusMetricsPort = "9088"
	DefaultPodPrometheusPort                 = "9091"
	NodeGroupAnnotationKey                   = KServeAPIGroupName + "/nodegroup"
	LoggerSecretNameKey                      = KServeAPIGroupName + "/logger-secret-name"
	LoggerCredentialPathKey                  = KServeAPIGroupName + "/logger-secret-path"
	LoggerCredentialFileKey                  = KServeAPIGroupName + "/logger-secret-file"
	DisableAutoUpdateAnnotationKey           = KServeAPIGroupName + "/disable-auto-update"
	KernelCacheSupportedAnnotationKey        = KServeAPIGroupName + "/kernelcache-supported"
	KernelCacheSidecarInjectionAnnotationKey = KServeAPIGroupName + "/kernelcache-sidecar-injection"
	KernelCacheNodeGroupAnnotationKey        = KServeAPIGroupName + "/kernelcache-nodegroup"
	ModelFormatAnnotationKey                 = "modelFormat"
	InferencePoolMigratedAnnotationKey       = KServeAPIGroupName + "/inferencepool-migrated"
	// Managed DRA Experimental Annotations
	// These annotations provide an intentionally limited-scope convenience feature for basic DRA use cases.
	// Complex DRA topologies should use native Kubernetes ResourceClaimTemplate objects directly.
	ManagedDRADeviceClassAnnotationKey   = KServeAPIGroupName + "/exp-dra-device-class"
	ManagedDRACelSelectorAnnotationKey   = KServeAPIGroupName + "/exp-dra-cel-selector"
	ManagedDRADeviceCountAnnotationKey   = KServeAPIGroupName + "/exp-dra-device-count"
	ManagedDRAContainerNameAnnotationKey = KServeAPIGroupName + "/exp-dra-container-name"
	// ModelExpress Experimental Annotations
	// The mode annotation enables ModelExpress weight loading for an LLMInferenceService:
	// "layered" keeps KServe's model delivery and adds peer-to-peer transfer, "native"
	// hands weight loading to ModelExpress.
	ModelExpressModeAnnotationKey          = KServeAPIGroupName + "/exp-modelexpress-mode"
	ModelExpressAddressAnnotationKey       = KServeAPIGroupName + "/exp-modelexpress-address"
	ModelExpressTokenAudienceAnnotationKey = KServeAPIGroupName + "/exp-modelexpress-token-audience"
	ModelExpressRevisionAnnotationKey      = KServeAPIGroupName + "/exp-modelexpress-revision"
)

// Values of the LocalModelCachePolicyAnnotationKey
// (serving.kserve.io/local-model-cache-policy).
const (
	LocalModelCachePolicyFallbackToSource = "FallbackToSource"
	LocalModelCachePolicyCacheRequired    = "CacheRequired"
)

// ServingRuntime Server Type Annotations
var (
	ServerTypeAnnotationKey = KServeAPIGroupName + "/server-type"
)

// InferenceService Internal Annotations
var (
	InferenceServiceInternalAnnotationsPrefix        = "internal." + KServeAPIGroupName
	StorageInitializerSourceUriInternalAnnotationKey = InferenceServiceInternalAnnotationsPrefix + "/storage-initializer-sourceuri"
	StorageSpecAnnotationKey                         = InferenceServiceInternalAnnotationsPrefix + "/storage-spec"
	StorageSpecParamAnnotationKey                    = InferenceServiceInternalAnnotationsPrefix + "/storage-spec-param"
	StorageSpecKeyAnnotationKey                      = InferenceServiceInternalAnnotationsPrefix + "/storage-spec-key"
	StorageContainerNameAnnotationKey                = InferenceServiceInternalAnnotationsPrefix + "/storage-container-name"
	LoggerInternalAnnotationKey                      = InferenceServiceInternalAnnotationsPrefix + "/logger"
	LoggerSinkUrlInternalAnnotationKey               = InferenceServiceInternalAnnotationsPrefix + "/logger-sink-url"
	LoggerModeInternalAnnotationKey                  = InferenceServiceInternalAnnotationsPrefix + "/logger-mode"
	LoggerMetadataHeadersInternalAnnotationKey       = InferenceServiceInternalAnnotationsPrefix + "/logger-metadata-headers"
	LoggerMetadataAnnotationsInternalAnnotationKey   = InferenceServiceInternalAnnotationsPrefix + "/logger-metadata-annotations"
	LoggerLogAllResponsesInternalAnnotationKey       = InferenceServiceInternalAnnotationsPrefix + "/logger-log-all-responses"
	BatcherInternalAnnotationKey                     = InferenceServiceInternalAnnotationsPrefix + "/batcher"
	BatcherMaxBatchSizeInternalAnnotationKey         = InferenceServiceInternalAnnotationsPrefix + "/batcher-max-batchsize"
	BatcherMaxLatencyInternalAnnotationKey           = InferenceServiceInternalAnnotationsPrefix + "/batcher-max-latency"
	AgentShouldInjectAnnotationKey                   = InferenceServiceInternalAnnotationsPrefix + "/agent"
	AgentModelConfigVolumeNameAnnotationKey          = InferenceServiceInternalAnnotationsPrefix + "/configVolumeName"
	AgentModelConfigMountPathAnnotationKey           = InferenceServiceInternalAnnotationsPrefix + "/configMountPath"
	AgentModelDirAnnotationKey                       = InferenceServiceInternalAnnotationsPrefix + "/modelDir"
	PredictorHostAnnotationKey                       = InferenceServiceInternalAnnotationsPrefix + "/predictor-host"
	PredictorProtocolAnnotationKey                   = InferenceServiceInternalAnnotationsPrefix + "/predictor-protocol"
	LocalModelLabel                                  = InferenceServiceInternalAnnotationsPrefix + "/localmodel"
	LocalModelNamespaceLabel                         = InferenceServiceInternalAnnotationsPrefix + "/localmodel-namespace"
	LocalModelSourceUriAnnotationKey                 = InferenceServiceInternalAnnotationsPrefix + "/localmodel-sourceuri"
	LocalModelPVCNameAnnotationKey                   = InferenceServiceInternalAnnotationsPrefix + "/localmodel-pvc-name"
	KernelCacheUsageAnnotationKey                    = InferenceServiceInternalAnnotationsPrefix + "/kernelcache-usage"
	KernelCacheCaptureGeneratedLabelKey              = InferenceServiceInternalAnnotationsPrefix + "/kernelcache-capture-generated"
	KernelCacheNodeGroupSelectionSourceAnnotationKey = InferenceServiceInternalAnnotationsPrefix + "/kernelcache-nodegroup-selection-source"
	ConfidentialEnabledAnnotationKey                 = InferenceServiceInternalAnnotationsPrefix + "/confidential-enabled"
	ConfidentialResourceIdAnnotationKey              = InferenceServiceInternalAnnotationsPrefix + "/confidential-resource-id"
	LocalModelLoRAAnnotationKey                      = InferenceServiceInternalAnnotationsPrefix + "/localmodel-lora"
	// LocalModelCachePolicyInternalAnnotationKey mirrors the user-facing
	// LocalModelCachePolicyAnnotationKey onto the internal localmodel prefix so
	// it propagates to serving pod templates (see the approved annotation
	// prefixes in the workload reconcilers) and reaches the pod mutator, which
	// reads it to enforce the policy for pods bound to a shared-PVC cache.
	// It is recorded by the defaulting webhooks, never set by users directly.
	LocalModelCachePolicyInternalAnnotationKey = InferenceServiceInternalAnnotationsPrefix + "/localmodel-cache-policy"
	// LocalModelCacheWaitIntentInternalAnnotationKey marks an InferenceService
	// that is bound to a not-yet-Ready shared-PVC LocalModelNamespaceCache only
	// as a fail-closed wait intent: the workload has never served from the
	// cache's current claim, so its pods are held by the pod mutator until the
	// cache reports Ready, and the cache reconciler does not count it as a
	// consumer that blocks re-import of the claim. It is written by defaulting
	// together with the binding and cleared by the cache reconciler once the
	// selection resolves to a servable cache.
	LocalModelCacheWaitIntentInternalAnnotationKey = InferenceServiceInternalAnnotationsPrefix + "/localmodel-cache-wait-import"
)

// Value of the LocalModelCacheWaitIntentInternalAnnotationKey.
const LocalModelCacheWaitIntentValue = "true"

// kserve networking constants
const (
	NetworkVisibility      = "networking.kserve.io/visibility"
	ClusterLocalVisibility = "cluster-local"
	ClusterLocalDomain     = "svc.cluster.local"
	IsvcNameHeader         = "KServe-Isvc-Name"
	IsvcNamespaceHeader    = "KServe-Isvc-Namespace"
	HostHeader             = "Host"
	GatewayName            = "kserve-ingress-gateway"
)

// StorageSpec Constants
var (
	DefaultStorageSpecSecret     = "storage-config"
	DefaultStorageSpecSecretPath = "/mnt/storage-secret" // #nosec G101
)

const (
	HfURIPrefix        = "hf://"
	MsURIPrefix        = "modelscope://"
	OciURIPrefix       = "oci://"
	OciNativeURIPrefix = "oci+native://"
	OciFetchURIPrefix  = "oci+fetch://"
	OciCsiURIPrefix    = "oci+csi://"
	PvcURIPrefix       = "pvc://"
	S3URIPrefix        = "s3://"

	// OciCsiDriverName and OciCsiReferenceAttribute follow the ModelPack model CSI contract, so any
	// CSI driver that implements it works with oci+csi://.
	OciCsiDriverName         = "model.csi.modelpack.org"
	OciCsiReferenceAttribute = "model.csi.modelpack.org/reference"

	PvcSourceMountName           = "kserve-pvc-source"
	StorageInitializerVolumeName = "kserve-provision-location"

	StorageInitializerContainerImage        = "kserve/storage-initializer"
	StorageInitializerContainerImageVersion = "latest"

	CpuModelcarDefault    = "10m"
	MemoryModelcarDefault = "15Mi"
)

// Controller Constants
var (
	ControllerLabelName                   = KServeName + "-controller-manager"
	DefaultIstioSidecarUID                = int64(1337)
	DefaultMinReplicas              int32 = 1
	IstioInitContainerName                = "istio-init"
	IstioInterceptModeRedirect            = "REDIRECT"
	IstioInterceptionModeAnnotation       = "sidecar.istio.io/interceptionMode"
	IstioSidecarUIDAnnotationKey          = KServeAPIGroupName + "/storage-initializer-uid"
	IstioSidecarStatusAnnotation          = "sidecar.istio.io/status"
)

var OTelBackend = "opentelemetry"

type (
	AutoscalerClassType                string
	AutoscalerHPAMetricsType           string
	AutoScalerKPAMetricsType           string
	AutoscalerKedaMetricsType          string
	AutoScalerMetricsSourceType        string
	AutoScalerMetricsSourceBackendType string
	AutoScalerType                     string
)

// DefaultAutoscalerClass Autoscaler Default Class
const (
	DefaultAutoscalerClass = AutoscalerClassHPA
)

// Supported Autoscaler Class
const (
	AutoscalerClassHPA      AutoscalerClassType = "hpa"
	AutoscalerClassKPA      AutoscalerClassType = "kpa"
	AutoscalerClassExternal AutoscalerClassType = "external"
	AutoscalerClassKeda     AutoscalerClassType = "keda"
	AutoscalerClassNone     AutoscalerClassType = "none"
)

// HPA Metrics Types
var (
	AutoScalerMetricsCPU    AutoscalerHPAMetricsType = "cpu"
	AutoScalerMetricsMemory AutoscalerHPAMetricsType = "memory"
)

// KPA Metrics Types
const (
	AutoScalerKPAMetricsRPS         AutoScalerKPAMetricsType = "rps"
	AutoScalerKPAMetricsConcurrency AutoScalerKPAMetricsType = "concurrency"
)

// KEDA metrics source type
const (
	AutoScalerMetricsSourcePrometheus    AutoScalerMetricsSourceBackendType = "prometheus"
	AutoScalerMetricsSourceGraphite      AutoScalerMetricsSourceBackendType = "graphite"
	AutoScalerMetricsSourceOpenTelemetry AutoScalerMetricsSourceBackendType = "opentelemetry"
)

// AutoscalerAllowedClassList Autoscaler Class types
var AutoscalerAllowedClassList = []AutoscalerClassType{
	AutoscalerClassHPA,
	AutoscalerClassExternal,
	AutoscalerClassKeda,
	AutoscalerClassNone,
}

// AutoscalerAllowedHPAMetricsList allowed resource metrics List.
var AutoscalerAllowedHPAMetricsList = []AutoscalerHPAMetricsType{
	AutoScalerMetricsCPU,
	AutoScalerMetricsMemory,
}

// AutoscalerAllowedKPAMetricsList allowed KPA metrics list.
var AutoscalerAllowedKPAMetricsList = []AutoScalerKPAMetricsType{
	AutoScalerKPAMetricsConcurrency,
	AutoScalerKPAMetricsRPS,
}

// DefaultCPUUtilization Autoscaler Default Metrics Value
var (
	DefaultCPUUtilization int32 = 80
)

// Webhook Constants
var (
	PodMutatorWebhookName              = KServeName + "-pod-mutator-webhook"
	ServingRuntimeValidatorWebhookName = KServeName + "-servingRuntime-validator-webhook"
)

// GPU Constants
const (
	NvidiaGPUResourceType          = "nvidia.com/gpu"
	NvidiaMigGPUResourceTypePrefix = "nvidia.com/mig"
	AmdGPUResourceType             = "amd.com/gpu"
	IntelGPUResourceType           = "intel.com/gpu"
	GaudiGPUResourceType           = "habana.ai/gaudi"
)

var CustomGPUResourceTypesAnnotationKey = KServeAPIGroupName + "/gpu-resource-types"

var DefaultGPUResourceTypeList = []string{
	NvidiaGPUResourceType,
	AmdGPUResourceType,
	IntelGPUResourceType,
	GaudiGPUResourceType,
}

// Confidential model serving environment variables
const (
	ConfidentialEnabledEnvVar    = "CONFIDENTIAL_ENABLED"
	ConfidentialResourceIdEnvVar = "CONFIDENTIAL_RESOURCE_ID"
)

// InferenceService Environment Variables
const (
	CustomSpecStorageUriEnvVarKey                     = "STORAGE_URI"
	CustomSpecProtocolEnvVarKey                       = "PROTOCOL"
	CustomSpecMultiModelServerEnvVarKey               = "MULTI_MODEL_SERVER"
	KServeContainerPrometheusMetricsPortEnvVarKey     = "KSERVE_CONTAINER_PROMETHEUS_METRICS_PORT"
	KServeContainerPrometheusMetricsPathEnvVarKey     = "KSERVE_CONTAINER_PROMETHEUS_METRICS_PATH"
	ModelInitModeEnvVarKey                            = "MODEL_INIT_MODE"
	QueueProxyAggregatePrometheusMetricsPortEnvVarKey = "AGGREGATE_PROMETHEUS_METRICS_PORT"
	InferenceServiceNameEnvVarKey                     = "INFERENCE_SERVICE_NAME"
)

type InferenceServiceComponent string

type InferenceServiceVerb string

type InferenceServiceProtocol string

// Knative constants
const (
	AutoscalerConfigmapName     = "config-autoscaler"
	AutoscalerAllowZeroScaleKey = "allow-zero-initial-scale"
	DefaultKnServingNamespace   = "knative-serving"
	KnativeLocalGateway         = "knative-serving/knative-local-gateway"
	KnativeIngressGateway       = "knative-serving/knative-ingress-gateway"
	VisibilityLabel             = "networking.knative.dev/visibility"
)

var (
	LocalGatewayHost = "knative-local-gateway.istio-system.svc." + network.GetClusterDomainName()
	IstioMeshGateway = "mesh"
)

const (
	WorkerNodeSuffix       = "worker"
	WorkerNodeSuffixPlural = "workers"
)

// InferenceService Component enums
const (
	Predictor   InferenceServiceComponent = "predictor"
	Explainer   InferenceServiceComponent = "explainer"
	Transformer InferenceServiceComponent = "transformer"
)

// InferenceService verb enums
const (
	Predict InferenceServiceVerb = "predict"
	Explain InferenceServiceVerb = "explain"
)

// InferenceService protocol enums
const (
	ProtocolV1         InferenceServiceProtocol = "v1"
	ProtocolV2         InferenceServiceProtocol = "v2"
	ProtocolGRPCV1     InferenceServiceProtocol = "grpc-v1"
	ProtocolGRPCV2     InferenceServiceProtocol = "grpc-v2"
	ProtocolUnknown    InferenceServiceProtocol = ""
	ProtocolVersionENV                          = "PROTOCOL_VERSION"
)

// InferenceService Endpoint Ports
const (
	InferenceServiceDefaultHttpPort     = "8080"
	InferenceServiceDefaultAgentPortStr = "9081"
	InferenceServiceDefaultAgentPort    = 9081
	CommonDefaultHttpPort               = 80
	AggregateMetricsPortName            = "aggr-metric"
)

// Labels to put on kservice
const (
	KServiceComponentLabel = "component"
	KServiceModelLabel     = "model"
	KServiceEndpointLabel  = "endpoint"
	KServeWorkloadKind     = KServeAPIGroupName + "/kind"
)

// Labels for TrainedModel
const (
	ParentInferenceServiceLabel = "inferenceservice"
	InferenceServiceLabel       = "serving.kserve.io/inferenceservice"
)

// Kubernetes recommended label keys (https://kubernetes.io/docs/concepts/overview/working-with-objects/common-labels/)
const (
	KubernetesAppNameLabelKey   = "app.kubernetes.io/name"
	KubernetesInstanceLabelKey  = "app.kubernetes.io/instance"
	KubernetesPartOfLabelKey    = "app.kubernetes.io/part-of"
	KubernetesComponentLabelKey = "app.kubernetes.io/component"
)

// KServe workload component label (key and value for "kserve.io/component" on workload resources)
const (
	KServeComponentLabelKey = "kserve.io/component"
	KServeComponentWorkload = "workload"
)

// LLM-d role label (key and values for "llm-d.ai/role" on workload pods)
const (
	LLMDRoleLabelKey = "llm-d.ai/role"
	LLMDRoleDecode   = "decode"
	LLMDRolePrefill  = "prefill"
	// llm-d-router v0.11.0 no longer accepts "both"; it only remains on workloads created in old version
	// use LLMDRolePrefillDecode to replace for newer version
	LLMDRoleBoth          = "both"
	LLMDRolePrefillDecode = "prefill-decode"
)

// LLMInferenceService label constants (uses Kubernetes recommended label keys above)
const (
	LLMInferenceServiceRevisionLabelKey = "serving.kserve.io/llmisvc-revision"
	LLMInferenceServicePartOfValue      = "llminferenceservice"
	// LLMInferenceService component label values (for KubernetesComponentLabelKey)
	LLMComponentRouter                = "llminferenceservice-router"
	LLMComponentRouterScheduler       = "llminferenceservice-router-scheduler"
	LLMComponentWorkload              = "llminferenceservice-workload"
	LLMComponentWorkloadPrefill       = "llminferenceservice-workload-prefill"
	LLMComponentWorkloadWorker        = "llminferenceservice-workload-worker"
	LLMComponentWorkloadLeader        = "llminferenceservice-workload-leader"
	LLMComponentWorkloadWorkerPrefill = "llminferenceservice-workload-worker-prefill"
	LLMComponentWorkloadLeaderPrefill = "llminferenceservice-workload-leader-prefill"
	LLMComponentInference             = "inference" // used in sample/template resources
	LLMComponentTokenizer             = "tokenizer" // standalone vLLM tokenizer deployment
)

// LLMInferenceService routing group label
const (
	// LLMRoutingGroupLabelKey identifies which traffic splitting group an LLMInferenceService belongs to.
	LLMRoutingGroupLabelKey = "serving.kserve.io/routing-group"

	// LLMHTTPRouteShardLabelKey marks an additional controller-managed HTTPRoute that carries part of an
	// LLMInferenceService's logical route. The value is the shard index; the first shard keeps the
	// original route name and carries no shard label. The label is a hint for humans only: the
	// controller finds its shards by name and ownership, and consumers should read
	// status.router.gateways[].httpRoutes.
	LLMHTTPRouteShardLabelKey = "serving.kserve.io/httproute-shard"

	// LLMServedByAnnotationKey enables the x-served-by response header middleware.
	// Set to "true" on an LLMInferenceService to inject the middleware.
	LLMServedByAnnotationKey = "serving.kserve.io/enable-served-by-header"

	// LLMDisaggregatedSetAnnotationKey selects the DisaggregatedSet workload backend for
	// a disaggregated (prefill/decode) LLMInferenceService, which manages both roles as
	// one object so they roll together during an upgrade instead of racing independently.
	//
	// It is read from spec.annotations after presets are merged. The P/D presets set it
	// to "true", so DisaggregatedSet is the default; a service sets it to "false" in its
	// own spec.annotations to keep using Deployments or LeaderWorkerSets. The only
	// accepted values are "true" and "false", compared case-insensitively after trimming,
	// matching StopAnnotationKey; anything else is rejected at admission.
	//
	// Using the backend additionally requires the DisaggregatedSet feature gate in the
	// "llmisvc" key of inferenceservice-config and the LWS DisaggregatedSet CRD on the
	// cluster. Without either, the annotation is inert and the service keeps using the
	// Deployment or LeaderWorkerSet path unchanged.
	LLMDisaggregatedSetAnnotationKey = KServeAPIGroupName + "/enable-disaggregated-set"

	// LLMAcceleratorAnnotationKey is the Status.Annotations key where the
	// resolved accelerator type (cpu/gpu/unknown) is persisted during
	// reconciliation for telemetry scraping.
	LLMAcceleratorAnnotationKey = "serving.kserve.io/accelerator-type"

	// WellKnownConfigPinAnnotationPrefix is the key prefix shared by all
	// config-pin annotations written to Status.Annotations by the
	// WellKnownConfigResolver. Used as an allowlist when reading config
	// references from annotations.
	WellKnownConfigPinAnnotationPrefix = "serving.kserve.io/config-"
)

// LLMInferenceService constants
const (
	// LLMISVCRoutingSidecarContainerName is the name of the routing sidecar container
	// that handles prefill disaggregation routing.
	LLMISVCRoutingSidecarContainerName = "llm-d-routing-sidecar"

	LLMISVCDefaultServiceAccountName = "default"

	// LLMISVCSchedulerAttachesLoRA controls whether the scheduler's tokenizer sidecar
	// receives LoRA adapter artifacts. The tokenizer only performs tokenization and does
	// not run inference, so LoRA weights are never needed.
	LLMISVCSchedulerAttachesLoRA = false
)

// InferenceService canary constants
const (
	InferenceServiceCanary = "canary"
)

// InferenceService model server args
const (
	ArgumentModelName       = "--model_name"
	ArgumentModelDir        = "--model_dir"
	ArgumentModelClassName  = "--model_class_name"
	ArgumentPredictorHost   = "--predictor_host"
	ArgumentPredictorUseSSL = "--predictor_use_ssl"
	ArgumentHttpPort        = "--http_port"
	ArgumentWorkers         = "--workers"
)

// Transformer-to-predictor TLS env var keys
const (
	PredictorHostEnvVar      = "PREDICTOR_HOST"
	PredictorPortEnvVar      = "PREDICTOR_PORT"
	PredictorProtocolEnvVar  = "PREDICTOR_PROTOCOL"
	TransformerTLSCertEnvVar = "KSERVE_TLS_CERT_FILE"
	TransformerTLSKeyEnvVar  = "KSERVE_TLS_KEY_FILE"
)

// InferenceService container names
const (
	InferenceServiceContainerName    = "kserve-container"
	LLMInferenceServiceContainerName = "main"
	StorageInitializerContainerName  = "storage-initializer"

	// TransformerContainerName transformer container name in collocation
	TransformerContainerName = "transformer-container"

	// WorkerContainerName is for worker node container
	WorkerContainerName     = "worker-container"
	QueueProxyContainerName = "queue-proxy"

	ModelcarContainerName     = "modelcar"
	ModelcarInitContainerName = "modelcar-init"
)

// DefaultModelLocalMountPath is where models will be mounted by the storage-initializer
const DefaultModelLocalMountPath = "/mnt/models"

// DefaultCaBundleVolumeMountPath Default path to mount CA bundle configmap volume
const DefaultCaBundleVolumeMountPath = "/etc/ssl/custom-certs"

// DefaultCaBundleFileName Default name for CA bundle file
const DefaultCaBundleFileName = "cabundle.crt"

// DefaultGlobalCaBundleConfigMapName Default CA bundle configmap name that will be created in the user namespace.
const DefaultGlobalCaBundleConfigMapName = "global-ca-bundle"

// Custom CA bundle configmap Environment Variables
const (
	CaBundleConfigMapNameEnvVarKey   = "CA_BUNDLE_CONFIGMAP_NAME"
	CaBundleVolumeMountPathEnvVarKey = "CA_BUNDLE_VOLUME_MOUNT_POINT"
)

// Multi-model InferenceService
const (
	ModelConfigVolumeName = "model-config"
	ModelDirVolumeName    = "model-dir"
	ModelConfigDir        = "/mnt/configs"
	ModelDir              = DefaultModelLocalMountPath
)

var (
	ServiceAnnotationDisallowedList = []string{
		autoscaling.MinScaleAnnotationKey,
		autoscaling.MaxScaleAnnotationKey,
		StorageInitializerSourceUriInternalAnnotationKey,
		"kubectl.kubernetes.io/last-applied-configuration",
		ModelFormatAnnotationKey,
	}

	RevisionTemplateLabelDisallowedList = []string{
		VisibilityLabel,
	}
)

// CheckResultType raw k8s deployment, resource exist check result
type CheckResultType int

const (
	CheckResultCreate  CheckResultType = 0
	CheckResultUpdate  CheckResultType = 1
	CheckResultExisted CheckResultType = 2
	CheckResultUnknown CheckResultType = 3
	CheckResultDelete  CheckResultType = 4
	CheckResultSkipped CheckResultType = 5
)

type DeploymentModeType string

const (
	LegacyServerless    DeploymentModeType = "Serverless" // deprecated: use Knative
	Knative             DeploymentModeType = "Knative"
	LegacyRawDeployment DeploymentModeType = "RawDeployment" // deprecated: use Standard
	Standard            DeploymentModeType = "Standard"
	DefaultDeployment   DeploymentModeType = Standard
	ModelMeshDeployment DeploymentModeType = "ModelMesh"
)

// ParseDeploymentMode parses deployment mode string from annotations and normalizes legacy modes
func ParseDeploymentMode(mode string) DeploymentModeType {
	if mode == "" {
		return DefaultDeployment
	}

	deploymentMode := DeploymentModeType(mode)

	// Normalize legacy modes
	switch deploymentMode {
	case LegacyRawDeployment:
		return Standard
	case LegacyServerless:
		return Knative
	default:
		return deploymentMode
	}
}

const (
	DefaultNSKnativeServing = "knative-serving"
)

// built-in runtime servers names
const (
	SKLearnServer     = "kserve-sklearnserver"
	MLServer          = "kserve-mlserver"
	TFServing         = "kserve-tensorflow-serving"
	XGBServer         = "kserve-xgbserver"
	TorchServe        = "kserve-torchserve"
	TritonServer      = "kserve-tritonserver"
	PMMLServer        = "kserve-pmmlserver"
	LGBServer         = "kserve-lgbserver"
	PaddleServer      = "kserve-paddleserver"
	HuggingFaceServer = "kserve-huggingfaceserver"
	VLLMServer        = "kserve-vllmserver"
)

// Server type annotation values
const (
	ServerTypeMLServer          = "mlserver"
	ServerTypeTritonServer      = "tritonserver"
	ServerTypeTorchServe        = "torchserve"
	ServerTypeOVMS              = "ovms"
	ServerTypePredictiveServer  = "predictiveserver"
	ServerTypeHuggingFaceServer = "huggingfaceserver"
	ServerTypePMMLServer        = "pmmlserver"
	ServerTypeLightGBMServer    = "lightgbmserver"
	ServerTypePaddleServer      = "paddleserver"
	ServerTypeTensorflowServing = "tensorflow-serving"
	ServerTypePyTorchServer     = "pytorchserver"
	ServerTypeSKLearnServer     = "sklearnserver"
	ServerTypeXGBoostServer     = "xgbserver"
	ServerTypeVLLMServer        = "vllmserver"
)

// GetServerTypeFromRuntimeName converts runtime name to server type for backward compatibility.
// This enables fallback from annotation-based to name-based runtime detection.
func GetServerTypeFromRuntimeName(runtimeName string) string {
	switch runtimeName {
	case MLServer:
		return ServerTypeMLServer
	case TorchServe:
		return ServerTypeTorchServe
	case TritonServer:
		return ServerTypeTritonServer
	case TFServing:
		return ServerTypeTensorflowServing
	case HuggingFaceServer:
		return ServerTypeHuggingFaceServer
	case VLLMServer:
		return ServerTypeVLLMServer
	default:
		return ""
	}
}

const (
	ModelClassLabel = "modelClass"
	ServiceEnvelope = "serviceEnvelope"
)

// MLServer environment variables
const (
	MLServerLoadModelsStartupEnv   = "MLSERVER_LOAD_MODELS_AT_STARTUP"
	MLServerModelImplementationEnv = "MLSERVER_MODEL_IMPLEMENTATION"
	MLServerModelNameEnv           = "MLSERVER_MODEL_NAME"
	MLServerModelURIEnv            = "MLSERVER_MODEL_URI"
)

// allowed model class implementation in mlserver
const (
	MLServerModelClassSKLearn  = "mlserver_sklearn.SKLearnModel"
	MLServerModelClassXGBoost  = "mlserver_xgboost.XGBoostModel"
	MLServerModelClassLightGBM = "mlserver_lightgbm.LightGBMModel"
	MLServerModelClassMLFlow   = "mlserver_mlflow.MLflowRuntime"
)

// torchserve service envelope label allowed values
const (
	ServiceEnvelopeKServe   = "kserve"
	ServiceEnvelopeKServeV2 = "kservev2"
)

// supported model type
const (
	SupportedModelSKLearn     = "sklearn"
	SupportedModelTensorflow  = "tensorflow"
	SupportedModelXGBoost     = "xgboost"
	SupportedModelPyTorch     = "pytorch"
	SupportedModelONNX        = "onnx"
	SupportedModelHuggingFace = "huggingface"
	SupportedModelPMML        = "pmml"
	SupportedModelLightGBM    = "lightgbm"
	SupportedModelPaddle      = "paddle"
	SupportedModelTriton      = "triton"
	SupportedModelMLFlow      = "mlflow"
	SupportedModelVLLM        = "vLLM"
)

type ProtocolVersion int

const (
	_ ProtocolVersion = iota
	V1
	V2
	GRPCV1
	GRPCV2
	Unknown
)

// revision label
const (
	RevisionLabel         = "serving.knative.dev/revision"
	RawDeploymentAppLabel = "app"
)

// container state reason
const (
	StateReasonRunning          = "Running"
	StateReasonCompleted        = "Completed"
	StateReasonError            = "Error"
	StateReasonCrashLoopBackOff = "CrashLoopBackOff"
)

// CRD Kinds
const (
	IstioVirtualServiceKind = "VirtualService"
	KnativeServiceKind      = "Service"
	HTTPRouteKind           = "HTTPRoute"
	GatewayKind             = "Gateway"
	ServiceKind             = "Service"
	KedaScaledObjectKind    = "ScaledObject"
	OpenTelemetryCollector  = "OpenTelemetryCollector"
)

// MultiNode environment variables
const (
	TensorParallelSizeEnvName   = "TENSOR_PARALLEL_SIZE"
	PipelineParallelSizeEnvName = "PIPELINE_PARALLEL_SIZE"
	RayNodeCountEnvName         = "RAY_NODE_COUNT"
	RequestGPUCountEnvName      = "REQUEST_GPU_COUNT"
)

// MultiNode default values
const (
	DefaultTensorParallelSize   = 1
	DefaultPipelineParallelSize = 1
)

// MultiNode executor backend annotation
// If not set, defaults to ray
const (
	MultiNodeExecutorBackendAnnotationKey = "multinode/executor-backend"
	MultiNodeExecutorBackendMp            = "mp"
)

// Multi Node Labels
var (
	MultiNodeRoleLabelKey = "multinode/role"
	MultiNodeHead         = "head"
	MultiNodeWorker       = "worker"
)

// GetRawServiceLabel generate native service label
func GetRawServiceLabel(service string) string {
	return "isvc." + service
}

// GetRawWorkerServiceLabel generate native service label for worker
func GetRawWorkerServiceLabel(service string) string {
	return "isvc." + service + "-" + WorkerNodeSuffix
}

// GetHeadServiceName generate head service name
func GetHeadServiceName(service string, isvcGeneration string) string {
	isvcName := strings.TrimSuffix(service, "-predictor")
	return isvcName + "-" + MultiNodeHead + "-" + isvcGeneration
}

// GetWorkerServiceName generate worker headless service name
func GetWorkerServiceName(service string, isvcGeneration string) string {
	isvcName := strings.TrimSuffix(service, "-predictor")
	return isvcName + "-" + WorkerNodeSuffixPlural + "-" + isvcGeneration
}

func (e InferenceServiceComponent) String() string {
	return string(e)
}

func (v InferenceServiceVerb) String() string {
	return string(v)
}

func GetEnvOrDefault(key string, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func InferenceServiceURL(scheme, name, namespace, domain string) string {
	return fmt.Sprintf("%s://%s.%s.%s%s", scheme, name, namespace, domain, InferenceServicePrefix(name))
}

func InferenceServiceHostName(name string, namespace string, domain string) string {
	return fmt.Sprintf("%s.%s.%s", name, namespace, domain)
}

func PredictorServiceName(name string, predictorName ...string) string {
	if len(predictorName) > 0 && predictorName[0] != "" {
		return name + "-" + predictorName[0] + "-" + string(Predictor)
	}
	return name + "-" + string(Predictor)
}

func PredictorWorkerServiceName(name string) string {
	return name + "-" + string(Predictor) + "-" + WorkerNodeSuffix
}

func CanaryPredictorServiceName(name string) string {
	return name + "-" + string(Predictor) + "-" + InferenceServiceCanary
}

func ExplainerServiceName(name string) string {
	return name + "-" + string(Explainer)
}

func CanaryExplainerServiceName(name string) string {
	return name + "-" + string(Explainer) + "-" + InferenceServiceCanary
}

func TransformerServiceName(name string) string {
	return name + "-" + string(Transformer)
}

func CanaryTransformerServiceName(name string) string {
	return name + "-" + string(Transformer) + "-" + InferenceServiceCanary
}

func CanaryServiceName(name string, component InferenceServiceComponent) string {
	return name + "-" + component.String() + "-" + InferenceServiceCanary
}

func ModelConfigName(inferenceserviceName string, shardId int) string {
	return fmt.Sprintf("modelconfig-%s-%d", inferenceserviceName, shardId)
}

func InferenceServicePrefix(name string) string {
	return "/v1/models/" + name
}

func PredictPath(name string, protocol InferenceServiceProtocol) string {
	path := ""
	switch protocol {
	case ProtocolV1:
		path = fmt.Sprintf("/v1/models/%s:predict", name)
	case ProtocolV2:
		path = fmt.Sprintf("/v2/models/%s/infer", name)
	}
	return path
}

func ExplainPath(name string) string {
	return fmt.Sprintf("/v1/models/%s:explain", name)
}

func PredictPrefix() string {
	return "^/v1/models/[\\w-]+(:predict)?"
}

func ExplainPrefix() string {
	return "^/v1/models/[\\w-]+:explain$"
}

// FallbackPrefix returns the regex pattern to match any path
func FallbackPrefix() string {
	return "^/.*$"
}

func PathBasedExplainPrefix() string {
	return "(/v1/models/[\\w-]+:explain)$"
}

// PathBasedExplainPath returns the explain endpoint path served by the explainer for the given model name.
func PathBasedExplainPath(modelName string) string {
	return "/v1/models/" + modelName + ":explain"
}

// PathBasedHTTPRouteName returns the name of the HTTPRoute holding the path based routing rules for the shared ingress domain.
func PathBasedHTTPRouteName(name string) string {
	return name + "-path"
}

func VirtualServiceHostname(name string, predictorHostName string) string {
	index := strings.Index(predictorHostName, ".")
	return name + predictorHostName[index:]
}

// Should only match 1..65535, but for simplicity it matches 0-99999.
const portMatch = `(?::\d{1,5})?`

// HostRegExp returns an ECMAScript regular expression to match either host or host:<any port>
// for clusterLocalHost, we will also match the prefixes.
func HostRegExp(host string) string {
	localDomainSuffix := "(?i).svc." + network.GetClusterDomainName()
	if !strings.HasSuffix(host, localDomainSuffix) {
		return exact(regexp.QuoteMeta(host) + portMatch)
	}
	prefix := regexp.QuoteMeta(strings.TrimSuffix(host, localDomainSuffix))
	clusterSuffix := regexp.QuoteMeta("(?i)." + network.GetClusterDomainName())
	svcSuffix := regexp.QuoteMeta("(?i).svc")
	return exact(prefix + optional(svcSuffix+optional(clusterSuffix)) + portMatch)
}

func exact(regexp string) string {
	return "^" + regexp + "$"
}

func optional(regexp string) string {
	return "(" + regexp + ")?"
}

func GetProtocolVersionInt(protocol InferenceServiceProtocol) ProtocolVersion {
	switch protocol {
	case ProtocolV1:
		return V1
	case ProtocolV2:
		return V2
	case ProtocolGRPCV1:
		return GRPCV1
	case ProtocolGRPCV2:
		return GRPCV2
	default:
		return Unknown
	}
}

func GetProtocolVersionString(protocol ProtocolVersion) InferenceServiceProtocol {
	switch protocol {
	case V1:
		return ProtocolV1
	case V2:
		return ProtocolV2
	case GRPCV1:
		return ProtocolGRPCV1
	case GRPCV2:
		return ProtocolGRPCV2
	default:
		return ProtocolUnknown
	}
}

func GetRouterReadinessProbe() *corev1.Probe {
	probe := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: RouterReadinessEndpoint,
				Port: intstr.IntOrString{
					Type:   intstr.Int,
					IntVal: RouterPort,
				},
				Scheme: corev1.URISchemeHTTP,
			},
		},
		InitialDelaySeconds: 5,
		TimeoutSeconds:      2,
		PeriodSeconds:       5,
		SuccessThreshold:    1,
		FailureThreshold:    3,
	}
	return probe
}

// KernelCacheCaptureRevisionName returns the deterministic generated capture
// name for a workload revision. The revision identifier is retained in full so
// Pods from the same ReplicaSet resolve the same KCC. Long source names are
// shortened with a digest to keep the result within the Kubernetes name limit.
func KernelCacheCaptureRevisionName(sourceName, revisionID string) string {
	const marker = "-kcc-"
	const maxNameLength = 63

	if sourceName == "" || revisionID == "" {
		return ""
	}
	suffix := marker + revisionID
	available := maxNameLength - len(suffix)
	if available <= 0 {
		return ""
	}
	if len(sourceName) <= available {
		return sourceName + suffix
	}

	digest := sha256.Sum256([]byte(sourceName))
	digestText := fmt.Sprintf("-%x", digest[:6])
	keep := available - len(digestText)
	if keep < 1 {
		return ""
	}
	return strings.TrimRight(sourceName[:keep], "-.") + digestText + suffix
}

// KernelCacheTargetImage returns the OCI image reference for one capture.
func KernelCacheTargetImage(registry, namespace, inferenceServiceName, captureID string) string {
	return fmt.Sprintf("%s/%s/kernel-cache-%s:%s", strings.TrimSuffix(registry, "/"), namespace, inferenceServiceName, captureID)
}

// LoRAModelRoutingStrategyAnnotationKey pins the LoRA routing strategy for one
// LLMInferenceService, overriding the cluster-wide loraModelRoutingStrategy.
// Set on spec.annotations, so a preset can carry it.
const LoRAModelRoutingStrategyAnnotationKey = KServeAPIGroupName + "/lora-model-routing-strategy"

// HTTPRouteMaxShardsAnnotationKey sets, for one LLMInferenceService, how many
// managed HTTPRoutes its inline route may be sharded into, overriding the
// cluster-wide httpRouteMaxShards ingress key. Read from spec.annotations.
// Consumers should find the resulting routes through
// status.router.gateways[].httpRoutes, not by name or label. A policy that
// targets a rule by sectionName must target every shard HTTPRoute holding
// part of that rule; the controller copies rules, not policies.
const HTTPRouteMaxShardsAnnotationKey = KServeAPIGroupName + "/httproute-max-shards"

// RenderedSpecValidationAnnotationKey marks the LLMInferenceService the
// controller dry-runs to validate a service's rendered spec. It is only set on
// that dry-run object, never on a stored one.
var RenderedSpecValidationAnnotationKey = InferenceServiceInternalAnnotationsPrefix + "/rendered-spec-validation"

// Bounds of the httpRouteMaxShards ingress key and HTTPRouteMaxShardsAnnotationKey.
// The default of 1 keeps sharding opt-in.
const (
	DefaultHTTPRouteMaxShards = 1
	MaxHTTPRouteMaxShards     = 16
)

// Values accepted by the loraModelRoutingStrategy ConfigMap key and the
// LoRAModelRoutingStrategyAnnotationKey annotation; compared case-insensitively.
const (
	LoRAModelRoutingStrategyExact = "exact"
	LoRAModelRoutingStrategyRegex = "regex"
)

// RouteRuleNamingAnnotationKey is read from spec.annotations, so a preset can
// carry it.
const RouteRuleNamingAnnotationKey = KServeAPIGroupName + "/route-rule-naming"

const (
	RouteRuleNamingPreset = "preset"
	RouteRuleNamingUnique = "unique"
)
