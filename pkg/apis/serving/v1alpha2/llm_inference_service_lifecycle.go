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

package v1alpha2

import (
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
)

// WVAUnsupportedReason identifies the non-blocking condition reported for
// existing resources that still contain deprecated WVA configuration.
const WVAUnsupportedReason = "WVAUnsupported"

// Top-level conditions. Ready aggregates PresetsCombined, WorkloadsReady and
// RouterReady via the Knative LivingConditionSet.
const (
	// PresetsCombined is True when all referenced LLMInferenceServiceConfig resources
	// have been found, merged and checked. False with reason ConfigNotFound when a
	// referenced config does not exist, LoRAMountPathCollision when two adapters resolve
	// to the same mount path, CombineBaseError on merge failure, or InvalidRenderedConfig
	// when the API server rejects the merged spec. Unknown with reason
	// ValidationUnavailable when the merged spec could not be checked at all.
	// Set by the config reconciler (config_merge.go). Always present.
	//
	// Counts towards Ready: when this is not True the controller stops before creating
	// any child resource, leaving WorkloadsReady and RouterReady stale. Including it
	// keeps Ready from reading True off those stale values, and puts the failure's
	// reason and message on Ready itself.
	PresetsCombined apis.ConditionType = "PresetsCombined"

	// WorkloadReady is True when all workload sub-conditions (MainWorkloadReady,
	// WorkerWorkloadReady, PrefillWorkloadReady, PrefillWorkerWorkloadReady,
	// ScalingReady, PrefillScalingReady, PVCEvictorReady) that are present are True.
	// Aggregated by DetermineWorkloadReadiness. Always present.
	WorkloadReady apis.ConditionType = "WorkloadsReady"

	// RouterReady is True when all router sub-conditions (GatewaysReady,
	// HTTPRoutesReady, InferencePoolReady, SchedulerWorkloadReady,
	// TokenizerReady) that are present are True. Aggregated by
	// DetermineRouterReadiness. Always present.
	RouterReady apis.ConditionType = "RouterReady"
)

// Workload sub-conditions rolled up into WorkloadsReady.
const (
	// MainWorkloadReady is True when the primary model-serving Deployment has
	// reached its desired replica count and all pods are passing readiness probes.
	// Set by the workload reconciler. Only present in single-node mode; cleared
	// in multi-node mode where WorkerWorkloadReady tracks the primary workload.
	MainWorkloadReady apis.ConditionType = "MainWorkloadReady"

	// WorkerWorkloadReady is True when the LeaderWorkerSet workload is available
	// (all groups ready). Set by the workload reconciler.
	// Only present in multi-node mode; in this mode it replaces MainWorkloadReady
	// as the primary workload condition.
	WorkerWorkloadReady apis.ConditionType = "WorkerWorkloadReady"

	// PrefillWorkloadReady is True when the prefill-phase workload is ready.
	// Set by the workload reconciler. Only present for prefill/decode (P/D)
	// disaggregated serving topologies.
	PrefillWorkloadReady apis.ConditionType = "PrefillWorkloadReady"

	// PrefillWorkerWorkloadReady is True when the multi-node worker pods for
	// the prefill workload are ready. Set by the workload reconciler.
	// Only present for multi-node P/D disaggregated serving topologies.
	PrefillWorkerWorkloadReady apis.ConditionType = "PrefillWorkerWorkloadReady"

	// ScalingReady is True when the autoscaler for the primary workload is
	// configured and operational. Set by the scaling reconciler.
	// Only present when autoscaling is configured; cleared (unset) otherwise,
	// so it does not block WorkloadsReady.
	ScalingReady apis.ConditionType = "ScalingReady"

	// PrefillScalingReady is True when the autoscaler for the prefill workload
	// is configured and operational. Set by the scaling reconciler.
	// Only present when autoscaling is configured for the prefill workload in
	// P/D disaggregated serving topologies; cleared (unset) otherwise.
	PrefillScalingReady apis.ConditionType = "PrefillScalingReady"

	// PVCEvictorReady is True when all shared PVC evictor Deployments required by
	// this service have available replicas. Only present when pvc.ref evictors
	// are configured.
	PVCEvictorReady apis.ConditionType = "PVCEvictorReady"
)

// Router sub-conditions rolled up into RouterReady.
const (
	// SchedulerWorkloadReady is True when the Endpoint Picker (EPP) scheduler
	// Deployment has reached its desired replica count. Set by the scheduler
	// reconciler. Only present when the scheduler is enabled.
	SchedulerWorkloadReady apis.ConditionType = "SchedulerWorkloadReady"

	// TokenizerReady is True when the standalone tokenizer Deployment has
	// reached its desired replica count and all pods are passing readiness
	// probes. Set by the tokenizer reconciler. Only present when
	// spec.router.scheduler.tokenizer is set.
	TokenizerReady apis.ConditionType = "TokenizerReady"
)

// Precise-routing conditions. They are independent of the Ready rollup: the
// approximate fallback keeps serving when precise matching is degraded.
const (
	// PreciseRoutingMode is an informational condition recording the current
	// routing mode. Its reason is Precise after opt-in and OptedOut after the
	// tokenizer-pool stanza is removed.
	PreciseRoutingMode apis.ConditionType = "PreciseRoutingMode"

	// PreciseRoutingParametersValid is True when all workload roles share the
	// hash seed, served model names, KV-event port and rendering flags, and the
	// tokenizer pool renders and releases like them.
	PreciseRoutingParametersValid apis.ConditionType = "PreciseRoutingParametersValid"

	// TokenizerAssetsReady is True when the tokenizer pool has the local
	// tokenizer, template, and config assets it needs to render prompts.
	TokenizerAssetsReady apis.ConditionType = "TokenizerAssetsReady"

	// KVEventsPortIsolated is False when a NetworkPolicy the service does not
	// own admits the KV-event port from beyond the EPP. KV events carry token
	// IDs, and policies are additive, so the controller cannot revoke it.
	KVEventsPortIsolated apis.ConditionType = "KVEventsPortIsolated"
)

// Reasons of the precise-routing conditions. They are part of the API contract.
const (
	PreciseRoutingModePreciseReason  = "Precise"
	PreciseRoutingModeOptedOutReason = "OptedOut"
	// PreciseRoutingModeNotConfiguredReason marks a service that opted in while
	// supplying its own EndpointPickerConfig without the precise plugins.
	PreciseRoutingModeNotConfiguredReason = "PreciseNotConfigured"

	ParameterMismatchReason = "ParameterMismatch"

	KVEventsPortExposedReason = "KVEventsPortExposed"

	StorageInitializerDisabledReason = "StorageInitializerDisabled"
	TokenizerAssetsUnavailableReason = "TokenizerAssetsUnavailable"
	TokenizerAssetsUnknownReason     = "TokenizerAssetsUnknown"
	TokenizerAssetsPendingReason     = "TokenizerAssetsPending"
)

const (
	// GatewaysReady is True when all referenced Gateway resources exist and
	// report ready status. Set by the router reconciler.
	// Only present when gateway refs are configured; cleared otherwise.
	GatewaysReady apis.ConditionType = "GatewaysReady"

	// HTTPRoutesReady is True when all HTTPRoute resources have been created
	// and accepted by their parent Gateways. Set by the router reconciler.
	// Only present when HTTP route configuration exists; cleared otherwise.
	HTTPRoutesReady apis.ConditionType = "HTTPRoutesReady"

	// InferencePoolReady is True when the InferencePool resource has been
	// created and is ready. Set by the router reconciler.
	// Only present when the scheduler is enabled.
	InferencePoolReady apis.ConditionType = "InferencePoolReady"

	// GroupReady is True when the routing group is healthy and all
	// members have valid backends. False with reason ModelNameMismatch when
	// group members serve different model names, ModelNameAmbiguous when no
	// strict majority exists, or BackendResolutionFailed when no members
	// could be resolved.
	// Independent of the Ready rollup - a broken group does not block the
	// resource from being Ready, since individual routing still works.
	// Only present when traffic splitting is configured (group + weight set).
	GroupReady apis.ConditionType = "GroupReady"

	// GroupDegraded is True when the group is serving but some members
	// could not be resolved (e.g., broken baseRef configs). Traffic splitting
	// continues with available members. False (or unset) when fully healthy.
	// Only present when traffic splitting is configured (group + weight set).
	GroupDegraded apis.ConditionType = "GroupDegraded"

	// PerModelPathsDropped reports whether the managed HTTPRoute, as last
	// written, dropped its per-model path matches because of the
	// serving.kserve.io/model-based-routing-only annotation. True with reason
	// SetOnService or SetOnAllGateways. False when the annotation is
	// configured but the paths are kept, with reason, in order of precedence:
	// DisabledOnService (the service says "false" while a parent Gateway says
	// "true"), UnrecognizedValue, NotSetOnAllGateways,
	// ModelBasedRoutingNotEnabled or NoModelRoutingMatches.
	// Independent of the Ready rollup - kept paths still serve every client.
	// Only present when the annotation is configured on the service or on a
	// parent Gateway of a managed route; absent means not configured.
	PerModelPathsDropped apis.ConditionType = "PerModelPathsDropped"

	// DisaggregatedSetUsed reports whether a service that requests the
	// DisaggregatedSet backend, by default through its P/D presets or in its own
	// spec.annotations, runs on it. False when the service keeps its current
	// workloads, with reason FeatureGateDisabled, CRDNotInstalled,
	// NoPrefillWorkload, RoleScalerNotInstalled or ReplicasMismatch.
	// Independent of the Ready rollup - the current workloads keep serving.
	// Only present when the backend is requested; absent means not requested.
	DisaggregatedSetUsed apis.ConditionType = "DisaggregatedSetUsed"
)

const (
	// ModelExpressReady is True when ModelExpress is configured into the engine
	// pods. False in native mode means the workload is not rendered; False in
	// layered mode means the workload renders without ModelExpress.
	// Independent of the Ready rollup.
	// Only present when serving.kserve.io/exp-modelexpress-mode is set.
	ModelExpressReady apis.ConditionType = "ModelExpressReady"

	// LocalModelCacheReady is True when the workload's shared-PVC local model
	// cache binding can serve the model from a cache whose import completed.
	// Independent of the Ready rollup: a workload that already holds the
	// imported copy on its current claim keeps serving (and stays Ready) through
	// node-agent propagation failures, with reason
	// SharedPVCServingFromImportRecord. False with reason
	// SharedPVCImportIncomplete while the workload waits for an import onto the
	// current claim instead of serving (or downloading to its own root disk).
	// Only present when the workload opts into
	// serving.kserve.io/local-model-cache-policy: CacheRequired. Cached
	// workloads without that policy (FallbackToSource, the default) never have
	// this condition: their serving path is not gated on cache readiness.
	LocalModelCacheReady apis.ConditionType = "LocalModelCacheReady"
)

const (
	// SharedPVCImportIncompleteReason marks LocalModelCacheReady False while the
	// bound shared-PVC cache is not Ready and no model is imported onto the
	// current claim: the workload waits for the import instead of serving.
	SharedPVCImportIncompleteReason = "SharedPVCImportIncomplete"

	// SharedPVCServingFromImportRecordReason marks LocalModelCacheReady False
	// while the bound shared-PVC cache is not Ready (e.g. node-agent
	// propagation incomplete) but the workload keeps serving the model copy
	// that the cache's import record attests on the current claim.
	SharedPVCServingFromImportRecordReason = "SharedPVCServingFromImportRecord"
)

var llmInferenceServiceCondSet = apis.NewLivingConditionSet(
	PresetsCombined,
	WorkloadReady,
	RouterReady,
)

func (in *LLMInferenceService) GetStatus() *duckv1.Status {
	return &in.Status.Status
}

func (in *LLMInferenceService) GetConditionSet() apis.ConditionSet {
	return llmInferenceServiceCondSet
}

func (in *LLMInferenceService) MarkMainWorkloadReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(MainWorkloadReady)
}

func (in *LLMInferenceService) MarkMainWorkloadNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(MainWorkloadReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkMainWorkloadUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(MainWorkloadReady)
}

func (in *LLMInferenceService) MarkWorkerWorkloadReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(WorkerWorkloadReady)
}

func (in *LLMInferenceService) MarkWorkerWorkloadNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(WorkerWorkloadReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkWorkerWorkloadUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(WorkerWorkloadReady)
}

func (in *LLMInferenceService) MarkPrefillWorkloadReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(PrefillWorkloadReady)
}

func (in *LLMInferenceService) MarkPrefillWorkloadNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(PrefillWorkloadReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkPrefillWorkloadUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(PrefillWorkloadReady)
}

func (in *LLMInferenceService) MarkPrefillWorkerWorkloadReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(PrefillWorkerWorkloadReady)
}

func (in *LLMInferenceService) MarkPrefillWorkerWorkloadNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(PrefillWorkerWorkloadReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkPrefillWorkerWorkloadUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(PrefillWorkerWorkloadReady)
}

func (in *LLMInferenceService) MarkModelExpressReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(ModelExpressReady)
}

func (in *LLMInferenceService) MarkModelExpressNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(ModelExpressReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkModelExpressUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(ModelExpressReady)
}

func (in *LLMInferenceService) MarkLocalModelCacheReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(LocalModelCacheReady)
}

func (in *LLMInferenceService) MarkLocalModelCacheNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(LocalModelCacheReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkLocalModelCacheUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(LocalModelCacheReady)
}

func (in *LLMInferenceService) MarkScalingReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(ScalingReady)
}

func (in *LLMInferenceService) MarkScalingNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(ScalingReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkScalingUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(ScalingReady)
}

func (in *LLMInferenceService) MarkPrefillScalingReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(PrefillScalingReady)
}

func (in *LLMInferenceService) MarkPrefillScalingNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(PrefillScalingReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkPrefillScalingUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(PrefillScalingReady)
}

func (in *LLMInferenceService) MarkPVCEvictorReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(PVCEvictorReady)
}

func (in *LLMInferenceService) MarkPVCEvictorNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(PVCEvictorReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkPVCEvictorUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(PVCEvictorReady)
}

// DetermineWorkloadReadiness rolls up sub-conditions into the top-level WorkloadsReady
// condition. Any sub-condition that is False blocks overall readiness.
//
// ScalingReady and PrefillScalingReady are included in the rollup because a misconfigured
// autoscaler (e.g. broken metrics pipeline) should surface as a service-level issue.
// When scaling is not configured, the controller calls MarkScalingUnset / MarkPrefillScalingUnset
// which clears the condition entirely — GetCondition returns nil, and nil entries are
// skipped by the loop below. This means unconfigured scaling never blocks readiness.
func (in *LLMInferenceService) DetermineWorkloadReadiness() {
	subConditions := []*apis.Condition{
		in.GetStatus().GetCondition(MainWorkloadReady),
		in.GetStatus().GetCondition(WorkerWorkloadReady),
		in.GetStatus().GetCondition(PrefillWorkloadReady),
		in.GetStatus().GetCondition(PrefillWorkerWorkloadReady),
		in.GetStatus().GetCondition(ScalingReady),
		in.GetStatus().GetCondition(PrefillScalingReady),
		in.GetStatus().GetCondition(PVCEvictorReady),
	}

	for _, cond := range subConditions {
		if cond == nil {
			continue
		}
		// Existing WVA resources remain operational with autoscaling disabled. Keep
		// the persistent warning visible without making the workload NotReady.
		if (cond.Type == ScalingReady || cond.Type == PrefillScalingReady) && cond.Reason == WVAUnsupportedReason {
			continue
		}
		if cond.IsFalse() {
			in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(WorkloadReady, cond.Reason, cond.Message)
			return
		}
	}
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(WorkloadReady)
}

func (in *LLMInferenceService) MarkPresetsCombinedReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(PresetsCombined)
}

func (in *LLMInferenceService) MarkPresetsCombinedNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(PresetsCombined, reason, messageFormat, messageA...)
}

// MarkPresetsCombinedUnknown reports that the merged config could not be checked,
// as opposed to being rejected.
func (in *LLMInferenceService) MarkPresetsCombinedUnknown(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkUnknown(PresetsCombined, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkSchedulerWorkloadReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(SchedulerWorkloadReady)
}

func (in *LLMInferenceService) MarkSchedulerWorkloadNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(SchedulerWorkloadReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkSchedulerWorkloadUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(SchedulerWorkloadReady)
}

func (in *LLMInferenceService) MarkTokenizerReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(TokenizerReady)
}

func (in *LLMInferenceService) MarkTokenizerNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(TokenizerReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkTokenizerUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(TokenizerReady)
}

func (in *LLMInferenceService) MarkPreciseRoutingMode(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrueWithReason(PreciseRoutingMode, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkPreciseRoutingParametersValid() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(PreciseRoutingParametersValid)
}

func (in *LLMInferenceService) MarkPreciseRoutingParametersInvalid(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(PreciseRoutingParametersValid, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkPreciseRoutingParametersValidUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(PreciseRoutingParametersValid)
}

func (in *LLMInferenceService) MarkKVEventsPortIsolated() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(KVEventsPortIsolated)
}

func (in *LLMInferenceService) MarkKVEventsPortExposed(messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(KVEventsPortIsolated, KVEventsPortExposedReason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkKVEventsPortIsolatedUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(KVEventsPortIsolated)
}

func (in *LLMInferenceService) MarkTokenizerAssetsReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(TokenizerAssetsReady)
}

func (in *LLMInferenceService) MarkTokenizerAssetsNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(TokenizerAssetsReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkTokenizerAssetsUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(TokenizerAssetsReady)
}

func (in *LLMInferenceService) MarkGatewaysReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(GatewaysReady)
}

func (in *LLMInferenceService) MarkGatewaysReadyUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(GatewaysReady)
}

func (in *LLMInferenceService) MarkGatewaysNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(GatewaysReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkHTTPRoutesReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(HTTPRoutesReady)
}

func (in *LLMInferenceService) MarkHTTPRoutesNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(HTTPRoutesReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkHTTPRoutesReadyUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(HTTPRoutesReady)
}

func (in *LLMInferenceService) MarkInferencePoolReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(InferencePoolReady)
}

func (in *LLMInferenceService) MarkInferencePoolNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(InferencePoolReady, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkInferencePoolReadyUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(InferencePoolReady)
}

func (in *LLMInferenceService) MarkGroupReady() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(GroupReady)
}

func (in *LLMInferenceService) MarkGroupNotReady(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(GroupReady, reason, messageFormat, messageA...)
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(GroupDegraded)
}

func (in *LLMInferenceService) MarkGroupReadyUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(GroupReady)
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(GroupDegraded)
}

func (in *LLMInferenceService) MarkGroupDegraded(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrueWithReason(GroupDegraded, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkGroupNotDegraded() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(GroupDegraded)
}

func (in *LLMInferenceService) MarkPerModelPathsDropped(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrueWithReason(PerModelPathsDropped, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkPerModelPathsKept(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(PerModelPathsDropped, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkPerModelPathsDroppedUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(PerModelPathsDropped)
}

func (in *LLMInferenceService) MarkDisaggregatedSetUsed() {
	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(DisaggregatedSetUsed)
}

func (in *LLMInferenceService) MarkDisaggregatedSetNotUsed(reason, messageFormat string, messageA ...interface{}) {
	in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(DisaggregatedSetUsed, reason, messageFormat, messageA...)
}

func (in *LLMInferenceService) MarkDisaggregatedSetUsedUnset() {
	_ = in.GetConditionSet().Manage(in.GetStatus()).ClearCondition(DisaggregatedSetUsed)
}

func (in *LLMInferenceService) DetermineRouterReadiness() {
	subConditions := []*apis.Condition{
		in.GetStatus().GetCondition(GatewaysReady),
		in.GetStatus().GetCondition(HTTPRoutesReady),
		in.GetStatus().GetCondition(InferencePoolReady),
		in.GetStatus().GetCondition(SchedulerWorkloadReady),
		in.GetStatus().GetCondition(TokenizerReady),
	}

	for _, cond := range subConditions {
		if cond == nil {
			continue
		}
		if cond.IsFalse() {
			in.GetConditionSet().Manage(in.GetStatus()).MarkFalse(RouterReady, cond.Reason, cond.Message)
			return
		}
	}

	in.GetConditionSet().Manage(in.GetStatus()).MarkTrue(RouterReady)
}
