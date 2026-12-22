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
	"context"
	"fmt"
	"slices"

	"k8s.io/utils/ptr"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	kservevalidation "github.com/kserve/kserve/pkg/validation"
)

// +kubebuilder:webhook:path=/validate-serving-kserve-io-v1alpha1-llminferenceservice,mutating=false,failurePolicy=fail,sideEffects=None,groups=serving.kserve.io,resources=llminferenceservices,verbs=create;update,versions=v1alpha1,name=llminferenceservice.kserve-webhook-server.v1alpha1.validator,admissionReviewVersions=v1

// LLMInferenceServiceValidator is responsible for validating the LLMInferenceService resource
// when it is created, updated, or deleted.
// +kubebuilder:object:generate=false
type LLMInferenceServiceValidator struct {
	// InlineRouteDryRun, when set, dry-runs the inline route rules as
	// HTTPRoutes; see v1alpha2.LLMInferenceServiceValidator.
	InlineRouteDryRun v1alpha2.InlineRouteDryRunFunc
	// InlineRouteCap, when set, rejects inline rules that cannot fit the
	// HTTPRoutes the service may use; see v1alpha2.LLMInferenceServiceValidator.
	InlineRouteCap v1alpha2.InlineRouteCapFunc
}

var _ admission.Validator[*LLMInferenceService] = &LLMInferenceServiceValidator{}

func (l *LLMInferenceServiceValidator) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &LLMInferenceService{}).
		WithValidator(l).
		Complete()
}

func (l *LLMInferenceServiceValidator) ValidateCreate(ctx context.Context, llmSvc *LLMInferenceService) (admission.Warnings, error) {
	return l.validate(ctx, nil, llmSvc)
}

func (l *LLMInferenceServiceValidator) ValidateUpdate(ctx context.Context, prev, llmSvc *LLMInferenceService) (admission.Warnings, error) {
	if llmSvc.GetDeletionTimestamp() != nil {
		return admission.Warnings{}, nil
	}

	return l.validate(ctx, prev, llmSvc)
}

func (l *LLMInferenceServiceValidator) ValidateDelete(_ context.Context, _ *LLMInferenceService) (admission.Warnings, error) {
	// No validation needed for deletion
	return admission.Warnings{}, nil
}

func inlineRouteSpec(llmSvc *LLMInferenceService) *gwapiv1.HTTPRouteSpec {
	if r := llmSvc.Spec.Router; r != nil && r.Route != nil && r.Route.HTTP != nil {
		return r.Route.HTTP.Spec
	}
	return nil
}

func (l *LLMInferenceServiceValidator) validate(ctx context.Context, prev *LLMInferenceService, llmSvc *LLMInferenceService) (admission.Warnings, error) {
	logger := log.FromContext(ctx)
	logger.Info("Validating LLMInferenceService v1alpha1", "name", llmSvc.Name, "namespace", llmSvc.Namespace)

	confidentialWarnings, confidentialErrs := l.validateConfidential(llmSvc)
	warnings := make(admission.Warnings, 0, len(confidentialWarnings))
	warnings = append(warnings, confidentialWarnings...)
	var inlineRouteErrs field.ErrorList
	if r := llmSvc.Spec.Router; r != nil && r.Route != nil && r.Route.HTTP != nil && r.Route.HTTP.Spec != nil {
		inlineRouteErrs = slices.Concat(
			v1alpha2.ValidateHTTPRoutePaths(r.Route.HTTP.Spec, field.NewPath("spec", "router", "route", "http", "spec")),
			v1alpha2.ValidateHTTPRouteSize(r.Route.HTTP.Spec, field.NewPath("spec", "router", "route", "http", "spec")),
		)
	}

	allErrs := slices.Concat(
		l.validateRouterCrossFieldConstraints(llmSvc),
		l.validateTrafficFields(llmSvc),
		l.validateParallelismConstraints(llmSvc),
		l.validateSchedulerConfig(llmSvc),
		l.validateWVAConfig(prev, llmSvc),
		l.validateScaling(llmSvc),
		l.validateKVCacheOffloading(llmSvc),
		l.validateRolloutStrategy(llmSvc),
		l.validateLoRAAdapters(llmSvc),
		kservevalidation.ValidateManagedDRAAnnotations(llmSvc.GetAnnotations()),
		l.validateModelExpress(llmSvc),
		confidentialErrs,
		v1alpha2.ValidateLoRAModelRoutingStrategyAnnotation(llmSvc.Spec.Annotations, field.NewPath("spec", "annotations")),
		v1alpha2.ValidateHTTPRouteMaxShardsAnnotation(llmSvc.Spec.Annotations, field.NewPath("spec", "annotations")),
		inlineRouteErrs,
		v1alpha2.ValidateRouteRuleNamingAnnotation(llmSvc.Spec.Annotations, field.NewPath("spec", "annotations")),
		kservevalidation.ValidateDisaggregatedSetAnnotation(llmSvc.Spec.Annotations, field.NewPath("spec", "annotations")),
		kservevalidation.ValidateLocalModelCachePolicyAnnotation(llmSvc.Annotations, field.NewPath("metadata", "annotations")),
		l.validateImmutable(prev, llmSvc),
	)

	// Last and only on an otherwise valid spec, as it calls the API server. An
	// update that leaves the inline route alone has nothing new to check, so a
	// metadata or workload write does not depend on the HTTPRoute API.
	var prevSpec *gwapiv1.HTTPRouteSpec
	var prevAnnotations map[string]string
	if prev != nil {
		prevSpec = inlineRouteSpec(prev)
		prevAnnotations = prev.Spec.Annotations
	}
	spec := inlineRouteSpec(llmSvc)
	checkCtx, cancel := v1alpha2.InlineRouteCheckContext(ctx)
	defer cancel()
	// No rendered spec dry-run skip: the controller sends that as v1alpha2.
	if len(allErrs) == 0 &&
		(v1alpha2.InlineRouteCapInputChanged(prevSpec, spec, prevAnnotations, llmSvc.Spec.Annotations) ||
			prev != nil && v1alpha2.InlineRouteBaseRefsEditChecked(checkCtx, l.InlineRouteCap, llmSvc.Namespace, spec, llmSvc.Spec.Annotations, prev.Spec.BaseRefs, llmSvc.Spec.BaseRefs)) {
		capWarnings, capErrs := v1alpha2.CheckInlineRouteCap(checkCtx, l.InlineRouteCap, llmSvc.Namespace, llmSvc.Spec.Annotations, llmSvc.Spec.BaseRefs,
			spec, field.NewPath("spec", "router", "route", "http", "spec"))
		warnings = append(warnings, capWarnings...)
		allErrs = append(allErrs, capErrs...)
	}
	if len(allErrs) == 0 && !v1alpha2.InlineRouteUnchanged(prevSpec, spec) {
		dryRunWarnings, dryRunErrs := v1alpha2.DryRunInlineRouteSpec(checkCtx, l.InlineRouteDryRun, llmSvc.Namespace, llmSvc.Name,
			spec, field.NewPath("spec", "router", "route", "http", "spec"))
		warnings = append(warnings, dryRunWarnings...)
		allErrs = append(allErrs, dryRunErrs...)
	}

	if len(allErrs) == 0 {
		logger.V(2).Info("LLMInferenceService v1alpha1 is valid", "llmisvc", llmSvc)
		return warnings, nil
	}

	return warnings, apierrors.NewInvalid(
		LLMInferenceServiceGVK.GroupKind(),
		llmSvc.Name, allErrs)
}

// validateWVAConfig keeps the WVA fields readable for upgrade compatibility.
// Existing WVA configuration may remain unchanged or be removed, but adding or
// modifying it is rejected because WVA is no longer reconciled.
func (l *LLMInferenceServiceValidator) validateWVAConfig(prev, llmSvc *LLMInferenceService) field.ErrorList {
	var allErrs field.ErrorList
	validateWorkload := func(path *field.Path, oldWorkload, newWorkload *WorkloadSpec) {
		var oldWVA, newWVA *WVASpec
		if oldWorkload != nil && oldWorkload.Scaling != nil {
			oldWVA = oldWorkload.Scaling.WVA
		}
		if newWorkload != nil && newWorkload.Scaling != nil {
			newWVA = newWorkload.Scaling.WVA
		}
		if newWVA != nil && oldWVA == nil {
			allErrs = append(allErrs, field.Forbidden(path.Child("scaling", "wva"),
				"WVA autoscaling is no longer supported; remove spec.scaling.wva and use direct KEDA scaling if needed"))
		} else if newWVA != nil && !equality.Semantic.DeepEqual(oldWVA, newWVA) {
			allErrs = append(allErrs, field.Forbidden(path.Child("scaling", "wva"),
				"WVA autoscaling is no longer supported; existing WVA configuration must remain unchanged or be removed"))
		}
	}

	var oldSpec *LLMInferenceServiceSpec
	if prev != nil {
		oldSpec = &prev.Spec
	}
	validateWorkload(field.NewPath("spec"), workloadSpec(oldSpec), workloadSpec(&llmSvc.Spec))
	var oldPrefill, newPrefill *WorkloadSpec
	if oldSpec != nil {
		oldPrefill = oldSpec.Prefill
	}
	newPrefill = llmSvc.Spec.Prefill
	validateWorkload(field.NewPath("spec", "prefill"), oldPrefill, newPrefill)
	return allErrs
}

func workloadSpec(spec *LLMInferenceServiceSpec) *WorkloadSpec {
	if spec == nil {
		return nil
	}
	return &spec.WorkloadSpec
}

func (l *LLMInferenceServiceValidator) validateRouterCrossFieldConstraints(llmSvc *LLMInferenceService) field.ErrorList {
	router := llmSvc.Spec.Router
	if router == nil || router.Route == nil {
		return field.ErrorList{}
	}

	routerPath := field.NewPath("spec").Child("router")
	gatewayPath := routerPath.Child("gateway")
	gwRefsPath := gatewayPath.Child("refs")
	routePath := routerPath.Child("route")
	httpRoutePath := routePath.Child("http")
	httpRouteRefs := httpRoutePath.Child("refs")
	httpRouteSpec := httpRoutePath.Child("spec")

	httpRoute := router.Route.HTTP
	if httpRoute == nil {
		return field.ErrorList{}
	}

	var allErrs field.ErrorList

	// Both refs and spec cannot be used together
	if len(httpRoute.Refs) > 0 && httpRoute.Spec != nil {
		allErrs = append(allErrs, field.Invalid(
			httpRoutePath,
			httpRoute,
			fmt.Sprintf("unsupported configuration: cannot use both custom HTTPRoute refs ('%s') and an inline route spec ('%s'); "+
				"choose one",
				httpRouteRefs, httpRouteSpec,
			),
		),
		)
	}

	// User-defined routes (refs) cannot be used with managed gateway (empty gateway config)
	if len(httpRoute.Refs) > 0 && router.Gateway != nil && len(router.Gateway.Refs) == 0 {
		allErrs = append(allErrs, field.Invalid(
			httpRouteRefs,
			httpRoute.Refs,
			fmt.Sprintf("unsupported configuration: custom HTTP routes ('%s') cannot be used with a managed gateway ('%s'); "+
				"either remove '%s' or set '%s'",
				httpRouteRefs, gatewayPath, httpRouteRefs, gwRefsPath,
			),
		))
	}

	// Managed route spec referring to the gateway cannot be used with user-defined gateway refs
	if httpRoute.Spec != nil && len(httpRoute.Spec.ParentRefs) > 0 &&
		router.Gateway != nil && len(router.Gateway.Refs) > 0 {
		allErrs = append(allErrs, field.Invalid(
			httpRoutePath.Child("spec"),
			httpRoute.Spec,
			fmt.Sprintf("unsupported configuration: managed HTTP route spec ('%s') cannot be used with custom gateway refs ('%s'); "+
				"either remove '%s' or '%s.parentRefs'",
				httpRouteSpec, gwRefsPath, gwRefsPath, httpRouteSpec,
			),
		))
	}

	return allErrs
}

func (l *LLMInferenceServiceValidator) validateParallelismConstraints(llmSvc *LLMInferenceService) field.ErrorList {
	var allErrs field.ErrorList

	allErrs = append(allErrs, l.validateWorkloadParallelism(field.NewPath("spec"), &llmSvc.Spec.WorkloadSpec)...)

	if llmSvc.Spec.Prefill != nil {
		allErrs = append(allErrs, l.validateWorkloadParallelism(field.NewPath("spec").Child("prefill"), llmSvc.Spec.Prefill)...)
	}

	return allErrs
}

func (l *LLMInferenceServiceValidator) validateWorkloadParallelism(basePath *field.Path, workload *WorkloadSpec) field.ErrorList {
	var allErrs field.ErrorList

	if workload.Worker != nil && workload.Parallelism == nil {
		allErrs = append(allErrs, field.Invalid(
			basePath.Child("worker"),
			workload.Worker,
			"when worker is specified, parallelism must be configured for either data parallelism or pipeline parallelism",
		))
		return allErrs
	}

	if workload.Parallelism == nil {
		return field.ErrorList{}
	}

	parallelismPath := basePath.Child("parallelism")
	parallelism := workload.Parallelism

	if workload.Worker != nil && !parallelism.IsDataParallel() && !parallelism.IsPipelineParallel() {
		allErrs = append(allErrs, field.Invalid(
			basePath.Child("worker"),
			workload.Worker,
			"when worker is specified, parallelism must be configured for either data parallelism or pipeline parallelism",
		))
	}

	if parallelism.IsPipelineParallel() && parallelism.IsDataParallel() {
		allErrs = append(allErrs, field.Invalid(
			parallelismPath,
			parallelism,
			"cannot set both pipeline parallelism and data parallelism (data or dataLocal) simultaneously",
		))
	}

	// Data and DataLocal must always be set together
	if (parallelism.Data != nil) != (parallelism.DataLocal != nil) {
		if parallelism.Data != nil && parallelism.DataLocal == nil {
			allErrs = append(allErrs, field.Invalid(
				parallelismPath.Child("dataLocal"),
				parallelism.DataLocal,
				"dataLocal must be set when data is set",
			))
		}
		if parallelism.DataLocal != nil && parallelism.Data == nil {
			allErrs = append(allErrs, field.Invalid(
				parallelismPath.Child("data"),
				parallelism.Data,
				"data must be set when dataLocal is set",
			))
		}
	}

	if parallelism.Pipeline != nil && *parallelism.Pipeline <= 0 {
		allErrs = append(allErrs, field.Invalid(
			parallelismPath.Child("pipeline"),
			*parallelism.Pipeline,
			"pipeline parallelism must be greater than 0",
		))
	}

	if parallelism.Data != nil && *parallelism.Data <= 0 {
		allErrs = append(allErrs, field.Invalid(
			parallelismPath.Child("data"),
			*parallelism.Data,
			"data parallelism must be greater than 0",
		))
	}

	if parallelism.DataLocal != nil && *parallelism.DataLocal <= 0 {
		allErrs = append(allErrs, field.Invalid(
			parallelismPath.Child("dataLocal"),
			*parallelism.DataLocal,
			"dataLocal parallelism must be greater than 0",
		))
	}

	return allErrs
}

func (l *LLMInferenceServiceValidator) validateImmutable(prev *LLMInferenceService, curr *LLMInferenceService) field.ErrorList {
	var allErrs field.ErrorList
	if prev == nil {
		return allErrs
	}

	specPath := field.NewPath("spec")

	allErrs = append(allErrs, l.validateImmutableParallelism(specPath, prev.Spec.Parallelism, curr.Spec.Parallelism)...)
	if curr.Spec.Prefill != nil && prev.Spec.Prefill != nil {
		allErrs = append(allErrs, l.validateImmutableParallelism(specPath.Child("prefill"), prev.Spec.Prefill.Parallelism, curr.Spec.Prefill.Parallelism)...)
	}

	return allErrs
}

func (l *LLMInferenceServiceValidator) validateImmutableParallelism(basePath *field.Path, prev *ParallelismSpec, curr *ParallelismSpec) field.ErrorList {
	var allErrs field.ErrorList
	if pSize, cSize := ptr.Deref(prev.GetSize(), 1), ptr.Deref(curr.GetSize(), 1); cSize != pSize {
		allErrs = append(allErrs, immutable(
			basePath.Child("parallelism"),
			cSize,
			fmt.Sprintf("total parallelism size is immutable, previous size %d, curr size %d", pSize, cSize),
		))
	}
	return allErrs
}

func (l *LLMInferenceServiceValidator) validateSchedulerConfig(svc *LLMInferenceService) field.ErrorList {
	var allErrs field.ErrorList

	if svc.Spec.Router == nil || svc.Spec.Router.Scheduler == nil {
		return allErrs
	}

	schedulerPath := field.NewPath("spec", "router", "scheduler")

	if svc.Spec.Router.Scheduler.Replicas != nil && *svc.Spec.Router.Scheduler.Replicas <= 0 {
		allErrs = append(allErrs, field.Invalid(schedulerPath.Child("replicas"), *svc.Spec.Router.Scheduler.Replicas, "scheduler replicas must be greater than zero"))
	}

	if svc.Spec.Router.Scheduler.Config == nil {
		return allErrs
	}

	configPath := schedulerPath.Child("config")

	if svc.Spec.Router.Scheduler.Config.Ref == nil && svc.Spec.Router.Scheduler.Config.Inline == nil {
		allErrs = append(allErrs, field.Invalid(
			configPath,
			svc.Spec.Router.Scheduler.Config,
			"either inline or ref is required",
		))
	}

	if svc.Spec.Router.Scheduler.Config.Inline != nil && svc.Spec.Router.Scheduler.Config.Ref != nil {
		allErrs = append(allErrs, field.Invalid(
			configPath,
			svc.Spec.Router.Scheduler.Config,
			"both inline and ref are set, either specify inline or ref",
		))
	}

	if svc.Spec.Router.Scheduler.Config.Inline != nil && len(svc.Spec.Router.Scheduler.Config.Inline.Raw) < 3 /* we expect at least a few characters '{...}' */ {
		allErrs = append(allErrs, field.Invalid(
			configPath.Child("inline"),
			svc.Spec.Router.Scheduler.Config.Inline,
			"inline configuration is invalid",
		))
	}

	if svc.Spec.Router.Scheduler.Config.Ref != nil {
		if svc.Spec.Router.Scheduler.Config.Ref.Name == "" {
			allErrs = append(allErrs, field.Invalid(
				configPath.Child("ref", "name"),
				svc.Spec.Router.Scheduler.Config.Ref,
				"name is empty",
			))
		}
	}

	return allErrs
}

func (l *LLMInferenceServiceValidator) validateScaling(llmSvc *LLMInferenceService) field.ErrorList {
	var allErrs field.ErrorList

	// Validate scaling on the main (decode) workload
	allErrs = append(allErrs, l.validateWorkloadScaling(field.NewPath("spec"), &llmSvc.Spec.WorkloadSpec)...)

	// Validate scaling on the prefill workload, if present
	if llmSvc.Spec.Prefill != nil {
		allErrs = append(allErrs, l.validateWorkloadScaling(field.NewPath("spec").Child("prefill"), llmSvc.Spec.Prefill)...)
	}

	// Validate actuator backend consistency across decode and prefill.
	// Convert to the hub (v1alpha2) type and delegate to its exported validator so
	// the consistency rules live in exactly one place.
	decode := convertWorkloadSpecToV1Alpha2(&llmSvc.Spec.WorkloadSpec)
	var prefill *v1alpha2.WorkloadSpec
	if llmSvc.Spec.Prefill != nil {
		p := convertWorkloadSpecToV1Alpha2(llmSvc.Spec.Prefill)
		prefill = &p
	}
	allErrs = append(allErrs, v1alpha2.ValidateActuatorConsistency(&decode, prefill)...)

	return allErrs
}

func (l *LLMInferenceServiceValidator) validateWorkloadScaling(basePath *field.Path, workload *WorkloadSpec) field.ErrorList {
	// Convert to the hub (v1alpha2) type and delegate to its exported validator so
	// the scaling rules live in exactly one place.
	w := convertWorkloadSpecToV1Alpha2(workload)
	return v1alpha2.ValidateWorkloadScaling(basePath, &w)
}

func (l *LLMInferenceServiceValidator) validateKVCacheOffloading(llmSvc *LLMInferenceService) field.ErrorList {
	var allErrs field.ErrorList
	w := convertWorkloadSpecToV1Alpha2(&llmSvc.Spec.WorkloadSpec)
	allErrs = append(allErrs, v1alpha2.ValidateKVCacheOffloadingSpec(w.KVCacheOffloading, field.NewPath("spec", "kvCacheOffloading"))...)
	if llmSvc.Spec.Prefill != nil {
		prefill := convertWorkloadSpecToV1Alpha2(llmSvc.Spec.Prefill)
		allErrs = append(allErrs, v1alpha2.ValidateKVCacheOffloadingSpec(prefill.KVCacheOffloading, field.NewPath("spec", "prefill", "kvCacheOffloading"))...)
	}
	return allErrs
}

func (l *LLMInferenceServiceValidator) validateRolloutStrategy(llmSvc *LLMInferenceService) field.ErrorList {
	var allErrs field.ErrorList

	isMultiNode := llmSvc.Spec.Worker != nil
	w := convertWorkloadSpecToV1Alpha2(&llmSvc.Spec.WorkloadSpec)
	allErrs = append(allErrs, v1alpha2.ValidateWorkloadRolloutFields(field.NewPath("spec"), w.RolloutStrategy, isMultiNode)...)

	if llmSvc.Spec.Prefill != nil {
		prefillMultiNode := llmSvc.Spec.Prefill.Worker != nil
		p := convertWorkloadSpecToV1Alpha2(llmSvc.Spec.Prefill)
		allErrs = append(allErrs, v1alpha2.ValidateWorkloadRolloutFields(field.NewPath("spec").Child("prefill"), p.RolloutStrategy, prefillMultiNode)...)
	}

	return allErrs
}

// validateModelExpress validates the serving.kserve.io/exp-modelexpress-* annotations and,
// when the model URI is set on the service itself, that the mode can load it.
func (l *LLMInferenceServiceValidator) validateModelExpress(llmSvc *LLMInferenceService) field.ErrorList {
	var loraURIs []string
	if llmSvc.Spec.Model.LoRA != nil {
		for _, a := range llmSvc.Spec.Model.LoRA.Adapters {
			loraURIs = append(loraURIs, a.URI.String())
		}
	}
	errs := kservevalidation.ValidateModelExpress(llmSvc.GetAnnotations(), llmSvc.Spec.Model.URI.String(), loraURIs)
	// Native ModelExpress cannot honor the CacheRequired policy (see the
	// v1alpha2 twin of this check).
	if mode, _ := kservevalidation.ModelExpressModeFromAnnotations(llmSvc.GetAnnotations()); mode == kservevalidation.ModelExpressModeNative {
		if required, _ := kservevalidation.LocalModelCachePolicyRequired(llmSvc.GetAnnotations()); required {
			errs = append(errs, field.Invalid(
				field.NewPath("metadata", "annotations").Key(constants.LocalModelCachePolicyAnnotationKey),
				llmSvc.GetAnnotations()[constants.LocalModelCachePolicyAnnotationKey],
				fmt.Sprintf("%s=%s bypasses the local model cache, so it cannot honor annotation %s: %s; use %s instead or drop the cache policy",
					constants.ModelExpressModeAnnotationKey, kservevalidation.ModelExpressModeNative,
					constants.LocalModelCachePolicyAnnotationKey,
					constants.LocalModelCachePolicyCacheRequired, kservevalidation.ModelExpressModeLayered),
			))
		}
	}
	return errs
}

// validateConfidential validates the confidential spec on the model with the same rules as v1alpha2.
func (l *LLMInferenceServiceValidator) validateConfidential(llmSvc *LLMInferenceService) (admission.Warnings, field.ErrorList) {
	confidential := llmSvc.Spec.Model.Confidential
	if confidential == nil {
		return nil, nil
	}

	return kservevalidation.ValidateConfidentialSpec(
		confidential.Enabled,
		confidential.ResourceId,
		llmSvc.Spec.Model.URI.String(),
		field.NewPath("spec", "model"),
	)
}

func (l *LLMInferenceServiceValidator) validateLoRAAdapters(llmSvc *LLMInferenceService) field.ErrorList {
	if llmSvc.Spec.Model.LoRA == nil {
		return nil
	}
	hub := convertLoRASpecToV1Alpha2(llmSvc.Spec.Model.LoRA)
	return v1alpha2.ValidateLoRAAdapters(hub, ptr.Deref(llmSvc.Spec.Model.Name, llmSvc.Name), field.NewPath("spec", "model", "lora"))
}

// immutable returns a *Error indicating "unsupported mutation".
// This is used to report unsupported mutation of values.
func immutable(path *field.Path, value interface{}, detail string) *field.Error {
	return &field.Error{Type: field.ErrorTypeNotSupported, Field: path.String(), BadValue: value, Detail: detail}
}

func (l *LLMInferenceServiceValidator) validateTrafficFields(
	llmSvc *LLMInferenceService,
) field.ErrorList {
	router := llmSvc.Spec.Router
	if router == nil || router.Route == nil {
		return nil
	}

	route := router.Route
	routePath := field.NewPath("spec", "router", "route")
	var allErrs field.ErrorList

	hasGroup := route.Group != nil
	hasWeight := route.Weight != nil

	if !hasGroup && !hasWeight {
		return nil
	}

	if router.Ingress != nil {
		return field.ErrorList{field.Invalid(
			routePath.Child("group"),
			ptr.Deref(route.Group, ""),
			"traffic splitting requires Gateway API routing; the controller manages HTTPRoutes, not Ingress resources",
		)}
	}

	if hasWeight && !hasGroup {
		allErrs = append(allErrs, field.Required(
			routePath.Child("group"),
			"weight requires group",
		))
	}
	if hasGroup && !hasWeight {
		allErrs = append(allErrs, field.Required(
			routePath.Child("weight"),
			"group requires weight",
		))
	}

	if len(allErrs) > 0 {
		return allErrs
	}

	if route.HTTP != nil && route.HTTP.HasRefs() {
		allErrs = append(allErrs, field.Invalid(
			routePath.Child("group"),
			*route.Group,
			"traffic splitting cannot be used with custom HTTPRoute refs; controller-managed routes (route.http.spec or route.http: {}) are required",
		))
	}

	return allErrs
}
