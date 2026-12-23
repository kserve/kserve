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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/coreos/go-semver/semver"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

// Configuration template name suffixes for different LLM deployment patterns
// These configs are automatically applied based on the service configuration
const (
	// Single node deployment template
	configTemplateNameSuffix = "config-llm-template"
	// Single node SGLang deployment template
	configSGLangTemplateNameSuffix = "config-sglang-template"
	// Single node vLLM-Omni deployment template (TTS/TTI modality endpoints)
	configOmniTemplateNameSuffix = "config-llm-omni-template"
	// Disaggregated prefill/decode templates
	configDecodeTemplateNameSuffix  = "config-llm-decode-template"
	configPrefillTemplateNameSuffix = "config-llm-prefill-template"
	// Pipeline parallel worker configurations
	configDecodeWorkerPipelineParallelNameSuffix  = "config-llm-decode-worker-pipeline-parallel"
	configWorkerPipelineParallelNameSuffix        = "config-llm-worker-pipeline-parallel"
	configPrefillWorkerPipelineParallelNameSuffix = "config-llm-prefill-worker-pipeline-parallel"
	// Data parallel worker configurations
	configWorkerDataParallelNameSuffix                 = "config-llm-worker-data-parallel"
	configDecodeWorkerDataParallelNameSuffix           = "config-llm-decode-worker-data-parallel"
	configPrefillWorkerDataParallelNameSuffix          = "config-llm-prefill-worker-data-parallel"
	configDecodeWorkerDataParallelMultiPortNameSuffix  = "config-llm-decode-worker-data-parallel-multi-port"
	configPrefillWorkerDataParallelMultiPortNameSuffix = "config-llm-prefill-worker-data-parallel-multi-port"
	// Router and scheduler configurations
	configRouterSchedulerNameSuffix                   = "config-llm-scheduler"
	configRouterSchedulerDefaultEPPConfigNameSuffix   = "config-llm-scheduler-eppconfig-default"    // default EPPConfig
	configRouterSchedulerDefaultPDEPPConfigNameSuffix = "config-llm-scheduler-eppconfig-default-pd" // default EPPConfig for P/D
	configRouterSchedulerModalityEPPConfigNameSuffix  = "config-llm-scheduler-eppconfig-modality"   // load-only EPPConfig for omni TTS/TTI
	configRouterSchedulerEmbeddingEPPConfigNameSuffix = "config-llm-scheduler-eppconfig-embedding"  // load-only EPPConfig for embedding models
	configRouterRouteNameSuffix                       = "config-llm-router-route"
	configTokenizerNameSuffix                         = "config-llm-tokenizer" // #nosec G101
	// Opt-in embedding overlay, selected through spec.baseRefs
	configEmbeddingNameSuffix = "config-llm-embedding"
	// Tracing configurations
	configTracingNameSuffix = "config-llm-tracing"
)

var (
	configPrefix                                = constants.GetEnvOrDefault("LLM_INFERENCE_SERVICE_CONFIG_PREFIX", "kserve-")
	configTemplateName                          = configPrefix + configTemplateNameSuffix
	configSGLangTemplateName                    = configPrefix + configSGLangTemplateNameSuffix
	configOmniTemplateName                      = configPrefix + configOmniTemplateNameSuffix
	configDecodeTemplateName                    = configPrefix + configDecodeTemplateNameSuffix
	configDecodeWorkerPipelineParallelName      = configPrefix + configDecodeWorkerPipelineParallelNameSuffix
	configWorkerPipelineParallelName            = configPrefix + configWorkerPipelineParallelNameSuffix
	configWorkerDataParallelName                = configPrefix + configWorkerDataParallelNameSuffix
	configDecodeWorkerDataParallelName          = configPrefix + configDecodeWorkerDataParallelNameSuffix
	configPrefillTemplateName                   = configPrefix + configPrefillTemplateNameSuffix
	configPrefillWorkerPipelineParallelName     = configPrefix + configPrefillWorkerPipelineParallelNameSuffix
	configPrefillWorkerDataParallelName         = configPrefix + configPrefillWorkerDataParallelNameSuffix
	configRouterSchedulerName                   = configPrefix + configRouterSchedulerNameSuffix
	configRouterSchedulerDefaultEPPConfigName   = configPrefix + configRouterSchedulerDefaultEPPConfigNameSuffix
	configRouterSchedulerDefaultPDEPPConfigName = configPrefix + configRouterSchedulerDefaultPDEPPConfigNameSuffix
	configRouterSchedulerModalityEPPConfigName  = configPrefix + configRouterSchedulerModalityEPPConfigNameSuffix
	configRouterSchedulerEmbeddingEPPConfigName = configPrefix + configRouterSchedulerEmbeddingEPPConfigNameSuffix
	configRouterRouteName                       = configPrefix + configRouterRouteNameSuffix
	configTokenizerName                         = configPrefix + configTokenizerNameSuffix
	configEmbeddingName                         = configPrefix + configEmbeddingNameSuffix
	configTracingName                           = configPrefix + configTracingNameSuffix
)

// FIXME move those presets to well-known when they're finally known :)
var _ = sets.New[string](
	configPrefillWorkerPipelineParallelName,
	configDecodeWorkerPipelineParallelName,
	configWorkerPipelineParallelName,
)

// WellKnownDefaultConfigs contains the set of default configuration templates
// that are automatically applied based on the LLM service deployment pattern
var WellKnownDefaultConfigs = sets.New[string](
	configTemplateName,
	configSGLangTemplateName,
	configOmniTemplateName,
	configDecodeTemplateName,
	configWorkerDataParallelName,
	configDecodeWorkerDataParallelName,
	configPrefillTemplateName,
	configPrefillWorkerDataParallelName,
	configRouterSchedulerName,
	configRouterSchedulerDefaultEPPConfigName,
	configRouterSchedulerDefaultPDEPPConfigName,
	configRouterSchedulerModalityEPPConfigName,
	configRouterSchedulerEmbeddingEPPConfigName,
	configRouterRouteName,
	configTokenizerName,
	configTracingName,
)

// WellKnownBaseRefConfigs are shipped presets selected only through baseRefs.
// They must not enter WellKnownDefaultConfigs: existing services should neither
// adopt nor implicitly pin them during a controller upgrade.
var WellKnownBaseRefConfigs = sets.New[string](
	configPrefix+configDecodeWorkerDataParallelMultiPortNameSuffix,
	configPrefix+configPrefillWorkerDataParallelMultiPortNameSuffix,
	configEmbeddingName,
)

const (
	precisePrefixCacheScorerName = "precise-prefix-cache-scorer"

	// vLLM serves embedding models through its pooling runner.
	poolingRunnerFlag  = "--runner"
	poolingRunnerValue = "pooling"
)

const (
	// MergeAppendFieldsAnnotation opts an LLMInferenceServiceConfig out of the
	// default atomic list replacement for the fields it lists: values are
	// appended to the merged result instead. The entries use the Kustomize
	// field-path syntax from #5685, which generalizes this mechanism to more
	// fields; only appendRouteRulesFieldPath is honored here.
	MergeAppendFieldsAnnotation = "serving.kserve.io/merge-append-fields"
	appendRouteRulesFieldPath   = "router.route.http.spec.rules"
)

// appendFieldsDeclared reports whether the config opts the given field into
// append semantics through MergeAppendFieldsAnnotation. Entries naming other
// fields are ignored, so configs written for the general mechanism (#5685)
// keep working once that lands.
func appendFieldsDeclared(cfg *v1alpha2.LLMInferenceServiceConfig, logger logr.Logger, field string) bool {
	raw, ok := cfg.Annotations[MergeAppendFieldsAnnotation]
	if !ok {
		return false
	}
	declared := false
	for _, entry := range strings.Split(raw, "\n") {
		entry = strings.TrimSpace(entry)
		switch {
		case entry == field:
			declared = true
		case entry != "":
			logger.Info("Ignoring unsupported merge-append-fields entry",
				"config", cfg.Namespace+"/"+cfg.Name, "entry", entry, "supported", appendRouteRulesFieldPath)
		}
	}
	return declared
}

// routerPresetMinVersion is the minimum llm-d-router version that supports
// both the preset-based EPPConfig plugins and the llm-d.ai/v1 API. Services
// running older router images fall back to the hardcoded schedulerConfigText().
var routerPresetMinVersion = semver.New("1.0.0")

var useVersionedConfig, _ = strconv.ParseBool(constants.GetEnvOrDefault("LLM_INFERENCE_SERVICE_VERSIONED_CONFIG", "true"))

// SGLangServingRuntimeName is the well-known ClusterServingRuntime name shipped
// with KServe that supplies the SGLang container image. When spec.runtime is
// set to this name, the controller selects the SGLang infrastructure template
// (kserve-config-sglang-template).
//
// TODO: Longer term we want to make kserve-config-llm-template engine-agnostic
// (no image, aligned probes / volumes / security context across engines) so
// that the ServingRuntime alone drives engine selection. At that point this
// name-based mapping and kserve-config-sglang-template can be removed.
const SGLangServingRuntimeName = "kserve-llm-sglang"

// OmniServingRuntimeName is the well-known ClusterServingRuntime name shipped
// with KServe that identifies the vLLM-Omni engine. When spec.runtime is set
// to this name, the controller layers the omni overlay config
// (kserve-config-llm-omni-template) on top of the base vLLM template, appends
// --omni to the workload args, and selects the modality EPP preset instead of
// the text prefix-cache chain, which has no TokenizedRequest for audio/image
// inputs.
const OmniServingRuntimeName = "kserve-llm-omni"

// isOmniRuntime reports whether the service targets the vLLM-Omni runtime.
func isOmniRuntime(runtime *string) bool {
	return runtime != nil && *runtime == OmniServingRuntimeName
}

// isVLLMRuntime reports whether the service runs the vLLM single-node stack:
// no runtime named, or a runtime other than the well-known SGLang and Omni
// ClusterServingRuntimes.
func isVLLMRuntime(runtime *string) bool {
	return runtime == nil || (*runtime != SGLangServingRuntimeName && *runtime != OmniServingRuntimeName)
}

// embeddingSelected reports whether the service opts into the embedding preset
// through spec.baseRefs.
func embeddingSelected(spec v1alpha2.LLMInferenceServiceSpec) bool {
	return slices.ContainsFunc(spec.BaseRefs, func(ref corev1.LocalObjectReference) bool {
		return ref.Name == configEmbeddingName
	})
}

// selectSingleNodeTemplateNames returns the well-known config template names
// for a single-node Non-P/D deployment based on the requested runtime, in
// merge order (lowest precedence first). When runtime points at the
// well-known SGLang ServingRuntime, the SGLang-specific infrastructure
// template is used; for the omni runtime the omni overlay is layered on top
// of the base vLLM template so only the omni-specific diff (image, probes,
// security context) lives in its own config; otherwise the default vLLM
// template alone.
func selectSingleNodeTemplateNames(runtime *string) []string {
	if isOmniRuntime(runtime) {
		return []string{configTemplateName, configOmniTemplateName}
	}
	if runtime != nil && *runtime == SGLangServingRuntimeName {
		return []string{configSGLangTemplateName}
	}
	return []string{configTemplateName}
}

// omniRuntimeArg is the vLLM-Omni flag the controller appends to the workload's
// main container args when spec.runtime selects the omni runtime. The base vLLM
// template forwards container args to `vllm serve` (the "--" convention), so
// the flag rides along without the omni overlay forking the template command.
const omniRuntimeArg = "--omni"

// injectOmniRuntimeArgs prepends the vLLM-Omni flag to the single-node
// workload's main container args for omni services. It runs after the merge so
// a user's own container args cannot drop the flag, and it is idempotent so
// re-renders leave the args untouched.
func injectOmniRuntimeArgs(cfg *v1alpha2.LLMInferenceServiceConfig, omni bool) {
	if !omni || cfg.Spec.Template == nil {
		return
	}
	c := utils.GetContainerWithName(cfg.Spec.Template, mainContainerName)
	if c == nil || slices.Contains(c.Args, omniRuntimeArg) {
		return
	}
	c.Args = append([]string{omniRuntimeArg}, c.Args...)
}

// injectEmbeddingRunnerArgs prepends vLLM's pooling runner to the main
// container args for embedding services. It runs after the merge so a user's
// own args cannot drop the flag, and it is idempotent so re-renders leave the
// args untouched. Prepending leaves user args later on the command line, so
// an explicit --runner in the service spec still wins.
func injectEmbeddingRunnerArgs(cfg *v1alpha2.LLMInferenceServiceConfig, embedding bool) {
	if !embedding || cfg.Spec.Template == nil {
		return
	}
	c := utils.GetContainerWithName(cfg.Spec.Template, mainContainerName)
	if c == nil || slices.Contains(c.Args, poolingRunnerValue) {
		return
	}
	c.Args = append([]string{poolingRunnerFlag, poolingRunnerValue}, c.Args...)
}

// CombineOption is a functional option for combineBaseRefsConfig
type CombineOption func(*combineOptions)

type combineOptions struct {
	skipClearSchedulerConfigRef bool
}

// presetAnnotationPrefix marks annotations a config contributes to the controller
// rather than to the rendered spec. They are collected while configs are merged
// and never reach a pod.
//
// Only configs KServe ships are read; one on a user's config is logged and
// ignored, so an internal detail does not become an API that cannot be
// withdrawn.
const presetAnnotationPrefix = "internal." + constants.KServeAPIGroupName + "/"

// CombinedConfig holds the output of combineBaseRefsConfig.
type CombinedConfig struct {
	// Config is the merged LLMInferenceServiceConfig.
	Config *v1alpha2.LLMInferenceServiceConfig
	// AppliedConfigRefs is the ordered list of configs that were applied, tagged by source.
	// May be incomplete when returned alongside a non-nil error.
	AppliedConfigRefs []v1alpha2.AppliedConfigRef
	// ResolvedSchedulerConfigMap identifies the ConfigMap resolved from the
	// scheduler's Config.Ref. Nil when no ConfigMap was referenced.
	ResolvedSchedulerConfigMap *types.NamespacedName
}

type routingSidecarArgsError struct{ error }

// routerVersionSupportsPreset reports whether the scheduler config's declared
// llm-d-router version (app.kubernetes.io/version annotation) is >=
// routerPresetMinVersion. Returns false when the annotation is absent or
// unparseable, so the caller falls back to the hardcoded schedulerConfigText().
func routerVersionSupportsPreset(ctx context.Context, cfg *v1alpha2.LLMInferenceServiceConfig) bool {
	if cfg.Spec.Router == nil || cfg.Spec.Router.Scheduler == nil {
		return false
	}
	versionStr, ok := cfg.Spec.Router.Scheduler.Annotations["app.kubernetes.io/version"]
	if !ok || versionStr == "" {
		return false
	}
	supportsPreset, err := versionAtLeast(versionStr, routerPresetMinVersion.String())
	if err != nil {
		log.FromContext(ctx).Error(err, "Failed to parse llm-d-router version from scheduler config", "version", versionStr)
		return false
	}
	return supportsPreset
}

// validateRoutingSidecarArgs rejects P/D sidecar commands incompatible with
// the required minimum llm-d-router version. The scheduler version annotation
// applies to both the endpoint-picker and routing-sidecar images.
// Legacy --pool-group values are not rejected here; migrateLegacyPoolGroup
// rewrites them after base-config reconciliation.
func validateRoutingSidecarArgs(spec *v1alpha2.LLMInferenceServiceSpec) error {
	if spec == nil || spec.Prefill == nil || spec.Router == nil || spec.Router.Scheduler == nil {
		return nil
	}

	minVersion := "1.0.0"
	routerIsV1, _ := versionAtLeast(
		spec.Router.Scheduler.Annotations["app.kubernetes.io/version"], minVersion,
	)
	if !routerIsV1 {
		return nil
	}

	for _, workload := range []struct {
		field string
		pod   *corev1.PodSpec
	}{
		{"spec.template", spec.Template},
		{"spec.worker", spec.Worker},
	} {
		sidecar := routingSidecar(workload.pod)
		if sidecar == nil {
			continue
		}
		args := slices.Concat(sidecar.Command, sidecar.Args)
		var actions []string
		if _, found := flagValue(args, "--vllm-port"); found {
			actions = append(actions, "replace --vllm-port with --model-server-port and use llm-d-router-disagg-sidecar v1.0.0 or newer")
		}
		if len(actions) > 0 {
			return &routingSidecarArgsError{fmt.Errorf(
				"%s llm-d-routing-sidecar command is incompatible with llm-d-router v%s+: %s; update the LLMInferenceService spec or its referenced LLMInferenceServiceConfig",
				workload.field, minVersion, strings.Join(actions, " and "),
			)}
		}
	}
	return nil
}

func flagValue(args []string, name string) (string, bool) {
	for i, arg := range args {
		if arg == name && i+1 < len(args) {
			return args[i+1], true
		}
		if value, found := strings.CutPrefix(arg, name+"="); found {
			return value, true
		}
	}
	return "", false
}

func versionAtLeast(version, minimum string) (bool, error) {
	versionValue, err := semver.NewVersion(version)
	if err != nil {
		return false, err
	}

	minimumVersion := semver.New(minimum)
	return versionValue.Compare(*minimumVersion) >= 0, nil
}

// hasSchedulerEPPConfig reports whether a spec already supplies an EPPConfig for
// the scheduler, either inline via .router.scheduler.config or as a
// --config-text/--config-file flag on the "main" container. Such a config is
// user-owned, so no preset is injected on top of it.
func hasSchedulerEPPConfig(spec v1alpha2.LLMInferenceServiceSpec) bool {
	if spec.Router == nil || spec.Router.Scheduler == nil {
		return false
	}
	return spec.Router.Scheduler.Config != nil || hasMainContainerConfigFlag(spec)
}

// hasMainContainerConfigFlag reports whether the scheduler's "main" container
// already carries a config flag (--config-text/--config-file). If so, the user
// supplies the EPPConfig and we skip injecting a default llmisvcconfig preset.
func hasMainContainerConfigFlag(spec v1alpha2.LLMInferenceServiceSpec) bool {
	if spec.Router == nil || spec.Router.Scheduler == nil || spec.Router.Scheduler.Template == nil {
		return false
	}
	return configFlagFromContainers(spec.Router.Scheduler.Template.Containers) != nil
}

// injectLoRAAffinityScorer adds lora-affinity-scorer to the scheduler config
// so requests go to pods that already have the adapter loaded. Skips if this plugin already present.
func injectLoRAAffinityScorer(cfg *v1alpha2.LLMInferenceServiceConfig) error {
	if cfg.Spec.Router == nil || cfg.Spec.Router.Scheduler == nil ||
		cfg.Spec.Router.Scheduler.Config == nil || cfg.Spec.Router.Scheduler.Config.Inline == nil {
		return nil
	}

	epp := map[string]interface{}{}
	if err := yaml.Unmarshal(cfg.Spec.Router.Scheduler.Config.Inline.Raw, &epp); err != nil {
		return fmt.Errorf("failed to parse scheduler config for LoRA injection: %w", err)
	}

	// Append the scorer to the plugins list, skip if already there.
	plugins, _ := epp["plugins"].([]interface{})
	for _, p := range plugins {
		if m, ok := p.(map[string]interface{}); ok {
			if t, _ := m["type"].(string); t == loraAffinityScorerPlugin {
				return nil
			}
		}
	}
	epp["plugins"] = append(plugins, map[string]interface{}{"type": loraAffinityScorerPlugin})

	// Add lora-affinity-scorer with weight 4 into each scheduling profile's plugins.
	profiles, _ := epp["schedulingProfiles"].([]interface{})
	for _, pr := range profiles {
		profile, ok := pr.(map[string]interface{})
		if !ok {
			continue
		}
		entries, _ := profile["plugins"].([]interface{})
		profile["plugins"] = append(entries,
			map[string]interface{}{"pluginRef": loraAffinityScorerPlugin, "weight": int64(4)})
	}

	raw, err := json.Marshal(epp)
	if err != nil {
		return fmt.Errorf("failed to marshal scheduler config after lora-affinity-scorer injection: %w", err)
	}
	cfg.Spec.Router.Scheduler.Config.Inline = &runtime.RawExtension{Raw: raw}
	return nil
}

// conditionMessage renders err for a status condition, dropping the "terminal
// error: " that controller-runtime prepends. That prefix describes whether the
// controller will requeue, which is not something a user can act on.
func conditionMessage(err error) string {
	// Defensive: nothing on this path returns a terminal error today, since
	// reconcileBaseRefs classifies them. Kept so a future one cannot leak the
	// prefix into a message a user reads.
	//
	// The marker can sit at any depth and unwrapping to reach it would discard the
	// context wrapped around it, so the terminal layer is located and only its own
	// rendering is swapped for its cause's - replacing the first "terminal error: "
	// anywhere in the message would also hit one that came from the spec.
	for e := err; e != nil; e = errors.Unwrap(e) {
		if !errors.Is(e, reconcile.TerminalError(nil)) {
			break
		}
		inner := errors.Unwrap(e)
		if inner == nil {
			break
		}
		if errors.Is(inner, reconcile.TerminalError(nil)) {
			continue
		}
		return strings.Replace(err.Error(), e.Error(), inner.Error(), 1)
	}
	return err.Error()
}

// reconcileBaseRefs resolves and merges the referenced configs, then checks the
// merged spec by dry-running it against the API server.
//
// A missing config, an unservable merged spec, or a spec the API server rejects
// returns reconcile.TerminalError: each is a pure function of the spec and its
// referenced configs, so retrying fixes none of them and the controller waits for a
// watch event on either instead. Any other error is returned as-is and requeued with
// backoff.
func (r *LLMISVCReconciler) reconcileBaseRefs(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, config *Config) (*v1alpha2.LLMInferenceServiceConfig, error) {
	// Combine base configurations with service-specific overrides
	// This includes default configs based on deployment pattern (single node, multi-node, etc.)
	result, err := r.combineBaseRefsConfig(ctx, llmSvc, config)
	if err != nil {
		if utils.GetForceStopRuntime(llmSvc) {
			llmSvc.MarkPresetsCombinedNotReady("Stopped", "Service is stopped with warning: %v", err.Error())

			return &v1alpha2.LLMInferenceServiceConfig{
				Spec: *llmSvc.Spec.DeepCopy(),
			}, nil
		}

		llmSvc.Status.AppliedConfigRefs = nil

		// Both are raised inside combineBaseRefsConfig but classified here, because that
		// function also runs in the watch mapping handlers: an unrelated Gateway or
		// ConfigMap change would otherwise mark the condition and fire the event for a
		// service nothing is reconciling.
		var cfgNotFound *configNotFoundError
		if errors.As(err, &cfgNotFound) {
			llmSvc.MarkPresetsCombinedNotReady("ConfigNotFound", "%s", cfgNotFound.Error())
			return nil, reconcile.TerminalError(cfgNotFound)
		}

		var collision *loRAMountPathCollisionError
		if errors.As(err, &collision) {
			r.Eventf(llmSvc, corev1.EventTypeWarning, "LoRAMountPathCollision", "%s", collision.Error())
			llmSvc.MarkPresetsCombinedNotReady("LoRAMountPathCollision", "%s", collision.Error())
			return nil, reconcile.TerminalError(collision)
		}

		var slotConflict *kvTransferSlotError
		if errors.As(err, &slotConflict) {
			r.Eventf(llmSvc, corev1.EventTypeWarning, "KVTransferSlotConflict", "%s", slotConflict.Error())
			llmSvc.MarkPresetsCombinedNotReady("KVTransferSlotConflict", "%s", slotConflict.Error())
			return nil, reconcile.TerminalError(slotConflict)
		}

		var dpRouting *dataParallelRoutingError
		if errors.As(err, &dpRouting) {
			llmSvc.MarkPresetsCombinedNotReady("DataParallelRoutingInvalid", "%s", dpRouting.Error())
			return nil, reconcile.TerminalError(dpRouting)
		}

		var sidecarArgs *routingSidecarArgsError
		if errors.As(err, &sidecarArgs) {
			r.Eventf(llmSvc, corev1.EventTypeWarning, "RoutingSidecarArgsInvalid", "%s", sidecarArgs.Error())
			llmSvc.MarkPresetsCombinedNotReady("RoutingSidecarArgsInvalid", "%s", sidecarArgs.Error())
			return nil, reconcile.TerminalError(sidecarArgs)
		}

		llmSvc.MarkPresetsCombinedNotReady("CombineBaseError", "%s", conditionMessage(err))
		return nil, fmt.Errorf("failed to combine base-configurations: %w", err)
	}

	// The LLMInferenceServiceConfig CRD's OpenAPI constraints are relaxed
	// to allow Go templating. Validate the rendered spec through the
	// LLMInferenceService CRD's full admission chain: OpenAPI/CEL schema
	// rules and KServe's validating webhook.
	validationSpec := *result.Config.Spec.DeepCopy()
	normalizeRawExtensionsToJSON(&validationSpec)
	validationService := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: kmeta.ChildName(llmSvc.Name, "-validation-"),
			Namespace:    llmSvc.GetNamespace(),
		},
		Spec: validationSpec,
	}
	if (llmSvc.Spec.Scaling != nil && llmSvc.Spec.Scaling.WVA != nil) ||
		(llmSvc.Spec.Prefill != nil && llmSvc.Spec.Prefill.Scaling != nil && llmSvc.Spec.Prefill.Scaling.WVA != nil) {
		// A synthetic CREATE would reject retained WVA as new adoption and
		// prevent upgrade cleanup. Dry-run an UPDATE of the existing service
		// instead: admission still rejects WVA additions or mutations, and
		// the rendered spec is validated without changing the stored resource.
		validationService.ObjectMeta = *llmSvc.ObjectMeta.DeepCopy()
		err = r.Update(ctx, validationService, client.DryRunAll)
	} else {
		err = r.Create(ctx, validationService, client.DryRunAll)
	}
	if err != nil {
		if utils.GetForceStopRuntime(llmSvc) {
			llmSvc.MarkPresetsCombinedNotReady("Stopped", "Service is stopped with warning: %v", err.Error())

			return &v1alpha2.LLMInferenceServiceConfig{
				Spec: *llmSvc.Spec.DeepCopy(),
			}, nil
		}

		llmSvc.Status.AppliedConfigRefs = result.AppliedConfigRefs

		// Anything other than Invalid means the spec was never checked: the API server
		// timed out, the webhook was unreachable, RBAC was revoked. Nothing about the
		// service changed, so no watch event will fire when it recovers - requeue
		// instead. Unknown, not False: the service may still be serving.
		if !apierrors.IsInvalid(err) {
			llmSvc.MarkPresetsCombinedUnknown("ValidationUnavailable", "%s",
				renderedConfigConditionMessage(err, result.AppliedConfigRefs))

			return nil, fmt.Errorf("failed to dry-run validate rendered config: %w", err)
		}

		llmSvc.MarkPresetsCombinedNotReady("InvalidRenderedConfig", "%s",
			renderedConfigConditionMessage(err, result.AppliedConfigRefs))

		return nil, reconcile.TerminalError(fmt.Errorf("rendered config rejected: %w", err))
	}

	llmSvc.Status.AppliedConfigRefs = result.AppliedConfigRefs
	llmSvc.MarkPresetsCombinedReady()

	return result.Config, nil
}

// normalizeRawExtensionsToJSON converts YAML-encoded RawExtension fields to
// JSON so the spec can be sent to the apiserver (which expects JSON in
// RawExtension.Raw). This is needed because scheduler Config.Ref resolution
// stores the ConfigMap value as-is (which may be YAML).
func normalizeRawExtensionsToJSON(spec *v1alpha2.LLMInferenceServiceSpec) {
	if spec.Router == nil || spec.Router.Scheduler == nil ||
		spec.Router.Scheduler.Config == nil || spec.Router.Scheduler.Config.Inline == nil {
		return
	}
	raw := spec.Router.Scheduler.Config.Inline.Raw
	if len(raw) > 0 && raw[0] != '{' {
		if jsonBytes, err := yaml.YAMLToJSON(raw); err == nil {
			spec.Router.Scheduler.Config.Inline.Raw = jsonBytes
		}
	}
}

func renderedConfigConditionMessage(err error, refs []v1alpha2.AppliedConfigRef) string {
	refNames := make([]string, 0, len(refs))
	for _, ref := range refs {
		refNames = append(refNames, fmt.Sprintf("%s:%s/%s", ref.Source, ref.Namespace, ref.Name))
	}

	return fmt.Sprintf("dry-run validation failed after merging configs [%s]: %s",
		strings.Join(refNames, ", "), validationDetail(err))
}

// validationDetail lists the rejected fields from a validation error. The full
// error text is only a fallback: it starts with the name of the throwaway object
// the dry-run creates, which the user never wrote and cannot look up.
func validationDetail(err error) string {
	var statusErr apierrors.APIStatus
	if !errors.As(err, &statusErr) {
		return err.Error()
	}

	details := statusErr.Status().Details
	if details == nil || len(details.Causes) == 0 {
		return err.Error()
	}

	msgs := make([]string, 0, len(details.Causes))
	for _, cause := range details.Causes {
		if cause.Field == "" {
			msgs = append(msgs, cause.Message)
			continue
		}
		msgs = append(msgs, fmt.Sprintf("%s: %s", cause.Field, cause.Message))
	}

	return strings.Join(msgs, "; ")
}

// configRef is one config to merge, carrying who asked for it. Provenance is
// recorded where the ref is created rather than recovered from its position
// afterwards: a ref appended on the wrong side of a boundary would silently
// promote a user's config to a preset, and presets are trusted with reserved
// annotations and with owning the sizes the controller computes.
type configRef struct {
	corev1.LocalObjectReference
	source v1alpha2.AppliedConfigSource
	// fromBaseRefs is true for the refs copied from spec.baseRefs; only those
	// contribute additive route rules. It is carried at creation time because
	// a baseRef can shadow a well-known name and fetch the same object.
	fromBaseRefs bool
}

// presetRef is a config KServe selected for this service.
func presetRef(name string) configRef {
	return configRef{
		LocalObjectReference: corev1.LocalObjectReference{Name: name},
		source:               v1alpha2.AppliedConfigSourcePreset,
	}
}

// userRef is a config the service asked for through spec.baseRefs.
func userRef(ref corev1.LocalObjectReference) configRef {
	return configRef{LocalObjectReference: ref, source: v1alpha2.AppliedConfigSourceUserRef}
}

// combineBaseRefsConfig applies well-known config overlays to inject default values for various components, when some components are
// enabled. These LLMInferenceServiceConfig resources must exist in either resource namespace (prioritized) or
// SystemNamespace (e.g. `kserve`).
// It determines which deployment pattern is being used (single node, multi-node, disaggregated) and applies appropriate defaults.
func (r *LLMISVCReconciler) combineBaseRefsConfig(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, reconcilerConfig *Config) (*CombinedConfig, error) {
	logger := log.FromContext(ctx).WithName("combineBaseRefsConfig")

	wr := &WellKnownConfigResolver{}
	wr.Attach(llmSvc)

	dpConfigs := dataParallelConfigSelection{}
	baseRefPresets := sets.New[string]()
	baseRefSpecs := make([]v1alpha2.LLMInferenceServiceSpec, 0, len(llmSvc.Spec.BaseRefs))
	for _, ref := range llmSvc.Spec.BaseRefs {
		cfg, err := r.getConfig(ctx, llmSvc, ref.Name)
		if err != nil {
			return nil, err
		}
		if cfg != nil {
			if err := dpConfigs.add(cfg); err != nil {
				return nil, &dataParallelRoutingError{err}
			}
			if cfg.Annotations[configReplacesPresetAnnotation] != "" {
				baseRefPresets.Insert(ref.Name)
			}
			baseRefSpecs = append(baseRefSpecs, cfg.Spec)
		}
	}

	// Applied with baseRefs last, so a config that supplies a field replaces the
	// service's own. That order is what the model name copy-back below relies on:
	// webhook defaulting always leaves one set on the service, so a config that
	// supplies one could not otherwise take effect. The spec that gets applied
	// merges the other way round, with the service last.
	resolvedSpec, err := MergeSpecs(ctx, append([]v1alpha2.LLMInferenceServiceSpec{*llmSvc.Spec.DeepCopy()}, baseRefSpecs...)...)
	if err != nil {
		return nil, fmt.Errorf("failed to merge specs: %w", err)
	}

	if resolvedSpec.Model.Name != nil {
		// If original model name was defaulted check if it was not substituted by baseRef
		llmSvc.Spec.Model.Name = resolvedSpec.Model.Name
	}

	logger.V(2).Info("Resolved spec", "spec", resolvedSpec)

	refs := make([]configRef, 0, len(llmSvc.Spec.BaseRefs))

	// Check if user provided a customized config in llmisvc then inject EPPConfig accordingly
	// we only mutate configs we generated.
	injectDefaultSchedulerConfig := resolvedSpec.Router != nil &&
		resolvedSpec.Router.Scheduler != nil &&
		!hasSchedulerEPPConfig(resolvedSpec)

	// The embedding preset requires the vLLM runtime: SGLang has no pooling
	// runner, and the omni runtime already fails the route-rule cap with the
	// preset's two additions.
	if embeddingSelected(resolvedSpec) && !isVLLMRuntime(resolvedSpec.Runtime) {
		return nil, fmt.Errorf("%s requires the vLLM runtime, but the service runs %q",
			configEmbeddingName, ptr.Deref(resolvedSpec.Runtime, ""))
	}

	if resolvedSpec.Router != nil && resolvedSpec.Router.Scheduler != nil && !resolvedSpec.Router.Scheduler.Pool.HasRef() {
		// Set router pod deployment
		schedulerConfigName := wr.Resolve(llmSvc, configRouterSchedulerName)
		refs = append(refs, presetRef(schedulerConfigName))

		if injectDefaultSchedulerConfig {
			schedulerCfg, err := r.getConfig(ctx, llmSvc, schedulerConfigName)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve scheduler config %q: %w", schedulerConfigName, err)
			}

			// resolvedSpec covers .spec plus the user's baseRefs only - the
			// well-known scheduler config is merged further down, so an EPPConfig
			// supplied there (by an admin customizing the preset) is invisible to
			// the check above. It is still user-owned: injecting on top of it would
			// make preserveSchedulerConfig append a second --config-text and
			// silently shadow it.
			if hasSchedulerEPPConfig(schedulerCfg.Spec) {
				injectDefaultSchedulerConfig = false
			}

			// Select the default EndpointPickerConfig from the llmisvcconfig presets.
			// The presets require llm-d-router image version >= routerPresetMinVersion.
			// Older images fall back to the hardcoded schedulerConfigText().
			// The final merge applies the service after baseRefs, so its
			// scheduler version wins over both baseRefs and the well-known config.
			versionCfg := schedulerCfg
			if resolvedSpec.Router.Scheduler.Annotations["app.kubernetes.io/version"] != "" {
				versionCfg = &v1alpha2.LLMInferenceServiceConfig{Spec: resolvedSpec}
			}
			if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil &&
				llmSvc.Spec.Router.Scheduler.Annotations["app.kubernetes.io/version"] != "" {
				versionCfg = &v1alpha2.LLMInferenceServiceConfig{Spec: llmSvc.Spec}
			}
			if injectDefaultSchedulerConfig && routerVersionSupportsPreset(ctx, versionCfg) {
				switch {
				case isOmniRuntime(resolvedSpec.Runtime):
					// Omni TTS/TTI: load-only profile. The text prefix-cache
					// chain has no TokenizedRequest for audio/image inputs.
					refs = append(refs, presetRef(wr.Resolve(llmSvc, configRouterSchedulerModalityEPPConfigName)))
				case resolvedSpec.Prefill != nil: // P/D disagg.
					refs = append(refs, presetRef(wr.Resolve(llmSvc, configRouterSchedulerDefaultPDEPPConfigName)))
				case embeddingSelected(resolvedSpec): // Embedding: load-only profile.
					refs = append(refs, presetRef(wr.Resolve(llmSvc, configRouterSchedulerEmbeddingEPPConfigName)))
				default:
					refs = append(refs, presetRef(wr.Resolve(llmSvc, configRouterSchedulerDefaultEPPConfigName)))
				}
			}
		}
	}

	if resolvedSpec.Router != nil && resolvedSpec.Router.Scheduler != nil && isTokenizerEnabled(resolvedSpec) {
		refs = append(refs, presetRef(wr.Resolve(llmSvc, configTokenizerName)))
	}
	if resolvedSpec.Router != nil && resolvedSpec.Router.Route != nil && !resolvedSpec.Router.Route.HTTP.HasRefs() {
		// For the HTTP route configuration we don't use versioned defaults since this configuration depends on the
		// GW API provider version.
		refs = append(refs, presetRef(configRouterRouteName))
	}
	// Inject tracing default configs when tracing is enabled (field is non-nil)
	if resolvedSpec.Tracing != nil {
		refs = append(refs, presetRef(wr.Resolve(llmSvc, configTracingName)))
	}

	if resolvedSpec.Prefill != nil { // P/D
		// Prefill
		switch {
		case resolvedSpec.Prefill.Worker == nil:
			// single-node prefill
			refs = append(refs, presetRef(wr.Resolve(llmSvc, configPrefillTemplateName)))
		case resolvedSpec.Prefill.Worker != nil && resolvedSpec.Prefill.Parallelism.IsDataParallel():
			// multi-node Data Parallel prefill
			if !dpConfigs.prefill {
				refs = append(refs, presetRef(wr.Resolve(llmSvc, configPrefillWorkerDataParallelName)))
			}
		case resolvedSpec.Prefill.Worker != nil && resolvedSpec.Prefill.Parallelism.IsPipelineParallel():
			// multi-node Pipeline Parallel prefill
			refs = append(refs, presetRef(wr.Resolve(llmSvc, configPrefillWorkerPipelineParallelName)))
		}
		// Decode
		switch {
		case resolvedSpec.Worker == nil:
			// single-node decode
			refs = append(refs, presetRef(wr.Resolve(llmSvc, configDecodeTemplateName)))
		case resolvedSpec.Worker != nil && resolvedSpec.Parallelism.IsDataParallel():
			// multi-node Data Parallel decode
			if !dpConfigs.decode {
				refs = append(refs, presetRef(wr.Resolve(llmSvc, configDecodeWorkerDataParallelName)))
			}
		case resolvedSpec.Worker != nil && resolvedSpec.Parallelism.IsPipelineParallel():
			// multi-node Pipeline Parallel decode
			refs = append(refs, presetRef(wr.Resolve(llmSvc, configDecodeWorkerPipelineParallelName)))
		}
	} else { // Non P/D
		switch {
		case resolvedSpec.Worker == nil:
			// single-node -- select template(s) based on runtime
			for _, name := range selectSingleNodeTemplateNames(resolvedSpec.Runtime) {
				refs = append(refs, presetRef(wr.Resolve(llmSvc, name)))
			}
		case resolvedSpec.Worker != nil && resolvedSpec.Parallelism.IsDataParallel():
			// multi-node Data Parallel
			refs = append(refs, presetRef(wr.Resolve(llmSvc, configWorkerDataParallelName)))
		case resolvedSpec.Worker != nil && resolvedSpec.Parallelism.IsPipelineParallel():
			// multi-node Pipeline Parallel
			refs = append(refs, presetRef(wr.Resolve(llmSvc, configWorkerPipelineParallelName)))
		}
	}

	// Append explicit base refs to override well know configs.
	for _, ref := range llmSvc.Spec.BaseRefs {
		// Standalone topology presets keep their sizing policy across renamed
		// release prefixes. Namespace-local copies remain user-owned below.
		var cr configRef
		if baseRefPresets.Has(ref.Name) {
			cr = presetRef(ref.Name)
		} else {
			cr = userRef(ref)
		}
		cr.fromBaseRefs = true
		refs = append(refs, cr)
	}

	specs := make([]v1alpha2.LLMInferenceServiceSpec, 0, len(refs)+1)
	appliedRefs := make([]v1alpha2.AppliedConfigRef, 0, len(refs)+1)

	// Prepend the ServingRuntime/ClusterServingRuntime container spec (if spec.runtime
	// resolves) as the lowest-priority merge layer. This gives operators one place —
	// the runtime resource — to pin the engine image while leaving every downstream
	// layer (well-known configs, user baseRefs, service spec.template) free to
	// override it.
	runtimeSpec, err := r.resolveRuntimeSpec(ctx, llmSvc)
	if err != nil {
		return nil, err
	}
	if runtimeSpec != nil {
		specs = append(specs, *runtimeSpec)
		appliedRefs = append(appliedRefs, v1alpha2.AppliedConfigRef{
			Name:   gwapiv1.ObjectName(*llmSvc.Spec.Runtime),
			Source: v1alpha2.AppliedConfigSourceServingRuntime,
		})
	}

	shmSizing := kvCacheShmSizing{}
	// The service spec is the top merge layer: when it sets route rules it owns
	// the route, and baseRef rules must not be added back on top of it. Custom
	// HTTPRoute refs own the route the same way, whichever layer sets them:
	// they exclude the well-known route preset above, and an inline route spec
	// from a config would collide with them.
	_, serviceOwnsRouteRules := takeRouteRules(&llmSvc.Spec)
	routeRefsOwned := resolvedSpec.Router != nil && resolvedSpec.Router.Route != nil && resolvedSpec.Router.Route.HTTP.HasRefs()
	var routeRuleAdditions []gwapiv1.HTTPRouteRule
	for _, ref := range refs {
		cfg, err := r.getConfig(ctx, llmSvc, ref.Name)
		if err != nil {
			return nil, err
		}
		if cfg != nil {
			mergeSpec := cfg.Spec
			// Route rules replace by default. A config declaring the field in
			// MergeAppendFieldsAnnotation opts into additive composition
			// instead; without the annotation the merge keeps its previous
			// result for every existing service.
			if ref.fromBaseRefs && !serviceOwnsRouteRules && !routeRefsOwned {
				if appendFieldsDeclared(cfg, logger, appendRouteRulesFieldPath) {
					if rules, ok := takeRouteRules(&mergeSpec); ok {
						routeRuleAdditions = append(routeRuleAdditions, rules...)
						mergeSpec = *cfg.Spec.DeepCopy()
						mergeSpec.Router.Route.HTTP.Spec.Rules = nil
					}
				} else if _, replaces := takeRouteRules(&mergeSpec); replaces {
					// The last baseRef wins: a config replacing route rules
					// discards the additions collected from earlier ones.
					routeRuleAdditions = nil
				}
			} else if ref.fromBaseRefs && routeRefsOwned && appendFieldsDeclared(cfg, logger, appendRouteRulesFieldPath) {
				// The service's custom route refs cannot coexist with an
				// inline route spec: drop the config's whole spec. A config
				// may legally carry no route at all, in which case there is
				// nothing to drop.
				if mergeSpec.Router != nil && mergeSpec.Router.Route != nil && mergeSpec.Router.Route.HTTP != nil {
					mergeSpec = *cfg.Spec.DeepCopy()
					mergeSpec.Router.Route.HTTP.Spec = nil
				}
			}
			specs = append(specs, mergeSpec)
			// getConfig prefers the service's namespace, so a copy a user put there
			// answers to a well-known name. Being asked for by KServe is not enough;
			// the object must also be one KServe ships.
			source := ref.source
			if cfg.Namespace != constants.KServeNamespace {
				source = v1alpha2.AppliedConfigSourceUserRef
			}
			policy := kvCacheShmPolicy{userDeclared: source == v1alpha2.AppliedConfigSourceUserRef, declaredBy: ref.Name}
			var reserved map[string]string
			utils.PropagatePrefixedMap(cfg.Annotations, &reserved, presetAnnotationPrefix)
			switch {
			case len(reserved) == 0:
			case source == v1alpha2.AppliedConfigSourceUserRef:
				logger.Info("Ignoring reserved annotations on a user-supplied config",
					"config", ref.Name, "annotations", slices.Sorted(maps.Keys(reserved)))
			default:
				raw := reserved[shmPercentOfCPUAnnotation]
				if percent, ok := parseShmPercentOfCPU(raw); ok {
					policy.percentOfCPU = percent
				} else if raw != "" {
					logger.Info("Ignoring unusable KV cache shared-memory headroom percentage; leaving the declared size alone",
						"config", ref.Name, "annotation", shmPercentOfCPUAnnotation, "value", raw)
				}
			}
			shmSizing.record(cfg, policy)
			appliedRefs = append(appliedRefs, v1alpha2.AppliedConfigRef{
				Name:      gwapiv1.ObjectName(ref.Name),
				Namespace: gwapiv1.Namespace(cfg.Namespace),
				Source:    source,
			})
		}
	}
	shmSizing.record(&v1alpha2.LLMInferenceServiceConfig{Spec: llmSvc.Spec},
		kvCacheShmPolicy{userDeclared: true, declaredBy: "the service spec"})
	spec, err := MergeSpecs(ctx, append(specs, llmSvc.Spec)...)
	if err != nil {
		return nil, fmt.Errorf("failed to merge specs: %w", err)
	}

	llmSvcCfg := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: *llmSvc.ObjectMeta.DeepCopy(),
		Spec:       spec,
	}
	// Validate selected topology counts before evaluating any rank templates.
	if err := dpConfigs.configurePool(llmSvcCfg, resolvedSpec); err != nil {
		return nil, &dataParallelRoutingError{err}
	}
	dpConfigs.configureActivePorts(llmSvcCfg)
	applyRouteRuleAdditions(&llmSvcCfg.Spec, routeRuleAdditions)
	// reconcileBaseRefs dry-runs the merged spec against the CRD, which caps
	// route rules at 16 and the route preset uses all of them. Strip the
	// omni-only rules here so the validated spec is the one that gets
	// rendered; the strip in expectedHTTPRoute is then a no-op.
	if !isOmniRuntime(resolvedSpec.Runtime) &&
		llmSvcCfg.Spec.Router != nil && llmSvcCfg.Spec.Router.Route != nil &&
		llmSvcCfg.Spec.Router.Route.HTTP != nil && llmSvcCfg.Spec.Router.Route.HTTP.Spec != nil {
		llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules = stripModalityRouteRules(llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules)
	}
	var resolvedSchedulerConfigMap *types.NamespacedName

	if llmSvcCfg.Spec.Router != nil &&
		llmSvcCfg.Spec.Router.Scheduler != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Pool != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Pool.Spec != nil &&
		len(llmSvcCfg.Spec.Router.Scheduler.Pool.Spec.Selector.MatchLabels) == 0 {
		selector := GetWorkloadLabelSelector(llmSvc.ObjectMeta, &llmSvcCfg.Spec)

		gieSelector := make(map[igwapi.LabelKey]igwapi.LabelValue, len(selector))
		for k, v := range selector {
			gieSelector[igwapi.LabelKey(k)] = igwapi.LabelValue(v)
		}
		llmSvcCfg.Spec.Router.Scheduler.Pool.Spec.Selector.MatchLabels = gieSelector
	}

	if llmSvcCfg.Spec.Router != nil &&
		llmSvcCfg.Spec.Router.Scheduler != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Template != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Template.ServiceAccountName == "" {
		llmSvcCfg.Spec.Router.Scheduler.Template.ServiceAccountName = kmeta.ChildName(llmSvc.GetName(), "-epp-sa")
	}

	// Render against the merged spec so templates see the values that get applied.
	// Shallow copies suffice: ReplaceVariables only reads the service.
	effectiveSvc := *llmSvc
	effectiveSvc.Spec = llmSvcCfg.Spec

	llmSvcCfg, err = ReplaceVariables(&effectiveSvc, llmSvcCfg, reconcilerConfig)
	if err != nil {
		return &CombinedConfig{Config: llmSvcCfg, AppliedConfigRefs: appliedRefs}, err
	}

	// Publisher path matches are normalized here, before reconcileBaseRefs
	// dry-run validates the rendered config.
	if llmSvcCfg.Spec.Router != nil && llmSvcCfg.Spec.Router.Route != nil && llmSvcCfg.Spec.Router.Route.HTTP.HasSpec() {
		route := llmSvcCfg.Spec.Router.Route.HTTP.Spec
		route.Rules = normalizePublisherPathMatches(route.Rules, &effectiveSvc)
	}

	// Add the lora-affinity-scorer to the scheduler config only when
	// .spec.model.lora.adapters is set and the user did not supply their own
	// scheduler config (via .spec.router.scheduler.config or a config flag in
	// the scheduler template args).
	if injectDefaultSchedulerConfig && resolvedSpec.Model.LoRA != nil && len(resolvedSpec.Model.LoRA.Adapters) > 0 {
		if err := injectLoRAAffinityScorer(llmSvcCfg); err != nil {
			return &CombinedConfig{Config: llmSvcCfg, AppliedConfigRefs: appliedRefs}, err
		}
	}

	if declared := applyKVCacheShmSizing(llmSvcCfg, shmSizing); len(declared) > 0 {
		logger.Info("Shared-memory size is declared in the spec; leaving it as written and not adding the KV cache tier",
			"workloads", declared, "mountPath", sharedMemoryMountPath)
	}

	if err := applyKVCacheCarriers(llmSvcCfg); err != nil {
		return nil, err
	}

	if err := validateRoutingSidecarArgs(&llmSvcCfg.Spec); err != nil {
		return &CombinedConfig{Config: llmSvcCfg, AppliedConfigRefs: appliedRefs}, err
	}

	injectOmniRuntimeArgs(llmSvcCfg, isOmniRuntime(resolvedSpec.Runtime))

	injectEmbeddingRunnerArgs(llmSvcCfg, embeddingSelected(resolvedSpec))

	injectManagedDRAIntoConfig(llmSvc, llmSvcCfg)

	// Update HTTPRoute parentRefs to point to the custom gateway if Gateway.Refs is specified.
	// This ensures the managed HTTPRoute references the correct gateway instead of the default one from presets.
	if llmSvcCfg.Spec.Router != nil &&
		llmSvcCfg.Spec.Router.Route != nil &&
		llmSvcCfg.Spec.Router.Route.HTTP.HasSpec() &&
		llmSvcCfg.Spec.Router.Gateway.HasRefs() {
		llmSvcCfg.Spec.Router.Route.HTTP.Spec.ParentRefs = ToParentRefs(llmSvcCfg.Spec.Router.Gateway.Refs)
	}

	// Point HTTPRoute to a Service if there is no Scheduler or InferencePool, and the HTTPRoute uses the default
	// InferencePool (to handle cases where the HTTPRoute Spec uses a custom BackendRef).
	if llmSvcCfg.Spec.Router != nil &&
		llmSvcCfg.Spec.Router.Route != nil &&
		llmSvcCfg.Spec.Router.Route.HTTP.HasSpec() &&
		llmSvcCfg.Spec.Router.Scheduler == nil {
		for i := range llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules {
			for j := range llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules[i].BackendRefs {
				if isDefaultBackendRef(llmSvc, llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules[i].BackendRefs[j].BackendRef) {
					llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules[i].BackendRefs[j].Group = ptr.To[gwapiv1.Group]("")
					llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules[i].BackendRefs[j].Kind = ptr.To[gwapiv1.Kind]("Service")
					llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules[i].BackendRefs[j].Name = gwapiv1.ObjectName(workloadServiceName(llmSvc))
				}
			}
		}
	}

	// Point HTTPRoute to InferencePool reference if specified.
	if llmSvcCfg.Spec.Router != nil &&
		llmSvcCfg.Spec.Router.Route != nil &&
		llmSvcCfg.Spec.Router.Route.HTTP.HasSpec() &&
		llmSvcCfg.Spec.Router.Scheduler != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Pool.HasRef() {
		for i := range llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules {
			for j := range llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules[i].BackendRefs {
				if isDefaultBackendRef(llmSvc, llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules[i].BackendRefs[j].BackendRef) {
					llmSvcCfg.Spec.Router.Route.HTTP.Spec.Rules[i].BackendRefs[j].Name = gwapiv1.ObjectName(llmSvcCfg.Spec.Router.Scheduler.Pool.Ref.Name)
				}
			}
		}
	}

	// Resolve the external Scheduler configuration.
	if llmSvcCfg.Spec.Router != nil &&
		llmSvcCfg.Spec.Router.Scheduler != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Config != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Config.Ref != nil {
		cmName := llmSvcCfg.Spec.Router.Scheduler.Config.Ref.Name
		cm, err := Get(ctx, r.Client, client.ObjectKey{Namespace: llmSvc.GetNamespace(), Name: cmName}, &corev1.ConfigMap{}, WithGetFallbackAPIServerConfigMap(r.Clientset))
		if err != nil {
			if !apierrors.IsNotFound(err) {
				return &CombinedConfig{Config: llmSvcCfg, AppliedConfigRefs: appliedRefs}, fmt.Errorf("failed to get ConfigMap %s/%s: %w", llmSvc.GetNamespace(), cmName, err)
			}

			if strings.HasPrefix(cmName, "config-scheduler-") {
				cm, err = Get(ctx, r.Client, client.ObjectKey{Namespace: constants.KServeNamespace, Name: cmName}, &corev1.ConfigMap{}, WithGetFallbackAPIServerConfigMap(r.Clientset))
				if err != nil {
					return &CombinedConfig{Config: llmSvcCfg, AppliedConfigRefs: appliedRefs}, fmt.Errorf("failed to get scheduler config %q from namespaces [%q, %q]: %w", cmName, llmSvc.Namespace, constants.KServeNamespace, err)
				}
			}
		}
		if llmSvcCfg.Spec.Router.Scheduler.Config.Ref.Key == "" {
			llmSvcCfg.Spec.Router.Scheduler.Config.Ref.Key = "epp"
		}
		cfg, ok := cm.Data[llmSvcCfg.Spec.Router.Scheduler.Config.Ref.Key]
		if !ok {
			return &CombinedConfig{Config: llmSvcCfg, AppliedConfigRefs: appliedRefs}, fmt.Errorf("ConfigMap %s/%s doesn't have key %q in data",
				cm.GetNamespace(),
				cm.GetName(),
				llmSvcCfg.Spec.Router.Scheduler.Config.Ref.Key,
			)
		}
		resolvedSchedulerConfigMap = &types.NamespacedName{
			Namespace: cm.GetNamespace(),
			Name:      cm.GetName(),
		}
		llmSvcCfg.Spec.Router.Scheduler.Config.Inline = &runtime.RawExtension{Raw: []byte(cfg)}
		// Clear the Ref since it has been resolved to Inline; the two fields are
		// mutually exclusive in a valid LLMInferenceService.
		llmSvcCfg.Spec.Router.Scheduler.Config.Ref = nil

		// If predicted-latency-producer plugin is still in use, emit Event on Warning
		if hasPluginInSpec(llmSvcCfg.Spec, "predicted-latency-producer") {
			r.Eventf(llmSvc, corev1.EventTypeWarning, "LatencyPredictorConfigRef",
				"predicted-latency-producer plugin is deprecated, should be removed to avoid disruptions in the future")
		}
	}

	// The v1 InferencePool CRD requires port when endpointPickerRef.kind is "Service" (or
	// unspecified, which defaults to "Service"). Configs created before GIE v1.2.0
	// omit the port field entirely. Without this default the controller's
	// dry-run update fails the CEL rule: "port is required when kind is 'Service' or
	// unspecified (defaults to 'Service')". We check both Kind=="Service" and Kind==""
	// because the kubebuilder default is only applied server-side during admission, not
	// during in-process deserialization.
	if llmSvcCfg.Spec.Router != nil &&
		llmSvcCfg.Spec.Router.Scheduler != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Pool != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Pool.Spec != nil &&
		llmSvcCfg.Spec.Router.Scheduler.Pool.Spec.EndpointPickerRef != nil &&
		(llmSvcCfg.Spec.Router.Scheduler.Pool.Spec.EndpointPickerRef.Port == nil || llmSvcCfg.Spec.Router.Scheduler.Pool.Spec.EndpointPickerRef.Port.Number == 0) &&
		(llmSvcCfg.Spec.Router.Scheduler.Pool.Spec.EndpointPickerRef.Kind == "Service" || llmSvcCfg.Spec.Router.Scheduler.Pool.Spec.EndpointPickerRef.Kind == "") {
		llmSvcCfg.Spec.Router.Scheduler.Pool.Spec.EndpointPickerRef.Port = ptr.To(igwapi.Port{Number: 9002})
	}

	// Resolve LoRA adapters from the final merged spec and embed the result in reconcilerConfig.
	// Doing this here ties resolution to the config-merge step so all downstream workload
	// functions share a single, consistent resolution rather than each re-parsing the spec.
	loraAdapters, err := enumerateLoRAAdapters(llmSvcCfg.Spec)
	if err != nil {
		return &CombinedConfig{Config: llmSvcCfg, AppliedConfigRefs: appliedRefs}, fmt.Errorf("failed to enumerate LoRA adapters: %w", err)
	}
	reconcilerConfig.ResolvedLoRAAdapters = loraAdapters

	return &CombinedConfig{
		Config:                     llmSvcCfg,
		AppliedConfigRefs:          appliedRefs,
		ResolvedSchedulerConfigMap: resolvedSchedulerConfigMap,
	}, nil
}

func isUsingTokenizerSidecar(spec v1alpha2.LLMInferenceServiceSpec) bool {
	if spec.Router == nil || spec.Router.Scheduler == nil || spec.Router.Scheduler.Template == nil {
		return false
	}
	return utils.GetContainerWithName(spec.Router.Scheduler.Template, tokenizerContainerName) != nil
}

func (r *LLMISVCReconciler) isModelBasedRoutingEnabled(
	ctx context.Context,
	llmSvc *v1alpha2.LLMInferenceService,
	cfg *Config,
) bool {
	if cfg.ModelBasedRoutingHeaderName == "" {
		return false
	}

	// Ensure the workload has been deployed with the alternative served model name for model-based routing.
	// Older presets associated with the previous version will have this unset.
	if v, ok := llmSvc.Spec.Annotations[AnnotationModelBasedRoutingEnabled]; !ok || v != "true" {
		return false
	}

	switch cfg.ModelBasedRoutingMode {
	case ModelBasedRoutingDisabled:
		return false
	case ModelBasedRoutingForced:
		return true
	default:
		gateways, err := r.CollectReferencedGateways(ctx, llmSvc)
		if err != nil {
			log.FromContext(ctx).Error(err, "failed to collect reference gateways to establish model-based routing enabled, defaulting to ModelBasedRoutingMode", "ModelBasedRoutingMode", cfg.ModelBasedRoutingMode)
			return cfg.ModelBasedRoutingMode != ModelBasedRoutingDisabled
		}
		for _, gw := range gateways {
			if gw.Annotations[AnnotationModelBasedRoutingEnabled] == "false" {
				return false
			}
		}
		return true
	}
}

func stripModelBasedRoutingRules(rules []gwapiv1.HTTPRouteRule, headerName string) []gwapiv1.HTTPRouteRule {
	if headerName == "" {
		return rules
	}
	var filtered []gwapiv1.HTTPRouteRule
	for i := range rules {
		var kept []gwapiv1.HTTPRouteMatch
		for _, match := range rules[i].Matches {
			if !isModelBasedRoutingMatch(match, headerName) {
				kept = append(kept, match)
			}
		}
		if len(kept) > 0 {
			rules[i].Matches = kept
			filtered = append(filtered, rules[i])
		}
	}
	return filtered
}

// takeRouteRules reports the route rules a spec carries, and whether it has
// any. Callers strip them from the layers entering MergeSpecs and compose them
// through applyRouteRuleAdditions instead.
func takeRouteRules(spec *v1alpha2.LLMInferenceServiceSpec) ([]gwapiv1.HTTPRouteRule, bool) {
	if spec.Router == nil || spec.Router.Route == nil ||
		spec.Router.Route.HTTP == nil || spec.Router.Route.HTTP.Spec == nil {
		return nil, false
	}
	rules := spec.Router.Route.HTTP.Spec.Rules
	if len(rules) == 0 {
		return nil, false
	}
	return rules, true
}

// applyRouteRuleAdditions appends route rules from baseRef-selected configs to
// the merged route rules. Rules that went through MergeSpecs would replace the
// generated routes instead of extending them, so the caller strips them from
// the merge layers. A rule sharing a name with a merged rule contributes its
// matches to that rule; a rule with a new name is inserted before the
// catch-all rules so it is matched first. Matches already present are skipped,
// so re-reconciles and shadowed preset names are no-ops.
func applyRouteRuleAdditions(spec *v1alpha2.LLMInferenceServiceSpec, additions []gwapiv1.HTTPRouteRule) {
	if len(additions) == 0 ||
		spec.Router == nil || spec.Router.Route == nil ||
		spec.Router.Route.HTTP == nil || spec.Router.Route.HTTP.Spec == nil {
		return
	}
	rules := spec.Router.Route.HTTP.Spec.Rules
	for _, add := range additions {
		if idx := routeRuleIndexByName(rules, add.Name); idx >= 0 {
			rules[idx].Matches = appendUniqueRouteMatches(rules[idx].Matches, add.Matches)
			continue
		}
		if routeRuleIndexByValue(rules, add) >= 0 {
			continue
		}
		// A match-only addition names the rule it extends. When the merge
		// replaced that rule there is nothing to extend, and inserting the
		// matches as a standalone rule would leave them with no backend.
		// Rules carrying their own action (filters such as RequestRedirect
		// legitimately omit backendRefs) are kept.
		if len(add.BackendRefs) == 0 && len(add.Filters) == 0 {
			continue
		}
		insertAt := len(rules)
		for i := range rules {
			if strings.Contains(routeRuleName(rules[i]), "catch-all") {
				insertAt = i
				break
			}
		}
		rules = append(rules, add)
		copy(rules[insertAt+1:], rules[insertAt:])
		rules[insertAt] = add
	}
	spec.Router.Route.HTTP.Spec.Rules = rules
}

func routeRuleName(rule gwapiv1.HTTPRouteRule) string {
	return string(ptr.Deref(rule.Name, ""))
}

func routeRuleIndexByName(rules []gwapiv1.HTTPRouteRule, name *gwapiv1.SectionName) int {
	if name == nil {
		return -1
	}
	for i := range rules {
		if rules[i].Name != nil && *rules[i].Name == *name {
			return i
		}
	}
	return -1
}

func routeRuleIndexByValue(rules []gwapiv1.HTTPRouteRule, rule gwapiv1.HTTPRouteRule) int {
	for i := range rules {
		if equality.Semantic.DeepEqual(rules[i], rule) {
			return i
		}
	}
	return -1
}

func appendUniqueRouteMatches(dst, additions []gwapiv1.HTTPRouteMatch) []gwapiv1.HTTPRouteMatch {
	for _, add := range additions {
		duplicate := false
		for _, existing := range dst {
			if equality.Semantic.DeepEqual(existing, add) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			dst = append(dst, add)
		}
	}
	return dst
}

// modalityEndpointPathPrefixes are the URL path prefixes of the omni TTS/TTI
// endpoints exposed by the route preset.
var modalityEndpointPathPrefixes = []string{"/v1/audio", "/v1/images"}

// isModalityEndpointPath reports whether a route match path targets an omni
// modality endpoint: /v1/audio or /v1/images either as the rewritten tail of a
// PathPrefix match (e.g. /{namespace}/{name}/v1/audio or the publisher-
// qualified equivalent) or as the head of an Exact model-routing match
// (e.g. /v1/audio/speech).
func isModalityEndpointPath(path string) bool {
	for _, prefix := range modalityEndpointPathPrefixes {
		if strings.HasSuffix(path, prefix) || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// stripModalityRouteRules drops the omni TTS/TTI endpoint rules and matches
// from a rendered route. The route preset ships them so one preset can serve
// every runtime, but they consume the Gateway API rule and match caps that
// LoRA adapter expansion also needs: every model-routing match is duplicated
// once per adapter, so the six modality matches measurably shrink the adapter
// budget of text services. Services not running the omni runtime can never
// serve those endpoints, so the rules are dead weight for them. Removing them
// here restores the pre-omni routing footprint until the route preset is
// restructured (kserve/kserve#6360).
func stripModalityRouteRules(rules []gwapiv1.HTTPRouteRule) []gwapiv1.HTTPRouteRule {
	filtered := make([]gwapiv1.HTTPRouteRule, 0, len(rules))
	for i := range rules {
		kept := make([]gwapiv1.HTTPRouteMatch, 0, len(rules[i].Matches))
		for _, match := range rules[i].Matches {
			if match.Path == nil || !isModalityEndpointPath(ptr.Deref(match.Path.Value, "")) {
				kept = append(kept, match)
			}
		}
		switch {
		case len(kept) == 0:
			// Every match targeted a modality endpoint (v1-audio-path and
			// friends): drop the whole rule.
		case len(kept) < len(rules[i].Matches):
			// Mixed rule (v1-model-routing): keep the non-modality matches.
			rules[i].Matches = kept
			filtered = append(filtered, rules[i])
		default:
			filtered = append(filtered, rules[i])
		}
	}
	return filtered
}

// expandLoRAAdapterMatches duplicates model-routing header matches for each LoRA
// adapter so that adapter requests are routed through the same backend as the base
// model. Matches within a Gateway API rule are OR'd, so a rule ends up matching
// "base model OR adapter-1 OR adapter-2 …" — all targeting the same InferencePool.
//
// Only matches naming headerName are duplicated; path-only rules and rules with
// unrelated headers are left untouched.
func expandLoRAAdapterMatches(rules []gwapiv1.HTTPRouteRule, namespace string, adapters []v1alpha2.LLMModelSpec, headerName string) {
	if headerName == "" || len(adapters) == 0 {
		return
	}

	sorted := make([]v1alpha2.LLMModelSpec, len(adapters))
	copy(sorted, adapters)
	slices.SortFunc(sorted, func(a, b v1alpha2.LLMModelSpec) int {
		return strings.Compare(ptr.Deref(a.Name, ""), ptr.Deref(b.Name, ""))
	})

	for i := range rules {
		var adapterMatches []gwapiv1.HTTPRouteMatch
		for _, match := range rules[i].Matches {
			if !isModelBasedRoutingMatch(match, headerName) {
				continue
			}
			for _, adapter := range sorted {
				if adapter.Name == nil {
					continue
				}
				am := *match.DeepCopy()
				for h := range am.Headers {
					if isModelRoutingHeader(am.Headers[h].Name, headerName) {
						am.Headers[h].Value = fullyQualifiedModelName(namespace, *adapter.Name)
					}
				}
				adapterMatches = append(adapterMatches, am)
			}
		}
		rules[i].Matches = append(rules[i].Matches, adapterMatches...) //nolint:gosec // G602: i ranges over rules
	}
}

// ToParentRefs converts a slice of UntypedObjectReference (gateway refs) to a slice
// of gwapiv1.ParentReference suitable for setting on an HTTPRoute's CommonRouteSpec.
// When a ref includes SectionName, the generated ParentReference targets that
// specific Gateway listener; otherwise the route attaches to all listeners.
func ToParentRefs(gatewayRefs []v1alpha2.GatewayObjectReference) []gwapiv1.ParentReference {
	parentRefs := make([]gwapiv1.ParentReference, 0, len(gatewayRefs))
	for _, ref := range gatewayRefs {
		parentRef := gwapiv1.ParentReference{
			Name:        ref.Name,
			Group:       ptr.To(gwapiv1.Group("gateway.networking.k8s.io")),
			Kind:        ptr.To(gwapiv1.Kind("Gateway")),
			SectionName: ref.SectionName,
		}
		// Keep Namespace nil when the ref omits it so Gateway API defaults to
		// the route namespace, matching validation and watch matching behavior.
		if ref.Namespace != "" {
			namespace := ref.Namespace
			parentRef.Namespace = &namespace
		}
		parentRefs = append(parentRefs, parentRef)
	}
	return parentRefs
}

// templateGlobalConfig exposes only the non-sensitive fields of Config to templates.
// StorageConfig and CredentialConfig are intentionally excluded to prevent template
// injection from accessing internal controller configuration.
type templateGlobalConfig struct {
	SystemNamespace         string
	IngressGatewayName      string
	IngressGatewayNamespace string
	EnableTLS               bool
	TLSMinVersion           string
	TLSCipherSuites         string
	TLSCipherSuitesOpenSSL  string
	EPPMaxRequestBodySize   string

	// ModelBasedRoutingHeaderName is the HTTP header used to select a model in
	// shared-gateway deployments (e.g. "X-Gateway-Model-Name"). Exposed here so
	// that HTTPRoute templates can reference it via {{ .GlobalConfig.ModelBasedRoutingHeaderName }}.
	ModelBasedRoutingHeaderName string

	// InferencePoolNamespacedName represents the inference pool namespaced reference in the format "<namespace>/<name>",
	// or simply `<name>`.
	InferencePoolNamespacedName string
}

// templateFuncs are the functions a LLMInferenceServiceConfig preset may call.
//
// Every entry is a public contract: a pinned preset is re-rendered by whatever
// controller version is installed, so changing a signature or an output here
// rewrites the pod spec of untouched workloads and restarts them.
//
// Retire an entry by moving it to deprecatedTemplateFuncs, not by editing or
// deleting it in place.
var templateFuncs = map[string]any{
	"ChildName": kmeta.ChildName,
	// Frozen v1 contract for standalone rank configs. Template comparisons need
	// a numeric value rather than the API's *int32. Missing counts mean one rank.
	"localDataParallelRanksV1": func(value any) int32 {
		parallelism, ok := value.(*v1alpha2.ParallelismSpec)
		if !ok || parallelism == nil || parallelism.DataLocal == nil {
			return 1
		}
		return *parallelism.DataLocal
	},
	// Frozen v1 contract for the bundled presets: rank ports are consecutive,
	// beginning at 8000. Custom traffic ports require an explicit active-ports
	// annotation and matching InferencePool targetPorts in the service or baseRef.
	"activeDataParallelPortsV1": func(value any) string {
		local := int32(1)
		if parallelism, ok := value.(*v1alpha2.ParallelismSpec); ok && parallelism != nil && parallelism.DataLocal != nil {
			local = *parallelism.DataLocal
		}
		if local < 1 || local > 8 {
			return ""
		}
		ports := make([]string, 0, local)
		for rank := range local {
			ports = append(ports, strconv.Itoa(8000+int(rank)))
		}
		return strings.Join(ports, ",")
	},
	"eppGOMEMLIMIT": eppGOMEMLIMIT,
	// shutdownTimeout computes the vLLM --shutdown-timeout value from a *corev1.PodSpec
	// (or nil): max(0, tgps - preStop - min(5, tgps)), defaulting tgps to 60 when unset.
	// The 5-second buffer reserves time for signal propagation and final process cleanup
	// before Kubernetes sends SIGKILL.
	"shutdownTimeout": func(spec any, preStop int64) int64 {
		const defaultTGPS = int64(60)
		var tgpsVal int64
		if spec != nil {
			if ps, ok := spec.(*corev1.PodSpec); ok && ps != nil && ps.TerminationGracePeriodSeconds != nil {
				tgpsVal = *ps.TerminationGracePeriodSeconds
			} else {
				tgpsVal = defaultTGPS
			}
		} else {
			tgpsVal = defaultTGPS
		}
		buf := min(int64(5), tgpsVal)
		result := tgpsVal - preStop - buf
		if result < 0 {
			return 0
		}
		return result
	},
}

// deprecatedTemplateFuncs are frozen. No preset in config/llmisvcconfig calls
// them any more, but presets pinned by running services still do, and
// text/template rejects an unknown function at parse time - so removing one does
// not degrade those services, it breaks them outright.
//
// The rules for this map:
//
//   - Do not change a signature, an output, or an escaping rule. Whatever an
//     entry emitted when it was deprecated is the contract now, bugs included.
//   - Do not delete an entry while any supported release could still have a
//     preset pinned against it.
//   - Fix the bug in the replacement, never here.
//
// Each entry records what replaced it.
var deprecatedTemplateFuncs = map[string]any{
	// kvTransferConfig: replaced by the kvTransferArgsEnvVar slot, which the
	// controller fills in after rendering. The unconditional TieringOffloadingSpec
	// below is the bug that slot exists to fix, and it stays - a pinned preset that
	// rendered it must keep rendering it.
	//
	// The body is a copy of what shipped, deliberately not a call into the live
	// path: sharing a helper with the carrier once let a guard added for the new
	// path change what this renders.
	"kvTransferConfig": func(spec any) string {
		kv, ok := spec.(*v1alpha2.KVCacheOffloadingSpec)
		if !ok || kv == nil {
			return ""
		}
		extraConfig := map[string]any{
			"spec_name":        "TieringOffloadingSpec",
			"cpu_bytes_to_use": kv.CPU.Value(),
		}
		if kv.EvictionPolicy != "" {
			extraConfig["eviction_policy"] = kv.EvictionPolicy
		}
		var secondaryTiers []map[string]any
		for i, s := range kv.Secondary {
			if s.FileSystem == nil {
				continue
			}
			secondaryTiers = append(secondaryTiers, map[string]any{
				"type":     "fs",
				"root_dir": fmt.Sprintf("/mnt/kv-cache-%d", i),
			})
		}
		if len(secondaryTiers) > 0 {
			extraConfig["secondary_tiers"] = secondaryTiers
		}
		b, err := json.Marshal(map[string]any{
			"kv_connector":              "OffloadingConnector",
			"kv_role":                   "kv_both",
			"kv_connector_extra_config": extraConfig,
		})
		if err != nil {
			return ""
		}
		// \\\" decodes to \" after ReplaceVariables re-unmarshals this as JSON, and
		// the \" then survives the KV_TRANSFER_ARGS="..." bash assignment in the
		// template. Plain " would be eaten by the shell and vLLM would get invalid JSON.
		return "--kv-transfer-config '" + strings.ReplaceAll(string(b), `"`, `\\\"`) + "'"
	},
}

// ReplaceVariables processes the configuration as a Go template to substitute
// variables with values from the LLM service and global configuration.
func ReplaceVariables(llmSvc *v1alpha2.LLMInferenceService, llmSvcCfg *v1alpha2.LLMInferenceServiceConfig, reconcilerConfig *Config) (*v1alpha2.LLMInferenceServiceConfig, error) {
	templateBytes, err := json.Marshal(llmSvcCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config for template processing: %w", err)
	}
	buf := bytes.NewBuffer(nil)
	var gc templateGlobalConfig
	if reconcilerConfig != nil {
		gc = templateGlobalConfig{
			SystemNamespace:             reconcilerConfig.SystemNamespace,
			IngressGatewayName:          reconcilerConfig.IngressGatewayName,
			IngressGatewayNamespace:     reconcilerConfig.IngressGatewayNamespace,
			EnableTLS:                   reconcilerConfig.EnableTLS,
			TLSMinVersion:               reconcilerConfig.TLSMinVersion,
			TLSCipherSuites:             reconcilerConfig.TLSCipherSuites,
			TLSCipherSuitesOpenSSL:      reconcilerConfig.TLSCipherSuitesOpenSSL,
			EPPMaxRequestBodySize:       reconcilerConfig.EPPMaxRequestBodySize,
			ModelBasedRoutingHeaderName: reconcilerConfig.ModelBasedRoutingHeaderName,
		}
		infPoolNamespacedName := types.NamespacedName{
			Name:      (&v1alpha2.SchedulerSpec{}).InferencePoolName(llmSvc),
			Namespace: llmSvc.GetNamespace(),
		}
		if llmSvcCfg.Spec.Router != nil {
			infPoolNamespacedName.Name = llmSvcCfg.Spec.Router.Scheduler.InferencePoolName(llmSvc)
		}
		gc.InferencePoolNamespacedName = infPoolNamespacedName.String()
	}
	config := struct {
		*v1alpha2.LLMInferenceService
		GlobalConfig templateGlobalConfig
	}{
		LLMInferenceService: llmSvc,
		GlobalConfig:        gc,
	}
	t, err := template.New("config").
		Funcs(templateFuncs).
		Funcs(deprecatedTemplateFuncs).
		Option("missingkey=error").
		Parse(string(templateBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to parse template config: %w", err)
	}
	if err := t.Execute(buf, config); err != nil {
		return nil, fmt.Errorf("failed to merge config: %w", err)
	}

	out := &v1alpha2.LLMInferenceServiceConfig{}
	if err := json.Unmarshal(buf.Bytes(), out); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config from template: %w", err)
	}
	dropOmittedArgs(out)
	return out, nil
}

// OmittedArgMarker lets a preset drop an argv entry when its value is unset,
// which a template cannot do alone: rendering runs over the JSON encoding, so an
// action can blank a list element but not remove it.
const OmittedArgMarker = "__KSERVE_OMIT_ARG__"

// dropOmittedArgs removes marked entries from the command and args of every
// container in every pod spec. Only those fields are filtered so a marker in a
// probe or environment value cannot be silently removed.
func dropOmittedArgs(cfg *v1alpha2.LLMInferenceServiceConfig) {
	if cfg == nil {
		return
	}
	podSpecs := []*corev1.PodSpec{cfg.Spec.Template, cfg.Spec.Worker}
	if cfg.Spec.Prefill != nil {
		podSpecs = append(podSpecs, cfg.Spec.Prefill.Template, cfg.Spec.Prefill.Worker)
	}
	if cfg.Spec.Router != nil && cfg.Spec.Router.Scheduler != nil {
		podSpecs = append(podSpecs, cfg.Spec.Router.Scheduler.Template)
		if cfg.Spec.Router.Scheduler.Tokenizer != nil {
			podSpecs = append(podSpecs, cfg.Spec.Router.Scheduler.Tokenizer.Template)
		}
	}

	for _, podSpec := range podSpecs {
		if podSpec == nil {
			continue
		}
		for _, containers := range [][]corev1.Container{podSpec.InitContainers, podSpec.Containers} {
			for i := range containers {
				containers[i].Command = slices.DeleteFunc(containers[i].Command, func(arg string) bool {
					return arg == OmittedArgMarker
				})
				containers[i].Args = slices.DeleteFunc(containers[i].Args, func(arg string) bool {
					return arg == OmittedArgMarker
				})
			}
		}
	}
}

// configNotFoundError is returned by getConfig when an LLMInferenceServiceConfig
// cannot be found in either the service namespace or the system namespace.
// It carries the config name and the ordered list of namespaces that were searched.
// TODO: extend Error() to list the LLMInferenceServiceConfig resources that do exist
// in the searched namespaces, so the operator can see available alternatives at a glance.
type configNotFoundError struct {
	Name       string
	Namespaces []string
}

func (e *configNotFoundError) Error() string {
	return fmt.Sprintf("LLMInferenceServiceConfig %q not found in namespaces %v", e.Name, e.Namespaces)
}

// getConfig retrieves kserveapis.LLMInferenceServiceConfig with the given name from either the kserveapis.LLMInferenceService
// namespace or from the SystemNamespace (e.g. 'kserve'), prioritizing the former.
// This allows for both global default configs and service-specific overrides.
func (r *LLMISVCReconciler) getConfig(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, name string) (*v1alpha2.LLMInferenceServiceConfig, error) {
	cfg := &v1alpha2.LLMInferenceServiceConfig{}
	if err := r.Get(ctx, client.ObjectKey{Name: name, Namespace: llmSvc.Namespace}, cfg); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("failed to get LLMInferenceServiceConfig %s/%s: %w", llmSvc.Namespace, name, err)
		}
		cfg = &v1alpha2.LLMInferenceServiceConfig{}
		if err := r.Get(ctx, client.ObjectKey{Name: name, Namespace: constants.KServeNamespace}, cfg); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, &configNotFoundError{Name: name, Namespaces: []string{llmSvc.Namespace, constants.KServeNamespace}}
			}
			return nil, fmt.Errorf("failed to get LLMInferenceServiceConfig %q from namespaces [%q, %q]: %w",
				name, llmSvc.Namespace, constants.KServeNamespace, err)
		}
		return cfg, nil
	}
	return cfg, nil
}

func MergeSpecs(ctx context.Context, cfgs ...v1alpha2.LLMInferenceServiceSpec) (v1alpha2.LLMInferenceServiceSpec, error) {
	if len(cfgs) == 0 {
		return v1alpha2.LLMInferenceServiceSpec{}, nil
	}

	out := cfgs[0]
	for i := 1; i < len(cfgs); i++ {
		cfg := cfgs[i]
		var err error
		out, err = mergeSpecs(ctx, out, cfg)
		if err != nil {
			return v1alpha2.LLMInferenceServiceSpec{}, fmt.Errorf("failed to merge specs: %w", err)
		}
	}
	return out, nil
}

func hasPVCEvictorResources(resources corev1.ResourceRequirements) bool {
	return len(resources.Requests) > 0 || len(resources.Limits) > 0 || len(resources.Claims) > 0
}

func pvcEvictorContainerRef(podSpec *corev1.PodSpec) *corev1.Container {
	index := findPVCEvictorContainerTemplateIndex(podSpec)
	if index < 0 {
		return nil
	}
	return &podSpec.Containers[index]
}

func replacePVCEvictorResources(finalPodSpec, overridePodSpec *corev1.PodSpec) {
	if finalPodSpec == nil || overridePodSpec == nil {
		return
	}
	finalContainer := pvcEvictorContainerRef(finalPodSpec)
	overrideContainer := pvcEvictorContainerRef(overridePodSpec)
	if finalContainer == nil || overrideContainer == nil || !hasPVCEvictorResources(overrideContainer.Resources) {
		return
	}
	finalContainer.Resources = *overrideContainer.Resources.DeepCopy()
}

func normalizePVCEvictorMerge(final, override *v1alpha2.LLMInferenceServiceSpec) {
	if final == nil || override == nil {
		return
	}

	replacePVCEvictorResources(final.Template, override.Template)
	replacePVCEvictorResources(final.Worker, override.Worker)

	if final.Prefill == nil || override.Prefill == nil {
		return
	}
	replacePVCEvictorResources(final.Prefill.Template, override.Prefill.Template)
	replacePVCEvictorResources(final.Prefill.Worker, override.Prefill.Worker)
}

// mergeSpecs performs a strategic merge by creating a clean patch from the override
// object and applying it to the base object.
func mergeSpecs(ctx context.Context, base, override v1alpha2.LLMInferenceServiceSpec) (v1alpha2.LLMInferenceServiceSpec, error) {
	base = *base.DeepCopy()
	replaceEnvOverrides(&base, &override)

	baseJSON, err := json.Marshal(base)
	if err != nil {
		return v1alpha2.LLMInferenceServiceSpec{}, fmt.Errorf("could not marshal base spec: %w", err)
	}

	// To create a patch containing only the fields specified in the override,
	// we create a patch between a zero-valued ("empty") object and the override object.
	// This prevents zero-valued fields in the override struct (e.g., an empty string for an
	// unspecified image) from incorrectly wiping out values from the base.
	zero := v1alpha2.LLMInferenceServiceSpec{}
	zeroJSON, err := json.Marshal(zero)
	if err != nil {
		return v1alpha2.LLMInferenceServiceSpec{}, fmt.Errorf("could not marshal zero spec: %w", err)
	}

	// This ensures that only explicitly set fields in the override are applied, preventing
	// zero-valued fields from overwriting meaningful base values.
	override.SetDefaults(ctx)

	overrideJSON, err := json.Marshal(override)
	if err != nil {
		return v1alpha2.LLMInferenceServiceSpec{}, fmt.Errorf("could not marshal override spec: %w", err)
	}

	logger := log.FromContext(ctx)

	// Create the patch. It will only contain the non-default fields from the override.
	patch, err := strategicpatch.CreateTwoWayMergePatch(zeroJSON, overrideJSON, v1alpha2.LLMInferenceServiceSpec{})
	if err != nil {
		return v1alpha2.LLMInferenceServiceSpec{}, fmt.Errorf("could not create merge patch from override: %w", err)
	}

	logger.V(2).Info("merging specs (patch)", "patch", string(patch), "base", string(baseJSON), "override", string(overrideJSON), "zero", string(zeroJSON))

	// Apply this "clean" patch to the base JSON. The strategic merge logic will correctly
	// merge lists and objects based on their Kubernetes patch strategy annotations.
	mergedJSON, err := strategicpatch.StrategicMergePatch(baseJSON, patch, v1alpha2.LLMInferenceServiceSpec{})
	if err != nil {
		return v1alpha2.LLMInferenceServiceSpec{}, fmt.Errorf("could not apply merge patch: %w", err)
	}

	// Unmarshal the merged JSON back into a Go struct.
	var finalSpec v1alpha2.LLMInferenceServiceSpec
	if err := json.Unmarshal(mergedJSON, &finalSpec); err != nil {
		return v1alpha2.LLMInferenceServiceSpec{}, fmt.Errorf("could not unmarshal merged spec: %w", err)
	}
	normalizePVCEvictorMerge(&finalSpec, &override)
	return finalSpec, nil
}

// replaceEnvOverrides clears the value source of a base EnvVar when an override
// sets it from another kind of source. Kubernetes strategic merge would otherwise
// combine, for example, a base valueFrom with an override value, which is invalid
// for EnvVar.
func replaceEnvOverrides(base, override *v1alpha2.LLMInferenceServiceSpec) {
	if base == nil || override == nil {
		return
	}

	for _, pair := range [][2]*corev1.PodSpec{
		{base.Template, override.Template},
		{base.Worker, override.Worker},
	} {
		replacePodSpecEnvOverrides(pair[0], pair[1])
	}
	if base.Prefill != nil && override.Prefill != nil {
		replacePodSpecEnvOverrides(base.Prefill.Template, override.Prefill.Template)
		replacePodSpecEnvOverrides(base.Prefill.Worker, override.Prefill.Worker)
	}
	if base.Router != nil && override.Router != nil &&
		base.Router.Scheduler != nil && override.Router.Scheduler != nil {
		replacePodSpecEnvOverrides(base.Router.Scheduler.Template, override.Router.Scheduler.Template)
		if base.Router.Scheduler.Tokenizer != nil && override.Router.Scheduler.Tokenizer != nil {
			replacePodSpecEnvOverrides(base.Router.Scheduler.Tokenizer.Template, override.Router.Scheduler.Tokenizer.Template)
		}
	}
}

func replacePodSpecEnvOverrides(base, override *corev1.PodSpec) {
	if base == nil || override == nil {
		return
	}

	replaceContainerEnvOverrides(base.Containers, override.Containers)
	replaceContainerEnvOverrides(base.InitContainers, override.InitContainers)
}

func replaceContainerEnvOverrides(base, override []corev1.Container) {
	for i := range override {
		for j := range base {
			if base[j].Name == override[i].Name {
				clearReplacedEnvSources(base[j].Env, override[i].Env)
			}
		}
	}
}

// clearReplacedEnvSources empties, in place, the source of each base entry the
// override sets from another kind of source. The entry keeps its slot: env order
// is part of the pod template, and a $(VAR) reference only sees earlier entries.
func clearReplacedEnvSources(base, override []corev1.EnvVar) {
	for _, value := range override {
		if value.Value == "" && (value.ValueFrom == nil || *value.ValueFrom == (corev1.EnvVarSource{})) {
			continue
		}
		for i := range base {
			if base[i].Name == value.Name && !sameEnvValueSource(base[i], value) {
				base[i].Value, base[i].ValueFrom = "", nil
			}
		}
	}
}

func sameEnvValueSource(a, b corev1.EnvVar) bool {
	return envValueSourceName(a.ValueFrom) == envValueSourceName(b.ValueFrom)
}

func envValueSourceName(source *corev1.EnvVarSource) string {
	switch {
	case source == nil:
		return "value"
	case source.FieldRef != nil:
		return "fieldRef"
	case source.ResourceFieldRef != nil:
		return "resourceFieldRef"
	case source.ConfigMapKeyRef != nil:
		return "configMapKeyRef"
	case source.SecretKeyRef != nil:
		return "secretKeyRef"
	case source.FileKeyRef != nil:
		return "fileKeyRef"
	default:
		return "unknown"
	}
}

func isDefaultBackendRef(llmSvc *v1alpha2.LLMInferenceService, ref gwapiv1.BackendRef) bool {
	defaultInfPoolName := (&v1alpha2.SchedulerSpec{}).InferencePoolName(llmSvc)
	// Check Kind and Name only - Group can be either v1 or v1alpha2
	return ptr.Deref[gwapiv1.Kind](ref.Kind, "") == "InferencePool" &&
		string(ref.Name) == defaultInfPoolName
}

type ModelBasedRoutingMode string

const (
	ModelBasedRoutingEnabled  ModelBasedRoutingMode = "enabled"
	ModelBasedRoutingForced   ModelBasedRoutingMode = "forced"
	ModelBasedRoutingDisabled ModelBasedRoutingMode = "disabled"
)

func parseModelBasedRoutingMode(s string) ModelBasedRoutingMode {
	switch strings.ToLower(s) {
	case "forced":
		return ModelBasedRoutingForced
	case "disabled":
		return ModelBasedRoutingDisabled
	default:
		return ModelBasedRoutingEnabled
	}
}

const (
	StaticWellKnownConfigResolverPrefix = "serving.kserve.io/"
)

// WellKnownConfigResolver snapshots well-known config name mappings into Status.Annotations
// and resolves pinned names during reconciliation. This ensures that future prefix changes
// don't affect existing services.
type WellKnownConfigResolver struct{}

// Attach pins the current well-known config name mappings into the LLMInferenceService's
// Status.Annotations at first reconciliation. Already-pinned entries are preserved.
// NOTE: This mutates llmSvc.Status.Annotations in-place; the caller is responsible for
// persisting the status update.
func (w *WellKnownConfigResolver) Attach(llmSvc *v1alpha2.LLMInferenceService) {
	if !useVersionedConfig {
		return
	}
	for _, t := range WellKnownDefaultConfigs.UnsortedList() {
		suffix, _ := strings.CutPrefix(t, configPrefix)
		key := StaticWellKnownConfigResolverPrefix + suffix

		if v, ok := llmSvc.Status.Annotations[key]; ok && v != "" {
			continue
		}

		if llmSvc.Status.Annotations == nil {
			llmSvc.Status.Annotations = map[string]string{}
		}
		llmSvc.Status.Annotations[key] = t
	}
}

// Resolve returns the pinned config name from Status.Annotations if versioned config
// resolution is enabled, otherwise returns the name as-is.
func (w *WellKnownConfigResolver) Resolve(llmSvc *v1alpha2.LLMInferenceService, name string) string {
	if !useVersionedConfig || llmSvc.Status.Annotations == nil {
		return name
	}

	suffix, _ := strings.CutPrefix(name, configPrefix)
	key := StaticWellKnownConfigResolverPrefix + suffix
	if v, ok := llmSvc.Status.Annotations[key]; ok {
		return v
	}
	return name
}
