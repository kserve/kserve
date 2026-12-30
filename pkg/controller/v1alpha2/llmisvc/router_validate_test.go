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
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func quotaExceeded(name string) error {
	return apierrors.NewForbidden(schema.GroupResource{Group: httpRouteGV.Group, Resource: "httproutes"}, name,
		errors.New("exceeded quota: routes, requested: count/httproutes.gateway.networking.k8s.io=1, used: count/httproutes.gateway.networking.k8s.io=4, limited: count/httproutes.gateway.networking.k8s.io=4"))
}

func TestPackInlineRouteForValidation(t *testing.T) {
	spec := &gwapiv1.HTTPRouteSpec{Rules: append(repeatRules(17, 1), pathRule("lora", 70))}
	spec.Hostnames = []gwapiv1.Hostname{"example.com"}
	routes, sources := packInlineRouteForValidation("ns", "svc", spec)
	require.Len(t, routes, 3)
	for _, r := range routes {
		assertWithinGatewayLimits(t, r.Spec.Rules)
		require.Equal(t, "ns", r.Namespace)
		require.Equal(t, spec.Hostnames, r.Spec.Hostnames, "route level fields are kept")
	}
	require.Equal(t, "inline route rules 0-15", describeSourceRange(sources[0]))
	require.Equal(t, "inline route rules 16-17", describeSourceRange(sources[1]))
	require.Equal(t, "inline route rule 17", describeSourceRange(sources[2]))
}

func TestInlineRouteDryRun(t *testing.T) {
	restMapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{httpRouteGV})
	restMapper.Add(httpRouteGV.WithKind("HTTPRoute"), meta.RESTScopeNamespace)
	spec := &gwapiv1.HTTPRouteSpec{Rules: repeatRules(20, 1)}

	t.Run("every route is a dry-run create and nothing is stored", func(t *testing.T) {
		var created []string
		c := fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithRESTMapper(restMapper).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					o := &client.CreateOptions{}
					for _, opt := range opts {
						opt.ApplyToCreate(o)
					}
					require.True(t, slices.Contains(o.DryRun, metav1.DryRunAll), "only dry-run creates are allowed")
					created = append(created, obj.GetName())
					return nil
				},
			}).Build()
		require.NoError(t, NewInlineRouteDryRun(c, c)(t.Context(), "ns", "svc", spec))
		require.Len(t, created, 2)
	})

	t.Run("a rejection names the source rules", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithRESTMapper(restMapper).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
					if obj.GetName() == "svc-kserve-route-1" {
						return rejectedHeaderValue(obj.GetName())
					}
					return nil
				},
			}).Build()
		err := NewInlineRouteDryRun(c, c)(t.Context(), "ns", "svc", spec)
		require.ErrorContains(t, err, "inline route rules 16-19")
		var rejected *v1alpha2.InlineRouteRejectedError
		require.ErrorAs(t, err, &rejected, "a rejection of the rules is a spec error")
	})

	t.Run("a rejection leaves out the route name, which is generated on the rendered path", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithRESTMapper(restMapper).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
					return rejectedHeaderValue(obj.GetName())
				},
			}).Build()
		err := NewInlineRouteDryRun(c, c)(t.Context(), "ns", "svc-validation-x7k2q", spec)
		require.ErrorContains(t, err, "spec.rules[0].matches[0].headers[0].value")
		require.NotContains(t, err.Error(), "svc-validation-x7k2q")
	})

	t.Run("a stored shard is dry-run updated so no spare quota is needed", func(t *testing.T) {
		stored := &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "svc-kserve-route", Namespace: "ns"}}
		var creates, updates []string
		c := fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithRESTMapper(restMapper).WithObjects(stored).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
					creates = append(creates, obj.GetName())
					return quotaExceeded(obj.GetName())
				},
				Patch: func(_ context.Context, _ client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					o := &client.PatchOptions{}
					o.ApplyOptions(opts)
					require.True(t, slices.Contains(o.DryRun, metav1.DryRunAll), "only dry-run updates are allowed")
					data, err := patch.Data(obj)
					require.NoError(t, err)
					var ops []struct {
						Op    string                `json:"op"`
						Path  string                `json:"path"`
						Value gwapiv1.HTTPRouteSpec `json:"value"`
					}
					require.NoError(t, json.Unmarshal(data, &ops))
					require.Len(t, ops, 1)
					require.Equal(t, "replace", ops[0].Op)
					require.Equal(t, "/spec", ops[0].Path)
					require.Len(t, ops[0].Value.Rules, 16, "the packed rules replace the stored ones")
					updates = append(updates, obj.GetName())
					return nil
				},
			}).Build()
		require.NoError(t, NewInlineRouteDryRun(c, c)(t.Context(), "ns", "svc", spec),
			"a create rejected only by quota says nothing about the rules")
		require.Equal(t, []string{"svc-kserve-route"}, updates)
		require.Equal(t, []string{"svc-kserve-route-1"}, creates)
	})

	t.Run("the stored shard is read through the reader, not the writer", func(t *testing.T) {
		stored := &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "svc-kserve-route", Namespace: "ns"}}
		reader := fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithRESTMapper(restMapper).WithObjects(stored).Build()
		var creates, updates []string
		// A standby replica's cached client has no HTTPRoute informer.
		writer := fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithRESTMapper(restMapper).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
					return errors.New("the writer must not be read")
				},
				Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
					creates = append(creates, obj.GetName())
					return nil
				},
				Patch: func(_ context.Context, _ client.WithWatch, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
					updates = append(updates, obj.GetName())
					return nil
				},
			}).Build()
		require.NoError(t, NewInlineRouteDryRun(reader, writer)(t.Context(), "ns", "svc", spec))
		require.Equal(t, []string{"svc-kserve-route"}, updates)
		require.Equal(t, []string{"svc-kserve-route-1"}, creates)
	})

	t.Run("a shard deleted after the read is dry-run created", func(t *testing.T) {
		stored := &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "svc-kserve-route", Namespace: "ns"}}
		var creates []string
		c := fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithRESTMapper(restMapper).WithObjects(stored).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(_ context.Context, _ client.WithWatch, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
					return apierrors.NewNotFound(schema.GroupResource{Group: httpRouteGV.Group, Resource: "httproutes"}, obj.GetName())
				},
				Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
					creates = append(creates, obj.GetName())
					return rejectedHeaderValue(obj.GetName())
				},
			}).Build()
		err := NewInlineRouteDryRun(c, c)(t.Context(), "ns", "svc", spec)
		var rejected *v1alpha2.InlineRouteRejectedError
		require.ErrorAs(t, err, &rejected, "the rules are still checked")
		require.Equal(t, []string{"svc-kserve-route"}, creates)
	})

	t.Run("a failure to check is not a rejection", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithRESTMapper(restMapper).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
					return apierrors.NewTimeoutError("request timed out", 1)
				},
			}).Build()
		err := NewInlineRouteDryRun(c, c)(t.Context(), "ns", "svc", spec)
		require.Error(t, err)
		var rejected *v1alpha2.InlineRouteRejectedError
		require.False(t, errors.As(err, &rejected), "a timeout must stay retryable: %v", err)
	})

	t.Run("no Gateway API means nothing to validate", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(invalidRouteScheme(t)).WithRESTMapper(restMapper).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
					return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: httpRouteGV.Group, Kind: "HTTPRoute"}}
				},
			}).Build()
		require.NoError(t, NewInlineRouteDryRun(c, c)(t.Context(), "ns", "svc", spec))
	})
}
