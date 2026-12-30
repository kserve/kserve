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
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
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
	cap1 := map[string]string{constants.HTTPRouteMaxShardsAnnotationKey: "1"}
	cap2 := map[string]string{constants.HTTPRouteMaxShardsAnnotationKey: "2"}
	cap16 := map[string]string{constants.HTTPRouteMaxShardsAnnotationKey: "16"}
	preset := func(name, namespace string, annotations map[string]string) client.Object {
		p := &v1alpha2.LLMInferenceServiceConfig{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
		p.Spec.Annotations = annotations
		return p
	}
	refs := func(names ...string) []corev1.LocalObjectReference {
		out := make([]corev1.LocalObjectReference, 0, len(names))
		for _, n := range names {
			out = append(out, corev1.LocalObjectReference{Name: n})
		}
		return out
	}
	const routePreset = "kserve-config-llm-router-route"
	rules17 := sizedRules(repeatSizes(17, 1)...)
	// One named rule past 64 matches splits into two parts that cannot share an HTTPRoute.
	namedSplit := sizedRules(65)
	namedSplit[0].Name = ptr.To(gwapiv1.SectionName("big"))
	// 17 rules on one path with different backends must share one HTTPRoute, whatever the cap.
	inseparable := sizedRules(repeatSizes(17, 1)...)
	for i := range inseparable {
		inseparable[i].Matches[0].Path.Value = ptr.To("/same")
		inseparable[i].BackendRefs[0].Name = gwapiv1.ObjectName(fmt.Sprintf("backend-%d", i))
	}

	for _, tt := range []struct {
		name          string
		rules         []gwapiv1.HTTPRouteRule
		annotations   map[string]string
		baseRefs      []corev1.LocalObjectReference
		routeCap      map[string]string // annotations of the route preset in the system namespace
		noRoutePreset bool
		presets       []client.Object
		wantErr       string
		notContains   string
		unchecked     bool // an error that is not a rejection: admission warns, reconcile decides
		failReads     bool
	}{
		{name: "16 rules fit the default cap", rules: sizedRules(repeatSizes(16, 1)...)},
		{name: "a route that fits one HTTPRoute needs no API read", rules: sizedRules(1, 1, 1), baseRefs: refs("two-routes"), failReads: true},
		{name: "a named rule split in two needs two HTTPRoutes though its counts fit one", rules: namedSplit, wantErr: "needs 2 HTTPRoutes"},
		{name: "a rule without matches counts as one match", rules: sizedRules(64, 64, 0), failReads: true, wantErr: "API server unavailable", unchecked: true},
		{name: "a route that needs more reads the cap", rules: rules17, failReads: true, wantErr: "API server unavailable", unchecked: true},
		{name: "17 rules do not", rules: rules17, wantErr: "needs 17 rules"},
		{
			name: "a cap from the ConfigMap offers raising it", rules: rules17,
			wantErr: "ConfigMap allows 1 HTTPRoutes; set the serving.kserve.io/httproute-max-shards annotation on this service (up to 16), ask an admin to raise httpRouteMaxShards",
		},
		{name: "the annotation raises the cap", rules: rules17, annotations: cap2},
		{name: "a preset annotation raises the cap", rules: rules17, baseRefs: refs("two-routes")},
		{name: "rules that only fit in more than 16 packed routes", rules: sizedRules(repeatSizes(31, 64, 1)...), annotations: cap16, wantErr: "needs 31 HTTPRoutes"},
		{name: "a layout that needs more than the annotation allows", rules: sizedRules(repeatSizes(3, 64, 1)...), annotations: cap2, wantErr: "needs 3 HTTPRoutes"},
		{name: "ties that let the packer use fewer routes than the rules in list order", rules: tieEverySecond(sizedRules(repeatSizes(17, 64, 1)...)), annotations: cap16},
		{
			name: "a baseRef found only in the system namespace", rules: rules17, baseRefs: refs("system-two"),
			presets: []client.Object{preset("system-two", constants.KServeNamespace, cap2)},
		},
		{name: "the last of two baseRefs carrying the annotation wins", rules: rules17, baseRefs: refs("one-route", "two-routes")},
		{name: "a later baseRef lowers what an earlier one raised", rules: rules17, baseRefs: refs("two-routes", "one-route"), wantErr: "needs 17 rules"},
		{name: "the service's annotation beats every preset", rules: rules17, annotations: cap1, baseRefs: refs("two-routes"), routeCap: cap2, wantErr: "needs 17 rules"},
		{name: "the route preset every inline route gets raises the cap", rules: rules17, routeCap: cap2},
		{name: "a namespace copy of the route preset raises the cap", rules: rules17, presets: []client.Object{preset(routePreset, "ns", cap2)}},
		{
			name: "a namespace copy of the route preset shadows the system one", rules: rules17, routeCap: cap2,
			presets: []client.Object{preset(routePreset, "ns", nil)}, wantErr: "needs 17 rules",
		},
		{name: "a baseRef overrides the route preset", rules: rules17, baseRefs: refs("two-routes"), routeCap: cap1},
		{
			name: "a missing baseRef that may raise the cap leaves it to reconcile", rules: rules17, baseRefs: refs("absent"),
			wantErr: `"absent" not found`, unchecked: true,
		},
		{
			name: "a missing route preset leaves it to reconcile", rules: rules17, noRoutePreset: true,
			wantErr: `"kserve-config-llm-router-route" not found`, unchecked: true,
		},
		{
			name: "a missing baseRef does not admit rules no cap can hold", rules: inseparable, routeCap: cap2, baseRefs: refs("absent"),
			wantErr: "equal precedence and different actions",
		},
		{name: "a missing baseRef does not matter when the rules fit the cap", rules: rules17, routeCap: cap2, baseRefs: refs("absent")},
		{name: "the service's annotation decides over a missing baseRef", rules: rules17, annotations: cap1, baseRefs: refs("absent"), wantErr: "needs 17 rules"},
		{
			name: "a cap from a baseRef names that config and no ConfigMap remedy", rules: sizedRules(repeatSizes(40, 1)...), baseRefs: refs("two-routes"),
			wantErr: "annotation serving.kserve.io/httproute-max-shards on LLMInferenceServiceConfig ns/two-routes allows 2 HTTPRoutes", notContains: "ConfigMap",
		},
		{
			name: "a cap from the route preset names that config", rules: sizedRules(repeatSizes(40, 1)...), routeCap: cap2,
			wantErr: "on LLMInferenceServiceConfig kserve/kserve-config-llm-router-route allows 2", notContains: "ConfigMap",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			objects := append([]client.Object{
				fixture.InferenceServiceCfgMap(constants.KServeNamespace),
				preset("two-routes", "ns", cap2), preset("one-route", "ns", cap1),
			}, tt.presets...)
			if !tt.noRoutePreset {
				objects = append(objects, preset(routePreset, constants.KServeNamespace, tt.routeCap))
			}
			builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...)
			if tt.failReads {
				builder = builder.WithInterceptorFuncs(interceptor.Funcs{
					Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
						return errors.New("API server unavailable")
					},
				})
			}
			c := builder.Build()

			err := llmisvc.NewInlineRouteCapCheck(c)(t.Context(), "ns", tt.annotations, tt.baseRefs, &gwapiv1.HTTPRouteSpec{Rules: tt.rules})

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
			var rejected *v1alpha2.InlineRouteRejectedError
			if tt.unchecked {
				require.False(t, errors.As(err, &rejected), "a cap that is not known yet must not reject: %v", err)
				return
			}
			require.ErrorAs(t, err, &rejected)
			require.NotContains(t, err.Error(), "stored routes", "nothing was stored yet")
			if tt.notContains != "" {
				require.NotContains(t, err.Error(), tt.notContains)
			}
		})
	}
}
