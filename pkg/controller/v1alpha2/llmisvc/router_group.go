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
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	kmeta "knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	v1alpha2 "github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

const reasonFinalizationPending = "FinalizationPending"

const groupFieldIndex = ".spec.router.route.group"

// resolvedMember holds the effective weight and backend for a single group member.
type resolvedMember struct {
	name       string
	modelNames []string
	weight     int32
	stopped    bool
	backendRef gwapiv1.BackendObjectReference
}

// setupGroupFieldIndex registers a field indexer on spec.router.route.group
// for efficient group member discovery without listing all LLMISVCs in a namespace.
func setupGroupFieldIndex(ctx context.Context, mgr client.FieldIndexer) error {
	return mgr.IndexField(ctx, &v1alpha2.LLMInferenceService{}, groupFieldIndex, groupIndexValue)
}

// groupIndexValue keys an LLMInferenceService by its namespace and group so
// members are looked up without listing the whole namespace.
func groupIndexValue(obj client.Object) []string {
	llmSvc := obj.(*v1alpha2.LLMInferenceService)
	if g := llmSvc.Spec.Router.Group(); g != nil {
		return []string{llmSvc.Namespace + "/" + *g}
	}
	return nil
}

// injectGroupBackendRefs post-processes the template-rendered HTTPRoute to add
// weighted backendRefs for all group members. Each member's route carries
// backendRefs for ALL members so the gateway can distribute traffic proportionally.
//
// Returns a groupResult for the caller to apply status after the route write.
func (r *LLMISVCReconciler) injectGroupBackendRefs(
	ctx context.Context,
	llmSvc *v1alpha2.LLMInferenceService,
	route *gwapiv1.HTTPRoute,
) (matching, divergent []resolvedMember, err error) {
	members, err := r.listGroupMembers(ctx, llmSvc)
	if err != nil {
		return nil, nil, fmt.Errorf("injecting group backends: %w", err)
	}

	resolved, err := r.resolveGroupMembers(filterEligibleMembers(members, llmSvc.Name))
	if err != nil {
		return nil, nil, err
	}

	// Only llmSvc has the merged spec, but its status can be older than the listed one.
	self := *llmSvc
	for i := range members {
		if members[i].Name == llmSvc.Name {
			self.Status = members[i].Status
		}
	}
	selfModels := resolvedModelNames(&self)
	selfSpecName := ptr.Deref(llmSvc.Spec.Model.Name, llmSvc.Name)

	for _, m := range resolved {
		if m.name == llmSvc.Name {
			m.backendRef = groupOwnerBackendRef(llmSvc, route, m.backendRef)
		}
		switch {
		case m.name == llmSvc.Name:
			// The listed copy has the stored spec, which can lack the model name from a baseRef.
			matching = append(matching, m)
		case len(m.modelNames) == 0:
			// Not known yet. Left out, like a running member that isn't routable.
			continue
		case m.stopped:
			// Stopped members have no status.Addresses. Compare against self's spec
			// model name rather than runtime-resolved names which may include
			// runtime-only aliases.
			if slices.Contains(m.modelNames, selfSpecName) {
				matching = append(matching, m)
			} else {
				divergent = append(divergent, m)
			}
		case slices.Equal(m.modelNames, selfModels):
			matching = append(matching, m)
		default:
			divergent = append(divergent, m)
		}
	}

	rewriteRulesForGroup(route, llmSvc, matching)

	return matching, divergent, nil
}

// The route is rendered from the merged spec before scheduler status is refreshed.
// Only a matching pool's status tells us which API group the gateway accepted.
func groupOwnerBackendRef(owner *v1alpha2.LLMInferenceService, route *gwapiv1.HTTPRoute, ref gwapiv1.BackendObjectReference) gwapiv1.BackendObjectReference {
	scheduler := owner.Spec.Router.Scheduler
	if scheduler == nil {
		ref.Group = nil
		ref.Kind = ptr.To(gwapiv1.Kind("Service"))
		ref.Name = gwapiv1.ObjectName(workloadServiceName(owner))
		return ref
	}

	name := gwapiv1.ObjectName(scheduler.InferencePoolName(owner))
	if ref.Name == name && ptr.Deref(ref.Kind, "") == "InferencePool" {
		return ref
	}
	ref.Kind = ptr.To(gwapiv1.Kind("InferencePool"))
	ref.Name = name
	ref.Group = ptr.To(gwapiv1.Group(constants.InferencePoolV1APIGroupName))
	if scheduler.Pool.HasRef() {
		return ref
	}
	for _, rule := range route.Spec.Rules {
		for _, backend := range rule.BackendRefs {
			if isDefaultBackendRef(owner, backend.BackendRef) && backend.Group != nil {
				ref.Group = backend.Group
				return ref
			}
		}
	}
	return ref
}

// resolveGroupMembers reads each member's backendRef from their status.
// Members without scheduler status use the workload Service as their backend.
func (r *LLMISVCReconciler) resolveGroupMembers(
	members []v1alpha2.LLMInferenceService,
) ([]resolvedMember, error) {
	resolved := make([]resolvedMember, 0, len(members))
	for i := range members {
		m := &members[i]
		stopped := utils.GetForceStopRuntime(m)
		w := ptr.Deref(m.Spec.Router.Weight(), 0)

		backendRef, err := resolveMemberBackendRef(m)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve backend for member %s: %w", m.Name, err)
		}

		resolved = append(resolved, resolvedMember{
			name:       m.Name,
			modelNames: resolvedModelNames(m),
			weight:     w,
			stopped:    stopped,
			backendRef: backendRef,
		})
	}

	slices.SortFunc(resolved, func(a, b resolvedMember) int {
		return cmp.Compare(a.name, b.name)
	})

	return resolved, nil
}

// resolvedModelNames returns the deduplicated, sorted set of model names
// served by a member. Prefers status.Addresses (which reflects baseRef merges)
// over raw spec. Names are compared as declared, without the publisher prefix,
// so a member without path URLs (AnnotationModelBasedRoutingOnly) compares
// equal to peers serving the same models. A stopped member has no addresses.
// With baseRefs its recorded model name is used, and nil returned without one.
func resolvedModelNames(m *v1alpha2.LLMInferenceService) []string {
	publisherPrefix := fullyQualifiedModelName(m.Namespace, "")
	var names []string
	for _, addr := range m.Status.Addresses {
		names = append(names, declaredModelNames(addr, publisherPrefix)...)
	}

	if len(names) > 0 {
		slices.Sort(names)
		return slices.Compact(names)
	}

	name := ptr.Deref(m.Spec.Model.Name, m.Name)
	if utils.GetForceStopRuntime(m) && len(m.Spec.BaseRefs) > 0 {
		recorded, ok := m.Status.Annotations[constants.LLMStoppedModelNameAnnotationKey]
		if !ok {
			return nil
		}
		name = recorded
	}
	names = append(names, name)
	if m.Spec.Model.LoRA != nil {
		for _, a := range m.Spec.Model.LoRA.Adapters {
			if a.Name != nil {
				names = append(names, *a.Name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// recordStoppedModelName keeps the merged model name of a stopped member for its
// peers, which only see the stored spec. Call once the baseRefs are merged, or
// when they can't be merged and no name is recorded yet.
func recordStoppedModelName(llmSvc *v1alpha2.LLMInferenceService) {
	if !utils.GetForceStopRuntime(llmSvc) || !llmSvc.Spec.Router.HasGroup() || len(llmSvc.Spec.BaseRefs) == 0 {
		delete(llmSvc.Status.Annotations, constants.LLMStoppedModelNameAnnotationKey)
		return
	}
	if llmSvc.Status.Annotations == nil {
		llmSvc.Status.Annotations = map[string]string{}
	}
	llmSvc.Status.Annotations[constants.LLMStoppedModelNameAnnotationKey] = ptr.Deref(llmSvc.Spec.Model.Name, llmSvc.Name)
}

// declaredModelNames recovers the model names as declared in the spec from the
// names an address lists. A model-routing address lists each model only by its
// publisher-qualified name, so the prefix is trimmed once. A path-based address
// lists each model under both names. Count occurrences because a qualified
// alias may also be another model's declared name. Consume shorter names first,
// pairing each with one qualified occurrence, independently of list order.
func declaredModelNames(addr v1alpha2.SourcedAddress, publisherPrefix string) []string {
	names := make([]string, 0, len(addr.Models))
	if addr.URL != nil && IsModelRoutingURL(addr.URL) {
		for _, model := range addr.Models {
			names = append(names, strings.TrimPrefix(model.Name, publisherPrefix))
		}
		return names
	}

	counts := make(map[string]int, len(addr.Models))
	var candidates []string
	for _, model := range addr.Models {
		if counts[model.Name] == 0 {
			candidates = append(candidates, model.Name)
		}
		counts[model.Name]++
	}
	slices.SortFunc(candidates, func(a, b string) int {
		return cmp.Compare(len(a), len(b))
	})
	for _, declared := range candidates {
		qualified := publisherPrefix + declared
		for counts[declared] > 0 && counts[qualified] > 0 {
			names = append(names, declared)
			counts[declared]--
			counts[qualified]--
		}
	}
	return names
}

// resolveMemberBackendRef reads the member's backend from its status or spec.
func resolveMemberBackendRef(
	member *v1alpha2.LLMInferenceService,
) (gwapiv1.BackendObjectReference, error) {
	if member.Spec.Router != nil &&
		member.Spec.Router.Scheduler != nil &&
		member.Spec.Router.Scheduler.Pool.HasRef() {
		return gwapiv1.BackendObjectReference{
			Group: ptr.To(gwapiv1.Group(constants.InferencePoolV1APIGroupName)),
			Kind:  ptr.To(gwapiv1.Kind("InferencePool")),
			Name:  gwapiv1.ObjectName(member.Spec.Router.Scheduler.Pool.Ref.Name),
			Port:  ptr.To(gwapiv1.PortNumber(8000)),
		}, nil
	}

	if member.Status.Router != nil &&
		member.Status.Router.Scheduler != nil &&
		member.Status.Router.Scheduler.InferencePool != nil {
		pool := member.Status.Router.Scheduler.InferencePool
		return gwapiv1.BackendObjectReference{
			Group: ptr.To(pool.Group),
			Kind:  ptr.To(pool.Kind),
			Name:  pool.Name,
			Port:  ptr.To(gwapiv1.PortNumber(8000)),
		}, nil
	}

	svcName := workloadServiceName(member)
	if svcName != "" {
		return gwapiv1.BackendObjectReference{
			Kind: ptr.To(gwapiv1.Kind("Service")),
			Name: gwapiv1.ObjectName(svcName),
			Port: ptr.To(gwapiv1.PortNumber(8000)),
		}, nil
	}

	return gwapiv1.BackendObjectReference{}, fmt.Errorf(
		"member %s/%s has no scheduler status and no workload service",
		member.Namespace, member.Name)
}

// finalizeGroupMembership ensures other members' routes no longer reference
// this member's backend before allowing deletion to proceed. Returns true when
// all members have converged, false when still waiting.
func (r *LLMISVCReconciler) finalizeGroupMembership(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (bool, error) {
	if !llmSvc.Spec.Router.HasGroup() {
		return true, nil
	}

	logger := log.FromContext(ctx)

	members, err := r.listGroupMembers(ctx, llmSvc)
	if err != nil {
		return false, fmt.Errorf("finalizing group membership: %w", err)
	}

	for i := range members {
		if members[i].Name == llmSvc.Name || !members[i].DeletionTimestamp.IsZero() {
			continue
		}
		route := &gwapiv1.HTTPRoute{}
		routeKey := types.NamespacedName{
			Name:      kmeta.ChildName(members[i].GetName(), "-kserve-route"),
			Namespace: members[i].GetNamespace(),
		}
		if err := r.Get(ctx, routeKey, route); err != nil {
			// An uninstalled Gateway API holds no reference to release; erroring
			// here would block deletion forever.
			if ignoreMissing(r.Client, err) {
				continue
			}
			return false, fmt.Errorf("checking member route %s for stale backendRefs: %w", routeKey.Name, err)
		}
		if routeReferencesMember(route, llmSvc) {
			logger.Info("Waiting for member to remove backendRef before deletion",
				"member", members[i].Name)
			llmSvc.MarkGroupNotReady(reasonFinalizationPending,
				"waiting for member %s to remove backendRef before deletion", members[i].Name)
			return false, nil
		}
	}

	return true, nil
}

// routeReferencesMember reports whether any rule still carries a backendRef for
// member's backend.
func routeReferencesMember(route *gwapiv1.HTTPRoute, member *v1alpha2.LLMInferenceService) bool {
	for _, rule := range route.Spec.Rules {
		for _, ref := range rule.BackendRefs {
			if backendRefersTo(ref, route.Namespace, member) {
				return true
			}
		}
	}
	return false
}

// backendRefersTo reports whether ref addresses one of member's backends.
// Backend identity comes from isExpectedBackendRef, the same matcher the group
// rewrite uses, so an explicitly referenced InferencePool is recognised here too.
// The namespace guard is additional: a ref may name another namespace's
// identically named backend.
func backendRefersTo(ref gwapiv1.HTTPBackendRef, routeNamespace string, member *v1alpha2.LLMInferenceService) bool {
	// An unset or empty namespace means the route's own namespace.
	refNamespace := string(ptr.Deref(ref.Namespace, ""))
	if refNamespace == "" {
		refNamespace = routeNamespace
	}
	if refNamespace != member.Namespace {
		return false
	}
	return isExpectedBackendRef(member, ref.BackendRef)
}

// listGroupMembers returns all LLMISVCs in the same namespace with the same group.
func (r *LLMISVCReconciler) listGroupMembers(
	ctx context.Context,
	llmSvc *v1alpha2.LLMInferenceService,
) ([]v1alpha2.LLMInferenceService, error) {
	group := llmSvc.Spec.Router.Group()
	if group == nil {
		return nil, nil
	}
	list := &v1alpha2.LLMInferenceServiceList{}
	if err := r.List(ctx, list,
		client.InNamespace(llmSvc.Namespace),
		client.MatchingFields{groupFieldIndex: llmSvc.Namespace + "/" + *group},
	); err != nil {
		return nil, fmt.Errorf("failed to list group members for group %q: %w", *group, err)
	}
	return list.Items, nil
}

// filterEligibleMembers returns non-terminating members that are routable or
// force-stopped. Self always passes. Force-stopped members bypass the routable
// check so they remain visible in group status with stopped=true.
func filterEligibleMembers(members []v1alpha2.LLMInferenceService, selfName string) []v1alpha2.LLMInferenceService {
	eligible := make([]v1alpha2.LLMInferenceService, 0, len(members))
	for i := range members {
		if !members[i].DeletionTimestamp.IsZero() {
			continue
		}
		if members[i].Name != selfName &&
			!utils.GetForceStopRuntime(&members[i]) &&
			!isMemberRoutable(&members[i]) {
			continue
		}
		eligible = append(eligible, members[i])
	}
	return eligible
}

// isMemberRoutable reports whether a member's backend can take traffic from a
// peer's route: its scheduler path (InferencePool, EPP, tokenizer) is ready
// when configured, and every configured workload has at least one ready
// replica.
//
// It deliberately ignores the member's own HTTPRoutesReady and GatewaysReady
// (and so RouterReady, which rolls them up). Peers never send traffic through
// a member's route, only to its backend. Every route write bumps the route's
// generation and leaves HTTPRoutesReady False until the gateway re-accepts it,
// so gating on RouterReady let one member's route write drop it from its peers'
// routes, which rewrote and un-accepted their routes, which dropped them in
// turn. With concurrent reconciles that feedback loop never settles.
func isMemberRoutable(member *v1alpha2.LLMInferenceService) bool {
	for _, t := range memberBackendConditions {
		if cond := member.Status.GetCondition(t); cond != nil && !cond.IsTrue() {
			return false
		}
	}
	if member.Spec.Router != nil && member.Spec.Router.Scheduler != nil {
		if cond := member.Status.GetCondition(v1alpha2.InferencePoolReady); cond == nil || !cond.IsTrue() {
			return false
		}
	}
	ws := member.Status.Workloads
	if ws == nil || ws.Primary == nil {
		return false
	}
	for _, w := range []*v1alpha2.ObservedWorkloadStatus{ws.Primary, ws.Prefill, ws.Scheduler} {
		if w != nil && (w.ReadyReplicas == nil || *w.ReadyReplicas == 0) {
			return false
		}
	}
	return true
}

// memberBackendConditions are the router sub-conditions that describe a
// member's backend rather than its own route. When present and not True the
// member is not routable from peers.
var memberBackendConditions = []apis.ConditionType{
	v1alpha2.InferencePoolReady,
	v1alpha2.SchedulerWorkloadReady,
	v1alpha2.TokenizerReady,
}
