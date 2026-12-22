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
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/tracing"
	"github.com/kserve/kserve/pkg/utils"
)

const (
	defaultSchedulerServiceName      = "inference-scheduler"
	defaultServerServiceName         = "inference-server"
	defaultRoutingSidecarServiceName = "routing-sidecar"
	defaultTokenizerServiceName      = "tokenizer"
	tracingConfigVersionEnvVar       = "KSERVE_TRACING_CONFIG_VERSION"
)

// New presets opt in to component tracing so controller upgrades leave old
// pinned Pod templates unchanged. A different injection contract needs a new version.
func supportsComponentTracing(container *corev1.Container) bool {
	version, _ := utils.GetEnvVarValue(container.Env, tracingConfigVersionEnvVar)
	return version == "1"
}

// otelResourceAttributeEnvVars returns the standard k8s resource attribute env
// vars that are always injected when tracing is enabled. These use the downward
// API to populate node and pod names, then compose OTEL_RESOURCE_ATTRIBUTES.
func otelResourceAttributeEnvVars(namespace, llmisvcName string) []corev1.EnvVar {
	return []corev1.EnvVar{
		{
			Name: tracing.EnvOtelResourceAttributesNodeName,
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{
					APIVersion: "v1",
					FieldPath:  "spec.nodeName",
				},
			},
		},
		{
			Name: tracing.EnvOtelResourceAttributesPodName,
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{
					APIVersion: "v1",
					FieldPath:  "metadata.name",
				},
			},
		},
		{
			Name: tracing.EnvOtelResourceAttributes,
			Value: "k8s.namespace.name=" + namespace +
				",k8s.node.name=$(" + tracing.EnvOtelResourceAttributesNodeName + ")" +
				",k8s.pod.name=$(" + tracing.EnvOtelResourceAttributesPodName + ")" +
				",llmisvc.name=" + llmisvcName,
		},
	}
}

// injectSchedulerTracing injects tracing args and env vars into the scheduler
// (EPP) deployment's main container. The scheduler uses the --tracing=true flag
// and standard OTEL_* env vars. Returns true if the container was mutated.
//
// TracingSpec field values are expected to be populated by the well-known config
// merge (kserve-config-llm-tracing) before this function is called.
func injectSchedulerTracing(t *v1alpha2.TracingSpec, namespace, llmisvcName string, container *corev1.Container) bool {
	return injectGoTracing(t, namespace, llmisvcName, defaultSchedulerServiceName, container)
}

func injectGoTracing(t *v1alpha2.TracingSpec, namespace, llmisvcName, serviceName string, container *corev1.Container) bool {
	if t == nil {
		return false
	}

	// Checking Command is opt-in too, so old presets keep their existing Args.
	commandOverride := supportsComponentTracing(container) &&
		(tracing.HasArg(container.Command, "--tracing") || tracing.HasArg(container.Command, "-tracing"))
	if !tracing.HasArg(container.Args, "--tracing") &&
		!tracing.HasArg(container.Args, "-tracing") && !commandOverride {
		container.Args = append(container.Args, "--tracing=true")
	}

	resourceAttrs := otelResourceAttributeEnvVars(namespace, llmisvcName)
	tracingEnvVars := make([]corev1.EnvVar, 0, 5+len(resourceAttrs))
	tracingEnvVars = append(tracingEnvVars,
		corev1.EnvVar{Name: tracing.EnvOtelServiceName, Value: serviceName},
		corev1.EnvVar{Name: tracing.EnvOtelExporterEndpoint, Value: ptr.Deref(t.ExporterEndpoint, "")},
		corev1.EnvVar{Name: tracing.EnvOtelTracesExporter, Value: ptr.Deref(t.Exporter, "")},
		corev1.EnvVar{Name: tracing.EnvOtelTracesSampler, Value: ptr.Deref(t.Sampler, "")},
		corev1.EnvVar{Name: tracing.EnvOtelTracesSamplerArg, Value: ptr.Deref(t.SamplerArg, "")},
	)
	tracingEnvVars = append(tracingEnvVars, resourceAttrs...)

	container.Env = utils.AppendEnvVarIfNotExists(container.Env, tracingEnvVars...)
	return true
}

// injectServerTracing injects tracing args and env vars into the inference
// server (vLLM) deployment's main container. The server uses
// --otlp-traces-endpoint and --collect-detailed-traces args plus OTEL_* env vars.
// roleSuffix should be "-decode" or "-prefill". Returns true if the container was mutated.
//
// TracingSpec field values are expected to be populated by the well-known config
// merge (kserve-config-llm-tracing) before this function is called.
func injectServerTracing(t *v1alpha2.TracingSpec, namespace, llmisvcName, roleSuffix string, container *corev1.Container) bool {
	if !injectVLLMTracingEnv(t, namespace, llmisvcName, defaultServerServiceName+roleSuffix, container) {
		return false
	}

	// The Rust frontend exits at startup on both tracing args
	// (rust/src/cmd/src/cli/unsupported.rs), so a container that selects it
	// gets the OTEL_* env vars only and sends no traces.
	if rustFrontendSelected(container) {
		return true
	}

	appendOtlpEndpointArg(t, container)
	// Engine-only: --collect-detailed-traces traces model and worker execution.
	if !tracing.HasArg(container.Args, "--collect-detailed-traces") {
		container.Args = append(container.Args, "--collect-detailed-traces", "all")
	}
	return true
}

// warnRustFrontendTracing emits a Warning event naming the engine roles that force
// the vLLM Rust frontend while spec.tracing is set: it has no tracing
// (https://github.com/vllm-project/vllm/issues/44757). Like rustFrontendSelected, it
// sees literal env values only; the launch script logs the same for the others.
func (r *LLMISVCReconciler) warnRustFrontendTracing(llmSvc *v1alpha2.LLMInferenceService) {
	if llmSvc.Spec.Tracing == nil || ptr.Deref(llmSvc.Spec.Tracing.ExporterEndpoint, "") == "" {
		return
	}

	var roles []string
	for role, podSpec := range engineTemplates(llmSvc.Spec) {
		if rustFrontendSelected(utils.GetContainerWithName(podSpec, mainContainerName)) {
			roles = append(roles, role)
		}
	}
	if len(roles) == 0 {
		return
	}
	slices.Sort(roles)
	r.Eventf(llmSvc, corev1.EventTypeWarning, "TracingNotSupported",
		"vLLM sends no traces from %s: %s forces its Rust frontend, which does not support tracing (https://github.com/vllm-project/vllm/issues/44757); set it to 0 to use the Python frontend",
		strings.Join(roles, ", "), vllmRustFrontendEnv)
}

// injectTokenizerTracing injects tracing into the tokenizer's container. The
// tokenizer runs `vllm launch render`, an engine-free rendering server that
// never selects the Rust frontend: it takes --otlp-traces-endpoint but not the
// engine-only --collect-detailed-traces, and no frontend gating applies.
func injectTokenizerTracing(t *v1alpha2.TracingSpec, namespace, llmisvcName string, container *corev1.Container) bool {
	if !injectVLLMTracingEnv(t, namespace, llmisvcName, defaultTokenizerServiceName, container) {
		return false
	}
	appendOtlpEndpointArg(t, container)
	return true
}

// appendOtlpEndpointArg appends --otlp-traces-endpoint unless the container
// already sets it in Args, or sets it in Command on a preset that opts in to
// component tracing.
func appendOtlpEndpointArg(t *v1alpha2.TracingSpec, container *corev1.Container) {
	commandOverride := supportsComponentTracing(container) && tracing.HasArg(container.Command, "--otlp-traces-endpoint")
	if !tracing.HasArg(container.Args, "--otlp-traces-endpoint") && !commandOverride {
		container.Args = append(container.Args, "--otlp-traces-endpoint", ptr.Deref(t.ExporterEndpoint, ""))
	}
}

// injectVLLMTracingEnv injects the OTEL_* env vars every vLLM component reads.
// Returns false when tracing is not configured, leaving the container untouched.
func injectVLLMTracingEnv(t *v1alpha2.TracingSpec, namespace, llmisvcName, serviceName string, container *corev1.Container) bool {
	if t == nil {
		return false
	}

	endpoint := ptr.Deref(t.ExporterEndpoint, "")
	if endpoint == "" {
		return false
	}

	resourceAttrs := otelResourceAttributeEnvVars(namespace, llmisvcName)

	tracingEnvVars := make([]corev1.EnvVar, 0, 5+len(resourceAttrs))
	tracingEnvVars = append(tracingEnvVars,
		corev1.EnvVar{Name: tracing.EnvOtelServiceName, Value: serviceName},
		corev1.EnvVar{Name: tracing.EnvOtelExporterEndpoint, Value: endpoint},
		corev1.EnvVar{Name: tracing.EnvOtelTracesExporter, Value: ptr.Deref(t.Exporter, "")},
		corev1.EnvVar{Name: tracing.EnvOtelTracesSampler, Value: ptr.Deref(t.Sampler, "")},
		corev1.EnvVar{Name: tracing.EnvOtelTracesSamplerArg, Value: ptr.Deref(t.SamplerArg, "")},
	)
	tracingEnvVars = append(tracingEnvVars, resourceAttrs...)

	container.Env = utils.AppendEnvVarIfNotExists(container.Env, tracingEnvVars...)
	return true
}

// injectServerTracingIntoPodSpec configures the inference server and routing sidecar.
func injectServerTracingIntoPodSpec(t *v1alpha2.TracingSpec, namespace, llmisvcName, roleSuffix string, podSpec *corev1.PodSpec) bool {
	mutated := false
	if sidecar := routingSidecar(podSpec); sidecar != nil && supportsComponentTracing(sidecar) {
		mutated = injectGoTracing(t, namespace, llmisvcName, defaultRoutingSidecarServiceName, sidecar)
	}
	for i := range podSpec.Containers {
		if podSpec.Containers[i].Name == "main" {
			return injectServerTracing(t, namespace, llmisvcName, roleSuffix, &podSpec.Containers[i]) || mutated
		}
	}
	return mutated
}
