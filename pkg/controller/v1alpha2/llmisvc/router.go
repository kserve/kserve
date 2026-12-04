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
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	"knative.dev/pkg/network"

	"k8s.io/apimachinery/pkg/types"

	"k8s.io/utils/ptr"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"knative.dev/pkg/kmeta"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	igwapiv1alpha2 "github.com/kserve/kserve/pkg/apis/gie/v1alpha2pool"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

// AnnotationInferencePoolMigrated records when the HTTPRoute has migrated to v1 InferencePool.
// Once set to "v1", traffic will never fall back to v1alpha2 even during transient failures.
const AnnotationInferencePoolMigrated = "serving.kserve.io/inference-pool-migrated"

const AnnotationModelBasedRoutingEnabled = "serving.kserve.io/model-based-routing-enabled"

// AnnotationModelBasedRoutingOnly leaves model-based routing as the only way a
// managed HTTPRoute reaches the model: the per-model path matches
// (/{namespace}/{name}/... and /publishers/{namespace}/models/{model}/...) are
// dropped. Externally referenced routes are never changed. It is read from two
// places:
//   - the service's spec.annotations, where a true or false value decides for
//     that service, so a preset or the service owner can opt in alone or opt
//     out of a Gateway-wide setting;
//   - the parent Gateways' metadata.annotations, consulted otherwise: every
//     parent Gateway of the route has to set it to true, because the route is
//     shared and one Gateway's setting would otherwise break path URLs on the
//     others.
//
// Values are read with strconv.ParseBool, unlike the exact "true" that
// AnnotationModelBasedRoutingEnabled requires; an empty value counts as unset.
//
// It needs model-based routing to be active for the service: the workload
// preset has to set AnnotationModelBasedRoutingEnabled, which marks a runtime
// that serves the publisher-qualified model name. Otherwise the model-routing
// matches are stripped first, and a route without model-routing matches keeps
// its paths, so a route never loses both. The PerModelPathsDropped condition
// reports the outcome.
const AnnotationModelBasedRoutingOnly = "serving.kserve.io/model-based-routing-only"

// AnnotationLoRAModelRoutingStrategy pins the LoRA routing strategy for one
// service, overriding the cluster-wide loraModelRoutingStrategy. Read from
// spec.annotations like AnnotationModelBasedRoutingEnabled, so a preset can
// carry it; absent or empty means the ConfigMap value applies.
const AnnotationLoRAModelRoutingStrategy = constants.LoRAModelRoutingStrategyAnnotationKey

const AnnotationRouteRuleNaming = constants.RouteRuleNamingAnnotationKey

// ErrPreconditionNotMet indicates a non-transient routing precondition failure
// (e.g. a required CRD is missing or the routing strategy cannot be applied).
// The caller should mark status and then return either nil or a
// reconcile.TerminalError - never a plain error, which would requeue with
// backoff against inputs that only a spec or ConfigMap change can fix.
var ErrPreconditionNotMet = errors.New("precondition not met")

// reconcileRouter handles the networking and routing components for the LLM service
// This includes schedulers, HTTP routes, and various validation checks
func (r *LLMISVCReconciler) reconcileRouter(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, cfg *Config) error {
	logger := log.FromContext(ctx).WithName("reconcileRouter")
	ctx = log.IntoContext(ctx, logger)

	logger.Info("Reconciling Router")

	// Ensure readiness is determined even if errors occur
	defer llmSvc.DetermineRouterReadiness()

	if !utils.GetForceStopRuntime(llmSvc) && managedInferencePoolMissingEndpointPickerRef(llmSvc) {
		const reason = "EndpointPickerRefMissing"
		message := "spec.router.scheduler.pool.spec.endpointPickerRef is required for a managed InferencePool"
		llmSvc.MarkGatewaysReadyUnset()
		llmSvc.MarkHTTPRoutesReadyUnset()
		llmSvc.MarkSchedulerWorkloadNotReady(reason, "%s", message)
		llmSvc.MarkInferencePoolNotReady(reason, "%s", message)
		return reconcile.TerminalError(errors.New(message))
	}

	// Ensure platform-specific preconditions are met before proceeding.
	// A non-transient precondition failure (e.g. missing CRD) marks status and stops
	// reconciliation without requeuing — the condition won't resolve by retrying.
	if err := r.ensureGatewayPreconditions(ctx, llmSvc); err != nil {
		if errors.Is(err, ErrPreconditionNotMet) {
			llmSvc.MarkHTTPRoutesNotReady("GatewayPreconditionNotMet", "%s", err.Error())
			// This branch returns before validateRouterReferences clears them, so a
			// retained False would shadow the reason DetermineRouterReadiness surfaces.
			llmSvc.MarkGatewaysReadyUnset()
			llmSvc.MarkInferencePoolReadyUnset()
			return nil
		}
		llmSvc.MarkHTTPRoutesNotReady("HTTPRouteReconcileError", "%s", err.Error())
		return fmt.Errorf("failed to ensure gateway preconditions: %w", err)
	}

	// Validate that referenced resources exist before proceeding
	if err := r.validateRouterReferences(ctx, llmSvc); err != nil {
		return err
	}

	// Reconcile the scheduler component that manages inference pools
	if err := r.reconcileScheduler(ctx, llmSvc); err != nil {
		return r.schedulerReconcileError(llmSvc, err)
	}

	// Reconcile HTTP routes for traffic routing
	// We do not support Gateway's spec, when creating HTTPRoutes either the default gateway or those provided
	// as refs are attached to reconciled routes
	resolvedGWs, err := r.reconcileHTTPRoutes(ctx, llmSvc, cfg)
	if err != nil {
		if errors.Is(err, ErrPreconditionNotMet) {
			// The strategy the ConfigMap names cannot be applied to this spec.
			// Retrying re-renders the same inputs, so stop until one of them changes:
			// the spec and ConfigMap watches re-enqueue the service, and the terminal
			// error still surfaces through the reconcile log and event. The render
			// failed before any write, so a route from an earlier reconcile still
			// routes as before; a new service has none.
			llmSvc.MarkHTTPRoutesNotReady("RoutingPreconditionNotMet", "%s; any existing HTTPRoute keeps its previous matches", err.Error())
			return reconcile.TerminalError(fmt.Errorf("failed to reconcile HTTP routes: %w", err))
		}
		if apierrors.IsInvalid(err) {
			// A verdict on the route this spec and the ingress ConfigMap generate, rather
			// than a write that failed: the input is what has to change, and retrying
			// re-sends the same bytes. Its own reason so an operator can tell "edit the
			// spec" from "the cluster is having a moment" without reading the message.
			llmSvc.MarkHTTPRoutesNotReady("InvalidHTTPRoute", "%s", err.Error())
			return reconcile.TerminalError(fmt.Errorf("failed to reconcile HTTP routes: %w", err))
		}
		llmSvc.MarkHTTPRoutesNotReady("HTTPRouteReconcileError", "%s", err.Error())
		return fmt.Errorf("failed to reconcile HTTP routes: %w", err)
	}

	// Reconcile platform-specific networking resources
	if err := r.reconcileRouterPlatformNetworking(ctx, llmSvc); err != nil {
		llmSvc.MarkHTTPRoutesNotReady("PlatformNetworkingReconcileError", "Failed to reconcile platform networking: %v", err.Error())
		return fmt.Errorf("failed to reconcile router platform networking: %w", err)
	}

	// Evaluate the subconditions to determine overall router health
	if err := r.EvaluateInferencePoolConditions(ctx, llmSvc, resolvedGWs); err != nil {
		return fmt.Errorf("failed to evaluate Inference Pool conditions: %w", err)
	}

	r.EvaluateGatewayConditions(ctx, llmSvc, resolvedGWs)

	return nil
}

func (r *LLMISVCReconciler) schedulerReconcileError(llmSvc *v1alpha2.LLMInferenceService, err error) error {
	var unsupported *unsupportedSchedulerPluginError
	if errors.As(err, &unsupported) {
		llmSvc.MarkSchedulerWorkloadNotReady("UnsupportedSchedulerPlugin", "%s", unsupported.Error())
		r.Eventf(llmSvc, corev1.EventTypeWarning, "UnsupportedSchedulerPlugin", "%s", unsupported.Error())
		return reconcile.TerminalError(unsupported)
	}

	llmSvc.MarkSchedulerWorkloadNotReady("SchedulerReconcileError", "Failed to reconcile scheduler: %v", err.Error())
	return fmt.Errorf("failed to reconcile scheduler: %w", err)
}

// reconcileHTTPRoutes manages HTTPRoute resources for traffic routing.
// It handles both custom routes (via refs) and generated routes (via spec), and settles
// HTTPRoutesReady from the route objects it holds - evaluating here rather than in the
// caller keeps readiness off a re-read through a cache that may still hold the pre-write
// revision. Returns the resolved gateways discovered during URL assembly so the caller
// can pass them to the remaining evaluators without re-fetching.
func (r *LLMISVCReconciler) reconcileHTTPRoutes(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, cfg *Config) ([]ResolvedGateway, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling HTTPRoute")

	expectedHTTPRoute, renderErr := r.expectedHTTPRoute(ctx, llmSvc, cfg)

	if utils.GetForceStopRuntime(llmSvc) || llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Route == nil {
		llmSvc.MarkGroupReadyUnset()
		llmSvc.MarkPerModelPathsDroppedUnset()
		// Gateways referenced in the spec are still part of the routing topology here,
		// so they are returned for condition evaluation even though no HTTPRoute exists.
		resolvedGWs, err := r.updateRoutingStatus(ctx, llmSvc)
		if err != nil {
			return nil, err
		}
		if err := Delete(ctx, r, llmSvc, expectedHTTPRoute); err != nil {
			return nil, err
		}
		r.EvaluateHTTPRouteConditions(ctx, llmSvc, nil)
		return resolvedGWs, nil
	}

	// Checked only after the stop path above, which needs just the route's
	// identity: a strategy failure must not block teardown, and nothing below
	// may run against an incomplete spec.
	if renderErr != nil {
		return nil, fmt.Errorf("failed to render HTTPRoute: %w", renderErr)
	}

	// Before group injection: it keeps a rule on the service's own backend when
	// any of its matches is a per-model path, so stripping afterwards would
	// change which rules get the weighted group backends.
	var perModelPaths perModelPathsDecision
	if llmSvc.Spec.Router.Route.HTTP.HasSpec() {
		var err error
		if perModelPaths, err = r.applyModelBasedRoutingOnly(ctx, llmSvc, cfg, expectedHTTPRoute); err != nil {
			return nil, fmt.Errorf("failed to render HTTPRoute: %w", err)
		}
	}

	// Inject group members' backendRefs for traffic splitting.
	// Non-grouped members clear any stale GroupReady condition.
	var groupMatching, groupDivergent []resolvedMember
	if llmSvc.Spec.Router.HasGroup() {
		var err error
		groupMatching, groupDivergent, err = r.injectGroupBackendRefs(ctx, llmSvc, expectedHTTPRoute)
		if err != nil {
			return nil, err
		}
	} else {
		llmSvc.MarkGroupReadyUnset()
		if llmSvc.Status.Router != nil {
			llmSvc.Status.Router.Group = nil
		}
	}

	// Collect any explicitly referenced HTTPRoutes
	referencedRoutes, err := r.collectReferencedRoutes(ctx, llmSvc)
	if err != nil {
		return nil, fmt.Errorf("failed to collect referenced routes: %w", err)
	}

	route := llmSvc.Spec.Router.Route

	// If using custom routes via refs, delete our own
	if route.HTTP.HasRefs() {
		if err := Delete(ctx, r, llmSvc, expectedHTTPRoute); err != nil {
			return nil, err
		}
	}

	if route.HTTP.HasSpec() {
		// Model name collisions affect publisher paths and model-routing
		// headers. Headers carry the declared model name; publisher paths
		// carry its publisherModelPath, so distinct names can share a path.
		// Run unconditionally because publisher paths are always present.
		others := &v1alpha2.LLMInferenceServiceList{}
		if err := r.List(ctx, others, client.InNamespace(llmSvc.Namespace)); err != nil {
			logger.Error(err, "failed to list LLMISVCs for model name collision check")
		} else if collisions := findModelNameCollisions(llmSvc, others.Items); len(collisions) > 0 {
			r.Eventf(llmSvc, corev1.EventTypeWarning, "ModelNameCollision",
				"model name %q overlaps with %s in namespace %s; "+
					"shared publisher paths and model-routing headers cause the gateway to shadow one service. "+
					"Reachable at its own address %s/%s; safe to ignore if traffic splitting is planned",
				ptr.Deref(llmSvc.Spec.Model.Name, llmSvc.Name),
				strings.Join(collisions, ", "), llmSvc.Namespace,
				llmSvc.Namespace, llmSvc.Name)
		}

		if err := Reconcile(ctx, r, llmSvc, &gwapiv1.HTTPRoute{}, expectedHTTPRoute, semanticHTTPRouteIsEqual); err != nil {
			var invalid *apierrors.StatusError
			if apierrors.IsInvalid(err) && errors.As(err, &invalid) {
				// Report the API server's own field errors rather than Update's
				// "failed to get defaults for" wrapper.
				err = invalid
			}
			return nil, fmt.Errorf("failed to reconcile HTTPRoute %s/%s: %w", expectedHTTPRoute.GetNamespace(), expectedHTTPRoute.GetName(), err)
		}
		referencedRoutes = append(referencedRoutes, expectedHTTPRoute)
	}

	// After the route write, so the condition describes the stored route; any
	// earlier return leaves the previous value, as the stored route is
	// unchanged. The zero value clears it for externally referenced routes.
	perModelPaths.markOn(llmSvc)

	// Apply group status after the route write so status reflects committed state.
	if groupMatching != nil {
		r.applyGroupStatus(llmSvc, groupMatching, groupDivergent)
	}

	resolvedGWs, err := r.updateRoutingStatus(ctx, llmSvc, referencedRoutes...)
	if err != nil {
		return nil, err
	}

	r.EvaluateHTTPRouteConditions(ctx, llmSvc, referencedRoutes)

	return resolvedGWs, nil
}

// collectReferencedRoutes gathers all HTTPRoutes referenced by the service
// This is used for status updates and condition evaluation
func (r *LLMISVCReconciler) collectReferencedRoutes(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) ([]*gwapiv1.HTTPRoute, error) {
	if llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Route == nil || !llmSvc.Spec.Router.Route.HTTP.HasRefs() {
		return nil, nil
	}

	referencedRoutes := make([]*gwapiv1.HTTPRoute, 0, len(llmSvc.Spec.Router.Route.HTTP.Refs))

	// Fetch each referenced route
	for _, routeRef := range llmSvc.Spec.Router.Route.HTTP.Refs {
		route := &gwapiv1.HTTPRoute{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: llmSvc.GetNamespace(), Name: routeRef.Name}, route); err != nil {
			if apierrors.IsNotFound(err) {
				// Skip missing routes - validation is handled separately
				continue
			}
			return referencedRoutes, fmt.Errorf("failed to get HTTPRoute %s/%s: %w", llmSvc.GetName(), routeRef.Name, err)
		}

		referencedRoutes = append(referencedRoutes, route)
	}

	return referencedRoutes, nil
}

// expectedHTTPRoute creates the HTTPRoute specification for this service
// This route is created when the service specifies inline routing configuration.
// The returned route is always non-nil so callers that only need its identity
// (e.g. deletion) can use it even when the model-routing transform fails; on a
// non-nil error the returned route's spec is incomplete and must not be
// written to the cluster.
func (r *LLMISVCReconciler) expectedHTTPRoute(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, cfg *Config) (*gwapiv1.HTTPRoute, error) {
	httpRoute := &gwapiv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kmeta.ChildName(llmSvc.GetName(), "-kserve-route"),
			Namespace: llmSvc.GetNamespace(),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
			Labels: RouterLabels(llmSvc),
		},
	}

	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Route != nil && llmSvc.Spec.Router.Route.HTTP.HasSpec() {
		httpRoute.Spec = *llmSvc.Spec.Router.Route.HTTP.Spec.DeepCopy()

		// The route preset ships modality rules for the omni runtime. Strip
		// them for every other runtime so they do not consume the Gateway API
		// rule and match caps that LoRA adapter expansion needs; this runs
		// before the expansion so modality matches are not duplicated first.
		if !isOmniRuntime(llmSvc.Spec.Runtime) {
			httpRoute.Spec.Rules = stripModalityRouteRules(httpRoute.Spec.Rules)
		}

		if r.isModelBasedRoutingEnabled(ctx, llmSvc, cfg) {
			if err := applyLoRAModelRouting(httpRoute.Spec.Rules, llmSvc, cfg); err != nil {
				return httpRoute, err
			}
		} else {
			httpRoute.Spec.Rules = stripModelBasedRoutingRules(
				httpRoute.Spec.Rules,
				cfg.ModelBasedRoutingHeaderName,
			)
		}

		if err := applyRouteRuleNaming(httpRoute.Spec.Rules, llmSvc, cfg); err != nil {
			return httpRoute, err
		}
	}

	// Migration logic: check if we should switch from v1alpha2 to v1 InferencePool
	// Only applies to managed routes with a scheduler (not using external pool refs)
	if llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil ||
		llmSvc.Spec.Router.Scheduler.Pool.HasRef() {
		return httpRoute, nil
	}

	logger := log.FromContext(ctx).WithValues("migration", "InferencePool")

	curr := &gwapiv1.HTTPRoute{}
	routeExists := r.Get(ctx, client.ObjectKeyFromObject(httpRoute), curr) == nil

	const v1MigrationValue = "v1"
	var isMigrated bool
	var infPoolV1Alpha2Support, infPoolV1Support metav1.ConditionStatus

	if routeExists {
		migrationValue, hasMigrationAnnotation := curr.Annotations[AnnotationInferencePoolMigrated]
		isMigrated = hasMigrationAnnotation && migrationValue == v1MigrationValue
		infPoolV1Alpha2Support = IsInferencePoolV1Alpha2Supported(curr)
		infPoolV1Support = IsInferencePoolV1Supported(curr)
	}

	// Multiple target ports require v1 even before the gateway reports support.
	// Single-port pools retain the migration path for older gateway controllers.
	// Switch to v1 if:
	// - Gateway accepted v1 (route using v1 and ResolvedRefs=True), OR
	// - Gateway rejected v1alpha2 (route using v1alpha2 and ResolvedRefs=False/InvalidKind), OR
	// - Already migrated (annotation exists - one-way lock)
	if inferencePoolRequiresV1(&llmSvc.Spec) || isMigrated || infPoolV1Support == metav1.ConditionTrue || infPoolV1Alpha2Support == metav1.ConditionFalse {
		// Switch backendRef to v1 API group
		for i := range httpRoute.Spec.Rules {
			for j := range httpRoute.Spec.Rules[i].BackendRefs {
				if isDefaultBackendRef(llmSvc, httpRoute.Spec.Rules[i].BackendRefs[j].BackendRef) {
					httpRoute.Spec.Rules[i].BackendRefs[j].Group = ptr.To(gwapiv1.Group(constants.InferencePoolV1APIGroupName))
				}
			}
		}
		// Persist migration annotation
		if httpRoute.Annotations == nil {
			httpRoute.Annotations = make(map[string]string, 1)
		}
		httpRoute.Annotations[AnnotationInferencePoolMigrated] = v1MigrationValue

		logger.Info("Using InferencePool v1 API for HTTPRoute",
			"isMigrated", isMigrated,
			"infPoolV1Support", infPoolV1Support,
			"infPoolV1Alpha2Support", infPoolV1Alpha2Support,
			"httproute.curr.spec", curr.Spec,
			"httproute.curr.status", curr.Status,
			"httproute.expected.spec", httpRoute.Spec,
		)
	} else {
		// Not migrated yet, use v1alpha2
		for i := range httpRoute.Spec.Rules {
			for j := range httpRoute.Spec.Rules[i].BackendRefs {
				if isDefaultBackendRef(llmSvc, httpRoute.Spec.Rules[i].BackendRefs[j].BackendRef) {
					httpRoute.Spec.Rules[i].BackendRefs[j].Group = ptr.To(gwapiv1.Group(constants.InferencePoolV1Alpha2APIGroupName))
				}
			}
		}

		logger.Info("Using InferencePool v1alpha2 API for HTTPRoute",
			"isMigrated", isMigrated,
			"infPoolV1Support", infPoolV1Support,
			"infPoolV1Alpha2Support", infPoolV1Alpha2Support,
			"httproute.curr.spec", curr.Spec,
			"httproute.curr.status", curr.Status,
			"httproute.expected.spec", httpRoute.Spec,
		)
	}

	return httpRoute, nil
}

func (r *LLMISVCReconciler) updateRoutingStatus(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, routes ...*gwapiv1.HTTPRoute) ([]ResolvedGateway, error) {
	logger := log.FromContext(ctx)

	if utils.GetForceStopRuntime(llmSvc) {
		llmSvc.Status.Router = nil
		llmSvc.Status.URL = nil
		llmSvc.Status.Address = nil //nolint:staticcheck // retained for schema compatibility
		llmSvc.Status.Addresses = nil
		llmSvc.MarkHTTPRoutesNotReady("Stopped", "Service is stopped")
		return nil, nil
	}

	if llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Route == nil {
		// No KServe-managed or referenced HTTPRoute exists, so gateways cannot be
		// discovered through route parentRefs. Resolve them from spec.router.gateway.refs
		// instead: an external controller (Envoy AI Gateway, agentgateway, ...) attaches
		// the InferencePool to that Gateway with its own route type, which KServe neither
		// sees nor needs to understand.
		specGateways, err := r.resolveSpecRefGateways(ctx, llmSvc)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve referenced gateways: %w", err)
		}

		if len(specGateways) > 0 {
			if llmSvc.Status.Router == nil {
				llmSvc.Status.Router = &v1alpha2.RouterStatus{}
			}
			// No HTTPRoutes are listed for these gateways: the attaching route is
			// owned by the gateway implementation and is not a KServe concern.
			llmSvc.Status.Router.Gateways = observedGatewaysFromResolved(specGateways)
			// A routing group is defined on the route, so none can exist here. Clear it
			// explicitly now that status.router survives this path.
			llmSvc.Status.Router.Group = nil
		} else {
			llmSvc.Status.Router = nil
		}

		urlFn := apis.HTTPS
		statusCfg, err := r.loadConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to load config: %w", err)
		}
		if !statusCfg.EnableTLS {
			urlFn = apis.HTTP
		}
		// External URLs are deliberately not synthesized here: without the attaching
		// route, the hostname and path it serves are unknowable, and a fabricated
		// address is worse than none. A URL left from a route the service no longer has
		// is cleared for the same reason.
		llmSvc.Status.URL = nil
		llmSvc.Status.Addresses = []v1alpha2.SourcedAddress{{
			Addressable: duckv1.Addressable{
				URL: urlFn(network.GetServiceHostname(
					kmeta.ChildName(llmSvc.GetName(), "-kserve-workload-svc"),
					llmSvc.GetNamespace(),
				)),
			},
		}}
		// Deduplicated only now: observed status above needs the sectionName of every
		// ref, while readiness evaluation needs each Gateway once.
		return uniqueResolvedGateways(specGateways), nil
	}

	cfg, err := r.loadConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}

	var discovered []DiscoveredURL
	var allResolved []ResolvedGateway
	for _, route := range routes {
		resolvedGWs, err := DiscoverGateways(ctx, r.Client, route)
		if err != nil {
			return nil, fmt.Errorf("failed to discover gateways for route %s/%s: %w", route.GetNamespace(), route.GetName(), err)
		}
		allResolved = append(allResolved, resolvedGWs...)
		urls, err := DiscoverURLs(ctx, r.Client, resolvedGWs, route, *cfg)
		if IgnoreNoURLsDiscovered(err) != nil {
			return nil, fmt.Errorf("failed to discover URL for route %s/%s: %w", route.GetNamespace(), route.GetName(), err)
		}
		discovered = append(discovered, urls...)
	}

	if len(routes) > 0 {
		if llmSvc.Status.Router == nil {
			llmSvc.Status.Router = &v1alpha2.RouterStatus{}
		}
		llmSvc.Status.Router.Gateways = BuildObservedGateways(routes)
	}

	additional, err := r.discoverAdditionalURLs(ctx, llmSvc, discovered)
	if err != nil {
		return nil, fmt.Errorf("failed to discover additional URLs: %w", err)
	}
	discovered = append(discovered, additional...)

	slices.SortStableFunc(discovered, func(a, b DiscoveredURL) int {
		return cmp.Compare(a.URL.String(), b.URL.String())
	})

	externalURLs := FilterExternalURLs(discovered)
	if len(externalURLs) == 0 {
		logger.Info("no external URL discovered, using internal address")
		if len(discovered) > 0 {
			llmSvc.Status.URL = preferPathBasedURL(discovered, llmSvc.Namespace, llmSvc.Name, cfg.UrlScheme)
		} else {
			llmSvc.Status.URL = nil
		}
	} else {
		llmSvc.Status.URL = preferPathBasedURL(externalURLs, llmSvc.Namespace, llmSvc.Name, "")
	}

	llmSvc.Status.Addresses = make([]v1alpha2.SourcedAddress, 0, len(discovered))
	for _, d := range discovered {
		llmSvc.Status.Addresses = append(llmSvc.Status.Addresses, SourcedAddress(ctx, d, llmSvc))
	}

	// spec.router.gateway.refs is deliberately not merged in here. When a route exists it
	// resolves its own gateways, and pool readiness requires every gateway in scope to
	// have accepted the pool. A gateway declared in refs but not a parent of any route
	// never has the pool attached, so including it would pin the service at
	// WaitingForGateway for that gateway. The observed topology stays consistent with
	// the readiness scope for the same reason.

	// Deduplicate resolved gateways for downstream condition evaluation.
	return uniqueResolvedGateways(allResolved), nil
}

// preferPathBasedURL selects the first URL whose path starts with
// /{namespace}/{name}, preferring the one matching preferredScheme
// when multiple candidates exist.
func preferPathBasedURL(urls []DiscoveredURL, namespace, name, preferredScheme string) *apis.URL {
	prefix := "/" + namespace + "/" + name
	var firstPathMatch *apis.URL
	for _, u := range urls {
		if strings.HasPrefix(u.URL.Path, prefix) {
			if preferredScheme != "" && u.URL.Scheme == preferredScheme {
				return u.URL
			}
			if firstPathMatch == nil {
				firstPathMatch = u.URL
			}
		}
	}
	if firstPathMatch != nil {
		return firstPathMatch
	}
	return urls[0].URL
}

func RouterLabels(llmSvc *v1alpha2.LLMInferenceService) map[string]string {
	labels := map[string]string{
		constants.KubernetesComponentLabelKey: constants.LLMComponentRouter,
		constants.KubernetesAppNameLabelKey:   llmSvc.GetName(),
		constants.KubernetesPartOfLabelKey:    constants.LLMInferenceServicePartOfValue,
	}
	if llmSvc.Spec.Router.HasGroup() {
		labels[constants.LLMRoutingGroupLabelKey] = *llmSvc.Spec.Router.Route.Group
	}
	return labels
}

func semanticHTTPRouteIsEqual(e *gwapiv1.HTTPRoute, c *gwapiv1.HTTPRoute) bool {
	// Rules are fully controller-generated. Compare them exactly so removed LoRA
	// matches and group backends are removed from the stored route.
	//
	// ParentRefs and Hostnames require a subset comparison because the API server
	// may default fields such as ParentRef.Namespace.
	return equality.Semantic.DeepEqual(e.Spec.Rules, c.Spec.Rules) &&
		equality.Semantic.DeepDerivative(e.Spec.ParentRefs, c.Spec.ParentRefs) &&
		equality.Semantic.DeepDerivative(e.Spec.Hostnames, c.Spec.Hostnames) &&
		equality.Semantic.DeepDerivative(e.Labels, c.Labels) &&
		!hasStaleControllerLabels(e.Labels, c.Labels) &&
		equality.Semantic.DeepDerivative(e.Annotations, c.Annotations)
}

// hasStaleControllerLabels returns true when the current object carries a
// controller-managed label that the expected object does not. DeepDerivative
// alone misses this case because it only checks that expected is a subset of
// current - it never flags removals.
func hasStaleControllerLabels(expected, current map[string]string) bool {
	for _, key := range controllerManagedLabelKeys {
		_, inCurrent := current[key]
		_, inExpected := expected[key]
		if inCurrent && !inExpected {
			return true
		}
	}
	return false
}

var controllerManagedLabelKeys = []string{
	constants.LLMRoutingGroupLabelKey,
}

// EvaluateGatewayConditions evaluates the readiness of all Gateways referenced by the LLMInferenceService
// and updates the GatewaysReady condition accordingly. The resolved slice is provided by
// updateRoutingStatus so that gateways are not re-fetched from the API server.
func (r *LLMISVCReconciler) EvaluateGatewayConditions(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, resolved []ResolvedGateway) {
	logger := log.FromContext(ctx).WithName("evaluateGatewayConditions")

	if utils.GetForceStopRuntime(llmSvc) {
		llmSvc.MarkGatewaysNotReady("Stopped", "Service is stopped")
		return
	}

	// If no router or gateway configuration, mark as ready to clear any previous stopped state
	if llmSvc.Spec.Router == nil || !llmSvc.Spec.Router.Gateway.HasRefs() {
		logger.Info("No Gateway references found, skipping Gateway condition evaluation")
		llmSvc.MarkGatewaysReadyUnset()
		return
	}

	gateways := make([]*gwapiv1.Gateway, 0, len(resolved))
	for _, resolvedGateway := range resolved {
		gateways = append(gateways, resolvedGateway.Gateway)
	}

	notReadyGateways := EvaluateGatewayReadiness(ctx, gateways)

	if len(notReadyGateways) > 0 {
		gatewayNames := make([]string, len(notReadyGateways))
		for i, gw := range notReadyGateways {
			gatewayNames[i] = fmt.Sprintf("%s/%s", gw.Namespace, gw.Name)
		}
		llmSvc.MarkGatewaysNotReady("GatewaysNotReady", "The following Gateways are not ready: %v", gatewayNames)
		logger.V(2).Info("Some referenced Gateways are not ready", "gateways", notReadyGateways)
		return
	}
	llmSvc.MarkGatewaysReady()
	logger.Info("All referenced Gateways are ready")
}

// CollectReferencedGateways retrieves all Gateway objects referenced in the LLMInferenceService spec
func (r *LLMISVCReconciler) CollectReferencedGateways(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) ([]*gwapiv1.Gateway, error) {
	if llmSvc.Spec.Router == nil || !llmSvc.Spec.Router.Gateway.HasRefs() {
		return nil, nil
	}

	// Use a map to ensure gateways are not repeated (keyed by namespace/name)
	gatewayMap := make(map[string]*gwapiv1.Gateway)
	routes, err := r.collectReferencedRoutes(ctx, llmSvc)
	if err != nil {
		return nil, fmt.Errorf("failed to collect referenced routes: %w", err)
	}
	for _, route := range routes {
		discoveredGateways, err := DiscoverGateways(ctx, r.Client, route)
		if err != nil {
			return nil, fmt.Errorf("failed to discover gateways: %w", err)
		}
		for _, gateway := range discoveredGateways {
			key := gateway.Gateway.Namespace + "/" + gateway.Gateway.Name
			gatewayMap[key] = gateway.Gateway
		}
	}

	for _, ref := range llmSvc.Spec.Router.Gateway.Refs {
		gateway := &gwapiv1.Gateway{}
		gatewayKey := types.NamespacedName{
			Name:      string(ref.Name),
			Namespace: string(ref.Namespace),
		}

		// If namespace is not specified, use the same namespace as the LLMInferenceService
		if gatewayKey.Namespace == "" {
			gatewayKey.Namespace = llmSvc.GetNamespace()
		}

		err := r.Get(ctx, gatewayKey, gateway)
		if err != nil {
			return nil, fmt.Errorf("failed to get Gateway %s: %w", gatewayKey, err)
		}

		key := gateway.Namespace + "/" + gateway.Name
		gatewayMap[key] = gateway
	}

	// Convert map values to slice
	gateways := make([]*gwapiv1.Gateway, 0, len(gatewayMap))
	for _, gw := range gatewayMap {
		gateways = append(gateways, gw)
	}

	return gateways, nil
}

// EvaluateHTTPRouteConditions settles HTTPRoutesReady from the routes the reconcile pass
// already holds, so readiness never depends on re-reading an object through a cache that
// may still hold the pre-write revision.
func (r *LLMISVCReconciler) EvaluateHTTPRouteConditions(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, routes []*gwapiv1.HTTPRoute) {
	logger := log.FromContext(ctx).WithName("evaluateHTTPRouteConditions")

	if utils.GetForceStopRuntime(llmSvc) {
		llmSvc.MarkHTTPRoutesNotReady("Stopped", "Service is stopped")
		return
	}

	if llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Route == nil || llmSvc.Spec.Router.Route.HTTP == nil {
		logger.V(2).Info("No HTTPRoute configuration found, clearing HTTPRoutesReady condition")
		llmSvc.MarkHTTPRoutesReadyUnset()
		return
	}

	if len(routes) == 0 {
		// A service declaring an inline route always has that route in the list by the
		// time this runs. Getting here means the caller did not observe it, which must
		// not read as ready.
		if llmSvc.Spec.Router.Route.HTTP.HasSpec() {
			llmSvc.MarkHTTPRoutesNotReady("HTTPRouteNotObserved", "The managed HTTPRoute has not been observed yet")
			return
		}
		llmSvc.MarkHTTPRoutesReady()
		return
	}

	notReadyRoutes := EvaluateHTTPRouteReadiness(ctx, routes)
	if len(notReadyRoutes) == 0 {
		llmSvc.MarkHTTPRoutesReady()
		logger.V(2).Info("All HTTPRoutes are ready", "routes", routes)
		return
	}

	// Split routes carrying a gateway controller verdict from those no controller has
	// written an Accepted condition for. Only the former can be diagnosed from their
	// conditions; the latter are still in flight. Formatting the whole status for those
	// would embed pointer addresses that differ on every decode, so the message - and
	// with it the condition - would never settle.
	rejected := make([]string, 0, len(notReadyRoutes))
	pending := make([]string, 0, len(notReadyRoutes))
	for _, route := range notReadyRoutes {
		if cond := findNonReadyGatewayCondition(route); cond != nil {
			rejected = append(rejected, fmt.Sprintf("%s/%s: %s=%s (reason %q, message %q)", route.Namespace, route.Name, cond.Type, cond.Status, cond.Reason, cond.Message))
			continue
		}
		pending = append(pending, fmt.Sprintf("%s/%s", route.Namespace, route.Name))
	}

	// Both groups are reported whenever both exist - a rejected route must not hide the
	// ones still waiting. The reason names whichever group is blocking on its own.
	switch {
	case len(rejected) > 0 && len(pending) > 0:
		llmSvc.MarkHTTPRoutesNotReady("HTTPRoutesNotReady",
			"The following HTTPRoutes are not ready: %v; still waiting for a Gateway to accept: %v", rejected, pending)
	case len(rejected) > 0:
		llmSvc.MarkHTTPRoutesNotReady("HTTPRoutesNotReady",
			"The following HTTPRoutes are not ready: %v", rejected)
	default:
		llmSvc.MarkHTTPRoutesNotReady("WaitingForGateway",
			"The following HTTPRoutes exist but no Gateway controller has accepted them yet: %v", pending)
	}
	logger.V(2).Info("Some HTTPRoutes are not ready", "routes", notReadyRoutes)
}

// EvaluateInferencePoolConditions evaluates the readiness of all Inference Pools in the LLMInferenceService
// and updates the InferencePoolReady condition accordingly.
// During the v1alpha2 to v1 migration, it checks both pool versions for managed pools
// and considers the pool ready if at least one is ready.
func (r *LLMISVCReconciler) EvaluateInferencePoolConditions(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, resolvedGWs []ResolvedGateway) error {
	logger := log.FromContext(ctx).WithName("EvaluateInferencePoolConditions")

	if utils.GetForceStopRuntime(llmSvc) {
		llmSvc.MarkInferencePoolNotReady("Stopped", "Service is stopped")
		return nil
	}

	// If no router or scheduler configuration, mark Inference Pools as ready (no Inference Pools to evaluate)
	if llmSvc.Spec.Router == nil || llmSvc.Spec.Router.Scheduler == nil {
		logger.V(2).Info("Scheduler is disabled, clearing InferencePoolReady condition")
		llmSvc.MarkInferencePoolReadyUnset()
		if llmSvc.Status.Router != nil {
			llmSvc.Status.Router.Scheduler = nil
		}
		return nil
	}

	// Resolve gateway identities once for pool parent matching. resolvedGWs comes from
	// the HTTPRoute parentRefs when a route exists, or from spec.router.gateway.refs when
	// none does, so this scope is populated even in BYO-gateway deployments that have no
	// managed HTTPRoute.
	//
	// Every gateway in scope has to accept the pool. Without a route, the external route
	// that attaches the pool is invisible to KServe, so a ref is only in scope once it
	// shows up in the pool's parents: with gateway.refs [a, b] and an external route that
	// attaches the pool only to a, b never gets a parent entry and must not be waited for.
	// evaluateRoutelessPool applies that rule.
	gatewayKeys := resolvedGatewayKeys(resolvedGWs)
	routeless := llmSvc.Spec.Router.Route == nil
	var inScope map[types.NamespacedName]struct{}
	if routeless {
		inScope = gatewaySet(gatewayKeys)
	}

	// For referenced pools (external), only check that pool
	if llmSvc.Spec.Router.Scheduler.Pool != nil && llmSvc.Spec.Router.Scheduler.Pool.Ref != nil && llmSvc.Spec.Router.Scheduler.Pool.Ref.Name != "" {
		poolRef := llmSvc.Spec.Router.Scheduler.Pool.Ref
		curr := &igwapi.InferencePool{}
		err := r.Get(ctx, types.NamespacedName{Namespace: llmSvc.Namespace, Name: poolRef.Name}, curr)
		if err != nil {
			err := fmt.Errorf("failed to fetch referenced Inference Pool %s/%s: %w", llmSvc.Namespace, poolRef.Name, err)
			llmSvc.MarkInferencePoolNotReady("InferencePoolFetchError", err.Error())
			return err
		}
		setRoutingPoolStatus(llmSvc,
			gwapiv1.ObjectReference{
				Group: gwapiv1.Group("inference.networking.k8s.io"),
				Kind:  "InferencePool",
				Name:  gwapiv1.ObjectName(poolRef.Name),
			},
			gwapiv1.ObjectReference{
				Group: "",
				Kind:  "Service",
				Name:  gwapiv1.ObjectName(llmSvc.Spec.Router.EPPServiceName(llmSvc)),
			},
		)
		if routeless {
			evaluateRoutelessPool(ctx, llmSvc, curr.Namespace, curr.Name, v1PoolAcceptance(curr, inScope))
			return nil
		}
		return r.evaluateInferencePoolCondition(ctx, llmSvc, curr, gatewayKeys)
	}

	// For managed pools, check both v1 and v1alpha2 pools during migration.
	// Both pool versions are created by the scheduler reconciler - they live in different
	// API groups and can coexist. During migration, the gateway may only accept one version.
	expected := r.expectedSchedulerInferencePool(ctx, llmSvc)
	poolName := expected.Name
	poolNamespace := expected.Namespace

	// Check v1 pool - scoped to only the gateways currently in use. Without this,
	// stale parent entries from previously-referenced gateways can block readiness.
	v1Pool := &igwapi.InferencePool{}
	v1Err := r.Get(ctx, types.NamespacedName{Namespace: poolNamespace, Name: poolName}, v1Pool)
	var v1Acceptance poolAcceptance
	v1Ready := false
	switch {
	case v1Err != nil:
	case routeless:
		v1Acceptance = v1PoolAcceptance(v1Pool, inScope)
		v1Ready = v1Acceptance.accepted()
	default:
		v1Ready = IsInferencePoolReadyForGateways(v1Pool, gatewayKeys)
	}

	// A ready legacy pool cannot establish readiness for multiple target ports.
	// It may remain from an earlier single-port configuration of this service.
	if inferencePoolRequiresV1(&llmSvc.Spec) {
		setRoutingPoolStatus(llmSvc,
			gwapiv1.ObjectReference{Group: gwapiv1.Group(constants.InferencePoolV1APIGroupName), Kind: "InferencePool", Name: gwapiv1.ObjectName(poolName)},
			gwapiv1.ObjectReference{Group: "", Kind: "Service", Name: gwapiv1.ObjectName(llmSvc.Spec.Router.EPPServiceName(llmSvc))},
		)
		if v1Err != nil {
			llmSvc.MarkInferencePoolNotReady("InferencePoolFetchError", "Failed to fetch v1 Inference Pool %s/%s: %v", poolNamespace, poolName, v1Err)
			if apierrors.IsNotFound(v1Err) {
				return nil
			}
			return fmt.Errorf("failed to fetch v1 Inference Pool %s/%s: %w", poolNamespace, poolName, v1Err)
		}
		if routeless {
			evaluateRoutelessPool(ctx, llmSvc, poolNamespace, poolName, v1Acceptance)
			return nil
		}
		return r.evaluateInferencePoolCondition(ctx, llmSvc, v1Pool, gatewayKeys)
	}

	// Check v1alpha2 pool - treat CRD-not-installed as "version unavailable" (not an error)
	v1alpha2Pool := &igwapiv1alpha2.InferencePool{}
	v1alpha2Err := r.Get(ctx, types.NamespacedName{Namespace: poolNamespace, Name: poolName}, v1alpha2Pool)
	var v1alpha2Acceptance poolAcceptance
	v1alpha2Ready := false
	switch {
	case v1alpha2Err != nil:
	case routeless:
		v1alpha2Acceptance = v1alpha2PoolAcceptance(v1alpha2Pool, inScope)
		v1alpha2Ready = v1alpha2Acceptance.accepted()
	default:
		v1alpha2Ready = IsInferencePoolV1Alpha2ReadyForGateways(v1alpha2Pool, gatewayKeys)
	}

	// Record the pool and EPP service refs in status - the pool name is deterministic
	// regardless of whether the pool is ready or even exists yet.
	// Use the API group of the pool version the gateway actually accepts. This is
	// consumed by resolveMemberBackendRef when building group HTTPRoute backendRefs,
	// so it must match the version the gateway supports. Default to v1alpha2 (the
	// pre-migration default) when neither version is ready yet.
	poolGroup := gwapiv1.Group(constants.InferencePoolV1Alpha2APIGroupName)
	if v1Ready {
		poolGroup = gwapiv1.Group(constants.InferencePoolV1APIGroupName)
	}
	setRoutingPoolStatus(llmSvc,
		gwapiv1.ObjectReference{
			Group: poolGroup,
			Kind:  "InferencePool",
			Name:  gwapiv1.ObjectName(poolName),
		},
		gwapiv1.ObjectReference{
			Group: "",
			Kind:  "Service",
			Name:  gwapiv1.ObjectName(llmSvc.Spec.Router.EPPServiceName(llmSvc)),
		},
	)

	logger.V(2).Info("Checking InferencePool readiness",
		"pool", poolNamespace+"/"+poolName,
		"v1Ready", v1Ready,
		"v1Err", v1Err,
		"v1alpha2Ready", v1alpha2Ready,
		"v1alpha2Err", v1alpha2Err,
	)

	// Without a route, each gateway may attach either copy, so one copy being ready is
	// not enough: a gateway rejecting the other copy must still block readiness.
	if routeless && (v1Err == nil || v1alpha2Err == nil) {
		evaluateRoutelessPool(ctx, llmSvc, poolNamespace, poolName, v1Acceptance, v1alpha2Acceptance)
		return nil
	}

	// If at least one is ready, mark as ready
	if v1Ready || v1alpha2Ready {
		llmSvc.MarkInferencePoolReady()
		logger.V(2).Info("Inference Pool is ready", "v1Ready", v1Ready, "v1alpha2Ready", v1alpha2Ready)
		return nil
	}

	// Neither is ready - report status from the one that exists (prefer v1 since it's the target)
	if v1Err == nil {
		return r.evaluateInferencePoolCondition(ctx, llmSvc, v1Pool, gatewayKeys)
	}

	if v1alpha2Err == nil {
		relevant := filterRelevantV1Alpha2Parents(v1alpha2Pool.Status.Parents, gatewayKeys, v1alpha2Pool.Namespace)
		if len(relevant) == 0 {
			llmSvc.MarkInferencePoolNotReady("WaitingForGateway",
				"Inference Pool %s/%s exists but no Gateway controller has accepted it yet", poolNamespace, poolName)
			return nil
		}
		for _, gw := range gatewayKeys {
			if !hasMatchingV1Alpha2PoolParent(gw, relevant, v1alpha2Pool.Namespace) {
				llmSvc.MarkInferencePoolNotReady("WaitingForGateway",
					"Inference Pool %s/%s is not yet accepted by gateway %s/%s",
					poolNamespace, poolName, gw.Namespace, gw.Name)
				return nil
			}
		}
		if cond := findNonReadyV1Alpha2Condition(relevant, string(igwapiv1alpha2.InferencePoolConditionAccepted), v1alpha2Pool.Generation); cond != nil {
			llmSvc.MarkInferencePoolNotReady("InferencePoolNotReady", fmt.Sprintf(
				"%s/%s: %v=%#v (reason %q, message %q)",
				poolNamespace,
				poolName,
				cond.Type,
				cond.Status,
				cond.Reason,
				cond.Message,
			))
		} else {
			llmSvc.MarkInferencePoolNotReady("InferencePoolNotReady", fmt.Sprintf("The inference pool %s/%s is not ready", poolNamespace, poolName))
		}
		return nil
	}

	// Both failed to fetch - distinguish between "not found" and transient errors
	if (apierrors.IsNotFound(v1Err) || meta.IsNoMatchError(v1Err)) &&
		(apierrors.IsNotFound(v1alpha2Err) || meta.IsNoMatchError(v1alpha2Err)) {
		llmSvc.MarkInferencePoolNotReady("InferencePoolFetchError",
			fmt.Sprintf("Inference Pool %s/%s not found (checked v1 and v1alpha2)", poolNamespace, poolName))
		return nil
	}

	// At least one was a transient error - return it so the controller requeues
	err := fmt.Errorf("failed to fetch Inference Pool %s/%s: v1: %w, v1alpha2: %w", poolNamespace, poolName, v1Err, v1alpha2Err)
	llmSvc.MarkInferencePoolNotReady("InferencePoolFetchError", err.Error())
	return err
}

// evaluateRoutelessPool sets InferencePoolReady for a service without a route from what each
// copy of its pool (v1, and v1alpha2 during the migration) says about spec.router.gateway.refs.
// The external route that attaches the pool is invisible to KServe, so a ref counts once a
// copy lists it among its parents. At least one copy has to list a ref, and every listing has
// to accept the pool, on whichever copy it appears. One copy being accepted therefore does not
// hide a gateway rejecting the other. Each copy was read in one pass over its parents, so the
// whole check is linear in the refs plus the parents.
//
// With no refs the spec names no gateway, and there may be none: a standalone gateway can
// call the EPP without any Gateway API object. The pool then says nothing about readiness,
// so InferencePoolReady is left unset, as GatewaysReady and HTTPRoutesReady are when they
// have nothing to evaluate. This asks the spec and not the resolved gateways, which are
// also empty when resolution found nothing. The cost is that no condition then looks at
// the pool: one that nothing attaches, or that a gateway rejects, still reads Ready=True.
// Gating on it instead would wait forever whenever nothing writes status.parents.
func evaluateRoutelessPool(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, namespace, name string, copies ...poolAcceptance) {
	if !llmSvc.Spec.Router.Gateway.HasRefs() {
		llmSvc.MarkInferencePoolReadyUnset()
		return
	}

	listed, pending := 0, false
	for _, c := range copies {
		if cond := c.rejected; cond != nil {
			llmSvc.MarkInferencePoolNotReady("InferencePoolNotReady", "%s/%s: %v=%#v (reason %q, message %q)",
				namespace, name, cond.Type, cond.Status, cond.Reason, cond.Message)
			return
		}
		listed += c.listed
		pending = pending || c.pending
	}

	switch {
	case listed == 0:
		llmSvc.MarkInferencePoolNotReady("WaitingForGateway",
			"Inference Pool %s/%s exists but no Gateway controller has accepted it yet", namespace, name)
	case pending:
		llmSvc.MarkInferencePoolNotReady("InferencePoolNotReady", "The inference pool %s/%s is not ready", namespace, name)
	default:
		llmSvc.MarkInferencePoolReady()
		log.FromContext(ctx).V(2).Info("Inference Pool is ready", "pool", namespace+"/"+name)
	}
}

// evaluateInferencePoolCondition evaluates a single v1 InferencePool and updates the condition.
// Only pool parents matching the given gateway keys are considered.
func (r *LLMISVCReconciler) evaluateInferencePoolCondition(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, curr *igwapi.InferencePool, gateways []types.NamespacedName) error {
	relevant := filterRelevantV1Parents(curr.Status.Parents, gateways, curr.Namespace)
	if len(relevant) == 0 {
		llmSvc.MarkInferencePoolNotReady("WaitingForGateway",
			"Inference Pool %s/%s exists but no Gateway controller has accepted it yet", curr.Namespace, curr.Name)
		return nil
	}

	for _, gw := range gateways {
		if !hasMatchingV1PoolParent(gw, relevant, curr.Namespace) {
			llmSvc.MarkInferencePoolNotReady("WaitingForGateway",
				"Inference Pool %s/%s is not yet accepted by gateway %s/%s",
				curr.Namespace, curr.Name, gw.Namespace, gw.Name)
			return nil
		}
	}

	if !allParentsAccepted(relevant, curr.Generation) {
		if cond := findNonReadyCondition(relevant, string(igwapi.InferencePoolConditionAccepted), curr.Generation); cond != nil {
			llmSvc.MarkInferencePoolNotReady("InferencePoolNotReady", fmt.Sprintf(
				"%s/%s: %v=%#v (reason %q, message %q)",
				curr.Namespace,
				curr.Name,
				cond.Type,
				cond.Status,
				cond.Reason,
				cond.Message,
			))
		} else {
			llmSvc.MarkInferencePoolNotReady("InferencePoolNotReady",
				fmt.Sprintf("The inference pool %s/%s is not ready", curr.Namespace, curr.Name))
		}
		return nil
	}

	llmSvc.MarkInferencePoolReady()
	log.FromContext(ctx).V(2).Info("Inference Pool is ready", "pool", curr)
	return nil
}

// observedGatewaysFromResolved projects resolved gateways into observed status when no
// KServe-managed HTTPRoute binds them, as in bring-your-own-gateway deployments where an
// external controller attaches the InferencePool. HTTPRoutes is left empty because the
// attaching route belongs to the gateway implementation.
//
// As in BuildObservedGateways, each Gateway gets one entry with its listeners merged.
// spec.router.gateway.refs is not validated for uniqueness, so it can repeat a Gateway or
// mix a whole-Gateway ref with listener pins. A ref without sectionName covers every
// listener, so any such ref leaves Listeners nil regardless of the pins beside it.
func observedGatewaysFromResolved(resolved []ResolvedGateway) []v1alpha2.ObservedGateway {
	if len(resolved) == 0 {
		return nil
	}

	type gatewayListeners struct {
		pinned []gwapiv1.SectionName
		all    bool
	}

	byGateway := make(map[types.NamespacedName]*gatewayListeners, len(resolved))
	for _, rg := range resolved {
		key := types.NamespacedName{Namespace: rg.Gateway.Namespace, Name: rg.Gateway.Name}
		gl, ok := byGateway[key]
		if !ok {
			gl = &gatewayListeners{}
			byGateway[key] = gl
		}
		if rg.ParentRef.SectionName == nil {
			gl.all = true
			continue
		}
		gl.pinned = append(gl.pinned, *rg.ParentRef.SectionName)
	}

	observed := make([]v1alpha2.ObservedGateway, 0, len(byGateway))
	for key, gl := range byGateway {
		var listeners []gwapiv1.SectionName
		if !gl.all {
			slices.Sort(gl.pinned)
			listeners = slices.Compact(gl.pinned)
		}

		observed = append(observed, v1alpha2.ObservedGateway{
			ObjectReference: gwapiv1.ObjectReference{
				Group:     gwapiv1.Group(gwapiv1.GroupName),
				Kind:      "Gateway",
				Name:      gwapiv1.ObjectName(key.Name),
				Namespace: ptr.To(gwapiv1.Namespace(key.Namespace)),
			},
			Listeners: listeners,
		})
	}

	slices.SortFunc(observed, func(a, b v1alpha2.ObservedGateway) int {
		if c := cmp.Compare(string(ptr.Deref(a.Namespace, "")), string(ptr.Deref(b.Namespace, ""))); c != 0 {
			return c
		}
		return cmp.Compare(string(a.Name), string(b.Name))
	})

	return observed
}

// BuildObservedGateways constructs the RouterStatus.Gateways slice from HTTPRoutes.
// Gateway references are derived from each route's spec.parentRefs.
// Gateways are deduplicated by namespace/name; listeners and HTTPRoutes
// are aggregated per unique gateway and sorted for stable DeepEqual.
func BuildObservedGateways(routes []*gwapiv1.HTTPRoute) []v1alpha2.ObservedGateway {
	if len(routes) == 0 {
		return nil
	}

	type accumulator struct {
		gwName    string
		gwNS      string
		listeners []gwapiv1.SectionName
		routes    []gwapiv1.ObjectReference
	}

	acc := map[string]*accumulator{}

	for _, route := range routes {
		ref := gwapiv1.ObjectReference{
			Group:     gwapiv1.Group(gwapiv1.GroupName),
			Kind:      "HTTPRoute",
			Name:      gwapiv1.ObjectName(route.Name),
			Namespace: ptr.To(gwapiv1.Namespace(route.Namespace)),
		}

		for _, parentRef := range route.Spec.ParentRefs {
			gwNS := string(ptr.Deref(parentRef.Namespace, gwapiv1.Namespace(route.Namespace)))
			gwName := string(parentRef.Name)
			key := gwNS + "/" + gwName

			if _, ok := acc[key]; !ok {
				acc[key] = &accumulator{gwName: gwName, gwNS: gwNS}
			}
			a := acc[key]

			if parentRef.SectionName != nil {
				a.listeners = append(a.listeners, *parentRef.SectionName)
			}

			alreadyAdded := false
			for _, existing := range a.routes {
				if existing.Name == ref.Name {
					alreadyAdded = true
					break
				}
			}
			if !alreadyAdded {
				a.routes = append(a.routes, ref)
			}
		}
	}

	keys := make([]string, 0, len(acc))
	for k := range acc {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	result := make([]v1alpha2.ObservedGateway, 0, len(acc))
	for _, key := range keys {
		a := acc[key]

		var listeners []gwapiv1.SectionName
		if len(a.listeners) > 0 {
			seen := map[gwapiv1.SectionName]struct{}{}
			for _, l := range a.listeners {
				if _, ok := seen[l]; !ok {
					seen[l] = struct{}{}
					listeners = append(listeners, l)
				}
			}
			slices.SortFunc(listeners, cmp.Compare)
		}

		slices.SortFunc(a.routes, func(x, y gwapiv1.ObjectReference) int {
			return cmp.Compare(string(x.Name), string(y.Name))
		})

		result = append(result, v1alpha2.ObservedGateway{
			ObjectReference: gwapiv1.ObjectReference{
				Group:     gwapiv1.Group(gwapiv1.GroupName),
				Kind:      "Gateway",
				Name:      gwapiv1.ObjectName(a.gwName),
				Namespace: ptr.To(gwapiv1.Namespace(a.gwNS)),
			},
			Listeners:  listeners,
			HTTPRoutes: a.routes,
		})
	}

	return result
}
