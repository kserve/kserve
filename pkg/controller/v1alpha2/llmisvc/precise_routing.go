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
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/utils"
)

const (
	tokenizerCACertPath        = "/var/run/kserve/tls/ca.crt" //nolint:gosec // path to a CA bundle, not a credential
	kvEventsSocketPort         = 5557
	pythonHashSeedEnvVar       = "PYTHONHASHSEED"
	preciseConfigVersionEnvVar = "KSERVE_PRECISE_ROUTING_CONFIG_VERSION"
	preciseProfileScorerWeight = 3
)

// applyGeneratedPreciseSchedulerConfig turns the merged default
// EndpointPickerConfig into the precise topology. The default approximate
// producer/filter stays in place as the fallback path when tokenization fails.
func applyGeneratedPreciseSchedulerConfig(cfg *v1alpha2.LLMInferenceServiceConfig, enableTLS bool) error {
	if cfg == nil || !isPreciseRoutingEnabled(cfg.Spec) {
		return nil
	}
	if cfg.Spec.Router == nil || cfg.Spec.Router.Scheduler == nil {
		return nil
	}

	raw := []byte(nil)
	if cfg.Spec.Router.Scheduler.Config != nil && cfg.Spec.Router.Scheduler.Config.Inline != nil {
		raw = cfg.Spec.Router.Scheduler.Config.Inline.Raw
	}
	if len(raw) == 0 {
		// Older router presets have no inline config. Start from the legacy
		// default so the precise plugins are still added deterministically.
		tmp := *cfg
		tmp.Spec = *cfg.Spec.DeepCopy()
		raw = []byte(schedulerConfigText(&v1alpha2.LLMInferenceService{Spec: tmp.Spec}))
	}

	epp := map[string]interface{}{}
	if err := yaml.Unmarshal(raw, &epp); err != nil {
		return fmt.Errorf("failed to parse generated scheduler config: %w", err)
	}
	if epp["apiVersion"] == nil {
		epp["apiVersion"] = "llm-d.ai/v1"
	}
	if epp["kind"] == nil {
		epp["kind"] = "EndpointPickerConfig"
	}

	params := v1alpha2.ResolvePreciseRoutingParameters(cfg.Spec)
	if len(params.Mismatches) > 0 {
		// applyPreciseMatchingParameters left the workloads alone, so there is no
		// single parameter set to configure the EPP with. Staying on the
		// approximate plugins keeps routing correct; the status condition says why.
		return nil
	}
	plugins := pluginList(epp)
	var tokenProducer, preciseProducer, prefixScorer map[string]interface{}
	plugins, tokenProducer = ensurePlugin(plugins, tokenProducerPlugin)
	setTokenProducerParameters(tokenProducer, cfg, enableTLS)
	plugins, preciseProducer = ensurePlugin(plugins, precisePrefixCacheProducerPlugin)
	setPreciseProducerParameters(preciseProducer, params)
	plugins, prefixScorer = ensurePlugin(plugins, prefixCacheScorerPlugin)
	setPrefixScorerParameters(prefixScorer)
	epp["plugins"] = plugins

	addScorerToProfiles(epp)

	out, err := yaml.Marshal(epp)
	if err != nil {
		return fmt.Errorf("failed to marshal generated scheduler config: %w", err)
	}
	if cfg.Spec.Router.Scheduler.Config == nil {
		cfg.Spec.Router.Scheduler.Config = &v1alpha2.SchedulerConfigSpec{}
	}
	cfg.Spec.Router.Scheduler.Config.Inline = &runtime.RawExtension{Raw: out}
	return nil
}

func pluginList(epp map[string]interface{}) []interface{} {
	plugins, _ := epp["plugins"].([]interface{})
	return plugins
}

func ensurePlugin(plugins []interface{}, pluginType string) ([]interface{}, map[string]interface{}) {
	for _, raw := range plugins {
		plugin, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if plugin["type"] == pluginType {
			return plugins, plugin
		}
	}
	plugin := map[string]interface{}{"type": pluginType}
	return append(plugins, plugin), plugin
}

func setTokenProducerParameters(plugin map[string]interface{}, cfg *v1alpha2.LLMInferenceServiceConfig, enableTLS bool) {
	parameters := childMap(plugin, "parameters")
	parameters["backend"] = "vllm"
	parameters["modelName"] = tokenizerModelName
	vllm := childMap(parameters, "vllm")
	vllm["url"] = tokenizerServiceURL(&v1alpha2.LLMInferenceService{ObjectMeta: cfg.ObjectMeta}, enableTLS)
	if timeout := tokenizerPoolTimeout(cfg.Spec); timeout > 0 {
		vllm["timeout"] = timeout.String()
		// Chat/Messages/Responses use max(timeout, mmTimeout); keep the
		// tokenization budget identical for every render endpoint.
		vllm["mmTimeout"] = timeout.String()
	}
	if enableTLS {
		vllm["caCertPath"] = tokenizerCACertPath
	}
	parameters["vllm"] = vllm
	plugin["parameters"] = parameters
}

// Known limitation: LoRA requests get no precise affinity, because the EPP
// leaves the adapter out of its block keys. https://github.com/llm-d/llm-d-router/issues/3989
func setPreciseProducerParameters(plugin map[string]interface{}, params v1alpha2.PreciseRoutingParameters) {
	parameters := childMap(plugin, "parameters")
	tokenProcessor := childMap(parameters, "tokenProcessorConfig")
	if params.BlockSize > 0 {
		tokenProcessor["blockSizeTokens"] = params.BlockSize
	}
	tokenProcessor["hashSeed"] = params.HashSeed
	parameters["tokenProcessorConfig"] = tokenProcessor

	kvEvents := childMap(parameters, "kvEventsConfig")
	kvEvents["topicFilter"] = "kv@"
	kvEvents["discoverPods"] = true
	podDiscovery := childMap(kvEvents, "podDiscoveryConfig")
	podDiscovery["socketPort"] = effectiveKVEventsPort(params)
	kvEvents["podDiscoveryConfig"] = podDiscovery
	parameters["kvEventsConfig"] = kvEvents

	indexer := childMap(parameters, "indexerConfig")
	kvBlockIndex := childMap(indexer, "kvBlockIndexConfig")
	kvBlockIndex["enableMetrics"] = true
	indexer["kvBlockIndexConfig"] = kvBlockIndex
	parameters["indexerConfig"] = indexer
	plugin["parameters"] = parameters
}

func setPrefixScorerParameters(plugin map[string]interface{}) {
	parameters := childMap(plugin, "parameters")
	parameters["prefixMatchInfoProducerName"] = precisePrefixCacheProducerPlugin
	plugin["parameters"] = parameters
}

func addScorerToProfiles(epp map[string]interface{}) {
	profiles, _ := epp["schedulingProfiles"].([]interface{})
	for _, raw := range profiles {
		profile, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		refs, _ := profile["plugins"].([]interface{})
		found := false
		for _, rawRef := range refs {
			ref, ok := rawRef.(map[string]interface{})
			if ok && ref["pluginRef"] == prefixCacheScorerPlugin {
				found = true
				break
			}
		}
		if !found {
			refs = append(refs, map[string]interface{}{
				"pluginRef": prefixCacheScorerPlugin,
				"weight":    int32(preciseProfileScorerWeight),
			})
		}
		profile["plugins"] = refs
	}
	if len(profiles) > 0 {
		epp["schedulingProfiles"] = profiles
	}
}

func childMap(parent map[string]interface{}, key string) map[string]interface{} {
	if existing, ok := parent[key].(map[string]interface{}); ok && existing != nil {
		return existing
	}
	child := map[string]interface{}{}
	parent[key] = child
	return child
}

func tokenizerPoolTimeout(spec v1alpha2.LLMInferenceServiceSpec) time.Duration {
	if spec.Router == nil || spec.Router.Scheduler == nil || spec.Router.Scheduler.TokenizerPool == nil {
		return 0
	}
	timeout := spec.Router.Scheduler.TokenizerPool.TokenizationTimeout
	if timeout == nil {
		return 0
	}
	return timeout.Duration
}

// applyPreciseMatchingParameters injects the centrally derived matching set
// into every workload role and the tokenizer pool. If explicit values conflict
// it leaves the workloads untouched and lets status report the mismatch.
func applyPreciseMatchingParameters(spec *v1alpha2.LLMInferenceServiceSpec, modelName string) {
	if spec == nil || !isPreciseRoutingEnabled(*spec) {
		return
	}
	params := v1alpha2.ResolvePreciseRoutingParameters(*spec)
	if len(params.Mismatches) > 0 {
		return
	}

	for _, container := range workloadMainContainers(spec) {
		utils.AddOrReplaceEnv(container, pythonHashSeedEnvVar, params.HashSeed)
		if len(params.ServedModelNames) == 0 {
			ensureServedModelNames(container, modelName)
		} else {
			ensureContainerFlagValues(container, "--served-model-name", params.ServedModelNames)
		}
		ensureKVEventPublication(container, modelName)
	}

	pool := tokenizerPoolSpec(*spec)
	if pool == nil || spec.Router.Scheduler.Tokenizer == nil || spec.Router.Scheduler.Tokenizer.Template == nil {
		return
	}
	tokenizer := utils.GetContainerWithName(spec.Router.Scheduler.Tokenizer.Template, tokenizerDeploymentContainerName)
	if tokenizer == nil {
		return
	}
	// An unpinned pool follows the model server's vLLM release: a different
	// release can hash the same blocks differently.
	if tokenizer.Image == "" {
		tokenizer.Image = params.Image
	}
	utils.AddOrReplaceEnv(tokenizer, pythonHashSeedEnvVar, params.HashSeed)

	if !supportsPreciseFlagInjection(tokenizer) {
		return
	}

	if !hasContainerFlag(tokenizer, "--served-model-name") {
		names := params.ServedModelNames
		if len(names) == 0 && modelName != "" {
			names = []string{modelName}
		}
		if len(names) > 0 {
			ensureContainerFlagValues(tokenizer, "--served-model-name", names)
		}
	}
	if params.TrustRemoteCode {
		ensureContainerFlagOnly(tokenizer, "--trust-remote-code")
	}
	mirrorRenderingFlags(tokenizer, workloadMainContainers(spec))
}

func workloadMainContainers(spec *v1alpha2.LLMInferenceServiceSpec) []*corev1.Container {
	var containers []*corev1.Container
	for _, pod := range []*corev1.PodSpec{spec.Template, spec.Worker} {
		if pod == nil {
			continue
		}
		if container := utils.GetContainerWithName(pod, mainContainerName); container != nil {
			containers = append(containers, container)
		}
	}
	if spec.Prefill != nil {
		for _, pod := range []*corev1.PodSpec{spec.Prefill.Template, spec.Prefill.Worker} {
			if pod == nil {
				continue
			}
			if container := utils.GetContainerWithName(pod, mainContainerName); container != nil {
				containers = append(containers, container)
			}
		}
	}
	return containers
}

func ensureServedModelNames(container *corev1.Container, modelName string) {
	if hasContainerFlag(container, "--served-model-name") || modelName == "" {
		return
	}

	container.Args = append(container.Args, "--served-model-name", modelName)
}

// Engines publish under modelName only. The publisher alias is rewritten to it
// (precise_model_rewrite.go); a request under any other alias misses.
func ensureKVEventPublication(container *corev1.Container, modelName string) {
	if hasContainerFlag(container, "--kv-events-config") {
		return
	}
	kvConfig := fmt.Sprintf(`{"enable_kv_cache_events":true,"publisher":"zmq","endpoint":"tcp://*:%d","topic":"kv@$(POD_IP)@%s"}`, kvEventsSocketPort, modelName)
	utils.AddEnvVars(container, []corev1.EnvVar{
		{
			Name: "POD_IP",
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{FieldPath: "status.podIP"},
			},
		},
		{Name: "KV_EVENTS_CONFIG", Value: kvConfig},
	})
	container.Args = append(container.Args, "--kv-events-config", "$(KV_EVENTS_CONFIG)")
}

// New pool presets opt in to flag injection, so a controller upgrade leaves an
// old or hand-written Pod template's argv alone. The flags only take effect if
// the preset's command forwards "$@" to vllm; a different contract needs a new
// version. Mirrors supportsComponentTracing.
func supportsPreciseFlagInjection(container *corev1.Container) bool {
	version, _ := utils.GetEnvVarValue(container.Env, preciseConfigVersionEnvVar)

	return version == "1"
}

func mirrorRenderingFlags(tokenizer *corev1.Container, workloads []*corev1.Container) {
	for _, flag := range []string{"--tokenizer", "--tokenizer-mode", "--chat-template"} {
		if hasContainerFlag(tokenizer, flag) {
			continue
		}
		for _, workload := range workloads {
			if values := containerFlagValues(workload, flag); len(values) > 0 {
				ensureContainerFlag(tokenizer, flag, values[0])
				break
			}
		}
	}
}

func ensureContainerFlag(container *corev1.Container, flag, value string) {
	if hasContainerFlag(container, flag) {
		return
	}
	container.Args = append(container.Args, flag, value)
}

func ensureContainerFlagOnly(container *corev1.Container, flag string) {
	if hasContainerFlag(container, flag) {
		return
	}
	container.Args = append(container.Args, flag)
}

func ensureContainerFlagValues(container *corev1.Container, flag string, values []string) {
	if hasContainerFlag(container, flag) {
		return
	}
	container.Args = append(container.Args, flag)
	container.Args = append(container.Args, values...)
}

func hasContainerFlag(container *corev1.Container, flag string) bool {
	return v1alpha2.ContainerHasFlag(container, flag)
}

func containerFlagValues(container *corev1.Container, flag string) []string {
	return v1alpha2.ContainerFlagValues(container, flag)
}

// updatePreciseRoutingStatus records mode transitions and matching-parameter
// validation. It runs after the merged spec is known and before child resources
// are reconciled so the condition survives later failures.
func (r *LLMISVCReconciler) updatePreciseRoutingStatus(llmSvc *v1alpha2.LLMInferenceService) {
	precise := isPreciseRoutingEnabled(llmSvc.Spec)
	mode := llmSvc.Status.GetCondition(v1alpha2.PreciseRoutingMode)

	if !precise {
		llmSvc.MarkPreciseRoutingParametersValidUnset()
		llmSvc.MarkTokenizerAssetsUnset()
		llmSvc.MarkKVEventsPortIsolatedUnset()
		if mode != nil && mode.Reason != v1alpha2.PreciseRoutingModeOptedOutReason {
			llmSvc.MarkPreciseRoutingMode(v1alpha2.PreciseRoutingModeOptedOutReason, "Precise prefix cache-aware routing is disabled; approximate routing is active")
			r.Eventf(llmSvc, corev1.EventTypeNormal, "PreciseRoutingOptedOut",
				"LLMInferenceService %q switched to approximate routing", llmSvc.Name)
		}
		return
	}

	mismatches := v1alpha2.PreciseRoutingParameterMismatches(llmSvc.Spec)
	mismatches = append(mismatches, v1alpha2.PreciseRoutingPoolMismatches(llmSvc.Spec)...)
	if mismatch := eppKVEventsPortMismatch(llmSvc.Spec); mismatch != "" {
		mismatches = append(mismatches, mismatch)
	}
	if len(mismatches) > 0 {
		llmSvc.MarkPreciseRoutingParametersInvalid(v1alpha2.ParameterMismatchReason, "%s", strings.Join(mismatches, "; "))
	} else {
		llmSvc.MarkPreciseRoutingParametersValid()
	}

	reason := v1alpha2.PreciseRoutingModePreciseReason
	message := "Precise prefix cache-aware routing is enabled"
	if !hasPreciseProducerPlugin(llmSvc.Spec) {
		reason = v1alpha2.PreciseRoutingModeNotConfiguredReason
		message = "The tokenizer pool is reconciled, but the EndpointPickerConfig in spec.router.scheduler.config has no precise producer, so the scheduler still routes approximately"
	}

	if mode == nil || mode.Reason != reason {
		llmSvc.MarkPreciseRoutingMode(reason, "%s", message)
		r.Eventf(llmSvc, corev1.EventTypeNormal, "PreciseRoutingModeChanged",
			"LLMInferenceService %q precise routing mode is now %s", llmSvc.Name, reason)
	}
}

// warnPreciseEPPReplicas warns when a precise EPP runs more than one replica.
// Admission only sees scheduler.replicas, not an HPA or kubectl scale on the
// Deployment, which Reconcile preserves when scheduler.replicas is unset.
func (r *LLMISVCReconciler) warnPreciseEPPReplicas(llmSvc *v1alpha2.LLMInferenceService, scheduler *appsv1.Deployment) {
	if !isPreciseRoutingEnabled(llmSvc.Spec) || scheduler.Spec.Replicas == nil || *scheduler.Spec.Replicas <= 1 {
		return
	}

	r.Eventf(llmSvc, corev1.EventTypeWarning, "PreciseMultipleEPPReplicas",
		"Precise routing supports one EPP replica, but the scheduler Deployment has %d",
		*scheduler.Spec.Replicas)
}

// withTokenizerPoolTokenProducerConfig fills the tokenizer-pool timeout and CA
// into an inline token-producer without overriding explicit user values.
func withTokenizerPoolTokenProducerConfig(llmSvc *v1alpha2.LLMInferenceService, enableTLS bool) mutateSchedulerConfigFunc {
	return func(_ context.Context, u *unstructured.Unstructured) error {
		if !isPreciseRoutingEnabled(llmSvc.Spec) {
			return nil
		}
		plugins, _, err := unstructured.NestedSlice(u.Object, "plugins")
		if err != nil {
			return err
		}
		changed := false
		for _, raw := range plugins {
			plugin, ok := raw.(map[string]interface{})
			if !ok || plugin["type"] != tokenProducerPlugin {
				continue
			}
			params, _ := plugin["parameters"].(map[string]interface{})
			if params == nil {
				params = map[string]interface{}{}
				plugin["parameters"] = params
			}
			vllm, _ := params["vllm"].(map[string]interface{})
			if vllm == nil {
				vllm = map[string]interface{}{}
				params["vllm"] = vllm
			}
			if timeout := tokenizerPoolTimeout(llmSvc.Spec); timeout > 0 {
				if _, found := vllm["timeout"]; !found {
					vllm["timeout"] = timeout.String()
					changed = true
				}
				if _, found := vllm["mmTimeout"]; !found {
					vllm["mmTimeout"] = timeout.String()
					changed = true
				}
			}
			if enableTLS {
				if _, found := vllm["caCertPath"]; !found {
					vllm["caCertPath"] = tokenizerCACertPath
					changed = true
				}
			}
		}
		if changed {
			return unstructured.SetNestedSlice(u.Object, plugins, "plugins")
		}
		return nil
	}
}

// effectiveKVEventsPort is the port the engines publish KV events on: a
// user-set endpoint when there is one, else the port the controller injects.
func effectiveKVEventsPort(params v1alpha2.PreciseRoutingParameters) int32 {
	if params.KVEventsPort > 0 {
		return params.KVEventsPort
	}

	return kvEventsSocketPort
}

// kvEventsPortRange is an inclusive range of TCP ports.
type kvEventsPortRange struct {
	first, last int32
}

// kvEventsPortRanges lists the ports each workload role's engines bind for KV
// events, sorted and merged. vLLM offsets the configured port by each engine's
// global data-parallel rank, so a role with data parallelism 4 binds four
// consecutive ports across its pods.
func kvEventsPortRanges(spec v1alpha2.LLMInferenceServiceSpec) []kvEventsPortRange {
	roles := []*v1alpha2.WorkloadSpec{&spec.WorkloadSpec}
	if spec.Prefill != nil {
		roles = append(roles, spec.Prefill)
	}

	var ranges []kvEventsPortRange
	for _, role := range roles {
		ranks := int32(1)
		if role.Parallelism != nil && role.Parallelism.Data != nil && *role.Parallelism.Data > 1 {
			ranks = *role.Parallelism.Data
		}
		for _, port := range roleKVEventsPorts(role) {
			ranges = append(ranges, kvEventsPortRange{first: port, last: port + ranks - 1})
		}
	}

	return mergePortRanges(ranges)
}

// roleKVEventsPorts returns the base KV-event ports of a role's leader and
// worker pods, falling back to the injected port when neither sets one.
func roleKVEventsPorts(role *v1alpha2.WorkloadSpec) []int32 {
	var ports []int32
	for _, template := range []*corev1.PodSpec{role.Template, role.Worker} {
		if template == nil {
			continue
		}
		container := utils.GetContainerWithName(template, mainContainerName)
		if container == nil {
			continue
		}
		if port, ok := v1alpha2.KVEventsPort(container); ok {
			ports = append(ports, port)
		}
	}
	if len(ports) == 0 {
		ports = append(ports, kvEventsSocketPort)
	}

	return ports
}

func mergePortRanges(ranges []kvEventsPortRange) []kvEventsPortRange {
	slices.SortFunc(ranges, func(a, b kvEventsPortRange) int {
		return int(a.first - b.first)
	})

	merged := make([]kvEventsPortRange, 0, len(ranges))
	for _, r := range ranges {
		last := len(merged) - 1
		if last >= 0 && r.first <= merged[last].last+1 {
			merged[last].last = max(merged[last].last, r.last)
			continue
		}
		merged = append(merged, r)
	}

	return merged
}

// eppKVEventsSocketPort reads the port the precise producer subscribes on from
// the effective EndpointPickerConfig.
func eppKVEventsSocketPort(spec v1alpha2.LLMInferenceServiceSpec) (int32, bool) {
	raw, ok := inlineSchedulerConfigBytes(spec)
	if !ok {
		return 0, false
	}
	epp := map[string]interface{}{}
	if err := yaml.Unmarshal(raw, &epp); err != nil {
		return 0, false
	}

	plugins, _ := epp["plugins"].([]interface{})
	for _, entry := range plugins {
		plugin, _ := entry.(map[string]interface{})
		if plugin["type"] != precisePrefixCacheProducerPlugin && plugin["type"] != precisePrefixCacheScorerPlugin {
			continue
		}
		port, found, err := unstructured.NestedFieldNoCopy(plugin, "parameters", "kvEventsConfig", "podDiscoveryConfig", "socketPort")
		if err != nil || !found {
			continue
		}
		if value, ok := port.(float64); ok {
			return int32(value), true
		}
	}

	return 0, false
}

// eppKVEventsPortMismatch reports an EndpointPickerConfig subscribing on a
// port the engines do not publish on. Generated configs always agree; this
// catches a user-supplied one, which the controller never rewrites.
func eppKVEventsPortMismatch(spec v1alpha2.LLMInferenceServiceSpec) string {
	subscribed, ok := eppKVEventsSocketPort(spec)
	if !ok {
		return ""
	}
	published := effectiveKVEventsPort(v1alpha2.ResolvePreciseRoutingParameters(spec))
	if subscribed == published {
		return ""
	}

	return fmt.Sprintf("the EndpointPickerConfig subscribes to KV events on port %d but the engines publish on port %d", subscribed, published)
}
