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
	"encoding/json"
	"fmt"
	"maps"

	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/conversion"
	igwapiv1 "sigs.k8s.io/gateway-api-inference-extension/api/v1"

	igwapiv1alpha2 "github.com/kserve/kserve/pkg/apis/gie/v1alpha2pool"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

const (
	// ModelCriticalityAnnotationKey stores the model criticality when converting to v1alpha2.
	ModelCriticalityAnnotationKey = "internal.serving.kserve.io/model-criticality"
	// LoRACriticalitiesAnnotationKey stores LoRA adapter criticalities as JSON when converting to v1alpha2.
	LoRACriticalitiesAnnotationKey = "internal.serving.kserve.io/lora-criticalities"
	// InferencePoolTargetPortsAnnotationKey stores the target ports of an inline pool as JSON when
	// converting to v1alpha1. It is absent for a single port.
	InferencePoolTargetPortsAnnotationKey = "internal.serving.kserve.io/inference-pool-target-ports"
	// InferencePoolAppProtocolAnnotationKey stores the protocol of an inline pool when converting to
	// v1alpha1. It is absent for http, the default.
	InferencePoolAppProtocolAnnotationKey = "internal.serving.kserve.io/inference-pool-app-protocol"
)

// Compile-time interface compliance checks.
var (
	_ conversion.Convertible = &LLMInferenceService{}
	_ conversion.Convertible = &LLMInferenceServiceConfig{}
)

// ConvertTo converts this LLMInferenceService (v1alpha1) to the Hub version (v1alpha2).
func (src *LLMInferenceService) ConvertTo(dstRaw conversion.Hub) error {
	dst := dstRaw.(*v1alpha2.LLMInferenceService)

	// ObjectMeta
	dst.ObjectMeta = src.ObjectMeta

	// Preserve criticality values in annotations
	saveCriticalityToAnnotations(&dst.ObjectMeta, &src.Spec.Model)

	// Spec conversion
	dst.Spec = convertSpecToV1Alpha2(&src.Spec)
	if err := convertInferencePoolSpecToV1(&dst.ObjectMeta, src.Spec.Router, dst.Spec.Router); err != nil {
		return err
	}

	// Status conversion
	dst.Status = v1alpha2.LLMInferenceServiceStatus{
		URL:     src.Status.URL,
		Status:  src.Status.Status,
		Address: src.Status.Address, //nolint:staticcheck // SA1019: conversion keeps the deprecated field round-tripping
	}
	for _, addr := range src.Status.Addresses {
		dst.Status.Addresses = append(dst.Status.Addresses, v1alpha2.SourcedAddress{
			Addressable: addr,
		})
	}
	dst.Status.Router = convertRouterStatusToV1Alpha2(src.Status.Router)
	if ws := src.Status.Workloads; ws != nil {
		dst.Status.Workloads = &v1alpha2.WorkloadStatus{
			Primary:   (*v1alpha2.ObservedWorkloadStatus)(ws.Primary),
			Prefill:   (*v1alpha2.ObservedWorkloadStatus)(ws.Prefill),
			Service:   ws.Service,
			Scheduler: (*v1alpha2.ObservedWorkloadStatus)(ws.Scheduler),
		}
	}
	for _, ref := range src.Status.AppliedConfigRefs {
		dst.Status.AppliedConfigRefs = append(dst.Status.AppliedConfigRefs, v1alpha2.AppliedConfigRef{
			Name: ref.Name, Namespace: ref.Namespace, Source: v1alpha2.AppliedConfigSource(ref.Source),
		})
	}

	return nil
}

// ConvertFrom converts the Hub version (v1alpha2) to this LLMInferenceService (v1alpha1).
func (dst *LLMInferenceService) ConvertFrom(srcRaw conversion.Hub) error {
	src := srcRaw.(*v1alpha2.LLMInferenceService)

	// ObjectMeta
	dst.ObjectMeta = src.ObjectMeta

	// Spec conversion
	dst.Spec = convertSpecFromV1Alpha2(&src.Spec)
	if err := convertInferencePoolSpecFromV1(&dst.ObjectMeta, src.Spec.Router, dst.Spec.Router); err != nil {
		return err
	}

	// Restore criticality values from annotations
	restoreCriticalityFromAnnotations(&dst.ObjectMeta, &dst.Spec.Model)

	// Knative's AddressStatus has no fields for per-address origin or models.
	dst.Status = LLMInferenceServiceStatus{
		URL:    src.Status.URL,
		Status: src.Status.Status,
	}
	dst.Status.Address = src.Status.Address //nolint:staticcheck // retained for schema compatibility
	for _, sa := range src.Status.Addresses {
		dst.Status.Addresses = append(dst.Status.Addresses, sa.Addressable)
	}
	dst.Status.Router = convertRouterStatusFromV1Alpha2(src.Status.Router)
	if ws := src.Status.Workloads; ws != nil {
		dst.Status.Workloads = &WorkloadStatus{
			Primary:   (*ObservedWorkloadStatus)(ws.Primary),
			Prefill:   (*ObservedWorkloadStatus)(ws.Prefill),
			Service:   ws.Service,
			Scheduler: (*ObservedWorkloadStatus)(ws.Scheduler),
		}
	}
	for _, ref := range src.Status.AppliedConfigRefs {
		dst.Status.AppliedConfigRefs = append(dst.Status.AppliedConfigRefs, AppliedConfigRef{
			Name: ref.Name, Namespace: ref.Namespace, Source: AppliedConfigSource(ref.Source),
		})
	}

	return nil
}

// ConvertTo converts this LLMInferenceServiceConfig (v1alpha1) to the Hub version (v1alpha2).
func (src *LLMInferenceServiceConfig) ConvertTo(dstRaw conversion.Hub) error {
	dst := dstRaw.(*v1alpha2.LLMInferenceServiceConfig)

	// ObjectMeta
	dst.ObjectMeta = src.ObjectMeta

	// Preserve criticality values in annotations
	saveCriticalityToAnnotations(&dst.ObjectMeta, &src.Spec.Model)

	// Spec conversion
	dst.Spec = convertSpecToV1Alpha2(&src.Spec)
	if err := convertInferencePoolSpecToV1(&dst.ObjectMeta, src.Spec.Router, dst.Spec.Router); err != nil {
		return err
	}

	dst.Status = v1alpha2.LLMInferenceServiceConfigStatus{
		Status: src.Status.Status,
	}
	for _, ref := range src.Status.ReferencedBy {
		dst.Status.ReferencedBy = append(dst.Status.ReferencedBy, v1alpha2.UntypedObjectReference(ref))
	}

	return nil
}

// ConvertFrom converts the Hub version (v1alpha2) to this LLMInferenceServiceConfig (v1alpha1).
func (dst *LLMInferenceServiceConfig) ConvertFrom(srcRaw conversion.Hub) error {
	src := srcRaw.(*v1alpha2.LLMInferenceServiceConfig)

	// ObjectMeta
	dst.ObjectMeta = src.ObjectMeta

	// Spec conversion
	dst.Spec = convertSpecFromV1Alpha2(&src.Spec)
	if err := convertInferencePoolSpecFromV1(&dst.ObjectMeta, src.Spec.Router, dst.Spec.Router); err != nil {
		return err
	}

	dst.Status = LLMInferenceServiceConfigStatus{
		Status: src.Status.Status,
	}
	for _, ref := range src.Status.ReferencedBy {
		dst.Status.ReferencedBy = append(dst.Status.ReferencedBy, UntypedObjectReference(ref))
	}

	// Restore criticality values from annotations
	restoreCriticalityFromAnnotations(&dst.ObjectMeta, &dst.Spec.Model)

	return nil
}

func convertSpecToV1Alpha2(src *LLMInferenceServiceSpec) v1alpha2.LLMInferenceServiceSpec {
	dst := v1alpha2.LLMInferenceServiceSpec{
		Model:    convertModelSpecToV1Alpha2(&src.Model),
		Runtime:  src.Runtime,
		Suspend:  src.Suspend,
		BaseRefs: src.BaseRefs,
	}

	// StorageInitializer - direct copy since structs are identical
	if src.StorageInitializer != nil {
		dst.StorageInitializer = &v1alpha2.StorageInitializerSpec{
			Enabled: src.StorageInitializer.Enabled,
		}
	}

	// WorkloadSpec (inline)
	dst.WorkloadSpec = convertWorkloadSpecToV1Alpha2(&src.WorkloadSpec)

	// Router
	if src.Router != nil {
		dst.Router = convertRouterSpecToV1Alpha2(src.Router)
	}

	// Prefill
	if src.Prefill != nil {
		prefill := convertWorkloadSpecToV1Alpha2(src.Prefill)
		dst.Prefill = &prefill
	}

	// Tracing
	if src.Tracing != nil {
		dst.Tracing = &v1alpha2.TracingSpec{
			ExporterEndpoint: src.Tracing.ExporterEndpoint,
			Sampler:          src.Tracing.Sampler,
			SamplerArg:       src.Tracing.SamplerArg,
			Exporter:         src.Tracing.Exporter,
		}
	}

	return dst
}

func convertSpecFromV1Alpha2(src *v1alpha2.LLMInferenceServiceSpec) LLMInferenceServiceSpec {
	dst := LLMInferenceServiceSpec{
		Model:    convertModelSpecFromV1Alpha2(&src.Model),
		Runtime:  src.Runtime,
		Suspend:  src.Suspend,
		BaseRefs: src.BaseRefs,
	}

	// StorageInitializer - direct copy since structs are identical
	if src.StorageInitializer != nil {
		dst.StorageInitializer = &StorageInitializerSpec{
			Enabled: src.StorageInitializer.Enabled,
		}
	}

	// WorkloadSpec (inline)
	dst.WorkloadSpec = convertWorkloadSpecFromV1Alpha2(&src.WorkloadSpec)

	// Router
	if src.Router != nil {
		dst.Router = convertRouterSpecFromV1Alpha2(src.Router)
	}

	// Prefill
	if src.Prefill != nil {
		prefill := convertWorkloadSpecFromV1Alpha2(src.Prefill)
		dst.Prefill = &prefill
	}

	// Tracing
	if src.Tracing != nil {
		dst.Tracing = &TracingSpec{
			ExporterEndpoint: src.Tracing.ExporterEndpoint,
			Sampler:          src.Tracing.Sampler,
			SamplerArg:       src.Tracing.SamplerArg,
			Exporter:         src.Tracing.Exporter,
		}
	}

	return dst
}

func convertScalingSpecToV1Alpha2(src *ScalingSpec) *v1alpha2.ScalingSpec {
	if src == nil {
		return nil
	}

	dst := &v1alpha2.ScalingSpec{
		MinReplicas: src.MinReplicas,
		MaxReplicas: src.MaxReplicas,
	}

	if src.WVA != nil {
		dst.WVA = &v1alpha2.WVASpec{
			VariantCost: src.WVA.VariantCost,
		}
		if src.WVA.HPA != nil {
			dst.WVA.HPA = &v1alpha2.HPAScalingSpec{
				Behavior: src.WVA.HPA.Behavior,
			}
		}
		if src.WVA.KEDA != nil {
			dst.WVA.KEDA = convertKEDAScalingSpecToV1Alpha2(src.WVA.KEDA)
		}
	}

	if src.KEDA != nil {
		dst.KEDA = convertDirectKEDAScalingSpecToV1Alpha2(src.KEDA)
	}

	return dst
}

func convertScalingSpecFromV1Alpha2(src *v1alpha2.ScalingSpec) *ScalingSpec {
	if src == nil {
		return nil
	}

	dst := &ScalingSpec{
		MinReplicas: src.MinReplicas,
		MaxReplicas: src.MaxReplicas,
	}

	if src.WVA != nil {
		dst.WVA = &WVASpec{
			VariantCost: src.WVA.VariantCost,
		}
		if src.WVA.HPA != nil {
			dst.WVA.HPA = &HPAScalingSpec{
				Behavior: src.WVA.HPA.Behavior,
			}
		}
		if src.WVA.KEDA != nil {
			dst.WVA.KEDA = convertKEDAScalingSpecFromV1Alpha2(src.WVA.KEDA)
		}
	}

	if src.KEDA != nil {
		dst.KEDA = convertDirectKEDAScalingSpecFromV1Alpha2(src.KEDA)
	}

	return dst
}

func convertKEDAScalingSpecToV1Alpha2(src *KEDAScalingSpec) *v1alpha2.KEDAScalingSpec {
	if src == nil {
		return nil
	}
	return &v1alpha2.KEDAScalingSpec{
		PollingInterval:       src.PollingInterval,
		CooldownPeriod:        src.CooldownPeriod,
		InitialCooldownPeriod: src.InitialCooldownPeriod,
		IdleReplicaCount:      src.IdleReplicaCount,
		Fallback:              src.Fallback,
		Advanced:              src.Advanced,
	}
}

func convertKEDAScalingSpecFromV1Alpha2(src *v1alpha2.KEDAScalingSpec) *KEDAScalingSpec {
	if src == nil {
		return nil
	}
	return &KEDAScalingSpec{
		PollingInterval:       src.PollingInterval,
		CooldownPeriod:        src.CooldownPeriod,
		InitialCooldownPeriod: src.InitialCooldownPeriod,
		IdleReplicaCount:      src.IdleReplicaCount,
		Fallback:              src.Fallback,
		Advanced:              src.Advanced,
	}
}

func convertDirectKEDAScalingSpecToV1Alpha2(src *DirectKEDAScalingSpec) *v1alpha2.DirectKEDAScalingSpec {
	if src == nil {
		return nil
	}
	return &v1alpha2.DirectKEDAScalingSpec{
		KEDAScalingSpec: *convertKEDAScalingSpecToV1Alpha2(&src.KEDAScalingSpec),
		Triggers:        src.Triggers,
	}
}

func convertDirectKEDAScalingSpecFromV1Alpha2(src *v1alpha2.DirectKEDAScalingSpec) *DirectKEDAScalingSpec {
	if src == nil {
		return nil
	}
	return &DirectKEDAScalingSpec{
		KEDAScalingSpec: *convertKEDAScalingSpecFromV1Alpha2(&src.KEDAScalingSpec),
		Triggers:        src.Triggers,
	}
}

func convertModelSpecToV1Alpha2(src *LLMModelSpec) v1alpha2.LLMModelSpec {
	dst := v1alpha2.LLMModelSpec{
		URI:  src.URI,
		Name: src.Name,
		// Note: Criticality is preserved via annotations in ConvertTo/ConvertFrom
	}

	if src.LoRA != nil {
		dst.LoRA = convertLoRASpecToV1Alpha2(src.LoRA)
	}

	if src.Confidential != nil {
		dst.Confidential = &v1alpha2.ConfidentialSpec{
			Enabled:    src.Confidential.Enabled,
			ResourceId: src.Confidential.ResourceId,
		}
	}

	return dst
}

func convertModelSpecFromV1Alpha2(src *v1alpha2.LLMModelSpec) LLMModelSpec {
	dst := LLMModelSpec{
		URI:  src.URI,
		Name: src.Name,
		// Note: Criticality is restored from annotations in ConvertTo/ConvertFrom
	}

	if src.LoRA != nil {
		dst.LoRA = convertLoRASpecFromV1Alpha2(src.LoRA)
	}

	if src.Confidential != nil {
		dst.Confidential = &ConfidentialSpec{
			Enabled:    src.Confidential.Enabled,
			ResourceId: src.Confidential.ResourceId,
		}
	}

	return dst
}

func convertLoRASpecToV1Alpha2(src *LoRASpec) *v1alpha2.LoRASpec {
	if src == nil {
		return nil
	}

	dst := &v1alpha2.LoRASpec{
		MaxRank:        src.MaxRank,
		MaxAdapters:    src.MaxAdapters,
		MaxCpuAdapters: src.MaxCpuAdapters,
	}
	for _, adapter := range src.Adapters {
		dst.Adapters = append(dst.Adapters, convertModelSpecToV1Alpha2(&adapter))
	}

	return dst
}

func convertLoRASpecFromV1Alpha2(src *v1alpha2.LoRASpec) *LoRASpec {
	if src == nil {
		return nil
	}

	dst := &LoRASpec{
		MaxRank:        src.MaxRank,
		MaxAdapters:    src.MaxAdapters,
		MaxCpuAdapters: src.MaxCpuAdapters,
	}
	for _, adapter := range src.Adapters {
		dst.Adapters = append(dst.Adapters, convertModelSpecFromV1Alpha2(&adapter))
	}

	return dst
}

func convertWorkloadSpecToV1Alpha2(src *WorkloadSpec) v1alpha2.WorkloadSpec {
	dst := v1alpha2.WorkloadSpec{
		Replicas:    src.Replicas,
		Labels:      src.Labels,
		Annotations: src.Annotations,
		Template:    src.Template,
		Worker:      src.Worker,
	}

	if src.Parallelism != nil {
		dst.Parallelism = &v1alpha2.ParallelismSpec{
			Tensor:      src.Parallelism.Tensor,
			Pipeline:    src.Parallelism.Pipeline,
			Data:        src.Parallelism.Data,
			DataLocal:   src.Parallelism.DataLocal,
			DataRPCPort: src.Parallelism.DataRPCPort,
			Expert:      src.Parallelism.Expert,
		}
	}

	if src.Scaling != nil {
		dst.Scaling = convertScalingSpecToV1Alpha2(src.Scaling)
	}

	if src.KVCacheOffloading != nil {
		dst.KVCacheOffloading = convertKVCacheOffloadingToV1Alpha2(src.KVCacheOffloading)
	}

	if src.RolloutStrategy != nil {
		dst.RolloutStrategy = &v1alpha2.RolloutStrategy{
			MaxUnavailable: src.RolloutStrategy.MaxUnavailable,
			MaxSurge:       src.RolloutStrategy.MaxSurge,
		}
	}

	return dst
}

func convertWorkloadSpecFromV1Alpha2(src *v1alpha2.WorkloadSpec) WorkloadSpec {
	dst := WorkloadSpec{
		Replicas:    src.Replicas,
		Labels:      src.Labels,
		Annotations: src.Annotations,
		Template:    src.Template,
		Worker:      src.Worker,
	}

	if src.Parallelism != nil {
		dst.Parallelism = &ParallelismSpec{
			Tensor:      src.Parallelism.Tensor,
			Pipeline:    src.Parallelism.Pipeline,
			Data:        src.Parallelism.Data,
			DataLocal:   src.Parallelism.DataLocal,
			DataRPCPort: src.Parallelism.DataRPCPort,
			Expert:      src.Parallelism.Expert,
		}
	}

	if src.Scaling != nil {
		dst.Scaling = convertScalingSpecFromV1Alpha2(src.Scaling)
	}

	if src.KVCacheOffloading != nil {
		dst.KVCacheOffloading = convertKVCacheOffloadingFromV1Alpha2(src.KVCacheOffloading)
	}

	if src.RolloutStrategy != nil {
		dst.RolloutStrategy = &RolloutStrategy{
			MaxUnavailable: src.RolloutStrategy.MaxUnavailable,
			MaxSurge:       src.RolloutStrategy.MaxSurge,
		}
	}

	return dst
}

func convertKVCacheOffloadingToV1Alpha2(src *KVCacheOffloadingSpec) *v1alpha2.KVCacheOffloadingSpec {
	dst := &v1alpha2.KVCacheOffloadingSpec{
		CPU:            src.CPU,
		EvictionPolicy: src.EvictionPolicy,
	}
	for _, s := range src.Secondary {
		dst.Secondary = append(dst.Secondary, convertSecondaryTierToV1Alpha2(&s))
	}
	return dst
}

func convertKVCacheOffloadingFromV1Alpha2(src *v1alpha2.KVCacheOffloadingSpec) *KVCacheOffloadingSpec {
	dst := &KVCacheOffloadingSpec{
		CPU:            src.CPU,
		EvictionPolicy: src.EvictionPolicy,
	}
	for _, s := range src.Secondary {
		dst.Secondary = append(dst.Secondary, convertSecondaryTierFromV1Alpha2(&s))
	}
	return dst
}

func convertSecondaryTierToV1Alpha2(src *SecondaryTierSpec) v1alpha2.SecondaryTierSpec {
	dst := v1alpha2.SecondaryTierSpec{}
	if src.FileSystem != nil {
		dst.FileSystem = &v1alpha2.FileSystemTierSpec{}
		if src.FileSystem.EmptyDir != nil {
			dst.FileSystem.EmptyDir = &v1alpha2.EmptyDirTierSpec{
				Size: src.FileSystem.EmptyDir.Size,
			}
		}
		if src.FileSystem.PVC != nil {
			dst.FileSystem.PVC = &v1alpha2.PVCTierSpec{
				Spec: src.FileSystem.PVC.Spec,
			}
			if src.FileSystem.PVC.Ref != nil {
				dst.FileSystem.PVC.Ref = &v1alpha2.PVCRefTierSpec{
					Name: src.FileSystem.PVC.Ref.Name,
					Path: src.FileSystem.PVC.Ref.Path,
				}
			}
		}
	}
	return dst
}

func convertSecondaryTierFromV1Alpha2(src *v1alpha2.SecondaryTierSpec) SecondaryTierSpec {
	dst := SecondaryTierSpec{}
	if src.FileSystem != nil {
		dst.FileSystem = &FileSystemTierSpec{}
		if src.FileSystem.EmptyDir != nil {
			dst.FileSystem.EmptyDir = &EmptyDirTierSpec{
				Size: src.FileSystem.EmptyDir.Size,
			}
		}
		if src.FileSystem.PVC != nil {
			dst.FileSystem.PVC = &PVCTierSpec{
				Spec: src.FileSystem.PVC.Spec,
			}
			if src.FileSystem.PVC.Ref != nil {
				dst.FileSystem.PVC.Ref = &PVCRefTierSpec{
					Name: src.FileSystem.PVC.Ref.Name,
					Path: src.FileSystem.PVC.Ref.Path,
				}
			}
		}
	}
	return dst
}

func convertRouterSpecToV1Alpha2(src *RouterSpec) *v1alpha2.RouterSpec {
	if src == nil {
		return nil
	}

	dst := &v1alpha2.RouterSpec{}

	if src.Route != nil {
		dst.Route = &v1alpha2.GatewayRoutesSpec{}
		if src.Route.HTTP != nil {
			dst.Route.HTTP = &v1alpha2.HTTPRouteSpec{
				Refs: src.Route.HTTP.Refs,
				Spec: src.Route.HTTP.Spec,
			}
		}
		dst.Route.Group = src.Route.Group
		dst.Route.Weight = src.Route.Weight
	}

	if src.Gateway != nil {
		dst.Gateway = &v1alpha2.GatewaySpec{}
		for _, ref := range src.Gateway.Refs {
			dst.Gateway.Refs = append(dst.Gateway.Refs, v1alpha2.GatewayObjectReference{
				UntypedObjectReference: v1alpha2.UntypedObjectReference{
					Name:      ref.Name,
					Namespace: ref.Namespace,
				},
				SectionName: ref.SectionName,
			})
		}
	}

	if src.Ingress != nil {
		dst.Ingress = &v1alpha2.IngressSpec{}
		for _, ref := range src.Ingress.Refs {
			dst.Ingress.Refs = append(dst.Ingress.Refs, v1alpha2.UntypedObjectReference{
				Name:      ref.Name,
				Namespace: ref.Namespace,
			})
		}
	}

	if src.Scheduler != nil {
		dst.Scheduler = &v1alpha2.SchedulerSpec{
			Labels:      src.Scheduler.Labels,
			Annotations: src.Scheduler.Annotations,
			Template:    src.Scheduler.Template,
			Replicas:    src.Scheduler.Replicas,
		}
		if src.Scheduler.Pool != nil {
			// convertInferencePoolSpecToV1 sets Spec, it needs the object's annotations.
			dst.Scheduler.Pool = &v1alpha2.InferencePoolSpec{Ref: src.Scheduler.Pool.Ref}
		}
		if src.Scheduler.Config != nil {
			dst.Scheduler.Config = &v1alpha2.SchedulerConfigSpec{
				Inline: src.Scheduler.Config.Inline,
				Ref:    src.Scheduler.Config.Ref,
			}
		}
		if src.Scheduler.Tokenizer != nil {
			dst.Scheduler.Tokenizer = &v1alpha2.TokenizerSpec{
				Template: src.Scheduler.Tokenizer.Template,
			}
		}
	}

	return dst
}

// convertInferencePoolSpecToV1 converts the inline pool spec of src into dst and moves what
// convertInferencePoolSpecFromV1 saved from the annotations back into it. The saved ports apply only
// while targetPortNumber still is the first of them, otherwise the client picked a new port.
func convertInferencePoolSpecToV1(meta *metav1.ObjectMeta, src *RouterSpec, dst *v1alpha2.RouterSpec) error {
	savedPorts, hasPorts := meta.Annotations[InferencePoolTargetPortsAnnotationKey]
	savedProtocol := meta.Annotations[InferencePoolAppProtocolAnnotationKey]
	meta.Annotations = withoutInferencePoolAnnotations(meta.Annotations)
	if src == nil || src.Scheduler == nil || src.Scheduler.Pool == nil || src.Scheduler.Pool.Spec == nil {
		return nil
	}

	pool := &igwapiv1.InferencePool{}
	if err := (&igwapiv1alpha2.InferencePool{Spec: *src.Scheduler.Pool.Spec}).ConvertTo(pool); err != nil {
		return fmt.Errorf("failed to convert spec.router.scheduler.pool.spec: %w", err)
	}
	if hasPorts {
		var ports []igwapiv1.Port
		if err := json.Unmarshal([]byte(savedPorts), &ports); err != nil {
			return fmt.Errorf("failed to decode annotation %s: %w", InferencePoolTargetPortsAnnotationKey, err)
		}
		if len(ports) > 0 && int32(ports[0].Number) == src.Scheduler.Pool.Spec.TargetPortNumber {
			pool.Spec.TargetPorts = ports
		}
	}
	pool.Spec.AppProtocol = igwapiv1.AppProtocol(savedProtocol)
	dst.Scheduler.Pool.Spec = &pool.Spec
	return nil
}

// withoutInferencePoolAnnotations returns a copy, the two versions of an object share the map.
func withoutInferencePoolAnnotations(annotations map[string]string) map[string]string {
	annotations = maps.Clone(annotations)
	delete(annotations, InferencePoolTargetPortsAnnotationKey)
	delete(annotations, InferencePoolAppProtocolAnnotationKey)
	return annotations
}

func convertRouterSpecFromV1Alpha2(src *v1alpha2.RouterSpec) *RouterSpec {
	if src == nil {
		return nil
	}

	dst := &RouterSpec{}

	if src.Route != nil {
		dst.Route = &GatewayRoutesSpec{}
		if src.Route.HTTP != nil {
			dst.Route.HTTP = &HTTPRouteSpec{
				Refs: src.Route.HTTP.Refs,
				Spec: src.Route.HTTP.Spec,
			}
		}
		dst.Route.Group = src.Route.Group
		dst.Route.Weight = src.Route.Weight
	}

	if src.Gateway != nil {
		dst.Gateway = &GatewaySpec{}
		for _, ref := range src.Gateway.Refs {
			dst.Gateway.Refs = append(dst.Gateway.Refs, GatewayObjectReference{
				UntypedObjectReference: UntypedObjectReference{
					Name:      ref.Name,
					Namespace: ref.Namespace,
				},
				SectionName: ref.SectionName,
			})
		}
	}

	if src.Ingress != nil {
		dst.Ingress = &IngressSpec{}
		for _, ref := range src.Ingress.Refs {
			dst.Ingress.Refs = append(dst.Ingress.Refs, UntypedObjectReference{
				Name:      ref.Name,
				Namespace: ref.Namespace,
			})
		}
	}

	if src.Scheduler != nil {
		dst.Scheduler = &SchedulerSpec{
			Labels:      src.Scheduler.Labels,
			Annotations: src.Scheduler.Annotations,
			Template:    src.Scheduler.Template,
			Replicas:    src.Scheduler.Replicas,
		}
		if src.Scheduler.Pool != nil {
			// convertInferencePoolSpecFromV1 sets Spec, it needs the object's annotations.
			dst.Scheduler.Pool = &InferencePoolSpec{Ref: src.Scheduler.Pool.Ref}
		}
		if src.Scheduler.Config != nil {
			dst.Scheduler.Config = &SchedulerConfigSpec{
				Inline: src.Scheduler.Config.Inline,
				Ref:    src.Scheduler.Config.Ref,
			}
		}
		if src.Scheduler.Tokenizer != nil {
			dst.Scheduler.Tokenizer = &TokenizerSpec{
				Template: src.Scheduler.Tokenizer.Template,
			}
		}
	}

	return dst
}

// convertInferencePoolSpecFromV1 converts the inline pool spec of src into dst. The fields v1alpha1
// has no place for get an annotation each, server-side apply tracks them by key.
func convertInferencePoolSpecFromV1(meta *metav1.ObjectMeta, src *v1alpha2.RouterSpec, dst *RouterSpec) error {
	// A copy that a v1alpha2 client stored is stale.
	meta.Annotations = withoutInferencePoolAnnotations(meta.Annotations)
	if src == nil || src.Scheduler == nil || src.Scheduler.Pool == nil || src.Scheduler.Pool.Spec == nil {
		return nil
	}

	spec := src.Scheduler.Pool.Spec
	pool := &igwapiv1alpha2.InferencePool{}
	if err := pool.ConvertFrom(&igwapiv1.InferencePool{Spec: *spec}); err != nil {
		return fmt.Errorf("failed to convert spec.router.scheduler.pool.spec: %w", err)
	}
	dst.Scheduler.Pool.Spec = &pool.Spec

	if len(spec.TargetPorts) > 1 {
		ports, err := json.Marshal(spec.TargetPorts)
		if err != nil {
			return fmt.Errorf("failed to encode annotation %s: %w", InferencePoolTargetPortsAnnotationKey, err)
		}
		metav1.SetMetaDataAnnotation(meta, InferencePoolTargetPortsAnnotationKey, string(ports))
	}
	// The v1alpha2 schema defaults an absent protocol to http.
	if spec.AppProtocol != "" && spec.AppProtocol != igwapiv1.AppProtocolHTTP {
		metav1.SetMetaDataAnnotation(meta, InferencePoolAppProtocolAnnotationKey, string(spec.AppProtocol))
	}
	// One converted object over the annotation size limit fails the v1alpha1 LIST for everybody. A
	// v1alpha1 write of such an object loses the other ports and the protocol.
	if apivalidation.ValidateAnnotationsSize(meta.Annotations) != nil {
		meta.Annotations = withoutInferencePoolAnnotations(meta.Annotations)
	}
	return nil
}

func convertRouterStatusToV1Alpha2(src *RouterStatus) *v1alpha2.RouterStatus {
	if src == nil {
		return nil
	}

	dst := &v1alpha2.RouterStatus{}
	for _, gw := range src.Gateways {
		dst.Gateways = append(dst.Gateways, v1alpha2.ObservedGateway(gw))
	}
	if src.Scheduler != nil {
		dst.Scheduler = &v1alpha2.ObservedSchedulerStatus{
			InferencePool: src.Scheduler.InferencePool,
			Service:       src.Scheduler.Service,
		}
		if features := src.Scheduler.Features; features != nil {
			dst.Scheduler.Features = &v1alpha2.SchedulerFeatures{FlowControl: v1alpha2.FlowControlState(features.FlowControl)}
		}
	}
	if src.Group != nil {
		dst.Group = &v1alpha2.GroupStatus{Name: src.Group.Name}
		for _, member := range src.Group.Members {
			dst.Group.Members = append(dst.Group.Members, v1alpha2.GroupMemberStatus(member))
		}
	}

	return dst
}

func convertRouterStatusFromV1Alpha2(src *v1alpha2.RouterStatus) *RouterStatus {
	if src == nil {
		return nil
	}

	dst := &RouterStatus{}
	for _, gw := range src.Gateways {
		dst.Gateways = append(dst.Gateways, ObservedGateway(gw))
	}
	if src.Scheduler != nil {
		dst.Scheduler = &ObservedSchedulerStatus{
			InferencePool: src.Scheduler.InferencePool,
			Service:       src.Scheduler.Service,
		}
		if features := src.Scheduler.Features; features != nil {
			dst.Scheduler.Features = &SchedulerFeatures{FlowControl: FlowControlState(features.FlowControl)}
		}
	}
	if src.Group != nil {
		dst.Group = &GroupStatus{Name: src.Group.Name}
		for _, member := range src.Group.Members {
			dst.Group.Members = append(dst.Group.Members, GroupMemberStatus(member))
		}
	}

	return dst
}

// saveCriticalityToAnnotations stores criticality values in annotations to prevent data loss
// when converting from v1alpha1 to v1alpha2.
func saveCriticalityToAnnotations(meta *metav1.ObjectMeta, model *LLMModelSpec) {
	// Save model criticality
	if model.Criticality != nil && *model.Criticality != "" {
		if meta.Annotations == nil {
			meta.Annotations = make(map[string]string)
		}
		meta.Annotations[ModelCriticalityAnnotationKey] = string(*model.Criticality)
	}

	// Save LoRA adapter criticalities
	if model.LoRA != nil && len(model.LoRA.Adapters) > 0 {
		loraCriticalities := make(map[int]string)
		hasCriticality := false
		for i, adapter := range model.LoRA.Adapters {
			if adapter.Criticality != nil && *adapter.Criticality != "" {
				loraCriticalities[i] = string(*adapter.Criticality)
				hasCriticality = true
			}
		}
		if hasCriticality {
			if meta.Annotations == nil {
				meta.Annotations = make(map[string]string)
			}
			if data, err := json.Marshal(loraCriticalities); err == nil {
				meta.Annotations[LoRACriticalitiesAnnotationKey] = string(data)
			}
		}
	}
}

// restoreCriticalityFromAnnotations restores criticality values from annotations
// when converting from v1alpha2 to v1alpha1.
func restoreCriticalityFromAnnotations(meta *metav1.ObjectMeta, model *LLMModelSpec) {
	if meta.Annotations == nil {
		return
	}

	// Restore model criticality
	if criticality, ok := meta.Annotations[ModelCriticalityAnnotationKey]; ok && criticality != "" {
		c := Criticality(criticality)
		model.Criticality = &c
		delete(meta.Annotations, ModelCriticalityAnnotationKey)
	}

	// Restore LoRA adapter criticalities
	if loraData, ok := meta.Annotations[LoRACriticalitiesAnnotationKey]; ok && loraData != "" {
		var loraCriticalities map[int]string
		if err := json.Unmarshal([]byte(loraData), &loraCriticalities); err == nil {
			if model.LoRA != nil {
				for i := range model.LoRA.Adapters {
					if criticality, exists := loraCriticalities[i]; exists {
						c := Criticality(criticality)
						model.LoRA.Adapters[i].Criticality = &c
					}
				}
			}
		}
		delete(meta.Annotations, LoRACriticalitiesAnnotationKey)
	}

	// Clean up empty annotations map
	if len(meta.Annotations) == 0 {
		meta.Annotations = nil
	}
}
