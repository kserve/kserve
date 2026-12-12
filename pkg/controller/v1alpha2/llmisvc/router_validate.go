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
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

// NewInlineRouteDryRun returns the validating webhook's inline route check:
// the rules are split and packed into HTTPRoutes that each fit the Gateway
// API limits, and every one is sent to the API server as a dry-run, so the
// Gateway API CRD validates the nested rules the inline schema leaves out.
// It runs on kubectl apply and, through the rendered spec dry-run in
// combineBaseRefsConfig, on presets, so a bad rule fails before the workload
// rolls. Precedence grouping does not matter for validation, so the rules
// are packed in list order.
//
// Each packed route takes the name of the managed shard at its position.
// When that shard exists it is dry-run updated, otherwise dry-run created,
// so an update of a service never needs spare HTTPRoute quota. A create that
// only fails on quota is skipped: the quota says nothing about the rules,
// and the controller reports it when it writes the shard.
//
// A rejection of the rules is returned as *v1alpha2.InlineRouteRejectedError;
// any other error means the rules could not be checked.
//
// reader looks up the stored shard. Pass an uncached reader (the manager's
// API reader): webhooks are served by every replica, while the HTTPRoute
// informer only runs on the elected controller, so a cached read on a
// standby fails with ErrResourceNotCached. writer sends the dry-runs.
func NewInlineRouteDryRun(reader client.Reader, writer client.Writer) v1alpha2.InlineRouteDryRunFunc {
	return func(ctx context.Context, namespace, name string, spec *gwapiv1.HTTPRouteSpec) error {
		routes, sources := packInlineRouteForValidation(namespace, name, spec)
		for i, route := range routes {
			err := dryRunInlineRouteShard(ctx, reader, writer, route)
			switch {
			case err == nil, isQuotaExceeded(err):
				continue
			case meta.IsNoMatchError(err):
				return nil // Gateway API is not installed; nothing to validate against.
			case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
				return &v1alpha2.InlineRouteRejectedError{
					// The API server's text names the route, and on the rendered
					// spec dry-run that name is generated, so it would change the
					// condition message on every reconcile.
					Err: fmt.Errorf("%s: %s", describeSourceRange(sources[i]), validationDetail(err)),
				}
			default:
				return fmt.Errorf("dry-run of %s: %w", describeSourceRange(sources[i]), err)
			}
		}
		return nil
	}
}

// NewInlineRouteCapCheck returns the webhook's cap check. Admission reads the
// cap from the service's annotation, else the last of its baseRefs carrying
// it, else the route preset (kserve-config-llm-router-route), else
// httpRouteMaxShards, looking each preset up in the service's namespace and
// then the system namespace. Reconcile merges the route preset under the
// baseRefs for every inline route and never pins it to a versioned name, so
// both read the same object. Reconcile also merges the template, scheduler and
// worker presets the spec selects; a cap annotation on one of those is only
// seen at reconcile time, as are generated LoRA matches.
//
// A preset that is not found may be applied together with the service and not
// be stored yet. Rules that only fit a cap it could carry are therefore not
// rejected: the check returns the lookup error, the webhook admits with a
// warning, and reconcile waits for the preset.
func NewInlineRouteCapCheck(c client.Reader) v1alpha2.InlineRouteCapFunc {
	return func(ctx context.Context, namespace string, annotations map[string]string, baseRefs []corev1.LocalObjectReference, spec *gwapiv1.HTTPRouteSpec) error {
		// The packing reconcile uses, not the list order the dry-run packs in.
		// No cap is below one HTTPRoute, so a route that packs into one is
		// decided without an API read: services that do not shard pay nothing.
		shards, _, err := packHTTPRouteRules(spec.Rules)
		if err != nil {
			return &v1alpha2.InlineRouteRejectedError{Err: errors.New(admissionCapMessage(err))}
		}
		if len(shards) <= 1 {
			return nil
		}
		cfg, err := LoadConfig(ctx, c)
		if err != nil {
			return err
		}
		svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Namespace: namespace}}
		svc.Spec.Annotations = annotations
		var capFrom string
		var missing error
		if _, set := annotations[AnnotationHTTPRouteMaxShards]; !set {
			names := []string{configRouterRouteName}
			for _, ref := range baseRefs {
				names = append(names, ref.Name)
			}
			for _, name := range names {
				preset, err := lookupConfig(ctx, c, namespace, name)
				var notFound *configNotFoundError
				if errors.As(err, &notFound) {
					if missing == nil {
						missing = err
					}
					continue // reconcile reports the missing config
				}
				if err != nil {
					return err
				}
				if v, ok := preset.Spec.Annotations[AnnotationHTTPRouteMaxShards]; ok {
					svc.Spec.Annotations = map[string]string{AnnotationHTTPRouteMaxShards: v}
					capFrom = preset.Namespace + "/" + preset.Name
				}
			}
		}
		limit, source := httpRouteMaxShardsFor(svc, cfg)
		if capFrom != "" && source != configMapCapSource {
			source += " on LLMInferenceServiceConfig " + capFrom
		}
		reject := func(err error) error {
			if missing != nil {
				return missing
			}
			return &v1alpha2.InlineRouteRejectedError{Err: errors.New(admissionCapMessage(err))}
		}
		// Rule and match counts first, for the message reconcile gives.
		if err := checkHTTPRouteShardCapacity(spec.Rules, limit, source); err != nil {
			return reject(err)
		}
		if len(shards) > limit {
			return reject(httpRouteShardCapError(fmt.Sprintf("%d HTTPRoutes", len(shards)), limit, source))
		}
		return nil
	}
}

// admissionCapMessage drops the parts of a cap error that only make sense for a
// stored route, which the write being admitted has not touched.
func admissionCapMessage(err error) string {
	msg := strings.TrimPrefix(err.Error(), ErrPreconditionNotMet.Error()+": ")
	return strings.TrimSuffix(msg, "; the stored routes keep serving")
}

// dryRunInlineRouteShard dry-run updates route over the stored HTTPRoute of
// the same name, or dry-run creates it when there is none. The update is a
// JSON patch of the spec with no resourceVersion: an update with the version
// it read fails with a conflict, before the API server looks at the rules,
// when another writer changed the shard in between.
func dryRunInlineRouteShard(ctx context.Context, reader client.Reader, writer client.Writer, route *gwapiv1.HTTPRoute) error {
	stored := &gwapiv1.HTTPRoute{}
	err := reader.Get(ctx, client.ObjectKeyFromObject(route), stored)
	switch {
	case err == nil:
		patch, err := json.Marshal([]map[string]any{{"op": "replace", "path": "/spec", "value": route.Spec}})
		if err != nil {
			return err
		}
		err = writer.Patch(ctx, stored, client.RawPatch(types.JSONPatchType, patch), client.DryRunAll)
		if !apierrors.IsNotFound(err) {
			return err
		}
		// Deleted since the read.
		return writer.Create(ctx, route, client.DryRunAll)
	case apierrors.IsNotFound(err):
		return writer.Create(ctx, route, client.DryRunAll)
	default:
		return err
	}
}

// isQuotaExceeded reports a ResourceQuota rejection, which the API server
// returns as Forbidden with "exceeded quota" in the message.
func isQuotaExceeded(err error) bool {
	return apierrors.IsForbidden(err) && strings.Contains(err.Error(), "exceeded quota")
}

// packInlineRouteForValidation packs the rules of spec in list order into
// HTTPRoutes within the Gateway API rule and match limits, keeping the
// chunks of one named rule apart, and returns the source rule indexes of
// each route.
func packInlineRouteForValidation(namespace, name string, spec *gwapiv1.HTTPRouteSpec) ([]*gwapiv1.HTTPRoute, [][]int) {
	rules, origins := splitOversizedRules(spec.Rules)
	var groups [][]int
	current := make([]int, 0, min(len(rules), httpRouteMaxRules))
	matches, names := 0, map[int]struct{}{}
	for i := range rules {
		n := ruleMatchCount(&rules[i])
		_, sameName := names[origins[i]]
		sameName = sameName && rules[i].Name != nil
		if len(current) > 0 && (sameName || len(current) == httpRouteMaxRules || matches+n > httpRouteMaxTotalMatches) {
			groups = append(groups, current)
			current, matches, names = make([]int, 0, min(len(rules)-i, httpRouteMaxRules)), 0, map[int]struct{}{}
		}
		current = append(current, i)
		matches += n
		names[origins[i]] = struct{}{}
	}
	if len(current) > 0 {
		groups = append(groups, current)
	}

	routes := make([]*gwapiv1.HTTPRoute, 0, len(groups))
	sources := make([][]int, 0, len(groups))
	for g, group := range groups {
		route := &gwapiv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:      managedHTTPRouteName(name, g),
				Namespace: namespace,
			},
			Spec: *spec.DeepCopy(),
		}
		route.Spec.Rules = make([]gwapiv1.HTTPRouteRule, 0, len(group))
		for _, i := range group {
			route.Spec.Rules = append(route.Spec.Rules, *rules[i].DeepCopy())
		}
		routes = append(routes, route)
		sources = append(sources, sourceIndexes(group, origins))
	}
	return routes, sources
}
