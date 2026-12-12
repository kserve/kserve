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

package v1alpha1

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

func TestValidateUpdateSkipsDryRunWhenInlineRouteUnchanged(t *testing.T) {
	route := func(path string) *RouterSpec {
		return &RouterSpec{Route: &GatewayRoutesSpec{HTTP: &HTTPRouteSpec{Spec: &gwapiv1.HTTPRouteSpec{
			Rules: []gwapiv1.HTTPRouteRule{{Matches: []gwapiv1.HTTPRouteMatch{{Path: &gwapiv1.HTTPPathMatch{Value: ptr.To(path)}}}}},
		}}}}
	}
	for _, tt := range []struct {
		name         string
		prev, cur    *RouterSpec
		dryRunErr    error
		wantCalls    int
		wantWarnings int
	}{
		{name: "unchanged route", prev: route("/a"), cur: route("/a")},
		{name: "changed rules", prev: route("/a"), cur: route("/b"), wantCalls: 1},
		{name: "route added", prev: nil, cur: route("/a"), wantCalls: 1},
		{
			name: "a dry-run that cannot run admits with a warning", prev: route("/a"), cur: route("/b"),
			dryRunErr: errors.New("connection refused"), wantCalls: 1, wantWarnings: 1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			v := &LLMInferenceServiceValidator{InlineRouteDryRun: func(context.Context, string, string, *gwapiv1.HTTPRouteSpec) error {
				calls++
				return tt.dryRunErr
			}}
			prev, cur := newBaseLLMInferenceService(), newBaseLLMInferenceService()
			prev.Spec.Router, cur.Spec.Router = tt.prev, tt.cur
			warnings, err := v.ValidateUpdate(t.Context(), prev, cur)
			if err != nil {
				t.Fatal(err)
			}
			if calls != tt.wantCalls {
				t.Fatalf("dry-run calls = %d, want %d", calls, tt.wantCalls)
			}
			if len(warnings) != tt.wantWarnings {
				t.Fatalf("warnings = %q, want %d", warnings, tt.wantWarnings)
			}
		})
	}
}

func TestValidateInlineRouteCap(t *testing.T) {
	route := func(path string) *RouterSpec {
		return &RouterSpec{Route: &GatewayRoutesSpec{HTTP: &HTTPRouteSpec{Spec: &gwapiv1.HTTPRouteSpec{
			Rules: []gwapiv1.HTTPRouteRule{{Matches: []gwapiv1.HTTPRouteMatch{{Path: &gwapiv1.HTTPPathMatch{Value: ptr.To(path)}}}}},
		}}}}
	}
	raisesCap := []corev1.LocalObjectReference{{Name: "raises-cap"}}
	for _, tt := range []struct {
		name              string
		router            *RouterSpec
		annotations       map[string]string
		baseRefs          []corev1.LocalObjectReference
		generateName      string
		marker, dryRun    bool
		wantRejected      bool
		prevRouterForEdit *RouterSpec
		prevBaseRefs      []corev1.LocalObjectReference
	}{
		{name: "create", router: route("/a"), wantRejected: true},
		{name: "create with generateName", router: route("/a"), generateName: "svc-", wantRejected: true},
		{name: "rule edit of a service created with generateName", generateName: "svc-", prevRouterForEdit: route("/a"), router: route("/b"), wantRejected: true},
		// The controller dry-runs the rendered spec as v1alpha2, and the webhooks match their version exactly.
		{name: "the rendered spec marker under dry-run", router: route("/a"), generateName: "svc-validation-", marker: true, dryRun: true, wantRejected: true},
		{name: "update that leaves rules and annotation alone", prevRouterForEdit: route("/a"), router: route("/a")},
		{name: "update of the rules", prevRouterForEdit: route("/a"), router: route("/b"), wantRejected: true},
		{
			name: "update of the annotation", prevRouterForEdit: route("/a"), router: route("/a"),
			annotations: map[string]string{constants.HTTPRouteMaxShardsAnnotationKey: "2"}, wantRejected: true,
		},
		{
			name: "update of the baseRefs that drops a cap-raising preset", prevRouterForEdit: route("/a"), router: route("/a"),
			prevBaseRefs: raisesCap, wantRejected: true,
		},
		{
			name: "update of the baseRefs under a cap lowered out of band", prevRouterForEdit: route("/a"), router: route("/a"),
			prevBaseRefs: []corev1.LocalObjectReference{{Name: "workload-a"}}, baseRefs: []corev1.LocalObjectReference{{Name: "workload-b"}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Rules fit only when a baseRef raises the cap.
			v := &LLMInferenceServiceValidator{InlineRouteCap: func(_ context.Context, _ string, _ map[string]string, baseRefs []corev1.LocalObjectReference, _ *gwapiv1.HTTPRouteSpec) error {
				if slices.Equal(baseRefs, raisesCap) {
					return nil
				}
				return &v1alpha2.InlineRouteRejectedError{Err: errors.New("needs 17 rules")}
			}}
			cur := newBaseLLMInferenceService()
			cur.GenerateName = tt.generateName
			if tt.marker {
				cur.Annotations = map[string]string{constants.RenderedSpecValidationAnnotationKey: "true"}
			}
			ctx := t.Context()
			if tt.dryRun {
				ctx = admission.NewContextWithRequest(ctx, admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{DryRun: ptr.To(true)}})
			}
			cur.Spec.Router, cur.Spec.Annotations, cur.Spec.BaseRefs = tt.router, tt.annotations, tt.baseRefs
			var err error
			if tt.prevRouterForEdit != nil {
				prev := newBaseLLMInferenceService()
				prev.GenerateName = tt.generateName
				prev.Spec.Router, prev.Spec.BaseRefs = tt.prevRouterForEdit, tt.prevBaseRefs
				_, err = v.ValidateUpdate(ctx, prev, cur)
			} else {
				_, err = v.ValidateCreate(ctx, cur)
			}
			switch {
			case tt.wantRejected && (err == nil || !strings.Contains(err.Error(), "needs 17 rules")):
				t.Fatalf("a route that does not fit must be rejected, got %v", err)
			case !tt.wantRejected && err != nil:
				t.Fatalf("want admitted, got %v", err)
			}
		})
	}
}

func TestInlineRouteChecksShareOneDeadline(t *testing.T) {
	withRoute := func(baseRefs ...corev1.LocalObjectReference) *LLMInferenceService {
		svc := newBaseLLMInferenceService()
		svc.Spec.BaseRefs = baseRefs
		svc.Spec.Router = &RouterSpec{Route: &GatewayRoutesSpec{HTTP: &HTTPRouteSpec{Spec: &gwapiv1.HTTPRouteSpec{
			Rules: []gwapiv1.HTTPRouteRule{{Matches: []gwapiv1.HTTPRouteMatch{{Path: &gwapiv1.HTTPPathMatch{Value: ptr.To("/a")}}}}},
		}}}}
		return svc
	}
	for _, tt := range []struct {
		name string
		prev *LLMInferenceService
	}{
		{name: "create: cap check and dry-run"},
		{name: "baseRefs edit: cap check before and after", prev: withRoute(corev1.LocalObjectReference{Name: "a"})},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var deadlines []time.Time
			record := func(ctx context.Context) {
				deadline, ok := ctx.Deadline()
				require.True(t, ok, "an inline route check must not wait past the webhook timeout")
				deadlines = append(deadlines, deadline)
			}
			v := &LLMInferenceServiceValidator{
				InlineRouteCap: func(ctx context.Context, _ string, _ map[string]string, _ []corev1.LocalObjectReference, _ *gwapiv1.HTTPRouteSpec) error {
					record(ctx)
					return nil
				},
				InlineRouteDryRun: func(ctx context.Context, _, _ string, _ *gwapiv1.HTTPRouteSpec) error {
					record(ctx)
					return nil
				},
			}
			var err error
			if tt.prev != nil {
				_, err = v.ValidateUpdate(t.Context(), tt.prev, withRoute(corev1.LocalObjectReference{Name: "b"}))
			} else {
				_, err = v.ValidateCreate(t.Context(), withRoute())
			}

			require.NoError(t, err)
			require.Len(t, deadlines, 2)
			require.Equal(t, deadlines[0], deadlines[1], "the checks share one budget")
			require.LessOrEqual(t, time.Until(deadlines[0]), 5*time.Second, "at most half the 10 s webhook timeout")
		})
	}
}
