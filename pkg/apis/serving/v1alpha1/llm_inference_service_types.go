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

package v1alpha1

import (
	kedav1alpha1 "github.com/kedacore/keda/v2/apis/keda/v1alpha1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	igwapi "github.com/kserve/kserve/pkg/apis/gie/v1alpha2pool"
)

// Criticality defines how important it is to serve the model compared to other models.
// Criticality is intentionally a bounded enum to contain the possibilities that need to
// be supported by the load balancing algorithm.
// +kubebuilder:validation:Enum=Critical;Standard;Sheddable
type Criticality string

const (
	// Critical - Requests to this model should be shed last.
	Critical Criticality = "Critical"
	// Standard - Requests to this model will be queued or shed before critical traffic.
	Standard Criticality = "Standard"
	// Sheddable - Requests to this model should be shed before critical and standard traffic.
	Sheddable Criticality = "Sheddable"
)

// LLMInferenceService is the Schema for the llminferenceservices API, representing a single LLM deployment.
// It orchestrates the creation of underlying Kubernetes resources like Deployments and Services,
// and configures networking for exposing the model.
// +k8s:openapi-gen=true
// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="URL",type="string",JSONPath=".status.url"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Reason",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].reason"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="URLs",type="string",JSONPath=".status.addresses[*].url",priority=1
// +kubebuilder:resource:path=llminferenceservices,shortName=llmisvc
type LLMInferenceService struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   LLMInferenceServiceSpec   `json:"spec,omitempty"`
	Status LLMInferenceServiceStatus `json:"status,omitempty"`
}

// LLMInferenceServiceConfig is the Schema for the llminferenceserviceconfigs API.
// It acts as a template to provide base configurations that can be inherited by multiple LLMInferenceService instances.
// +k8s:openapi-gen=true
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Reason",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].reason"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type LLMInferenceServiceConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   LLMInferenceServiceSpec         `json:"spec,omitempty"`
	Status LLMInferenceServiceConfigStatus `json:"status,omitempty"`
}

// LLMInferenceServiceSpec defines the desired state of LLMInferenceService.
type LLMInferenceServiceSpec struct {
	// Suspend controls whether KServe creates serving workloads for this LLMInferenceService.
	// When true, the controller does not create the decode, prefill, scheduler or tokenizer
	// workloads and removes any that already exist. When false or unset, the service reconciles
	// normally.
	//
	// This field is the suspension point used by external queueing systems (for example Kueue)
	// that admit an LLMInferenceService against a quota. Suspension is all-or-nothing: a single
	// value covers every workload the service manages, including the prefill workload in a
	// disaggregated setup.
	//
	// Not part of the `LLMInferenceServiceConfig` schema.
	// +optional
	Suspend *bool `json:"suspend,omitempty"`

	// Model specification, including its URI, potential LoRA adapters, and storage details.
	// It's optional for `LLMInferenceServiceConfig` kind.
	// +optional
	Model LLMModelSpec `json:"model"`

	// Runtime is the name of a ServingRuntime (namespaced) or ClusterServingRuntime
	// that supplies the base container spec — primarily the container image — for the
	// inference workload. The controller resolves this name against ServingRuntime in
	// the LLMInferenceService's namespace first, then falls back to
	// ClusterServingRuntime. The resolved container spec is prepended as the
	// lowest-priority layer in the merge chain, so LLMInferenceServiceConfig
	// baseRefs and spec.template still override it.
	//
	// When omitted, the controller uses the default vLLM template
	// (kserve-config-llm-template) which ships its own image.
	//
	// +optional
	Runtime *string `json:"runtime,omitempty"`

	// StorageInitializer configuration for model artifact fetching.
	// +optional
	StorageInitializer *StorageInitializerSpec `json:"storageInitializer,omitempty"`

	// WorkloadSpec configurations for the primary inference deployment.
	// In a standard setup, this defines the main model server deployment.
	// In a disaggregated setup (when 'prefill' is specified), this configures the 'decode' workload.
	// +optional
	WorkloadSpec `json:",inline,omitempty"`

	// Router configuration for how the service is exposed. This section dictates the creation and management
	// of networking resources like Ingress or Gateway API objects (HTTPRoute, Gateway).
	// +optional
	Router *RouterSpec `json:"router,omitempty"`

	// Prefill configuration for disaggregated serving.
	// When this section is included, the controller creates a separate deployment for prompt processing (prefill)
	// in addition to the main 'decode' deployment, inspired by the llm-d architecture.
	// This allows for independent scaling and hardware allocation for prefill and decode steps.
	// +optional
	Prefill *WorkloadSpec `json:"prefill,omitempty"`

	// Tracing configuration for distributed tracing across all managed components.
	// When present (even as `{}`), distributed tracing is enabled with defaults.
	// When omitted, no tracing instrumentation is injected.
	// An inference server container that forces the vLLM Rust frontend with VLLM_USE_RUST_FRONTEND sends no traces,
	// because that frontend does not support tracing (https://github.com/vllm-project/vllm/issues/44757).
	// Set the variable to 0 to get them.
	// +optional
	Tracing *TracingSpec `json:"tracing,omitempty"`

	// BaseRefs allows inheriting and overriding configurations from one or more LLMInferenceServiceConfig instances.
	// The controller merges these base configurations, with the current LLMInferenceService spec taking the highest precedence.
	// When multiple baseRefs are provided, the last one in the list overrides previous ones.
	// +optional
	BaseRefs []corev1.LocalObjectReference `json:"baseRefs,omitempty"`

	// Selection describes when this config can be selected for a service: the
	// placement requirements of its pods. It is only permitted on
	// `LLMInferenceServiceConfig`; a service that sets it is rejected.
	// +optional
	Selection *SelectionSpec `json:"selection,omitempty"`
}

// SelectionSpec describes when an LLMInferenceServiceConfig can be selected for a
// service. It is read by KServe and never becomes part of a workload.
type SelectionSpec struct {
	// Requirements are the placement requirements of the config's model-server
	// pods (decode and prefill, with their workers), as a list of alternatives:
	// the config fits a cluster when any one entry does. Router and scheduler
	// pods are not covered. The requirements apply to every role that sets none
	// of its own under roles. A config without requirements fits any cluster.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	Requirements []LabeledPlacementRequirement `json:"requirements,omitempty"`

	// Roles sets requirements for single roles, in place of the top-level
	// requirements. The config fits a cluster only when every role does. An entry
	// for a role the final service doesn't have is ignored.
	// +optional
	Roles *RoleRequirements `json:"roles,omitempty"`
}

// LabeledPlacementRequirement is one alternative in the top-level list of
// requirements, with optional labels that describe it.
type LabeledPlacementRequirement struct {
	// Labels describe this alternative, for example the hardware target it
	// names, in addition to the config's own metadata.labels. They let one
	// config cover several hardware targets. Only top-level alternatives carry
	// labels; the alternatives of a single role don't.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	PlacementRequirement `json:",inline"`
}

// PlacementRequirement is one alternative in a list of requirements. Everything
// set in it must hold at once.
type PlacementRequirement struct {
	// Node is what one pod needs from the node it runs on.
	// +required
	Node *NodeRequirement `json:"node,omitempty"`
}

// NodeRequirement mirrors the scheduling fields of a pod. A node matches when it
// carries the nodeSelector labels, satisfies the matchExpressions and has the
// resources. A node that has the resources matches even while other pods use them.
type NodeRequirement struct {
	// Resources are what one pod requests, compared with the node's allocatable
	// resources.
	// +optional
	Resources corev1.ResourceList `json:"resources,omitempty"`

	// NodeSelector lists labels the node must carry, as in the pod's nodeSelector.
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// MatchExpressions are node label expressions that form one node affinity
	// term: all of them must hold.
	// +optional
	// +listType=atomic
	MatchExpressions []corev1.NodeSelectorRequirement `json:"matchExpressions,omitempty"`
}

// RoleRequirements holds the requirements of single roles. A role is a workload
// whose pods need their own nodes.
// +kubebuilder:validation:MinProperties=1
type RoleRequirements struct {
	// Decode is the main workload: the decode workload of a service with
	// prefill, and the only workload of a service without.
	// +optional
	Decode *RoleRequirement `json:"decode,omitempty"`

	// Prefill is the prefill workload of a service with prefill.
	// +optional
	Prefill *RoleRequirement `json:"prefill,omitempty"`
}

// RoleRequirement holds the requirements of one role.
// +kubebuilder:validation:MinProperties=1
type RoleRequirement struct {
	// Requirements are the alternatives for this role's pods, in place of the
	// top-level requirements. When omitted, the top-level requirements apply.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	Requirements []PlacementRequirement `json:"requirements,omitempty"`

	// Worker sets requirements for the worker pods of a multi-node role. Without
	// it, the workers have the same requirements as the role.
	// +optional
	Worker *WorkerRequirement `json:"worker,omitempty"`
}

// WorkerRequirement holds the requirements of a role's worker pods.
// +kubebuilder:validation:MinProperties=1
type WorkerRequirement struct {
	// Requirements are the alternatives for the worker pods, in place of the
	// role's requirements. When omitted, the role's requirements apply.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	Requirements []PlacementRequirement `json:"requirements,omitempty"`
}

// WorkloadSpec defines the configuration for a deployment workload, such as replicas and pod specifications.
// +kubebuilder:validation:XValidation:rule="!(has(self.replicas) && has(self.scaling))",message="replicas and scaling are mutually exclusive; use scaling for autoscaled deployments or replicas for static deployments"
type WorkloadSpec struct {
	// Number of replicas for the deployment.
	// +optional
	// +kubebuilder:validation:Minimum=0
	Replicas *int32 `json:"replicas,omitempty"`

	// Scaling configuration for autoscaling this workload.
	// When specified, the controller creates and manages autoscaling resources
	// (ServiceMonitor and the selected actuator — HPA or KEDA ScaledObject)
	// targeting this workload.
	// Mutually exclusive with the static 'replicas' field.
	// In a disaggregated setup, each workload (decode and prefill) can have its own independent scaling configuration,
	// resulting in separate autoscaling resources per workload.
	// +optional
	Scaling *ScalingSpec `json:"scaling,omitempty"`

	// Parallelism configurations for the runtime, such as tensor and pipeline parallelism.
	// These values are used to configure the underlying inference runtime (e.g., vLLM).
	// +optional
	Parallelism *ParallelismSpec `json:"parallelism,omitempty"`

	// Labels that will be added to the component pod.
	// More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	// Annotations that will be added to the component pod.
	// More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/annotations/
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// Template for the main pod spec.
	// In a multi-node deployment, this configures the "head" or "master" pod.
	// In a disaggregated deployment, this configures the "decode" pod if it's the top-level template,
	// or the "prefill" pod if it's within the Prefill block.
	// +optional
	Template *corev1.PodSpec `json:"template,omitempty"`

	// Worker configuration for multi-node deployments.
	// The presence of this field triggers the creation of a multi-node (distributed) setup.
	// This spec defines the configuration for the worker pods, while the main 'Template' field defines the head pod.
	// The controller is responsible for enabling discovery between head and worker pods.
	// +optional
	Worker *corev1.PodSpec `json:"worker,omitempty"`

	// KVCacheOffloading configures multi-tier KV cache CPU offloading for this workload.
	// The controller translates this into --kv-transfer-config for the vLLM serve command.
	// +optional
	KVCacheOffloading *KVCacheOffloadingSpec `json:"kvCacheOffloading,omitempty"`

	// RolloutStrategy configures how rolling updates are performed for this workload.
	// When omitted, Kubernetes/LWS defaults apply.
	// +optional
	RolloutStrategy *RolloutStrategy `json:"rolloutStrategy,omitempty"`
}

// KVCacheOffloadingSpec configures KV cache offloading via vLLM's OffloadingConnector.
type KVCacheOffloadingSpec struct {
	// CPU is the amount of CPU RAM to allocate as the primary KV cache tier
	// (maps to vLLM kv_connector_extra_config.cpu_bytes_to_use). Accepts standard
	// Kubernetes quantity notation, e.g. "10Gi".
	// This sizes one engine's tier. Tensor parallelism divides it across the engine's
	// ranks, but a pod running parallelism.dataLocal local engines holds one copy each,
	// so both the shared-memory volume and the container's memory limit have to cover
	// the product rather than this value alone.
	CPU resource.Quantity `json:"cpu"`

	// EvictionPolicy for the primary CPU KV cache tier. Defaults to "lru".
	// +optional
	// +kubebuilder:validation:Enum=lru;arc
	// +kubebuilder:default=lru
	EvictionPolicy string `json:"evictionPolicy,omitempty"`

	// Secondary is an ordered list of secondary KV cache tiers. vLLM cascades
	// through tiers in the order listed. Currently only fileSystem tiers are
	// supported; the array shape is designed to accommodate object store tiers
	// in a future follow-up without an API break.
	// +optional
	Secondary []SecondaryTierSpec `json:"secondary,omitempty"`
}

// SecondaryTierSpec defines one secondary KV cache tier.
// Exactly one field must be set.
type SecondaryTierSpec struct {
	// FileSystem configures a POSIX disk tier backed by a Kubernetes volume.
	// +optional
	FileSystem *FileSystemTierSpec `json:"fileSystem,omitempty"`
}

// FileSystemTierSpec configures a POSIX disk secondary tier.
// Exactly one of EmptyDir or PVC must be set.
type FileSystemTierSpec struct {
	// EmptyDir uses a node-local ephemeral emptyDir volume. No StorageClass required.
	// Each pod gets its own independent, node-local disk cache. The controller also
	// adds an ephemeral-storage resource request to the main container equal to the
	// size so the scheduler accounts for the disk space when placing the pod.
	// +optional
	EmptyDir *EmptyDirTierSpec `json:"emptyDir,omitempty"`

	// PVC configures a PVC-backed disk cache tier. Either Spec (for a controller-managed
	// ephemeral PVC per pod) or Ref (for a pre-existing user-managed PVC) must be set,
	// but not both.
	// +optional
	PVC *PVCTierSpec `json:"pvc,omitempty"`
}

// EmptyDirTierSpec configures a node-local ephemeral emptyDir volume as a KV cache tier.
type EmptyDirTierSpec struct {
	// Size is the maximum storage capacity for this tier (maps to emptyDir.sizeLimit).
	// The controller also requests this amount as ephemeral-storage on the main container.
	Size resource.Quantity `json:"size"`
}

// PVCTierSpec configures a PVC-backed KV cache tier.
// Exactly one of Spec or Ref must be set.
type PVCTierSpec struct {
	// Spec creates one ephemeral PVC per pod automatically. The PVC is owned by the pod
	// and deleted when the pod is deleted — it does not survive pod restarts.
	// +optional
	Spec *corev1.PersistentVolumeClaimSpec `json:"spec,omitempty"`

	// Ref mounts a pre-existing user-managed PVC as the disk cache. The PVC must
	// already exist. For a cache shared across replicas, provision an RWX PVC;
	// for per-pod persistent cache, provision a separate PVC per pod and reference
	// it by name.
	// +optional
	Ref *PVCRefTierSpec `json:"ref,omitempty"`
}

// PVCRefTierSpec mounts a pre-existing user-managed PVC as a KV cache tier.
type PVCRefTierSpec struct {
	// Name of the pre-existing PersistentVolumeClaim.
	Name string `json:"name"`

	// Path is a subdirectory within the PVC used as VolumeMount.subPath.
	// +optional
	Path string `json:"path,omitempty"`
}

// RolloutStrategy configures the rolling update behavior for a workload.
type RolloutStrategy struct {
	// MaxUnavailable specifies the maximum number of replicas that can be
	// unavailable during a rolling update. Value can be an absolute number
	// (ex: 5) or a percentage of total replicas (ex: "50%").
	// +optional
	MaxUnavailable *intstr.IntOrString `json:"maxUnavailable,omitempty"`

	// MaxSurge specifies the maximum number of replicas that can be scheduled
	// above the desired number of replicas during a rolling update. Value can
	// be an absolute number (ex: 5) or a percentage of total replicas (ex: "50%").
	// +optional
	MaxSurge *intstr.IntOrString `json:"maxSurge,omitempty"`
}

// LLMModelSpec defines the model source and its characteristics.
type LLMModelSpec struct {
	// URI of the model, specifying its location, e.g., hf://meta-llama/Llama-4-Scout-17B-16E-Instruct
	// The storage-initializer init container uses this URI to download the model.
	URI apis.URL `json:"uri"`

	// Name is the name of the model as it will be set in the "model" parameter for an incoming request.
	// If omitted, it will default to `metadata.name`. For LoRA adapters, this field is required.
	// +optional
	Name *string `json:"name,omitempty"`

	// Criticality defines how important it is to serve the model compared to other models.
	// This is used by the Inference Gateway scheduler.
	// +optional
	Criticality *Criticality `json:"criticality,omitempty"`

	// LoRA (Low-Rank Adaptation) adapters configurations.
	// Allows for specifying one or more LoRA adapters to be applied to the base model.
	// +optional
	LoRA *LoRASpec `json:"lora,omitempty"`

	// Confidential enables confidential model serving with encrypted model artifacts.
	// When enabled, the storage initializer decrypts model files using keys obtained
	// from a Key Broker Service (KBS) via TEE attestation.
	// +optional
	Confidential *ConfidentialSpec `json:"confidential,omitempty"`
}

// ConfidentialSpec enables confidential model serving with encrypted model artifacts.
// When enabled, the storage initializer will decrypt model files using keys obtained
// from a Key Broker Service (KBS) via TEE attestation.
type ConfidentialSpec struct {
	// Enabled controls whether confidential model serving is active.
	// When true, the confidential storage initializer image is used and
	// encrypted model artifacts are decrypted after download.
	Enabled bool `json:"enabled"`
	// ResourceId is the KBS resource identifier for the decryption key,
	// in the format kbs:///<repo>/<type>/<tag>.
	// +optional
	ResourceId *string `json:"resourceId,omitempty"`
}

// LoRASpec defines the configuration for LoRA adapters.
type LoRASpec struct {
	// Adapters specifies one or more LoRA adapters to load alongside the base model.
	// Supported URI schemes: hf://, s3://, pvc://.
	// Each adapter must have a unique name that differs from the base model name.
	// +optional
	// This type is recursive https://github.com/kubernetes-sigs/controller-tools/issues/585
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Adapters []LLMModelSpec `json:"adapters,omitempty"`

	// MaxRank is the maximum LoRA rank supported by the runtime (maps to vLLM --max-lora-rank).
	// Higher values allow adapters with higher rank but increase memory usage.
	// If not set, vLLM's default applies (16).
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxRank *int32 `json:"maxRank,omitempty"`

	// MaxAdapters is the maximum number of LoRA adapters that can be loaded simultaneously
	// (maps to vLLM --max-loras). Defaults to the number of configured adapters.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxAdapters *int32 `json:"maxAdapters,omitempty"`

	// MaxCpuAdapters is the maximum number of LoRA adapters stored in CPU memory
	// (maps to vLLM --max-cpu-loras). Defaults to the number of configured adapters.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxCpuAdapters *int32 `json:"maxCpuAdapters,omitempty"`
}

// StorageInitializerSpec defines the configuration for the storage initializer.
// The storage initializer is an initContainer responsible for downloading model artifacts
// from remote storage (s3://, hf://, modelscope://) before the main container starts.
//
// Example - Disable storage initializer:
//
//	storageInitializer:
//	  enabled: false
//
// Example - Explicitly enable (same as default):
//
//	storageInitializer:
//	  enabled: true
type StorageInitializerSpec struct {
	// Enabled controls whether the storage-initializer initContainer is created.
	// When nil or true, storage-initializer is created for applicable URIs (s3://, hf://, modelscope://).
	// When explicitly set to false, storage-initializer creation is skipped.
	// This is useful when models are pre-loaded via alternative mechanisms (e.g., custom init containers, modelcars).
	// Default: true (nil is treated as true for backward compatibility)
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
}

// RouterSpec defines the routing configuration for exposing the service.
// It supports Kubernetes Ingress and the Gateway API. The fields are mutually exclusive.
type RouterSpec struct {
	// Route configuration for the Gateway API.
	// If an empty object `{}` is provided, the controller creates and manages a new HTTPRoute.
	// +optional
	Route *GatewayRoutesSpec `json:"route,omitempty"`

	// Gateway configuration for the Gateway API, mutually exclusive with Ingress.
	// If an empty object `{}` is provided, the controller uses a default Gateway.
	// This must be used in conjunction with the 'Route' field for managed Gateway API resources.
	// +optional
	Gateway *GatewaySpec `json:"gateway,omitempty"`

	// Ingress configuration. This is mutually exclusive with Route and Gateway.
	// If an empty object `{}` is provided, the controller creates and manages a default Ingress resource.
	// +optional
	Ingress *IngressSpec `json:"ingress,omitempty"`

	// Scheduler configuration for the Inference Gateway extension.
	// If this field is non-empty, an InferenceModel resource will be created to integrate with the gateway's scheduler.
	// +optional
	Scheduler *SchedulerSpec `json:"scheduler,omitempty"`
}

// GatewayRoutesSpec defines the configuration for a Gateway API route.
type GatewayRoutesSpec struct {
	// HTTP route configuration.
	// +optional
	HTTP *HTTPRouteSpec `json:"http,omitempty"`

	// Group identifies the routing group this LLMISVC belongs to.
	// All members with the same group share weighted traffic distribution.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	Group *string `json:"group,omitempty"`

	// Weight is the proportional traffic share for this member.
	// Follows Gateway API backendRef weight semantics (proportional, not percentage).
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=1000000
	Weight *int32 `json:"weight,omitempty"`
}

// HTTPRouteSpec defines configurations for a Gateway API HTTPRoute.
// 'Spec' and 'Refs' are mutually exclusive and determine whether the route is managed by the controller or user-managed.
type HTTPRouteSpec struct {
	// Refs provides references to existing, user-managed HTTPRoute objects ("Bring Your Own" route).
	// The controller will validate the existence of these routes but will not modify them.
	// +optional
	Refs []corev1.LocalObjectReference `json:"refs,omitempty"`

	// Spec allows for providing a custom specification for an HTTPRoute.
	// If provided, the controller will create and manage an HTTPRoute with this specification.
	// +optional
	Spec *gwapiv1.HTTPRouteSpec `json:"spec,omitempty"`
}

// GatewaySpec defines the configuration for a Gateway API Gateway.
type GatewaySpec struct {
	// Refs provides references to existing, user-managed Gateway objects ("Bring Your Own" gateway).
	// The controller will use the specified Gateway instead of creating one.
	// +optional
	Refs []GatewayObjectReference `json:"refs,omitempty"`
}

// IngressSpec defines the configuration for a Kubernetes Ingress.
type IngressSpec struct {
	// Refs provides a reference to an existing, user-managed Ingress object ("Bring Your Own" ingress).
	// The controller will not create an Ingress but will use the referenced one to populate status URLs.
	// +optional
	Refs []UntypedObjectReference `json:"refs,omitempty"`
}

// SchedulerSpec defines the Inference Gateway extension configuration.
//
// The SchedulerSpec configures the connection from the Gateway to the model deployment leveraging the LLM optimized
// request Scheduler, also known as the Endpoint Picker (EPP). The EPP determines the exact pod that should handle the
// request and responds back to the Gateway with the target pod. The Gateway will then forward the request to the chosen pod.
//
// The Scheduler is only effective when having multiple inference pod replicas.
//
// Step 1 (endpoint selection): Gateway <-- ExtProc --> EPP (select the optimal replica to handle the request)
// Step 2 (endpoint routing): Gateway <-- forward request/response --> Inference Pod X
type SchedulerSpec struct {
	// Pool configuration for the InferencePool, which is part of the Inference Gateway extension.
	// +optional
	Pool *InferencePoolSpec `json:"pool,omitempty"`

	// Labels that will be added to the scheduler component pod.
	// More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	// Annotations that will be added to the scheduler component pod.
	// More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/annotations/
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// Template for the Inference Gateway Extension pod spec.
	// This configures the Endpoint Picker (EPP) Deployment.
	// +optional
	Template *corev1.PodSpec `json:"template,omitempty"`

	// Config is the configuration for the EndpointPicker.
	Config *SchedulerConfigSpec `json:"config,omitempty"`

	// Replicas is the number of replicas for the scheduler.
	Replicas *int32 `json:"replicas,omitempty"`

	// Tokenizer configures a standalone tokenizer deployment that serves the
	// vLLM render endpoint (/v1/completions/render) over HTTP.
	// +optional
	Tokenizer *TokenizerSpec `json:"tokenizer,omitempty"`
}

// TokenizerSpec configures a standalone tokenizer deployment.
type TokenizerSpec struct {
	// Template for the tokenizer pod spec. This is merged on top of the
	// well-known tokenizer config defaults (vLLM render container).
	// +optional
	Template *corev1.PodSpec `json:"template,omitempty"`
}

type SchedulerConfigSpec struct {
	// Inline EndpointPickerConfig
	Inline *runtime.RawExtension `json:"inline,omitempty"`

	// Ref is a reference to a ConfigMap key with EndpointPickerConfig.
	Ref *corev1.ConfigMapKeySelector `json:"ref,omitempty"`
}

// InferencePoolSpec defines the configuration for an InferencePool.
// 'Spec' and 'Ref' are mutually exclusive.
type InferencePoolSpec struct {
	// Spec defines an inline InferencePool specification.
	// +optional
	Spec *igwapi.InferencePoolSpec `json:"spec,omitempty"`

	// Ref is a reference to an existing InferencePool.
	// +optional
	Ref *corev1.LocalObjectReference `json:"ref,omitempty"`
}

// ScalingSpec configures autoscaling for the LLM inference deployment.
// When scaling is configured, the controller creates and manages autoscaling resources
// (ServiceMonitor and the selected actuator — HPA or KEDA ScaledObject).
// Direct KEDA scaling uses user-defined triggers. The deprecated WVA fields are retained only
// so existing resources can be decoded during upgrades; new WVA configuration is rejected.
// +kubebuilder:validation:XValidation:rule="!(has(self.wva) && has(self.keda))",message="wva and keda are mutually exclusive"
// +kubebuilder:validation:XValidation:rule="!has(self.keda) || size(self.keda.triggers) > 0",message="at least one trigger is required when using direct KEDA scaling"
// +kubebuilder:validation:XValidation:rule="!has(self.minReplicas) || self.minReplicas <= self.maxReplicas",message="minReplicas cannot exceed maxReplicas"
// +kubebuilder:validation:XValidation:rule="!has(self.wva) || !has(self.wva.keda) || !has(self.wva.keda.idleReplicaCount) || has(self.minReplicas)",message="minReplicas is required when idleReplicaCount is set"
// +kubebuilder:validation:XValidation:rule="!has(self.wva) || !has(self.wva.keda) || !has(self.wva.keda.idleReplicaCount) || !has(self.minReplicas) || self.wva.keda.idleReplicaCount < self.minReplicas",message="idleReplicaCount must be less than minReplicas; idleReplicaCount defines the replica floor when no triggers are active"
// +kubebuilder:validation:XValidation:rule="!has(self.keda) || !has(self.keda.idleReplicaCount) || has(self.minReplicas)",message="minReplicas is required when idleReplicaCount is set"
// +kubebuilder:validation:XValidation:rule="!has(self.keda) || !has(self.keda.idleReplicaCount) || !has(self.minReplicas) || self.keda.idleReplicaCount < self.minReplicas",message="idleReplicaCount must be less than minReplicas; idleReplicaCount defines the replica floor when no triggers are active"
type ScalingSpec struct {
	// MinReplicas is the minimum number of replicas for the deployment during active scaling.
	// This is the scaling floor when triggers are active.
	// For idle scale-down, use KEDA's idleReplicaCount instead.
	// Defaults to 1 if not specified.
	// +optional
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	MinReplicas *int32 `json:"minReplicas,omitempty"`

	// MaxReplicas is the maximum number of replicas for the deployment.
	// +kubebuilder:validation:Minimum=1
	MaxReplicas int32 `json:"maxReplicas"`

	// WVA is deprecated and retained only for decoding existing resources during upgrades.
	// Existing WVA configuration is not reconciled and new WVA configuration is rejected.
	// +optional
	WVA *WVASpec `json:"wva,omitempty"`

	// KEDA configures direct KEDA scaling without WVA.
	// Users specify their own triggers (CPU, Prometheus, queue depth, etc.) and the controller
	// creates a ScaledObject with those triggers.
	// +optional
	KEDA *DirectKEDAScalingSpec `json:"keda,omitempty"`
}

// WVASpec is the deprecated Workload Variant Autoscaler configuration retained for upgrade compatibility.
// New WVA configuration is rejected and existing WVA configuration is not reconciled.
// +kubebuilder:validation:XValidation:rule="!has(self.keda) || !has(self.keda.advanced) || !has(self.keda.advanced.scalingModifiers) || ((!has(self.keda.advanced.scalingModifiers.formula) || size(self.keda.advanced.scalingModifiers.formula) == 0) && (!has(self.keda.advanced.scalingModifiers.target) || size(self.keda.advanced.scalingModifiers.target) == 0) && (!has(self.keda.advanced.scalingModifiers.activationTarget) || size(self.keda.advanced.scalingModifiers.activationTarget) == 0) && (!has(self.keda.advanced.scalingModifiers.metricType) || size(self.keda.advanced.scalingModifiers.metricType) == 0))",message="scalingModifiers must not be set; WVA controls the scaling metric formula and logic"
type WVASpec struct {
	// VariantCost specifies the cost per replica for this variant (used in saturation analysis).
	// Must be a non-negative numeric string (e.g., "10", "10.0", "0.5").
	// Defaults to "10.0" if not specified.
	// +optional
	// +kubebuilder:validation:Pattern=`^\d+(\.\d+)?$`
	// +kubebuilder:default="10.0"
	VariantCost string `json:"variantCost,omitempty"`

	// ActuatorSpec defines the autoscaling actuator backend (HPA or KEDA).
	// Exactly one of HPA or KEDA must be specified.
	ActuatorSpec `json:",inline"`
}

// ActuatorSpec defines the autoscaling actuator backend for WVA.
// Exactly one of HPA or KEDA must be specified.
// +kubebuilder:validation:XValidation:rule="!(has(self.hpa) && has(self.keda))",message="hpa and keda are mutually exclusive; choose one actuator backend"
// +kubebuilder:validation:XValidation:rule="has(self.hpa) || has(self.keda)",message="either hpa or keda must be specified as the actuator backend"
type ActuatorSpec struct {
	// HPA configures the HorizontalPodAutoscaler as the actuator backend.
	// +optional
	HPA *HPAScalingSpec `json:"hpa,omitempty"`
	// KEDA configures a KEDA ScaledObject as the actuator backend.
	// +optional
	KEDA *KEDAScalingSpec `json:"keda,omitempty"`
}

// HPAScalingSpec configures the HorizontalPodAutoscaler behavior.
type HPAScalingSpec struct {
	// Behavior configures the scaling behavior of the target in both Up and Down directions.
	// +optional
	Behavior *autoscalingv2.HorizontalPodAutoscalerBehavior `json:"behavior,omitempty"`
}

// KEDAScalingSpec configures the KEDA ScaledObject for autoscaling.
// The fields are directly from the upstream KEDA ScaledObject API.
// +kubebuilder:validation:XValidation:rule="!has(self.advanced) || !has(self.advanced.horizontalPodAutoscalerConfig) || !has(self.advanced.horizontalPodAutoscalerConfig.name) || size(self.advanced.horizontalPodAutoscalerConfig.name) == 0",message="horizontalPodAutoscalerConfig.name must not be set; the controller manages the HPA name"
type KEDAScalingSpec struct {
	// PollingInterval is the interval in seconds to check each trigger on.
	// Must be at least 1 second.
	// +optional
	// +kubebuilder:validation:Minimum=1
	PollingInterval *int32 `json:"pollingInterval,omitempty"`

	// CooldownPeriod is the period in seconds to wait after the last trigger reported active
	// before scaling the resource back to its minimum replica count.
	// A value of 0 means scale down immediately with no cooldown.
	// +optional
	// +kubebuilder:validation:Minimum=0
	CooldownPeriod *int32 `json:"cooldownPeriod,omitempty"`

	// InitialCooldownPeriod is the period in seconds to wait after the ScaledObject is created
	// before KEDA starts evaluating triggers. Useful for LLM deployments where the model
	// takes time to load before it can serve traffic, preventing premature scale-up decisions.
	// +optional
	// +kubebuilder:validation:Minimum=0
	InitialCooldownPeriod *int32 `json:"initialCooldownPeriod,omitempty"`

	// IdleReplicaCount is the number of replicas KEDA will scale the resource down to
	// when there are no triggers active. This must be less than minReplicas.
	// Set to 0 for true scale-to-zero: KEDA scales the resource to zero replicas when idle
	// and immediately back to minReplicas once a trigger becomes active.
	// If not set, KEDA will not scale below minReplicas.
	// +optional
	// +kubebuilder:validation:Minimum=0
	IdleReplicaCount *int32 `json:"idleReplicaCount,omitempty"`

	// Fallback defines the replica count to maintain when the scaler is in a fallback state
	// (e.g., when metrics are unavailable). This allows the deployment to
	// hold a safe replica count during metric outages rather than scaling to zero.
	// +optional
	Fallback *kedav1alpha1.Fallback `json:"fallback,omitempty"`

	// Advanced specifies the advanced KEDA configuration options.
	// This includes HPA behavior configuration and restore-to-original replica count settings.
	// +optional
	Advanced *kedav1alpha1.AdvancedConfig `json:"advanced,omitempty"`
}

// DirectKEDAScalingSpec configures direct KEDA scaling.
// It embeds KEDAScalingSpec for shared ScaledObject settings and adds user-defined triggers.
type DirectKEDAScalingSpec struct {
	KEDAScalingSpec `json:",inline"`

	// Triggers defines the KEDA scaling triggers.
	// At least one trigger is required.
	// +kubebuilder:validation:MinItems=1
	// +listType=atomic
	Triggers []kedav1alpha1.ScaleTriggers `json:"triggers"`
}

// TracingSpec defines the distributed tracing configuration.
// When present (even as an empty object `{}`), tracing is enabled with sensible defaults.
// When omitted, no tracing instrumentation is injected.
type TracingSpec struct {
	// ExporterEndpoint is the OTLP exporter endpoint.
	// Maps to the OTEL_EXPORTER_OTLP_ENDPOINT environment variable.
	// Default: "http://otel-collector:4317"
	// +optional
	ExporterEndpoint *string `json:"exporterEndpoint,omitempty"`

	// Sampler specifies the sampler to use for traces.
	// Maps to the OTEL_TRACES_SAMPLER environment variable.
	// Default: "parentbased_traceidratio"
	// +optional
	Sampler *string `json:"sampler,omitempty"`

	// SamplerArg is an argument passed to the traces sampler (e.g. the sampling ratio).
	// Maps to the OTEL_TRACES_SAMPLER_ARG environment variable.
	// Default: "0.05" (5% sampling rate)
	// +optional
	SamplerArg *string `json:"samplerArg,omitempty"`

	// Exporter specifies which exporter is used for traces.
	// Maps to the OTEL_TRACES_EXPORTER environment variable.
	// Default: "otlp"
	// +optional
	Exporter *string `json:"exporter,omitempty"`
}

// ParallelismSpec defines the parallelism parameters for distributed inference.
type ParallelismSpec struct {
	// Tensor parallelism size.
	// +optional
	// +kubebuilder:validation:Minimum=1
	Tensor *int32 `json:"tensor,omitempty"`
	// Pipeline parallelism size.
	// +optional
	// +kubebuilder:validation:Minimum=1
	Pipeline *int32 `json:"pipeline,omitempty"`
	// Data parallelism size.
	// +optional
	// +kubebuilder:validation:Minimum=1
	Data *int32 `json:"data,omitempty"`
	// DataLocal data local parallelism size.
	// +optional
	// +kubebuilder:validation:Minimum=1
	DataLocal *int32 `json:"dataLocal,omitempty"`
	// DataRPCPort is the data parallelism RPC port.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	DataRPCPort *int32 `json:"dataRPCPort,omitempty"`
	// Expert enables expert parallelism.
	// +optional
	Expert bool `json:"expert,omitempty"`
}

// UntypedObjectReference is a reference to an object without a specific Group/Version/Kind.
// It's used for referencing networking resources like Ingresses where the exact type
// might be inferred or is not strictly required by this controller.
type UntypedObjectReference struct {
	// Name of the referenced object.
	Name gwapiv1.ObjectName `json:"name,omitempty"`
	// Namespace of the referenced object.
	Namespace gwapiv1.Namespace `json:"namespace,omitempty"`
}

// GatewayObjectReference is a reference to a Gateway resource.
// It extends UntypedObjectReference with Gateway-specific fields.
type GatewayObjectReference struct {
	UntypedObjectReference `json:",inline"`
	// SectionName is the name of a section within the target resource. When
	// set on a Gateway reference, it targets a specific listener by name.
	// When unset, the route is attached to all listeners on the referenced
	// Gateway that support the route type.
	// +optional
	SectionName *gwapiv1.SectionName `json:"sectionName,omitempty"`
}

// ObservedGateway is a Gateway this service is configured to use, with the
// listeners it targets and the HTTPRoutes of the service that name the Gateway as
// a parent. Used in status to record observed routing topology.
type ObservedGateway struct {
	// Embedded ObjectReference carries group, kind, name, namespace of the Gateway.
	gwapiv1.ObjectReference `json:",inline"`

	// Listeners lists the SectionNames of the Gateway listeners this service
	// targets, whether or not they accepted its routes. Nil means all listeners
	// (no SectionName was specified on the parentRef or gateway ref).
	// +optional
	// +listType=atomic
	Listeners []gwapiv1.SectionName `json:"listeners,omitempty"`

	// HTTPRoutes lists the HTTPRoutes of this service that name this Gateway as a
	// parent, whether or not the Gateway accepted them.
	// +optional
	// +listType=atomic
	HTTPRoutes []gwapiv1.ObjectReference `json:"httpRoutes,omitempty"`
}

// ObservedSchedulerStatus records the scheduler-related resources observed
// during the last successful routing reconciliation.
type ObservedSchedulerStatus struct {
	// InferencePool is the InferencePool observed as active for this service.
	// +optional
	InferencePool *gwapiv1.ObjectReference `json:"inferencePool,omitempty"`

	// Service is the EPP Service observed for this service.
	// +optional
	Service *gwapiv1.ObjectReference `json:"service,omitempty"`

	// Features reports EPP features as configured in the scheduler Deployment
	// the controller manages. Unset when the service references an
	// InferencePool instead of managing one.
	// +optional
	Features *SchedulerFeatures `json:"features,omitempty"`
}

// SchedulerFeatures reports EPP features as configured in the scheduler
// Deployment, not as running: the SchedulerWorkloadReady condition says
// whether the EPP runs. Like the rest of ObservedSchedulerStatus, it reflects
// the last successful routing reconciliation and can lag the Deployment while
// the Ready condition is False.
type SchedulerFeatures struct {
	// FlowControl reports whether the EPP starts with the flowControl feature
	// gate. Only then does it queue requests and serve them by
	// InferenceObjective priority; without it, priorities of 0 and above are
	// treated the same. Read from featureGates in the scheduler config, then
	// --feature-gates on the "main" container, the last entry naming the gate
	// deciding. Absent until a controller that reports it reconciles the
	// service; older controllers do not maintain it.
	// +optional
	FlowControl FlowControlState `json:"flowControl,omitempty"`
}

// FlowControlState is the state of the EPP flowControl feature gate. Treat a
// value this list does not name as Unknown.
// +kubebuilder:validation:Enum=Enabled;Disabled;Unknown
type FlowControlState string

const (
	// FlowControlEnabled indicates the last setting of the gate turns it on.
	FlowControlEnabled FlowControlState = "Enabled"
	// FlowControlDisabled indicates nothing sets the gate, which the EPP
	// versions KServe ships leave off, or the last setting turns it off.
	FlowControlDisabled FlowControlState = "Disabled"
	// FlowControlUnknown indicates the controller cannot determine the setting
	// from the Deployment, for example when the config comes from
	// --config-file, a value is a $(VAR) reference, the EPP runs from a shell
	// script, or a value is one the EPP rejects at start-up.
	FlowControlUnknown FlowControlState = "Unknown"
)

// RouterStatus records the networking resources observed during the last
// successful routing reconciliation.
// Nil when the service is stopped or has no route, no gateway refs and no scheduler.
type RouterStatus struct {
	// Gateways lists the Gateways this service is configured to use: the parents
	// of its HTTPRoutes or, without spec.router.route, the Gateways in
	// spec.router.gateway.refs. Being listed does not mean that a Gateway accepted
	// the service: after it rejects a route, the Gateway and the route stay listed.
	// The HTTPRoutesReady condition is True only when every listed Gateway has
	// accepted its routes. Without a route, httpRoutes is empty and HTTPRoutesReady
	// does not apply. InferencePoolReady is then True only when the listed Gateways
	// that report on the InferencePool, at least one, have all accepted it; it does
	// not say which ones did.
	// +optional
	// +listType=atomic
	Gateways []ObservedGateway `json:"gateways,omitempty"`

	// Scheduler records the observed scheduler topology.
	// Nil when the scheduler is not configured.
	// +optional
	Scheduler *ObservedSchedulerStatus `json:"scheduler,omitempty"`

	// Group reports the observed routing group topology.
	// Nil when this LLMISVC is not part of a routing group.
	// +optional
	Group *GroupStatus `json:"group,omitempty"`
}

// GroupStatus reports the observed state of the routing group this LLMISVC belongs to.
type GroupStatus struct {
	// Name of the routing group.
	Name string `json:"name"`

	// Members lists all observed members of the group with their weights
	// and resolved backend references.
	// +optional
	// +listType=map
	// +listMapKey=name
	Members []GroupMemberStatus `json:"members,omitempty"`
}

// GroupMemberStatus reports the observed state of a single group member.
type GroupMemberStatus struct {
	// Name of the group member (LLMInferenceService name).
	Name string `json:"name"`

	// Weight is the configured traffic weight for this member.
	Weight int32 `json:"weight"`

	// Stopped is true when the member has the force-stop annotation set.
	// A stopped member remains in the group but is omitted from peer routes.
	// +optional
	Stopped bool `json:"stopped,omitempty"`

	// BackendRef is the resolved backend for this member
	// (InferencePool or Service).
	// +optional
	BackendRef *gwapiv1.BackendObjectReference `json:"backendRef,omitempty"`
}

// ObservedWorkloadStatus identifies a workload resource and its observed replica state.
type ObservedWorkloadStatus struct {
	corev1.TypedLocalObjectReference `json:",inline"`

	// ReadyReplicas is the number of pods available to serve traffic.
	// Copied from the workload's status on each reconcile.
	// +optional
	ReadyReplicas *int32 `json:"readyReplicas,omitempty"`
}

// WorkloadStatus records the workload resources observed during the last
// successful reconciliation. Nil when no workload resources have been
// created yet, or when the service is stopped.
// +optional
type WorkloadStatus struct {
	// Primary is the main inference workload (Deployment or LeaderWorkerSet).
	// When disaggregated serving is configured, this workload handles
	// the decode phase; otherwise it handles both prefill and decode.
	// A service on the DisaggregatedSet backend references its
	// DisaggregatedSet here, with the ready replicas of the decode role.
	// +optional
	Primary *ObservedWorkloadStatus `json:"primary,omitempty"`

	// Prefill is the prefill workload in disaggregated serving mode.
	// Nil when disaggregated serving is not configured.
	// A service on the DisaggregatedSet backend references the same
	// DisaggregatedSet as Primary, with the ready replicas of the prefill role.
	// +optional
	Prefill *ObservedWorkloadStatus `json:"prefill,omitempty"`

	// Service is the Kubernetes Service fronting the primary inference workload.
	// +optional
	Service *corev1.TypedLocalObjectReference `json:"service,omitempty"`

	// Scheduler is the EPP scheduler Deployment.
	// Nil when the scheduler is not configured.
	// +optional
	Scheduler *ObservedWorkloadStatus `json:"scheduler,omitempty"`
}

// LLMInferenceServiceConfigStatus defines the observed state of LLMInferenceServiceConfig.
type LLMInferenceServiceConfigStatus struct {
	// Conditions of the resource.
	duckv1.Status `json:",inline"`

	// ReferencedBy lists the LLMInferenceService instances that reference this config,
	// including implicit references to well-known defaults.
	// +optional
	// +listType=atomic
	ReferencedBy []UntypedObjectReference `json:"referencedBy,omitempty"`
}

// AppliedConfigSource identifies how a configuration was selected for merging.
// +kubebuilder:validation:Enum=Preset;UserRef;ServingRuntime
type AppliedConfigSource string

const (
	// AppliedConfigSourcePreset indicates the config is one KServe both selected
	// and ships: chosen by the controller from the deployment pattern (single-node,
	// multi-node, disaggregated, scheduler, router) and resolved from the KServe
	// namespace.
	AppliedConfigSourcePreset AppliedConfigSource = "Preset"
	// AppliedConfigSourceUserRef indicates the config is not one KServe ships. That
	// covers a config referenced via spec.baseRefs, and also one resolved from the
	// service's own namespace under a well-known preset name - answering to the
	// name is not evidence of provenance, and such a copy is not trusted with the
	// settings a shipped preset contributes to the controller.
	AppliedConfigSourceUserRef AppliedConfigSource = "UserRef"
	// AppliedConfigSourceServingRuntime indicates the container spec was
	// contributed by a ServingRuntime or ClusterServingRuntime resolved from
	// spec.runtime, applied as the lowest-priority layer.
	AppliedConfigSourceServingRuntime AppliedConfigSource = "ServingRuntime"
)

// AppliedConfigRef identifies a resource that contributed to the final merged
// configuration during reconciliation.
type AppliedConfigRef struct {
	// Name of the LLMInferenceServiceConfig, ServingRuntime, or ClusterServingRuntime
	// resource that was applied.
	// +required
	Name gwapiv1.ObjectName `json:"name"`
	// Namespace where the LLMInferenceServiceConfig or ServingRuntime was resolved
	// from. Omitted for cluster-scoped resources such as ClusterServingRuntime.
	// +optional
	Namespace gwapiv1.Namespace `json:"namespace,omitempty"`
	// Source indicates where this config came from: one KServe ships and selected
	// itself, one the service referenced, or a container spec contributed by a
	// ServingRuntime. A config resolved outside the KServe namespace reports
	// UserRef even when it answers to a well-known preset name.
	// +required
	Source AppliedConfigSource `json:"source"`
}

// LLMInferenceServiceStatus defines the observed state of LLMInferenceService.
type LLMInferenceServiceStatus struct {
	// URL is the primary address for accessing the service.
	// It is set to an external (public) address when available, otherwise
	// it is promoted from the first discovered address (which may be
	// cluster-local or private) for easy discovery.
	// +optional
	URL *apis.URL `json:"url,omitempty"`

	// Conditions of the resource.
	duckv1.Status `json:",inline"`

	// Addressable endpoint for the service, including cluster-local URLs.
	duckv1.AddressStatus `json:",inline,omitempty"`

	// Router records the observed networking topology for this service.
	// Nil when the service is stopped or has no route, no gateway refs and no scheduler.
	// +optional
	Router *RouterStatus `json:"router,omitempty"`

	// Workloads records the observed workload resources for this service.
	// +optional
	Workloads *WorkloadStatus `json:"workloads,omitempty"`

	// AppliedConfigRefs records which resources were applied during the last
	// successful reconciliation, in merge precedence order.
	// Well-known configs (determined by the deployment pattern) appear first with
	// lower precedence, followed by explicitly referenced baseRefs with higher
	// precedence. The service's own spec always takes the highest precedence but
	// is not listed here.
	// +optional
	// Atomic because the controller always writes the full list and ordering encodes merge precedence.
	// +listType=atomic
	AppliedConfigRefs []AppliedConfigRef `json:"appliedConfigs,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// LLMInferenceServiceList is the list type for LLMInferenceService.
// +k8s:openapi-gen=true
// +kubebuilder:object:root=true
type LLMInferenceServiceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LLMInferenceService `json:"items"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// LLMInferenceServiceConfigList is the list type for LLMInferenceServiceConfig.
// +k8s:openapi-gen=true
// +kubebuilder:object:root=true
type LLMInferenceServiceConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LLMInferenceServiceConfig `json:"items"`
}
