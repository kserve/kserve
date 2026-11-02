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

package llmisvc_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
)

// sizedRules returns one rule per size, each with that many distinct exact matches.
func sizedRules(sizes ...int) []gwapiv1.HTTPRouteRule {
	rules := make([]gwapiv1.HTTPRouteRule, 0, len(sizes))
	for r, size := range sizes {
		rule := gwapiv1.HTTPRouteRule{BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{
			BackendObjectReference: gwapiv1.BackendObjectReference{Name: "backend", Port: ptr.To(gwapiv1.PortNumber(8000))},
		}}}}
		for m := range size {
			rule.Matches = append(rule.Matches, gwapiv1.HTTPRouteMatch{Path: &gwapiv1.HTTPPathMatch{
				Type: ptr.To(gwapiv1.PathMatchExact), Value: ptr.To(fmt.Sprintf("/r%d/m%d", r, m)),
			}})
		}
		rules = append(rules, rule)
	}
	return rules
}

func repeatSizes(pairs int, sizes ...int) []int {
	out := make([]int, 0, pairs*len(sizes))
	for range pairs {
		out = append(out, sizes...)
	}
	return out
}

// tieEverySecond gives every second rule one of three matches and its own backend,
// so the packer keeps those rules together and pairs the big rules between them.
func tieEverySecond(rules []gwapiv1.HTTPRouteRule) []gwapiv1.HTTPRouteRule {
	for i := 1; i < len(rules); i += 2 {
		rules[i].Matches = []gwapiv1.HTTPRouteMatch{{Path: &gwapiv1.HTTPPathMatch{
			Type: ptr.To(gwapiv1.PathMatchExact), Value: ptr.To(fmt.Sprintf("/tied/%d", i%3)),
		}}}
		rules[i].BackendRefs[0].Name = gwapiv1.ObjectName(fmt.Sprintf("backend-%d", i))
	}
	return rules
}

func TestInlineRouteCapCheck(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	cap2 := map[string]string{constants.HTTPRouteMaxShardsAnnotationKey: "2"}
	cap16 := map[string]string{constants.HTTPRouteMaxShardsAnnotationKey: "16"}
	preset := &v1alpha2.LLMInferenceServiceConfig{ObjectMeta: metav1.ObjectMeta{Name: "two-routes", Namespace: "ns"}}
	preset.Spec.Annotations = cap2

	for _, tt := range []struct {
		name        string
		rules       []gwapiv1.HTTPRouteRule
		annotations map[string]string
		baseRefs    []corev1.LocalObjectReference
		wantErr     string
	}{
		{name: "16 rules fit the default cap", rules: sizedRules(repeatSizes(16, 1)...)},
		{name: "17 rules do not", rules: sizedRules(repeatSizes(17, 1)...), wantErr: "needs 17 rules"},
		{name: "the annotation raises the cap", rules: sizedRules(repeatSizes(17, 1)...), annotations: cap2},
		{name: "a preset annotation raises the cap", rules: sizedRules(repeatSizes(17, 1)...), baseRefs: []corev1.LocalObjectReference{{Name: "two-routes"}}},
		{name: "a missing preset leaves the default", rules: sizedRules(repeatSizes(17, 1)...), baseRefs: []corev1.LocalObjectReference{{Name: "absent"}}, wantErr: "needs 17 rules"},
		{name: "rules that only fit in more than 16 packed routes", rules: sizedRules(repeatSizes(31, 64, 1)...), annotations: cap16, wantErr: "needs 31 HTTPRoutes"},
		{name: "a layout that needs more than the annotation allows", rules: sizedRules(repeatSizes(3, 64, 1)...), annotations: cap2, wantErr: "needs 3 HTTPRoutes"},
		{name: "ties that let the packer use fewer routes than the rules in list order", rules: tieEverySecond(sizedRules(repeatSizes(17, 64, 1)...)), annotations: cap16},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fixture.InferenceServiceCfgMap(constants.KServeNamespace), preset).Build()

			err := llmisvc.NewInlineRouteCapCheck(c)(t.Context(), "ns", tt.annotations, tt.baseRefs, &gwapiv1.HTTPRouteSpec{Rules: tt.rules})

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			var rejected *v1alpha2.InlineRouteRejectedError
			require.ErrorAs(t, err, &rejected)
			require.ErrorContains(t, err, tt.wantErr)
			require.NotContains(t, err.Error(), "stored routes", "nothing was stored yet")
		})
	}
}
