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
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func TestValidateUpdateSkipsDryRunWhenInlineRouteUnchanged(t *testing.T) {
	route := func(path string) *RouterSpec {
		return &RouterSpec{Route: &GatewayRoutesSpec{HTTP: &HTTPRouteSpec{Spec: &gwapiv1.HTTPRouteSpec{
			Rules: []gwapiv1.HTTPRouteRule{{Matches: []gwapiv1.HTTPRouteMatch{{Path: &gwapiv1.HTTPPathMatch{Value: ptr.To(path)}}}}},
		}}}}
	}
	for _, tt := range []struct {
		name      string
		prev, cur *RouterSpec
		wantCalls int
	}{
		{name: "unchanged route", prev: route("/a"), cur: route("/a")},
		{name: "changed rules", prev: route("/a"), cur: route("/b"), wantCalls: 1},
		{name: "route added", prev: nil, cur: route("/a"), wantCalls: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			v := &LLMInferenceServiceValidator{InlineRouteDryRun: func(context.Context, string, string, *gwapiv1.HTTPRouteSpec) error {
				calls++
				return nil
			}}
			prev, cur := newBaseLLMInferenceService(), newBaseLLMInferenceService()
			prev.Spec.Router, cur.Spec.Router = tt.prev, tt.cur
			if _, err := v.ValidateUpdate(t.Context(), prev, cur); err != nil {
				t.Fatal(err)
			}
			if calls != tt.wantCalls {
				t.Fatalf("dry-run calls = %d, want %d", calls, tt.wantCalls)
			}
		})
	}
}

func TestValidateInlineRouteCap(t *testing.T) {
	router := &RouterSpec{Route: &GatewayRoutesSpec{HTTP: &HTTPRouteSpec{Spec: &gwapiv1.HTTPRouteSpec{
		Rules: []gwapiv1.HTTPRouteRule{{Matches: []gwapiv1.HTTPRouteMatch{{Path: &gwapiv1.HTTPPathMatch{Value: ptr.To("/a")}}}}},
	}}}}
	v := &LLMInferenceServiceValidator{InlineRouteCap: func(context.Context, string, map[string]string, []corev1.LocalObjectReference, *gwapiv1.HTTPRouteSpec) error {
		return &v1alpha2.InlineRouteRejectedError{Err: errors.New("needs 17 rules")}
	}}
	svc := newBaseLLMInferenceService()
	svc.Spec.Router = router

	if _, err := v.ValidateCreate(t.Context(), svc); err == nil || !strings.Contains(err.Error(), "needs 17 rules") {
		t.Fatalf("a route that does not fit must be rejected, got %v", err)
	}
	if _, err := v.ValidateUpdate(t.Context(), svc.DeepCopy(), svc); err != nil {
		t.Fatalf("an update that leaves the rules alone must not be rejected, got %v", err)
	}
	svc.GenerateName = "svc-validation-"
	if _, err := v.ValidateCreate(t.Context(), svc); err != nil {
		t.Fatalf("the rendered spec dry-run reports the cap at reconcile, got %v", err)
	}
}
