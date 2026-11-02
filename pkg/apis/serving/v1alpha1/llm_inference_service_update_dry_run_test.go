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
	"testing"

	"k8s.io/utils/ptr"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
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
