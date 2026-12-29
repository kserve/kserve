/*
Copyright 2024 The KServe Authors.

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

package ingress

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp/cmpopts"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/format"
	corev1 "k8s.io/api/core/v1"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

// httpRouteClientInterceptor wraps a client.Client to simulate errors for testing
type httpRouteClientInterceptor struct {
	client.Client
	blockHTTPRouteCreation bool
}

func (c *httpRouteClientInterceptor) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	// Allow HTTPRoute creation to proceed normally
	return c.Client.Create(ctx, obj, opts...)
}

// Get intercepts Get calls to return NotFound for HTTPRoutes when blocked
func (c *httpRouteClientInterceptor) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	// Return NotFound for HTTPRoute Get calls when blocked
	// This simulates the case where HTTPRoute was created but then deleted or not found during status checks
	if c.blockHTTPRouteCreation {
		if _, ok := obj.(*gwapiv1.HTTPRoute); ok {
			return apierr.NewNotFound(schema.GroupResource{
				Group:    gwapiv1.GroupVersion.Group,
				Resource: "httproutes",
			}, key.Name)
		}
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func TestCreateRawURL(t *testing.T) {
	g := NewGomegaWithT(t)

	testCases := map[string]struct {
		isvc            *v1beta1.InferenceService
		ingressConfig   *v1beta1.IngressConfig
		expectedURL     string
		isErrorExpected bool
	}{
		"basic case": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:  "example.com",
				UrlScheme:      "http",
				DomainTemplate: "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
			},
			isErrorExpected: false,
			expectedURL:     "http://test-isvc-default.example.com",
		},
		"basic case with empty domain template": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:  "example.com",
				UrlScheme:      "http",
				DomainTemplate: "",
			},
			expectedURL:     "",
			isErrorExpected: true,
		},
		// DisableIngressCreation=true should relax only the 63-character DNS label limit
		"disableIngressCreation should not block on DNS label too long": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "t-44e43bb2",
					Namespace: "this-is-a-long-project-name-with-40-characters",
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:          "example.com",
				UrlScheme:              "http",
				DomainTemplate:         "{{.Name}}-predictor-{{.Namespace}}.{{.IngressDomain}}",
				DisableIngressCreation: true,
			},
			expectedURL:     "http://t-44e43bb2-predictor-this-is-a-long-project-name-with-40-characters.example.com",
			isErrorExpected: false,
		},
		// DisableIngressCreation=false should still validate DNS label length
		"enableIngressCreation should still validate DNS label length": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "t-44e43bb2",
					Namespace: "this-is-a-long-project-name-with-40-characters",
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:          "example.com",
				UrlScheme:              "http",
				DomainTemplate:         "{{.Name}}-predictor-{{.Namespace}}.{{.IngressDomain}}",
				DisableIngressCreation: false,
			},
			expectedURL:     "",
			isErrorExpected: true,
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			url, err := createRawURL(tc.isvc, tc.ingressConfig)
			if tc.isErrorExpected {
				g.Expect(err).To(HaveOccurred())
			} else {
				g.Expect(err).ToNot(HaveOccurred())
			}
			g.Expect(tc.expectedURL).To(BeComparableTo(url.String()))
		})
	}
}

func TestGetRawServiceHost(t *testing.T) {
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		isvc         *v1beta1.InferenceService
		expectedHost string
	}{
		"basic case": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
				},
			},
			expectedHost: "test-isvc-predictor.default.svc.cluster.local",
		},
		"basic case with transformer": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor:   v1beta1.PredictorSpec{},
					Transformer: &v1beta1.TransformerSpec{},
				},
			},
			expectedHost: "test-isvc-transformer.default.svc.cluster.local",
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			host := getRawServiceHost(tc.isvc)
			g.Expect(tc.expectedHost).To(BeComparableTo(host))
		})
	}
}

func TestCreateHTTPRouteMatch(t *testing.T) {
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		prefix             string
		expectedHTTPRoutes gwapiv1.HTTPRouteMatch
	}{
		"basic case": {
			prefix: "^.*$",
			expectedHTTPRoutes: gwapiv1.HTTPRouteMatch{
				Path: &gwapiv1.HTTPPathMatch{
					Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
					Value: ptr.To("^.*$"),
				},
			},
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			matches := createHTTPRouteMatch(tc.prefix)
			g.Expect(matches).To(BeComparableTo(tc.expectedHTTPRoutes))
		})
	}
}

func TestAddIsvcHeaders(t *testing.T) {
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		isvcName      string
		isvcNamespace string
	}{
		"basic case": {
			isvcName:      "test-isvc",
			isvcNamespace: "default",
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			headers := addIsvcHeaders(tc.isvcName, tc.isvcNamespace)
			g.Expect(headers.Type).To(BeComparableTo(gwapiv1.HTTPRouteFilterRequestHeaderModifier))
			g.Expect(headers.RequestHeaderModifier.Set).To(HaveLen(2))
			g.Expect(string(headers.RequestHeaderModifier.Set[0].Name)).To(BeComparableTo(constants.IsvcNameHeader))
			g.Expect(headers.RequestHeaderModifier.Set[0].Value).To(BeComparableTo(tc.isvcName))
			g.Expect(string(headers.RequestHeaderModifier.Set[1].Name)).To(BeComparableTo(constants.IsvcNamespaceHeader))
			g.Expect(headers.RequestHeaderModifier.Set[1].Value).To(BeComparableTo(tc.isvcNamespace))
		})
	}
}

func TestCreateHTTPRouteRule(t *testing.T) {
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		matches       []gwapiv1.HTTPRouteMatch
		filters       []gwapiv1.HTTPRouteFilter
		serviceName   string
		servicePort   int32
		expectedRules int
	}{
		"basic case": {
			matches: []gwapiv1.HTTPRouteMatch{
				{
					Path: &gwapiv1.HTTPPathMatch{
						Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
						Value: ptr.To("/predict"),
					},
				},
			},
			filters: []gwapiv1.HTTPRouteFilter{
				addIsvcHeaders("test-isvc", "default"),
			},
			serviceName:   "test-service",
			servicePort:   80,
			expectedRules: 1,
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			rule := createHTTPRouteRule(tc.matches, tc.filters, tc.serviceName, "default", tc.servicePort, DefaultTimeout)
			g.Expect(rule.Matches).To(HaveLen(tc.expectedRules))
			g.Expect(rule.Filters).To(HaveLen(tc.expectedRules))
			g.Expect(rule.BackendRefs).To(HaveLen(tc.expectedRules))
			g.Expect(string(rule.BackendRefs[0].Name)).To(BeComparableTo(tc.serviceName))
		})
	}
}

func TestSemanticHttpRouteEquals(t *testing.T) {
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		desired       *gwapiv1.HTTPRoute
		existing      *gwapiv1.HTTPRoute
		expectedEqual bool
	}{
		"equal routes": {
			desired: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"example.com"},
				},
			},
			existing: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"example.com"},
				},
			},
			expectedEqual: true,
		},
		"different routes": {
			desired: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"example.com"},
				},
			},
			existing: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"different.com"},
				},
			},
			expectedEqual: false,
		},
		"existing has extra hostname": {
			desired: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"isvc-default.example.com"},
				},
			},
			existing: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"isvc-default.example.com", "example.com"},
				},
			},
			expectedEqual: false,
		},
		"existing has extra rule": {
			desired: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Rules: []gwapiv1.HTTPRouteRule{{Matches: []gwapiv1.HTTPRouteMatch{createHTTPRouteMatch("^/.*$")}}},
				},
			},
			existing: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Rules: []gwapiv1.HTTPRouteRule{
						{Matches: []gwapiv1.HTTPRouteMatch{createHTTPRouteMatch("^/.*$")}},
						{Matches: []gwapiv1.HTTPRouteMatch{createHTTPRouteMatch("/serving/default/isvc/")}},
					},
				},
			},
			expectedEqual: false,
		},
		"existing rule has extra filter": {
			desired: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Rules: []gwapiv1.HTTPRouteRule{{Filters: []gwapiv1.HTTPRouteFilter{addIsvcHeaders("isvc", "default")}}},
				},
			},
			existing: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Rules: []gwapiv1.HTTPRouteRule{{Filters: []gwapiv1.HTTPRouteFilter{addIsvcHeaders("isvc", "default"), createPrefixRewriteFilter()}}},
				},
			},
			expectedEqual: false,
		},
		"existing has defaulted fields": {
			desired: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Rules: []gwapiv1.HTTPRouteRule{{BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{
						BackendObjectReference: gwapiv1.BackendObjectReference{Name: "isvc-predictor"},
					}}}}},
				},
			},
			existing: &gwapiv1.HTTPRoute{
				Spec: gwapiv1.HTTPRouteSpec{
					Rules: []gwapiv1.HTTPRouteRule{{BackendRefs: []gwapiv1.HTTPBackendRef{{BackendRef: gwapiv1.BackendRef{
						BackendObjectReference: gwapiv1.BackendObjectReference{Name: "isvc-predictor", Group: ptr.To(gwapiv1.Group(""))},
						Weight:                 ptr.To(int32(1)),
					}}}}},
				},
			},
			expectedEqual: true,
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			g.Expect(semanticHttpRouteEquals(tc.desired, tc.existing)).To(BeComparableTo(tc.expectedEqual))
		})
	}
}

func TestIsHTTPRouteReady(t *testing.T) {
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		httpRouteStatus gwapiv1.HTTPRouteStatus
		expectedReady   bool
		expectedReason  *string
		expectedMessage *string
	}{
		"route accepted": {
			httpRouteStatus: gwapiv1.HTTPRouteStatus{
				RouteStatus: gwapiv1.RouteStatus{
					Parents: []gwapiv1.RouteParentStatus{
						{
							Conditions: []metav1.Condition{
								{
									Type:   string(gwapiv1.RouteConditionAccepted),
									Status: metav1.ConditionTrue,
								},
								{
									Type:   string(gwapiv1.RouteConditionResolvedRefs),
									Status: metav1.ConditionTrue,
								},
							},
						},
					},
				},
			},
			expectedReady:   true,
			expectedReason:  nil,
			expectedMessage: nil,
		},
		"route not accepted": {
			httpRouteStatus: gwapiv1.HTTPRouteStatus{
				RouteStatus: gwapiv1.RouteStatus{
					Parents: []gwapiv1.RouteParentStatus{
						{
							Conditions: []metav1.Condition{
								{
									Type:    string(gwapiv1.RouteConditionAccepted),
									Status:  metav1.ConditionFalse,
									Reason:  "Route not accepted",
									Message: "Route not accepted",
								},
								{
									Type:   string(gwapiv1.RouteConditionResolvedRefs),
									Status: metav1.ConditionTrue,
								},
							},
						},
					},
				},
			},
			expectedReady:   false,
			expectedReason:  ptr.To("Route not accepted"),
			expectedMessage: ptr.To("Route not accepted"),
		},
		"no parent status": {
			httpRouteStatus: gwapiv1.HTTPRouteStatus{
				RouteStatus: gwapiv1.RouteStatus{
					Parents: []gwapiv1.RouteParentStatus{},
				},
			},
			expectedReady:   false,
			expectedReason:  ptr.To(HTTPRouteParentStatusNotAvailable),
			expectedMessage: ptr.To(HTTPRouteNotReady),
		},
		"resolved refs not ready": {
			httpRouteStatus: gwapiv1.HTTPRouteStatus{
				RouteStatus: gwapiv1.RouteStatus{
					Parents: []gwapiv1.RouteParentStatus{
						{
							Conditions: []metav1.Condition{
								{
									Type:   string(gwapiv1.RouteConditionAccepted),
									Status: metav1.ConditionTrue,
								},
								{
									Type:    string(gwapiv1.RouteConditionResolvedRefs),
									Status:  metav1.ConditionFalse,
									Reason:  "BackendNotFound",
									Message: "Backend service not found",
								},
							},
						},
					},
				},
			},
			expectedReady:   false,
			expectedReason:  ptr.To("BackendNotFound"),
			expectedMessage: ptr.To("Backend service not found"),
		},
		"multiple parents with one not ready": {
			httpRouteStatus: gwapiv1.HTTPRouteStatus{
				RouteStatus: gwapiv1.RouteStatus{
					Parents: []gwapiv1.RouteParentStatus{
						{
							Conditions: []metav1.Condition{
								{
									Type:   string(gwapiv1.RouteConditionAccepted),
									Status: metav1.ConditionTrue,
								},
								{
									Type:   string(gwapiv1.RouteConditionResolvedRefs),
									Status: metav1.ConditionTrue,
								},
							},
						},
						{
							Conditions: []metav1.Condition{
								{
									Type:    string(gwapiv1.RouteConditionAccepted),
									Status:  metav1.ConditionFalse,
									Reason:  "GatewayNotFound",
									Message: "Gateway not found",
								},
							},
						},
					},
				},
			},
			expectedReady:   false,
			expectedReason:  ptr.To("GatewayNotFound"),
			expectedMessage: ptr.To("Gateway not found"),
		},
		"both accepted and resolved refs false": {
			httpRouteStatus: gwapiv1.HTTPRouteStatus{
				RouteStatus: gwapiv1.RouteStatus{
					Parents: []gwapiv1.RouteParentStatus{
						{
							Conditions: []metav1.Condition{
								{
									Type:    string(gwapiv1.RouteConditionAccepted),
									Status:  metav1.ConditionFalse,
									Reason:  "NotAccepted",
									Message: "Route not accepted",
								},
								{
									Type:    string(gwapiv1.RouteConditionResolvedRefs),
									Status:  metav1.ConditionFalse,
									Reason:  "BackendNotFound",
									Message: "Backend not found",
								},
							},
						},
					},
				},
			},
			expectedReady:   false,
			expectedReason:  ptr.To("NotAccepted"),
			expectedMessage: ptr.To("Route not accepted"),
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			ready, reason, message := isHTTPRouteReady(tc.httpRouteStatus)
			g.Expect(ready).To(BeComparableTo(tc.expectedReady))
			g.Expect(reason).To(BeComparableTo(tc.expectedReason))
			g.Expect(message).To(BeComparableTo(tc.expectedMessage))
		})
	}
}

func TestCreateRawTopLevelHTTPRoute(t *testing.T) {
	format.MaxLength = 0
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		isvc          *v1beta1.InferenceService
		ingressConfig *v1beta1.IngressConfig
		expected      *gwapiv1.HTTPRoute
	}{
		"Predictor ready": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:            "example.com",
				UrlScheme:                "http",
				DomainTemplate:           "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway:     "kserve/kserve-gateway",
				AdditionalIngressDomains: &[]string{"additional.example.com"},
				EnableGatewayAPI:         true,
			},
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-isvc",
					Namespace:   "default",
					Annotations: map[string]string{},
					Labels:      map[string]string{},
				},
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"test-isvc-default.example.com", "test-isvc-default.additional.example.com"},
					Rules: []gwapiv1.HTTPRouteRule{
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To("^/.*$"),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-predictor",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
					},
					CommonRouteSpec: gwapiv1.CommonRouteSpec{
						ParentRefs: []gwapiv1.ParentReference{
							{
								Name:      "kserve-gateway",
								Kind:      ptr.To(gwapiv1.Kind(constants.GatewayKind)),
								Group:     (*gwapiv1.Group)(&gwapiv1.GroupVersion.Group),
								Namespace: ptr.To(gwapiv1.Namespace("kserve")),
							},
						},
					},
				},
			},
		},
		"When predictor not ready, httproute should not be created": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionFalse,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:            "example.com",
				UrlScheme:                "http",
				DomainTemplate:           "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway:     "kserve/kserve-gateway",
				AdditionalIngressDomains: &[]string{"additional.example.com"},
				EnableGatewayAPI:         true,
			},
			expected: nil,
		},
		"With transformer ready": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor:   v1beta1.PredictorSpec{},
					Transformer: &v1beta1.TransformerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.TransformerReady,
								Status: corev1.ConditionTrue,
							},
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:            "example.com",
				UrlScheme:                "http",
				DomainTemplate:           "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway:     "kserve/kserve-gateway",
				AdditionalIngressDomains: &[]string{"additional.example.com"},
				EnableGatewayAPI:         true,
			},
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-isvc",
					Namespace:   "default",
					Annotations: map[string]string{},
					Labels:      map[string]string{},
				},
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"test-isvc-default.example.com", "test-isvc-default.additional.example.com"},
					Rules: []gwapiv1.HTTPRouteRule{
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To("^/.*$"),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-transformer",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
					},
					CommonRouteSpec: gwapiv1.CommonRouteSpec{
						ParentRefs: []gwapiv1.ParentReference{
							{
								Name:      "kserve-gateway",
								Kind:      ptr.To(gwapiv1.Kind(constants.GatewayKind)),
								Group:     (*gwapiv1.Group)(&gwapiv1.GroupVersion.Group),
								Namespace: ptr.To(gwapiv1.Namespace("kserve")),
							},
						},
					},
				},
			},
		},
		"When transformer not ready, httproute should not be created": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor:   v1beta1.PredictorSpec{},
					Transformer: &v1beta1.TransformerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.TransformerReady,
								Status: corev1.ConditionFalse,
							},
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:            "example.com",
				UrlScheme:                "http",
				DomainTemplate:           "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway:     "kserve/kserve-gateway",
				AdditionalIngressDomains: &[]string{"additional.example.com"},
				EnableGatewayAPI:         true,
			},
			expected: nil,
		},
		"With explainer ready": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
					Explainer: &v1beta1.ExplainerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.ExplainerReady,
								Status: corev1.ConditionTrue,
							},
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:            "example.com",
				UrlScheme:                "http",
				DomainTemplate:           "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway:     "kserve/kserve-gateway",
				AdditionalIngressDomains: &[]string{"additional.example.com"},
				EnableGatewayAPI:         true,
			},
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-isvc",
					Namespace:   "default",
					Annotations: map[string]string{},
					Labels:      map[string]string{},
				},
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"test-isvc-default.example.com", "test-isvc-default.additional.example.com"},
					Rules: []gwapiv1.HTTPRouteRule{
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To(constants.ExplainPrefix()),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-explainer",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To("^/.*$"),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-predictor",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
					},
					CommonRouteSpec: gwapiv1.CommonRouteSpec{
						ParentRefs: []gwapiv1.ParentReference{
							{
								Name:      "kserve-gateway",
								Kind:      ptr.To(gwapiv1.Kind(constants.GatewayKind)),
								Group:     (*gwapiv1.Group)(&gwapiv1.GroupVersion.Group),
								Namespace: ptr.To(gwapiv1.Namespace("kserve")),
							},
						},
					},
				},
			},
		},
		"When explainer not ready, httproute should not be created": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
					Explainer: &v1beta1.ExplainerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.ExplainerReady,
								Status: corev1.ConditionFalse,
							},
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:            "example.com",
				UrlScheme:                "http",
				DomainTemplate:           "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway:     "kserve/kserve-gateway",
				AdditionalIngressDomains: &[]string{"additional.example.com"},
				EnableGatewayAPI:         true,
			},
			expected: nil,
		},
		"Path based routing with explainer": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
					Explainer: &v1beta1.ExplainerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.ExplainerReady,
								Status: corev1.ConditionTrue,
							},
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:            "example.com",
				UrlScheme:                "http",
				DomainTemplate:           "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway:     "kserve/kserve-gateway",
				AdditionalIngressDomains: &[]string{"additional.example.com"},
				PathTemplate:             "/serving/{{ .Namespace }}/{{ .Name }}",
				EnableGatewayAPI:         true,
			},
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-isvc",
					Namespace:   "default",
					Annotations: map[string]string{},
					Labels:      map[string]string{},
				},
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"test-isvc-default.example.com", "test-isvc-default.additional.example.com"},
					Rules: []gwapiv1.HTTPRouteRule{
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To(constants.ExplainPrefix()),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-explainer",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To("^/.*$"),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-predictor",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
					},
					CommonRouteSpec: gwapiv1.CommonRouteSpec{
						ParentRefs: []gwapiv1.ParentReference{
							{
								Name:      "kserve-gateway",
								Kind:      ptr.To(gwapiv1.Kind(constants.GatewayKind)),
								Group:     (*gwapiv1.Group)(&gwapiv1.GroupVersion.Group),
								Namespace: ptr.To(gwapiv1.Namespace("kserve")),
							},
						},
					},
				},
			},
		},
		"Path based routing with transformer": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor:   v1beta1.PredictorSpec{},
					Transformer: &v1beta1.TransformerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.TransformerReady,
								Status: corev1.ConditionTrue,
							},
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:            "example.com",
				UrlScheme:                "http",
				DomainTemplate:           "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway:     "kserve/kserve-gateway",
				AdditionalIngressDomains: &[]string{"additional.example.com"},
				PathTemplate:             "/serving/{{ .Namespace }}/{{ .Name }}",
				EnableGatewayAPI:         true,
			},
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-isvc",
					Namespace:   "default",
					Annotations: map[string]string{},
					Labels:      map[string]string{},
				},
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"test-isvc-default.example.com", "test-isvc-default.additional.example.com"},
					Rules: []gwapiv1.HTTPRouteRule{
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To("^/.*$"),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-transformer",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
					},
					CommonRouteSpec: gwapiv1.CommonRouteSpec{
						ParentRefs: []gwapiv1.ParentReference{
							{
								Name:      "kserve-gateway",
								Kind:      ptr.To(gwapiv1.Kind(constants.GatewayKind)),
								Group:     (*gwapiv1.Group)(&gwapiv1.GroupVersion.Group),
								Namespace: ptr.To(gwapiv1.Namespace("kserve")),
							},
						},
					},
				},
			},
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			s := scheme.Scheme
			s.AddKnownTypes(v1beta1.SchemeGroupVersion, &v1beta1.InferenceService{})
			s.AddKnownTypes(schema.GroupVersion{Group: gwapiv1.GroupVersion.Group, Version: gwapiv1.GroupVersion.Version},
				&gwapiv1.HTTPRoute{})
			client := fake.NewClientBuilder().WithScheme(s).Build()
			// Create a dummy service to test default suffix case
			_ = client.Create(t.Context(), &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc-default-predictor-default",
					Namespace: "default",
				},
				Spec: corev1.ServiceSpec{},
			})
			isvcConfig := &v1beta1.InferenceServicesConfig{
				ServiceAnnotationDisallowedList: []string{},
				ServiceLabelDisallowedList:      []string{},
			}
			ctx := context.TODO()

			fakeClient := fake.NewClientBuilder().Build()

			httpRoute, err := createRawTopLevelHTTPRoute(ctx, fakeClient, tc.isvc, tc.ingressConfig, isvcConfig)

			g.Expect(err).ToNot(HaveOccurred())
			if tc.expected != nil {
				g.Expect(httpRoute.Spec).To(BeComparableTo(tc.expected.Spec))
				g.Expect(httpRoute.ObjectMeta).To(BeComparableTo(tc.expected.ObjectMeta, cmpopts.IgnoreFields(httpRoute.ObjectMeta, "CreationTimestamp")))
			} else {
				g.Expect(httpRoute).To(BeNil())
			}
		})
	}
}

func TestCreateRawPredictorHTTPRoute(t *testing.T) {
	format.MaxLength = 0
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		isvc          *v1beta1.InferenceService
		ingressConfig *v1beta1.IngressConfig
		expected      *gwapiv1.HTTPRoute
	}{
		"Predictor ready": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:        "example.com",
				UrlScheme:            "http",
				DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway: "kserve/kserve-gateway",
				EnableGatewayAPI:     true,
			},
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-isvc-predictor",
					Namespace:   "default",
					Annotations: map[string]string{},
					Labels:      map[string]string{},
				},
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"test-isvc-predictor-default.example.com"},
					Rules: []gwapiv1.HTTPRouteRule{
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To("^/.*$"),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-predictor",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
					},
					CommonRouteSpec: gwapiv1.CommonRouteSpec{
						ParentRefs: []gwapiv1.ParentReference{
							{
								Group:     (*gwapiv1.Group)(&gwapiv1.GroupVersion.Group),
								Kind:      (*gwapiv1.Kind)(ptr.To(constants.GatewayKind)),
								Namespace: (*gwapiv1.Namespace)(ptr.To("kserve")),
								Name:      gwapiv1.ObjectName("kserve-gateway"),
							},
						},
					},
				},
			},
		},
		"Predictor not ready": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.PredictorReady,
								Status: corev1.ConditionFalse,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:        "example.com",
				UrlScheme:            "http",
				DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway: "kserve/kserve-gateway",
				EnableGatewayAPI:     true,
			},
			expected: nil,
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			s := scheme.Scheme
			s.AddKnownTypes(v1beta1.SchemeGroupVersion, &v1beta1.InferenceService{})
			s.AddKnownTypes(schema.GroupVersion{Group: gwapiv1.GroupVersion.Group, Version: gwapiv1.GroupVersion.Version},
				&gwapiv1.HTTPRoute{})
			client := fake.NewClientBuilder().WithScheme(s).Build()
			// Create a dummy service to test default suffix case
			_ = client.Create(t.Context(), &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc-default-predictor-default",
					Namespace: "default",
				},
				Spec: corev1.ServiceSpec{},
			})
			isvcConfig := &v1beta1.InferenceServicesConfig{
				ServiceAnnotationDisallowedList: []string{},
				ServiceLabelDisallowedList:      []string{},
			}
			ctx := context.TODO()

			fakeClient := fake.NewClientBuilder().Build()

			httpRoute, err := createRawPredictorHTTPRoute(ctx, fakeClient, tc.isvc, tc.ingressConfig, isvcConfig)

			g.Expect(err).ToNot(HaveOccurred())
			if tc.expected != nil {
				g.Expect(httpRoute.Spec).To(BeComparableTo(tc.expected.Spec))
				g.Expect(httpRoute.ObjectMeta).To(BeComparableTo(tc.expected.ObjectMeta, cmpopts.IgnoreFields(httpRoute.ObjectMeta, "CreationTimestamp")))
			} else {
				g.Expect(httpRoute).To(BeNil())
			}
		})
	}
}

func TestCreateRawTransformerHTTPRoute(t *testing.T) {
	format.MaxLength = 0
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		isvc          *v1beta1.InferenceService
		ingressConfig *v1beta1.IngressConfig
		expected      *gwapiv1.HTTPRoute
	}{
		"Transformer ready": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor:   v1beta1.PredictorSpec{},
					Transformer: &v1beta1.TransformerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.TransformerReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:        "example.com",
				UrlScheme:            "http",
				DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway: "kserve/kserve-gateway",
				EnableGatewayAPI:     true,
			},
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-isvc-transformer",
					Namespace:   "default",
					Annotations: map[string]string{},
					Labels:      map[string]string{},
				},
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"test-isvc-transformer-default.example.com"},
					Rules: []gwapiv1.HTTPRouteRule{
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To("^/.*$"),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-transformer",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
					},
					CommonRouteSpec: gwapiv1.CommonRouteSpec{
						ParentRefs: []gwapiv1.ParentReference{
							{
								Group:     (*gwapiv1.Group)(&gwapiv1.GroupVersion.Group),
								Kind:      (*gwapiv1.Kind)(ptr.To(constants.GatewayKind)),
								Namespace: (*gwapiv1.Namespace)(ptr.To("kserve")),
								Name:      gwapiv1.ObjectName("kserve-gateway"),
							},
						},
					},
				},
			},
		},
		"Transformer not ready": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor:   v1beta1.PredictorSpec{},
					Transformer: &v1beta1.TransformerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.TransformerReady,
								Status: corev1.ConditionFalse,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:        "example.com",
				UrlScheme:            "http",
				DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway: "kserve/kserve-gateway",
				EnableGatewayAPI:     true,
			},
			expected: nil,
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			s := scheme.Scheme
			s.AddKnownTypes(v1beta1.SchemeGroupVersion, &v1beta1.InferenceService{})
			s.AddKnownTypes(schema.GroupVersion{Group: gwapiv1.GroupVersion.Group, Version: gwapiv1.GroupVersion.Version},
				&gwapiv1.HTTPRoute{})
			client := fake.NewClientBuilder().WithScheme(s).Build()
			// Create a dummy service to test default suffix case
			_ = client.Create(t.Context(), &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc-default-transformer-default",
					Namespace: "default",
				},
				Spec: corev1.ServiceSpec{},
			})
			isvcConfig := &v1beta1.InferenceServicesConfig{
				ServiceAnnotationDisallowedList: []string{},
				ServiceLabelDisallowedList:      []string{},
			}
			ctx := context.TODO()

			fakeClient := fake.NewClientBuilder().Build()

			httpRoute, err := createRawTransformerHTTPRoute(ctx, fakeClient, tc.isvc, tc.ingressConfig, isvcConfig)

			g.Expect(err).ToNot(HaveOccurred())
			if tc.expected != nil {
				g.Expect(httpRoute.Spec).To(BeComparableTo(tc.expected.Spec))
				g.Expect(httpRoute.ObjectMeta).To(BeComparableTo(tc.expected.ObjectMeta, cmpopts.IgnoreFields(httpRoute.ObjectMeta, "CreationTimestamp")))
			} else {
				g.Expect(httpRoute).To(BeNil())
			}
		})
	}
}

func TestCreateRawExplainerHTTPRoute(t *testing.T) {
	format.MaxLength = 0
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		isvc          *v1beta1.InferenceService
		ingressConfig *v1beta1.IngressConfig
		expected      *gwapiv1.HTTPRoute
	}{
		"Explainer ready": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
					Explainer: &v1beta1.ExplainerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.ExplainerReady,
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:        "example.com",
				UrlScheme:            "http",
				DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway: "kserve/kserve-gateway",
				EnableGatewayAPI:     true,
			},
			expected: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-isvc-explainer",
					Namespace:   "default",
					Annotations: map[string]string{},
					Labels:      map[string]string{},
				},
				Spec: gwapiv1.HTTPRouteSpec{
					Hostnames: []gwapiv1.Hostname{"test-isvc-explainer-default.example.com"},
					Rules: []gwapiv1.HTTPRouteRule{
						{
							Matches: []gwapiv1.HTTPRouteMatch{
								{
									Path: &gwapiv1.HTTPPathMatch{
										Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
										Value: ptr.To("^/.*$"),
									},
								},
							},
							Filters: []gwapiv1.HTTPRouteFilter{
								{
									Type: gwapiv1.HTTPRouteFilterRequestHeaderModifier,
									RequestHeaderModifier: &gwapiv1.HTTPHeaderFilter{
										Set: []gwapiv1.HTTPHeader{
											{
												Name:  constants.IsvcNameHeader,
												Value: "test-isvc",
											},
											{
												Name:  constants.IsvcNamespaceHeader,
												Value: "default",
											},
										},
									},
								},
							},
							BackendRefs: []gwapiv1.HTTPBackendRef{
								{
									BackendRef: gwapiv1.BackendRef{
										BackendObjectReference: gwapiv1.BackendObjectReference{
											Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
											Name:      "test-isvc-explainer",
											Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
											Port:      ptr.To(int32(constants.CommonDefaultHttpPort)),
										},
									},
								},
							},
							Timeouts: &gwapiv1.HTTPRouteTimeouts{
								Request: ptr.To(gwapiv1.Duration("60s")),
							},
						},
					},
					CommonRouteSpec: gwapiv1.CommonRouteSpec{
						ParentRefs: []gwapiv1.ParentReference{
							{
								Group:     (*gwapiv1.Group)(&gwapiv1.GroupVersion.Group),
								Kind:      (*gwapiv1.Kind)(ptr.To(constants.GatewayKind)),
								Namespace: (*gwapiv1.Namespace)(ptr.To("kserve")),
								Name:      gwapiv1.ObjectName("kserve-gateway"),
							},
						},
					},
				},
			},
		},
		"Explainer not ready": {
			isvc: &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc",
					Namespace: "default",
				},
				Spec: v1beta1.InferenceServiceSpec{
					Predictor: v1beta1.PredictorSpec{},
					Explainer: &v1beta1.ExplainerSpec{},
				},
				Status: v1beta1.InferenceServiceStatus{
					Status: duckv1.Status{
						Conditions: []apis.Condition{
							{
								Type:   v1beta1.ExplainerReady,
								Status: corev1.ConditionFalse,
							},
						},
					},
				},
			},
			ingressConfig: &v1beta1.IngressConfig{
				IngressDomain:        "example.com",
				UrlScheme:            "http",
				DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
				KserveIngressGateway: "kserve/kserve-gateway",
				EnableGatewayAPI:     true,
			},
			expected: nil,
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			s := scheme.Scheme
			s.AddKnownTypes(v1beta1.SchemeGroupVersion, &v1beta1.InferenceService{})
			s.AddKnownTypes(schema.GroupVersion{Group: gwapiv1.GroupVersion.Group, Version: gwapiv1.GroupVersion.Version},
				&gwapiv1.HTTPRoute{})
			client := fake.NewClientBuilder().WithScheme(s).Build()
			// Create a dummy service to test default suffix case
			_ = client.Create(t.Context(), &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc-default-explainer-default",
					Namespace: "default",
				},
				Spec: corev1.ServiceSpec{},
			})
			isvcConfig := &v1beta1.InferenceServicesConfig{
				ServiceAnnotationDisallowedList: []string{},
				ServiceLabelDisallowedList:      []string{},
			}
			ctx := context.TODO()

			fakeClient := fake.NewClientBuilder().Build()

			httpRoute, err := createRawExplainerHTTPRoute(ctx, fakeClient, tc.isvc, tc.ingressConfig, isvcConfig)

			g.Expect(err).ToNot(HaveOccurred())
			if tc.expected != nil {
				g.Expect(httpRoute.Spec).To(BeComparableTo(tc.expected.Spec))
				g.Expect(httpRoute.ObjectMeta).To(BeComparableTo(tc.expected.ObjectMeta, cmpopts.IgnoreFields(httpRoute.ObjectMeta, "CreationTimestamp")))
			} else {
				g.Expect(httpRoute).To(BeNil())
			}
		})
	}
}

func TestRawHTTPRouteReconciler_reconcilePredictorHTTPRoute(t *testing.T) {
	g := NewGomegaWithT(t)
	s := scheme.Scheme
	_ = v1beta1.AddToScheme(s)
	_ = gwapiv1.Install(s)
	_ = corev1.AddToScheme(s)

	ingressConfig := &v1beta1.IngressConfig{
		IngressDomain:        "example.com",
		UrlScheme:            "http",
		DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
		KserveIngressGateway: "kserve/knative-gateway",
	}
	isvcConfig := &v1beta1.InferenceServicesConfig{}

	t.Run("creates predictor HTTPRoute if not exists", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(s).Build()
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foo",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})

		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}

		err := reconciler.reconcilePredictorHTTPRoute(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(t.Context(), types.NamespacedName{
			Name:      "foo-predictor",
			Namespace: "default",
		}, route)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Spec.Hostnames).To(ContainElement(gwapiv1.Hostname("foo-predictor-default.example.com")))
	})

	t.Run("does nothing if desired is nil (PredictorReady false)", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(s).Build()
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foo",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		// PredictorReady is not set or false

		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}

		err := reconciler.reconcilePredictorHTTPRoute(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(t.Context(), types.NamespacedName{
			Name:      "foo-predictor",
			Namespace: "default",
		}, route)
		g.Expect(apierr.IsNotFound(err)).To(BeTrue())
	})

	t.Run("updates HTTPRoute if spec changes", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(s).Build()
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foo",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})

		// Create an existing HTTPRoute with a different hostname
		existing := &gwapiv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foo-predictor",
				Namespace: "default",
			},
			Spec: gwapiv1.HTTPRouteSpec{
				Hostnames: []gwapiv1.Hostname{"old-host.example.com"},
			},
		}
		_ = client.Create(t.Context(), existing)

		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}

		err := reconciler.reconcilePredictorHTTPRoute(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(t.Context(), types.NamespacedName{
			Name:      "foo-predictor",
			Namespace: "default",
		}, route)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Spec.Hostnames).To(ContainElement(gwapiv1.Hostname("foo-predictor-default.example.com")))
	})
}

func TestRawHTTPRouteReconciler_reconcileTransformerHTTPRoute(t *testing.T) {
	g := NewGomegaWithT(t)
	s := scheme.Scheme
	s.AddKnownTypes(v1beta1.SchemeGroupVersion, &v1beta1.InferenceService{})
	s.AddKnownTypes(schema.GroupVersion{Group: gwapiv1.GroupVersion.Group, Version: gwapiv1.GroupVersion.Version}, &gwapiv1.HTTPRoute{})
	s.AddKnownTypes(corev1.SchemeGroupVersion, &corev1.Service{})

	ingressConfig := &v1beta1.IngressConfig{
		IngressDomain:        "example.com",
		UrlScheme:            "http",
		DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
		KserveIngressGateway: "kserve/knative-gateway",
	}
	isvcConfig := &v1beta1.InferenceServicesConfig{}

	t.Run("creates transformer HTTPRoute if not exists", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor:   v1beta1.PredictorSpec{},
				Transformer: &v1beta1.TransformerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   v1beta1.TransformerReady,
							Status: corev1.ConditionTrue,
						},
					},
				},
			},
		}
		client := fake.NewClientBuilder().WithScheme(s).Build()
		// Create a dummy transformer service so the reconciler finds it
		_ = client.Create(t.Context(), &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc-transformer",
				Namespace: "default",
			},
		})
		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}
		err := reconciler.reconcileTransformerHTTPRoute(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(t.Context(), types.NamespacedName{
			Name:      "test-isvc-transformer",
			Namespace: "default",
		}, route)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Spec.Hostnames).ToNot(BeEmpty())
	})

	t.Run("updates transformer HTTPRoute if spec changed", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc2",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor:   v1beta1.PredictorSpec{},
				Transformer: &v1beta1.TransformerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   v1beta1.TransformerReady,
							Status: corev1.ConditionTrue,
						},
					},
				},
			},
		}
		client := fake.NewClientBuilder().WithScheme(s).Build()
		_ = client.Create(t.Context(), &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc2-transformer",
				Namespace: "default",
			},
		})
		// Create an existing HTTPRoute with different spec
		existingRoute := &gwapiv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc2-transformer",
				Namespace: "default",
			},
			Spec: gwapiv1.HTTPRouteSpec{
				Hostnames: []gwapiv1.Hostname{"oldhost.example.com"},
			},
		}
		_ = client.Create(t.Context(), existingRoute)

		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}
		err := reconciler.reconcileTransformerHTTPRoute(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(t.Context(), types.NamespacedName{
			Name:      "test-isvc2-transformer",
			Namespace: "default",
		}, route)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Spec.Hostnames).To(ContainElement(gwapiv1.Hostname("test-isvc2-transformer-default.example.com")))
	})

	t.Run("does nothing if desired is nil", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc3",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor:   v1beta1.PredictorSpec{},
				Transformer: &v1beta1.TransformerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{
				Status: duckv1.Status{
					Conditions: duckv1.Conditions{
						{
							Type:   v1beta1.TransformerReady,
							Status: corev1.ConditionFalse,
						},
					},
				},
			},
		}
		client := fake.NewClientBuilder().WithScheme(s).Build()
		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}
		err := reconciler.reconcileTransformerHTTPRoute(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
	})
}

func TestRawHTTPRouteReconciler_reconcileExplainerHTTPRoute(t *testing.T) {
	g := NewGomegaWithT(t)
	s := scheme.Scheme
	s.AddKnownTypes(v1beta1.SchemeGroupVersion, &v1beta1.InferenceService{})
	s.AddKnownTypes(schema.GroupVersion{Group: gwapiv1.GroupVersion.Group, Version: gwapiv1.GroupVersion.Version}, &gwapiv1.HTTPRoute{})
	ctx := t.Context()

	ingressConfig := &v1beta1.IngressConfig{
		IngressDomain:        "example.com",
		UrlScheme:            "http",
		DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
		KserveIngressGateway: "kserve-system/kserve-gateway",
	}
	isvcConfig := &v1beta1.InferenceServicesConfig{}

	t.Run("creates explainer HTTPRoute when ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foo",
				Namespace: "bar",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
				Explainer: &v1beta1.ExplainerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.ExplainerReady, &apis.Condition{
			Type:   v1beta1.ExplainerReady,
			Status: corev1.ConditionTrue,
		})

		client := fake.NewClientBuilder().WithScheme(s).Build()
		// Create explainer service so default suffix is not used
		_ = client.Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foo-explainer",
				Namespace: "bar",
			},
		})

		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}

		err := reconciler.reconcileExplainerHTTPRoute(ctx, isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(ctx, types.NamespacedName{Name: "foo-explainer", Namespace: "bar"}, route)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Spec.Hostnames).ToNot(BeEmpty())
	})

	t.Run("does not create HTTPRoute if explainer not ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foo",
				Namespace: "bar",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
				Explainer: &v1beta1.ExplainerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		// ExplainerReady not set or false

		client := fake.NewClientBuilder().WithScheme(s).Build()
		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}

		err := reconciler.reconcileExplainerHTTPRoute(ctx, isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(ctx, types.NamespacedName{Name: "foo-explainer", Namespace: "bar"}, route)
		g.Expect(apierr.IsNotFound(err)).To(BeTrue())
	})

	t.Run("uses default suffix if explainer service with default suffix exists", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foo",
				Namespace: "bar",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
				Explainer: &v1beta1.ExplainerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.ExplainerReady, &apis.Condition{
			Type:   v1beta1.ExplainerReady,
			Status: corev1.ConditionTrue,
		})

		// Register HTTPRoute and corev1.Service types in the scheme for this test
		s.AddKnownTypes(schema.GroupVersion{Group: gwapiv1.GroupVersion.Group, Version: gwapiv1.GroupVersion.Version}, &gwapiv1.HTTPRoute{})
		s.AddKnownTypes(corev1.SchemeGroupVersion, &corev1.Service{})

		client := fake.NewClientBuilder().WithScheme(s).
			WithObjects(&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "foo-explainer-default",
					Namespace: "bar",
				},
			}).Build()

		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}

		err := reconciler.reconcileExplainerHTTPRoute(ctx, isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		_ = client.Get(ctx, types.NamespacedName{Name: "foo-explainer-default", Namespace: "bar"}, route)
	})
}

func TestRawHTTPRouteReconciler_reconcileTopLevelHTTPRoute(t *testing.T) {
	g := NewGomegaWithT(t)
	s := scheme.Scheme
	_ = gwapiv1.Install(s)
	_ = v1beta1.AddToScheme(s)

	ingressConfig := &v1beta1.IngressConfig{
		IngressDomain:        "example.com",
		UrlScheme:            "http",
		DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
		KserveIngressGateway: "kserve/kserve-gateway",
	}
	isvcConfig := &v1beta1.InferenceServicesConfig{}

	t.Run("creates top-level HTTPRoute for predictor only", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})

		client := fake.NewClientBuilder().WithScheme(s).WithObjects(
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc-predictor",
					Namespace: "default",
				},
			},
		).Build()

		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}

		err := reconciler.reconcileTopLevelHTTPRoute(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(t.Context(), types.NamespacedName{
			Name:      "test-isvc",
			Namespace: "default",
		}, route)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Spec.Hostnames).To(ContainElement(gwapiv1.Hostname("test-isvc-default.example.com")))
	})

	t.Run("creates top-level HTTPRoute for predictor+transformer+explainer", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc2",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor:   v1beta1.PredictorSpec{},
				Transformer: &v1beta1.TransformerSpec{},
				Explainer:   &v1beta1.ExplainerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})
		isvc.Status.SetCondition(v1beta1.TransformerReady, &apis.Condition{
			Type:   v1beta1.TransformerReady,
			Status: corev1.ConditionTrue,
		})
		isvc.Status.SetCondition(v1beta1.ExplainerReady, &apis.Condition{
			Type:   v1beta1.ExplainerReady,
			Status: corev1.ConditionTrue,
		})

		client := fake.NewClientBuilder().WithScheme(s).WithObjects(
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc2-predictor",
					Namespace: "default",
				},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc2-transformer",
					Namespace: "default",
				},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-isvc2-explainer",
					Namespace: "default",
				},
			},
		).Build()

		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}

		err := reconciler.reconcileTopLevelHTTPRoute(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(t.Context(), types.NamespacedName{
			Name:      "test-isvc2",
			Namespace: "default",
		}, route)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Spec.Hostnames).To(ContainElement(gwapiv1.Hostname("test-isvc2-default.example.com")))
		g.Expect(route.Spec.Rules).ToNot(BeEmpty())
	})

	t.Run("does not create HTTPRoute if predictor not ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc3",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		client := fake.NewClientBuilder().WithScheme(s).Build()
		reconciler := &RawHTTPRouteReconciler{
			client:        client,
			scheme:        s,
			ingressConfig: ingressConfig,
			isvcConfig:    isvcConfig,
		}
		err := reconciler.reconcileTopLevelHTTPRoute(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())

		route := &gwapiv1.HTTPRoute{}
		err = client.Get(t.Context(), types.NamespacedName{
			Name:      "test-isvc3",
			Namespace: "default",
		}, route)
		g.Expect(apierr.IsNotFound(err)).To(BeTrue())
	})
}

func TestRawHTTPRouteReconciler_Reconcile(t *testing.T) {
	g := NewGomegaWithT(t)

	// Setup minimal IngressConfig and InferenceServicesConfig
	ingressConfig := &v1beta1.IngressConfig{
		IngressDomain:        "example.com",
		UrlScheme:            "http",
		DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
		KserveIngressGateway: "kserve/knative-gateway",
	}
	isvcConfig := &v1beta1.InferenceServicesConfig{
		ServiceAnnotationDisallowedList: []string{},
		ServiceLabelDisallowedList:      []string{},
	}

	// Setup scheme and fake client
	s := scheme.Scheme
	s.AddKnownTypes(v1beta1.SchemeGroupVersion, &v1beta1.InferenceService{})
	s.AddKnownTypes(schema.GroupVersion{Group: gwapiv1.GroupVersion.Group, Version: gwapiv1.GroupVersion.Version}, &gwapiv1.HTTPRoute{})
	s.AddKnownTypes(corev1.SchemeGroupVersion, &corev1.Service{})

	// Helper to create a ready HTTPRoute status
	readyHTTPRoute := func(name, namespace string) *gwapiv1.HTTPRoute {
		return &gwapiv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
			},
			Status: gwapiv1.HTTPRouteStatus{
				RouteStatus: gwapiv1.RouteStatus{
					Parents: []gwapiv1.RouteParentStatus{
						{
							Conditions: []metav1.Condition{
								{
									Type:   string(gwapiv1.RouteConditionAccepted),
									Status: metav1.ConditionTrue,
								},
								{
									Type:   string(gwapiv1.RouteConditionResolvedRefs),
									Status: metav1.ConditionTrue,
								},
							},
						},
					},
				},
			},
		}
	}

	// Helper to create a predictor service (needed by createAddress)
	predictorService := func(isvcName, namespace string) *corev1.Service {
		return &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      constants.PredictorServiceName(isvcName),
				Namespace: namespace,
			},
			Spec: corev1.ServiceSpec{
				ClusterIP: "10.0.0.1",
			},
		}
	}

	t.Run("Reconcile disables ingress creation for cluster-local label", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc",
				Namespace: "default",
				Labels: map[string]string{
					constants.NetworkVisibility: constants.ClusterLocalVisibility,
				},
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		client := fake.NewClientBuilder().WithScheme(s).WithObjects(predictorService("test-isvc", "default")).Build()
		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result).To(Equal(ctrl.Result{}))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionTrue))
	})

	t.Run("Reconcile disables ingress creation for cluster-local domain", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		clusterLocalConfig := *ingressConfig
		clusterLocalConfig.IngressDomain = constants.ClusterLocalDomain
		client := fake.NewClientBuilder().WithScheme(s).WithObjects(predictorService("test-isvc", "default")).Build()
		reconciler := NewRawHTTPRouteReconciler(client, s, &clusterLocalConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result).To(Equal(ctrl.Result{}))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionTrue))
	})

	t.Run("Reconcile returns requeue if HTTPRoute not found", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})
		client := fake.NewClientBuilder().WithScheme(s).WithObjects(predictorService("test-isvc", "default")).Build()
		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
		// When HTTPRoutes are newly created, they have empty status which leads to ParentStatusNotAvailable
		g.Expect(cond.Reason).To(Equal("ParentStatusNotAvailable"))
		g.Expect(cond.Message).To(Equal("Predictor HttpRouteNotReady"))
	})

	t.Run("Reconcile sets IngressReady to False if HTTPRoute not ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})
		notReadyHTTPRoute := &gwapiv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:      constants.PredictorServiceName(isvc.Name),
				Namespace: isvc.Namespace,
			},
			Status: gwapiv1.HTTPRouteStatus{
				RouteStatus: gwapiv1.RouteStatus{
					Parents: []gwapiv1.RouteParentStatus{
						{
							Conditions: []metav1.Condition{
								{
									Type:    string(gwapiv1.RouteConditionAccepted),
									Status:  metav1.ConditionFalse,
									Reason:  "NotAccepted",
									Message: "Route not accepted",
								},
							},
						},
					},
				},
			},
		}
		client := fake.NewClientBuilder().
			WithScheme(s).
			WithObjects(
				notReadyHTTPRoute,
				readyHTTPRoute(isvc.Name, isvc.Namespace),
				&corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      constants.PredictorServiceName(isvc.Name),
						Namespace: isvc.Namespace,
					},
				},
			).
			Build()
		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
		g.Expect(cond.Reason).To(Equal("ParentStatusNotAvailable"))
		g.Expect(cond.Message).To(ContainSubstring("Predictor"))
	})

	t.Run("Reconcile with transformer and explainer, all HTTPRoutes ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor:   v1beta1.PredictorSpec{},
				Transformer: &v1beta1.TransformerSpec{},
				Explainer:   &v1beta1.ExplainerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})
		isvc.Status.SetCondition(v1beta1.TransformerReady, &apis.Condition{
			Type:   v1beta1.TransformerReady,
			Status: corev1.ConditionTrue,
		})
		isvc.Status.SetCondition(v1beta1.ExplainerReady, &apis.Condition{
			Type:   v1beta1.ExplainerReady,
			Status: corev1.ConditionTrue,
		})

		client := fake.NewClientBuilder().
			WithScheme(s).
			WithObjects(
				readyHTTPRoute(constants.PredictorServiceName(isvc.Name), isvc.Namespace),
				readyHTTPRoute(constants.TransformerServiceName(isvc.Name), isvc.Namespace),
				readyHTTPRoute(constants.ExplainerServiceName(isvc.Name), isvc.Namespace),
				readyHTTPRoute(isvc.Name, isvc.Namespace),
				&corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      constants.PredictorServiceName(isvc.Name),
						Namespace: isvc.Namespace,
					},
				},
				&corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      constants.TransformerServiceName(isvc.Name),
						Namespace: isvc.Namespace,
					},
				},
				&corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      constants.ExplainerServiceName(isvc.Name),
						Namespace: isvc.Namespace,
					},
				},
			).
			Build()

		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		// HTTPRoutes get updated by reconciler which resets their status, causing requeue
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
	})

	t.Run("Reconcile requeues when HTTPRoute not found", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc-requeue",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})

		// Create client without HTTPRoute objects - HTTPRoutes get created during reconciliation but have empty status
		client := fake.NewClientBuilder().WithScheme(s).WithObjects(predictorService("test-isvc-requeue", "default")).Build()
		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
		// HTTPRoutes are created during reconciliation but have empty status, leading to ParentStatusNotAvailable
		g.Expect(cond.Reason).To(Equal("ParentStatusNotAvailable"))
		g.Expect(cond.Message).To(ContainSubstring("HttpRouteNotReady"))
	})

	t.Run("Reconcile requeues when HTTPRoute not ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc-not-ready",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})

		// Create HTTPRoute with not ready status - needs to have the correct spec to avoid being updated
		ctx := context.TODO()

		fakeClient := fake.NewClientBuilder().Build()

		desiredPredictorRoute, err := createRawPredictorHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredPredictorRoute).NotTo(BeNil())

		notReadyHTTPRoute := desiredPredictorRoute.DeepCopy()
		// Set controller reference to match what the reconciler will set
		err = controllerutil.SetControllerReference(isvc, notReadyHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		notReadyHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:    string(gwapiv1.RouteConditionAccepted),
								Status:  metav1.ConditionFalse,
								Reason:  "NotAccepted",
								Message: "Route not accepted by gateway",
							},
						},
					},
				},
			},
		}

		client := fake.NewClientBuilder().
			WithScheme(s).
			WithObjects(
				notReadyHTTPRoute,
				readyHTTPRoute(isvc.Name, isvc.Namespace), // Top-level route is ready
				predictorService("test-isvc-not-ready", "default"),
			).
			Build()

		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
		g.Expect(cond.Reason).To(Equal("NotAccepted"))
		g.Expect(cond.Message).To(ContainSubstring("Predictor"))
	})

	t.Run("Reconcile requeues when transformer HTTPRoute not ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc-transformer",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor:   v1beta1.PredictorSpec{},
				Transformer: &v1beta1.TransformerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})
		isvc.Status.SetCondition(v1beta1.TransformerReady, &apis.Condition{
			Type:   v1beta1.TransformerReady,
			Status: corev1.ConditionTrue,
		})

		// Create ready predictor HTTPRoute but not ready transformer HTTPRoute
		ctx := context.TODO()

		fakeClient := fake.NewClientBuilder().Build()

		desiredPredictorRoute, err := createRawPredictorHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredPredictorRoute).NotTo(BeNil())

		readyPredictorHTTPRoute := desiredPredictorRoute.DeepCopy()
		// Set controller reference to match what the reconciler will set
		err = controllerutil.SetControllerReference(isvc, readyPredictorHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		readyPredictorHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:   string(gwapiv1.RouteConditionResolvedRefs),
								Status: metav1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		desiredTransformerRoute, err := createRawTransformerHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredTransformerRoute).NotTo(BeNil())

		notReadyTransformerHTTPRoute := desiredTransformerRoute.DeepCopy()
		// Set controller reference to match what the reconciler will set
		err = controllerutil.SetControllerReference(isvc, notReadyTransformerHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())

		// Create a temporary client to perform dry-run update on the test HTTPRoute
		// This ensures it has the same defaults as what the reconciler will apply
		tempClient := fake.NewClientBuilder().WithScheme(s).Build()
		err = tempClient.Create(t.Context(), notReadyTransformerHTTPRoute)
		g.Expect(err).ToNot(HaveOccurred())

		// Perform the same dry-run update that the reconciler will do
		err = tempClient.Update(t.Context(), notReadyTransformerHTTPRoute, client.DryRunAll)
		g.Expect(err).ToNot(HaveOccurred())

		notReadyTransformerHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:    string(gwapiv1.RouteConditionResolvedRefs),
								Status:  metav1.ConditionFalse,
								Reason:  "BackendNotFound",
								Message: "Backend service not found",
							},
						},
					},
				},
			},
		}

		// Create ready top-level HTTPRoute
		desiredTopLevelRoute, err := createRawTopLevelHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredTopLevelRoute).NotTo(BeNil())

		readyTopLevelHTTPRoute := desiredTopLevelRoute.DeepCopy()
		// Set controller reference to match what the reconciler will set
		err = controllerutil.SetControllerReference(isvc, readyTopLevelHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		readyTopLevelHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:   string(gwapiv1.RouteConditionResolvedRefs),
								Status: metav1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		transformerService := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      constants.TransformerServiceName("test-isvc-transformer"),
				Namespace: "default",
			},
			Spec: corev1.ServiceSpec{
				ClusterIP: "10.0.0.2",
			},
		}
		client := fake.NewClientBuilder().
			WithScheme(s).
			WithObjects(
				readyPredictorHTTPRoute,
				notReadyTransformerHTTPRoute,
				readyTopLevelHTTPRoute,
				transformerService,
			).
			Build()

		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
		g.Expect(cond.Reason).To(Equal("BackendNotFound"))
		g.Expect(cond.Message).To(ContainSubstring("Transformer"))
	})

	t.Run("Reconcile requeues when explainer HTTPRoute not ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc-explainer",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
				Explainer: &v1beta1.ExplainerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})
		isvc.Status.SetCondition(v1beta1.ExplainerReady, &apis.Condition{
			Type:   v1beta1.ExplainerReady,
			Status: corev1.ConditionTrue,
		})

		// Create ready predictor HTTPRoute but not ready explainer HTTPRoute
		ctx := context.TODO()

		fakeClient := fake.NewClientBuilder().Build()

		desiredPredictorRoute, err := createRawPredictorHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredPredictorRoute).NotTo(BeNil())

		readyPredictorHTTPRoute := desiredPredictorRoute.DeepCopy()
		// Set controller reference to match what the reconciler will set
		err = controllerutil.SetControllerReference(isvc, readyPredictorHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		readyPredictorHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:   string(gwapiv1.RouteConditionResolvedRefs),
								Status: metav1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		desiredExplainerRoute, err := createRawExplainerHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredExplainerRoute).NotTo(BeNil())

		notReadyExplainerHTTPRoute := desiredExplainerRoute.DeepCopy()
		// Set controller reference to match what the reconciler will set
		err = controllerutil.SetControllerReference(isvc, notReadyExplainerHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		notReadyExplainerHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:    string(gwapiv1.RouteConditionAccepted),
								Status:  metav1.ConditionFalse,
								Reason:  "UnsupportedProtocol",
								Message: "Protocol not supported",
							},
						},
					},
				},
			},
		}

		desiredTopLevelRoute, err := createRawTopLevelHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredTopLevelRoute).NotTo(BeNil())

		readyTopLevelHTTPRoute := desiredTopLevelRoute.DeepCopy()
		// Set controller reference to match what the reconciler will set
		err = controllerutil.SetControllerReference(isvc, readyTopLevelHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		readyTopLevelHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:   string(gwapiv1.RouteConditionResolvedRefs),
								Status: metav1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		client := fake.NewClientBuilder().
			WithScheme(s).
			WithObjects(
				readyPredictorHTTPRoute,
				notReadyExplainerHTTPRoute,
				readyTopLevelHTTPRoute,
				predictorService("test-isvc-explainer", "default"),
			).
			Build()

		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
		g.Expect(cond.Reason).To(Equal("UnsupportedProtocol"))
		g.Expect(cond.Message).To(ContainSubstring("Explainer"))
	})

	t.Run("Reconcile requeues when top-level HTTPRoute not ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc-toplevel",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})

		// Create ready predictor HTTPRoute but not ready top-level HTTPRoute
		ctx := context.TODO()
		fakeClient := fake.NewClientBuilder().Build()
		desiredTopLevelRoute, err := createRawTopLevelHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredTopLevelRoute).NotTo(BeNil())

		notReadyTopLevelHTTPRoute := desiredTopLevelRoute.DeepCopy()
		// Set controller reference to match what the reconciler will set
		err = controllerutil.SetControllerReference(isvc, notReadyTopLevelHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		notReadyTopLevelHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:    string(gwapiv1.RouteConditionResolvedRefs),
								Status:  metav1.ConditionFalse,
								Reason:  "InvalidKind",
								Message: "Invalid backend kind",
							},
						},
					},
				},
			},
		}

		desiredPredictorRoute, err := createRawPredictorHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredPredictorRoute).NotTo(BeNil())

		readyPredictorHTTPRoute := desiredPredictorRoute.DeepCopy()
		// Set controller reference to match what the reconciler will set
		err = controllerutil.SetControllerReference(isvc, readyPredictorHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		readyPredictorHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:   string(gwapiv1.RouteConditionResolvedRefs),
								Status: metav1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		client := fake.NewClientBuilder().
			WithScheme(s).
			WithObjects(
				readyPredictorHTTPRoute,
				notReadyTopLevelHTTPRoute,
				predictorService("test-isvc-toplevel", "default"),
			).
			Build()

		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
		g.Expect(cond.Reason).To(Equal("InvalidKind"))
		g.Expect(cond.Message).To(ContainSubstring("InferenceService"))
	})

	t.Run("Reconcile does not requeue when all HTTPRoutes are ready", func(t *testing.T) {
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc-all-ready",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor:   v1beta1.PredictorSpec{},
				Transformer: &v1beta1.TransformerSpec{},
				Explainer:   &v1beta1.ExplainerSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})
		isvc.Status.SetCondition(v1beta1.TransformerReady, &apis.Condition{
			Type:   v1beta1.TransformerReady,
			Status: corev1.ConditionTrue,
		})
		isvc.Status.SetCondition(v1beta1.ExplainerReady, &apis.Condition{
			Type:   v1beta1.ExplainerReady,
			Status: corev1.ConditionTrue,
		})

		ctx := context.TODO()

		fakeClient := fake.NewClientBuilder().Build()

		desiredPredictorRoute, err := createRawPredictorHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredPredictorRoute).NotTo(BeNil())

		readyPredictorHTTPRoute := desiredPredictorRoute.DeepCopy()
		err = controllerutil.SetControllerReference(isvc, readyPredictorHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		readyPredictorHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:   string(gwapiv1.RouteConditionResolvedRefs),
								Status: metav1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		desiredTransformerRoute, err := createRawTransformerHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredTransformerRoute).NotTo(BeNil())

		readyTransformerHTTPRoute := desiredTransformerRoute.DeepCopy()
		err = controllerutil.SetControllerReference(isvc, readyTransformerHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		readyTransformerHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:   string(gwapiv1.RouteConditionResolvedRefs),
								Status: metav1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		desiredExplainerRoute, err := createRawExplainerHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredExplainerRoute).NotTo(BeNil())

		readyExplainerHTTPRoute := desiredExplainerRoute.DeepCopy()
		err = controllerutil.SetControllerReference(isvc, readyExplainerHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		readyExplainerHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:   string(gwapiv1.RouteConditionResolvedRefs),
								Status: metav1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		desiredTopLevelRoute, err := createRawTopLevelHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(desiredTopLevelRoute).NotTo(BeNil())

		readyTopLevelHTTPRoute := desiredTopLevelRoute.DeepCopy()
		err = controllerutil.SetControllerReference(isvc, readyTopLevelHTTPRoute, s)
		g.Expect(err).ToNot(HaveOccurred())
		readyTopLevelHTTPRoute.Status = gwapiv1.HTTPRouteStatus{
			RouteStatus: gwapiv1.RouteStatus{
				Parents: []gwapiv1.RouteParentStatus{
					{
						Conditions: []metav1.Condition{
							{
								Type:   string(gwapiv1.RouteConditionAccepted),
								Status: metav1.ConditionTrue,
							},
							{
								Type:   string(gwapiv1.RouteConditionResolvedRefs),
								Status: metav1.ConditionTrue,
							},
						},
					},
				},
			},
		}

		transformerService := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      constants.TransformerServiceName("test-isvc-all-ready"),
				Namespace: "default",
			},
			Spec: corev1.ServiceSpec{
				ClusterIP: "10.0.0.2",
			},
		}
		client := fake.NewClientBuilder().
			WithScheme(s).
			WithObjects(
				readyPredictorHTTPRoute,
				readyTransformerHTTPRoute,
				readyExplainerHTTPRoute,
				readyTopLevelHTTPRoute,
				transformerService,
			).
			Build()

		reconciler := NewRawHTTPRouteReconciler(client, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeZero())
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionTrue))
	})

	t.Run("Reconcile handles HTTPRoute not found (IsNotFound error)", func(t *testing.T) {
		// This test specifically covers the edge case where checkHTTPRouteStatuses
		// encounters an IsNotFound error when trying to get HTTPRoutes
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-isvc-not-found",
				Namespace: "default",
			},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
			},
			Status: v1beta1.InferenceServiceStatus{},
		}
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{
			Type:   v1beta1.PredictorReady,
			Status: corev1.ConditionTrue,
		})

		// Create an interceptor client that blocks HTTPRoute creation
		// This ensures that when checkHTTPRouteStatuses tries to get HTTPRoutes,
		// it will encounter IsNotFound errors and trigger the edge case
		baseClient := fake.NewClientBuilder().
			WithScheme(s).
			WithObjects(
				// Add a Service to simulate that components are ready
				&corev1.Service{
					ObjectMeta: metav1.ObjectMeta{
						Name:      constants.PredictorServiceName(isvc.Name),
						Namespace: isvc.Namespace,
					},
				},
			).
			Build()

		interceptorClient := &httpRouteClientInterceptor{
			Client:                 baseClient,
			blockHTTPRouteCreation: true,
		}

		reconciler := NewRawHTTPRouteReconciler(interceptorClient, s, ingressConfig, isvcConfig)
		result, err := reconciler.Reconcile(t.Context(), isvc)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))

		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
		// This is the specific edge case we're testing - when HTTPRoute is not found,
		// the condition should be set with reason "Predictor Deployment NotReady" and
		// message "Predictor HTTPRoute not created"
		g.Expect(cond.Reason).To(Equal("Predictor Deployment NotReady"))
		g.Expect(cond.Message).To(Equal("Predictor HTTPRoute not created"))
	})
}

func TestResolveTimeout(t *testing.T) {
	g := NewGomegaWithT(t)
	testCases := map[string]struct {
		disableTimeout bool
		timeoutSeconds *int64
		expected       *gwapiv1.Duration
	}{
		"default timeout when not disabled and no override": {
			disableTimeout: false,
			timeoutSeconds: nil,
			expected:       DefaultTimeout,
		},
		"custom timeout when not disabled": {
			disableTimeout: false,
			timeoutSeconds: ptr.To(int64(120)),
			expected:       ptr.To(gwapiv1.Duration("120s")),
		},
		"nil timeout when disabled and no override": {
			disableTimeout: true,
			timeoutSeconds: nil,
			expected:       nil,
		},
		"nil timeout when disabled even with override": {
			disableTimeout: true,
			timeoutSeconds: ptr.To(int64(120)),
			expected:       nil,
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			result := resolveTimeout(tc.disableTimeout, tc.timeoutSeconds)
			g.Expect(result).To(BeComparableTo(tc.expected))
		})
	}
}

func newPathTestIsvc(transformer, explainer bool) *v1beta1.InferenceService {
	isvc := &v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "test-isvc", Namespace: "default", UID: "test-uid"},
		Spec:       v1beta1.InferenceServiceSpec{Predictor: v1beta1.PredictorSpec{}},
	}
	isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{Type: v1beta1.PredictorReady, Status: corev1.ConditionTrue})
	if transformer {
		isvc.Spec.Transformer = &v1beta1.TransformerSpec{}
		isvc.Status.SetCondition(v1beta1.TransformerReady, &apis.Condition{Type: v1beta1.TransformerReady, Status: corev1.ConditionTrue})
	}
	if explainer {
		isvc.Spec.Explainer = &v1beta1.ExplainerSpec{}
		isvc.Status.SetCondition(v1beta1.ExplainerReady, &apis.Condition{Type: v1beta1.ExplainerReady, Status: corev1.ConditionTrue})
	}
	return isvc
}

func newPathTestIngressConfig(pathTemplate string) *v1beta1.IngressConfig {
	return &v1beta1.IngressConfig{
		IngressDomain:        "example.com",
		UrlScheme:            "http",
		DomainTemplate:       "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
		KserveIngressGateway: "kserve/kserve-gateway",
		PathTemplate:         pathTemplate,
		EnableGatewayAPI:     true,
	}
}

func TestCreateRawPathHTTPRoute(t *testing.T) {
	g := NewGomegaWithT(t)
	isvcConfig := &v1beta1.InferenceServicesConfig{}
	headerFilter := addIsvcHeaders("test-isvc", "default")
	rewriteFilter := gwapiv1.HTTPRouteFilter{
		Type: gwapiv1.HTTPRouteFilterURLRewrite,
		URLRewrite: &gwapiv1.HTTPURLRewriteFilter{
			Path: &gwapiv1.HTTPPathModifier{
				Type:               gwapiv1.PrefixMatchHTTPPathModifier,
				ReplacePrefixMatch: ptr.To("/"),
			},
		},
	}
	prefixMatch := gwapiv1.HTTPRouteMatch{Path: &gwapiv1.HTTPPathMatch{
		Type:  ptr.To(gwapiv1.PathMatchPathPrefix),
		Value: ptr.To("/serving/default/test-isvc"),
	}}

	t.Run("returns nil when pathTemplate is not set", func(t *testing.T) {
		route, err := createRawPathHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), newPathTestIsvc(false, false), newPathTestIngressConfig(""), isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route).To(BeNil())
	})

	t.Run("returns nil when predictor is not ready", func(t *testing.T) {
		isvc := newPathTestIsvc(false, false)
		isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{Type: v1beta1.PredictorReady, Status: corev1.ConditionFalse})
		route, err := createRawPathHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), isvc, newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}"), isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route).To(BeNil())
	})

	t.Run("predictor only uses PathPrefix with prefix rewrite on the shared ingress domain", func(t *testing.T) {
		route, err := createRawPathHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), newPathTestIsvc(false, false),
			newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}/"), isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Name).To(Equal("test-isvc-path"))
		g.Expect(route.Spec.Hostnames).To(Equal([]gwapiv1.Hostname{"example.com"}))
		g.Expect(route.Spec.ParentRefs[0].Name).To(Equal(gwapiv1.ObjectName("kserve-gateway")))
		g.Expect(route.Spec.Rules).To(HaveLen(1))
		rule := route.Spec.Rules[0]
		g.Expect(rule.Matches).To(Equal([]gwapiv1.HTTPRouteMatch{prefixMatch}))
		g.Expect(rule.Filters).To(Equal([]gwapiv1.HTTPRouteFilter{headerFilter, rewriteFilter}))
		g.Expect(string(rule.BackendRefs[0].Name)).To(Equal("test-isvc-predictor"))
		for _, r := range route.Spec.Rules {
			g.Expect(*r.Matches[0].Path.Value).ToNot(Equal(constants.FallbackPrefix()))
		}
	})

	t.Run("routes to transformer when present", func(t *testing.T) {
		isvc := newPathTestIsvc(true, false)
		isvc.Spec.Transformer.TimeoutSeconds = ptr.To(int64(30))
		route, err := createRawPathHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), isvc, newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}"), isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Spec.Rules).To(HaveLen(1))
		g.Expect(string(route.Spec.Rules[0].BackendRefs[0].Name)).To(Equal("test-isvc-transformer"))
		g.Expect(*route.Spec.Rules[0].Timeouts.Request).To(Equal(gwapiv1.Duration("30s")))
	})

	t.Run("adds exact explain rule with full path rewrite when explainer present", func(t *testing.T) {
		route, err := createRawPathHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), newPathTestIsvc(false, true),
			newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}"), isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(route.Spec.Rules).To(HaveLen(2))
		explain := route.Spec.Rules[0]
		g.Expect(*explain.Matches[0].Path.Type).To(Equal(gwapiv1.PathMatchExact))
		g.Expect(*explain.Matches[0].Path.Value).To(Equal("/serving/default/test-isvc/v1/models/test-isvc:explain"))
		g.Expect(explain.Filters).To(Equal([]gwapiv1.HTTPRouteFilter{headerFilter, {
			Type: gwapiv1.HTTPRouteFilterURLRewrite,
			URLRewrite: &gwapiv1.HTTPURLRewriteFilter{
				Path: &gwapiv1.HTTPPathModifier{
					Type:            gwapiv1.FullPathHTTPPathModifier,
					ReplaceFullPath: ptr.To("/v1/models/test-isvc:explain"),
				},
			},
		}}))
		g.Expect(string(explain.BackendRefs[0].Name)).To(Equal("test-isvc-explainer"))
		g.Expect(route.Spec.Rules[1].Matches).To(Equal([]gwapiv1.HTTPRouteMatch{prefixMatch}))
	})
}

func TestCreateRawTopLevelHTTPRouteExcludesIngressDomainWithPathTemplate(t *testing.T) {
	g := NewGomegaWithT(t)
	route, err := createRawTopLevelHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), newPathTestIsvc(false, false),
		newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}"), &v1beta1.InferenceServicesConfig{})
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(route.Spec.Hostnames).To(Equal([]gwapiv1.Hostname{"test-isvc-default.example.com"}))
	g.Expect(route.Spec.Rules).To(HaveLen(1))
}

func TestRawHTTPRouteReconciler_reconcilePathHTTPRoute(t *testing.T) {
	g := NewGomegaWithT(t)
	s := scheme.Scheme
	_ = gwapiv1.Install(s)
	_ = v1beta1.AddToScheme(s)
	key := types.NamespacedName{Name: "test-isvc-path", Namespace: "default"}

	t.Run("creates path HTTPRoute and deletes it when pathTemplate is removed", func(t *testing.T) {
		isvc := newPathTestIsvc(false, false)
		c := fake.NewClientBuilder().WithScheme(s).Build()
		r := &RawHTTPRouteReconciler{
			client: c, scheme: s,
			ingressConfig: newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}"),
			isvcConfig:    &v1beta1.InferenceServicesConfig{},
		}
		g.Expect(r.reconcilePathHTTPRoute(t.Context(), isvc)).To(Succeed())
		route := &gwapiv1.HTTPRoute{}
		g.Expect(c.Get(t.Context(), key, route)).To(Succeed())
		g.Expect(route.Spec.Hostnames).To(Equal([]gwapiv1.Hostname{"example.com"}))
		g.Expect(metav1.GetControllerOf(route).UID).To(Equal(isvc.UID))

		// reconciling again is a no-op
		g.Expect(r.reconcilePathHTTPRoute(t.Context(), isvc)).To(Succeed())

		r.ingressConfig = newPathTestIngressConfig("")
		g.Expect(r.reconcilePathHTTPRoute(t.Context(), isvc)).To(Succeed())
		err := c.Get(t.Context(), key, &gwapiv1.HTTPRoute{})
		g.Expect(apierr.IsNotFound(err)).To(BeTrue())
	})

	t.Run("does nothing when pathTemplate is not set and route is absent", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(s).Build()
		r := &RawHTTPRouteReconciler{
			client: c, scheme: s,
			ingressConfig: newPathTestIngressConfig(""),
			isvcConfig:    &v1beta1.InferenceServicesConfig{},
		}
		g.Expect(r.reconcilePathHTTPRoute(t.Context(), newPathTestIsvc(false, false))).To(Succeed())
		err := c.Get(t.Context(), key, &gwapiv1.HTTPRoute{})
		g.Expect(apierr.IsNotFound(err)).To(BeTrue())
	})

	t.Run("deletes path HTTPRoute when isvc is stopped", func(t *testing.T) {
		isvc := newPathTestIsvc(false, false)
		c := fake.NewClientBuilder().WithScheme(s).Build()
		r := &RawHTTPRouteReconciler{
			client: c, scheme: s,
			ingressConfig: newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}"),
			isvcConfig:    &v1beta1.InferenceServicesConfig{},
		}
		g.Expect(r.reconcilePathHTTPRoute(t.Context(), isvc)).To(Succeed())
		isvc.Annotations = map[string]string{constants.StopAnnotationKey: "true"}
		g.Expect(r.reconcilePathHTTPRoute(t.Context(), isvc)).To(Succeed())
		err := c.Get(t.Context(), key, &gwapiv1.HTTPRoute{})
		g.Expect(apierr.IsNotFound(err)).To(BeTrue())
	})
}

func TestGetExplainerModelName(t *testing.T) {
	g := NewGomegaWithT(t)
	custom := func(args ...string) *v1beta1.ExplainerSpec {
		return &v1beta1.ExplainerSpec{PodSpec: v1beta1.PodSpec{Containers: []corev1.Container{{Args: args}}}}
	}
	art := func(args ...string) *v1beta1.ExplainerSpec {
		return &v1beta1.ExplainerSpec{ART: &v1beta1.ARTExplainerSpec{
			ExplainerExtensionSpec: v1beta1.ExplainerExtensionSpec{Container: corev1.Container{Args: args}},
		}}
	}
	tests := map[string]struct {
		explainer *v1beta1.ExplainerSpec
		expected  string
	}{
		"no explainer":          {nil, ""},
		"custom without arg":    {custom("--http_port", "8080"), "test-isvc"},
		"custom space form":     {custom("--model_name", "my-model"), "my-model"},
		"custom equals form":    {custom("--model_name=my-model"), "my-model"},
		"multiple uses last":    {custom("--model_name", "first", "--model_name=second"), "second"},
		"dangling flag":         {custom("--model_name"), "test-isvc"},
		"art override":          {art("--model_name", "art-model"), "art-model"},
		"art without override":  {art(), "test-isvc"},
		"empty custom pod spec": {&v1beta1.ExplainerSpec{}, "test-isvc"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			isvc := &v1beta1.InferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-isvc", Namespace: "default"},
				Spec:       v1beta1.InferenceServiceSpec{Explainer: tc.explainer},
			}
			g.Expect(getExplainerModelName(isvc)).To(Equal(tc.expected))
		})
	}
}

func TestCreateHTTPRouteRuleNilTimeout(t *testing.T) {
	g := NewGomegaWithT(t)

	matches := []gwapiv1.HTTPRouteMatch{
		{
			Path: &gwapiv1.HTTPPathMatch{
				Type:  ptr.To(gwapiv1.PathMatchRegularExpression),
				Value: ptr.To("/predict"),
			},
		},
	}
	filters := []gwapiv1.HTTPRouteFilter{addIsvcHeaders("test-isvc", "default")}

	t.Run("nil timeout omits Timeouts field", func(t *testing.T) {
		rule := createHTTPRouteRule(matches, filters, "test-service", "default", 80, nil)
		g.Expect(rule.Timeouts).To(BeNil())
	})

	t.Run("non-nil timeout sets Timeouts field", func(t *testing.T) {
		rule := createHTTPRouteRule(matches, filters, "test-service", "default", 80, DefaultTimeout)
		g.Expect(rule.Timeouts).ToNot(BeNil())
		g.Expect(rule.Timeouts.Request).To(BeComparableTo(DefaultTimeout))
	})
}

func TestCreateRawPredictorHTTPRouteDisableTimeout(t *testing.T) {
	format.MaxLength = 0
	g := NewGomegaWithT(t)

	isvc := &v1beta1.InferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-isvc",
			Namespace: "default",
		},
		Spec: v1beta1.InferenceServiceSpec{
			Predictor: v1beta1.PredictorSpec{},
		},
		Status: v1beta1.InferenceServiceStatus{
			Status: duckv1.Status{
				Conditions: []apis.Condition{
					{
						Type:   v1beta1.PredictorReady,
						Status: corev1.ConditionTrue,
					},
				},
			},
		},
	}

	isvcConfig := &v1beta1.InferenceServicesConfig{
		ServiceAnnotationDisallowedList: []string{},
		ServiceLabelDisallowedList:      []string{},
	}

	t.Run("timeout disabled produces no Timeouts field", func(t *testing.T) {
		ingressConfig := &v1beta1.IngressConfig{
			IngressDomain:           "example.com",
			UrlScheme:               "http",
			DomainTemplate:          "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
			KserveIngressGateway:    "kserve/kserve-gateway",
			EnableGatewayAPI:        true,
			DisableHTTPRouteTimeout: true,
		}
		ctx := context.TODO()

		fakeClient := fake.NewClientBuilder().Build()

		httpRoute, err := createRawPredictorHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(httpRoute).ToNot(BeNil())
		for _, rule := range httpRoute.Spec.Rules {
			g.Expect(rule.Timeouts).To(BeNil(), "expected Timeouts to be nil when DisableHTTPRouteTimeout is true")
		}
	})

	t.Run("timeout enabled produces Timeouts field", func(t *testing.T) {
		ingressConfig := &v1beta1.IngressConfig{
			IngressDomain:           "example.com",
			UrlScheme:               "http",
			DomainTemplate:          "{{.Name}}-{{.Namespace}}.{{.IngressDomain}}",
			KserveIngressGateway:    "kserve/kserve-gateway",
			EnableGatewayAPI:        true,
			DisableHTTPRouteTimeout: false,
		}
		ctx := context.TODO()

		fakeClient := fake.NewClientBuilder().Build()

		httpRoute, err := createRawPredictorHTTPRoute(ctx, fakeClient, isvc, ingressConfig, isvcConfig)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(httpRoute).ToNot(BeNil())
		for _, rule := range httpRoute.Spec.Rules {
			g.Expect(rule.Timeouts).ToNot(BeNil(), "expected Timeouts to be set when DisableHTTPRouteTimeout is false")
			g.Expect(rule.Timeouts.Request).To(BeComparableTo(DefaultTimeout))
		}
	})
}

func TestApplyCanaryWeights(t *testing.T) {
	t.Run("single canary ready", func(t *testing.T) {
		g := NewGomegaWithT(t)
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-model", Namespace: "default"},
			Spec: v1beta1.InferenceServiceSpec{
				Canary: []v1beta1.CanarySpec{
					{
						TrafficPercent: 20,
						Predictor:      v1beta1.PredictorSpec{Name: "v2"},
					},
				},
			},
			Status: v1beta1.InferenceServiceStatus{
				CanaryStatuses: []v1beta1.CanaryStatus{
					{Name: "v2", Ready: true, TrafficPercent: 20},
				},
			},
		}
		httpRoute := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{
						BackendRefs: []gwapiv1.HTTPBackendRef{
							{
								BackendRef: gwapiv1.BackendRef{
									BackendObjectReference: gwapiv1.BackendObjectReference{
										Kind:      ptr.To(gwapiv1.Kind(constants.ServiceKind)),
										Name:      "my-model-predictor",
										Namespace: (*gwapiv1.Namespace)(ptr.To("default")),
										Port:      ptr.To(int32(80)),
									},
								},
							},
						},
					},
				},
			},
		}

		applyCanaryWeights(isvc, httpRoute)

		backends := httpRoute.Spec.Rules[0].BackendRefs
		g.Expect(backends).To(HaveLen(2))
		g.Expect(*backends[0].Weight).To(Equal(int32(80)))
		g.Expect(string(backends[0].Name)).To(Equal("my-model-predictor"))
		g.Expect(*backends[1].Weight).To(Equal(int32(20)))
		g.Expect(string(backends[1].Name)).To(Equal("my-model-v2-predictor"))
	})

	t.Run("multiple canaries all ready", func(t *testing.T) {
		g := NewGomegaWithT(t)
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-model", Namespace: "default"},
			Spec: v1beta1.InferenceServiceSpec{
				Canary: []v1beta1.CanarySpec{
					{TrafficPercent: 20, Predictor: v1beta1.PredictorSpec{Name: "v2"}},
					{TrafficPercent: 30, Predictor: v1beta1.PredictorSpec{Name: "v3"}},
				},
			},
			Status: v1beta1.InferenceServiceStatus{
				CanaryStatuses: []v1beta1.CanaryStatus{
					{Name: "v2", Ready: true, TrafficPercent: 20},
					{Name: "v3", Ready: true, TrafficPercent: 30},
				},
			},
		}
		httpRoute := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{
						BackendRefs: []gwapiv1.HTTPBackendRef{
							{BackendRef: gwapiv1.BackendRef{
								BackendObjectReference: gwapiv1.BackendObjectReference{
									Kind: ptr.To(gwapiv1.Kind(constants.ServiceKind)),
									Name: "my-model-predictor",
									Port: ptr.To(int32(80)),
								},
							}},
						},
					},
				},
			},
		}

		applyCanaryWeights(isvc, httpRoute)

		backends := httpRoute.Spec.Rules[0].BackendRefs
		g.Expect(backends).To(HaveLen(3))
		g.Expect(*backends[0].Weight).To(Equal(int32(50)))
		g.Expect(*backends[1].Weight).To(Equal(int32(20)))
		g.Expect(string(backends[1].Name)).To(Equal("my-model-v2-predictor"))
		g.Expect(*backends[2].Weight).To(Equal(int32(30)))
		g.Expect(string(backends[2].Name)).To(Equal("my-model-v3-predictor"))
	})

	t.Run("dual-protocol rules all ready", func(t *testing.T) {
		g := NewGomegaWithT(t)
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-model", Namespace: "default"},
			Spec: v1beta1.InferenceServiceSpec{
				Canary: []v1beta1.CanarySpec{
					{TrafficPercent: 25, Predictor: v1beta1.PredictorSpec{Name: "v2"}},
				},
			},
			Status: v1beta1.InferenceServiceStatus{
				CanaryStatuses: []v1beta1.CanaryStatus{
					{Name: "v2", Ready: true, TrafficPercent: 25},
				},
			},
		}
		httpRoute := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{BackendRefs: []gwapiv1.HTTPBackendRef{
						{BackendRef: gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{
							Name: "my-model-predictor", Port: ptr.To(int32(9090)),
						}}},
					}},
					{BackendRefs: []gwapiv1.HTTPBackendRef{
						{BackendRef: gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{
							Name: "my-model-predictor", Port: ptr.To(int32(80)),
						}}},
					}},
				},
			},
		}

		applyCanaryWeights(isvc, httpRoute)

		// Both rules should get canary backends
		for _, rule := range httpRoute.Spec.Rules {
			g.Expect(rule.BackendRefs).To(HaveLen(2))
			g.Expect(*rule.BackendRefs[0].Weight).To(Equal(int32(75)))
			g.Expect(*rule.BackendRefs[1].Weight).To(Equal(int32(25)))
		}
	})

	t.Run("skips rules with no backends", func(t *testing.T) {
		g := NewGomegaWithT(t)
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-model"},
			Spec: v1beta1.InferenceServiceSpec{
				Canary: []v1beta1.CanarySpec{
					{TrafficPercent: 10, Predictor: v1beta1.PredictorSpec{Name: "v2"}},
				},
			},
			Status: v1beta1.InferenceServiceStatus{
				CanaryStatuses: []v1beta1.CanaryStatus{
					{Name: "v2", Ready: true, TrafficPercent: 10},
				},
			},
		}
		httpRoute := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{BackendRefs: nil},
				},
			},
		}

		applyCanaryWeights(isvc, httpRoute)
		g.Expect(httpRoute.Spec.Rules[0].BackendRefs).To(BeNil())
	})

	t.Run("canary not ready - excluded from backends", func(t *testing.T) {
		g := NewGomegaWithT(t)
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-model", Namespace: "default"},
			Spec: v1beta1.InferenceServiceSpec{
				Canary: []v1beta1.CanarySpec{
					{TrafficPercent: 20, Predictor: v1beta1.PredictorSpec{Name: "v2"}},
				},
			},
			Status: v1beta1.InferenceServiceStatus{
				CanaryStatuses: []v1beta1.CanaryStatus{
					{Name: "v2", Ready: false, TrafficPercent: 20},
				},
			},
		}
		httpRoute := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{BackendRefs: []gwapiv1.HTTPBackendRef{
						{BackendRef: gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{
							Kind: ptr.To(gwapiv1.Kind(constants.ServiceKind)),
							Name: "my-model-predictor",
							Port: ptr.To(int32(80)),
						}}},
					}},
				},
			},
		}

		applyCanaryWeights(isvc, httpRoute)

		backends := httpRoute.Spec.Rules[0].BackendRefs
		g.Expect(backends).To(HaveLen(1))
		g.Expect(*backends[0].Weight).To(Equal(int32(100)))
		g.Expect(string(backends[0].Name)).To(Equal("my-model-predictor"))
	})

	t.Run("mixed readiness - only ready canary gets traffic", func(t *testing.T) {
		g := NewGomegaWithT(t)
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-model", Namespace: "default"},
			Spec: v1beta1.InferenceServiceSpec{
				Canary: []v1beta1.CanarySpec{
					{TrafficPercent: 20, Predictor: v1beta1.PredictorSpec{Name: "v2"}},
					{TrafficPercent: 30, Predictor: v1beta1.PredictorSpec{Name: "v3"}},
				},
			},
			Status: v1beta1.InferenceServiceStatus{
				CanaryStatuses: []v1beta1.CanaryStatus{
					{Name: "v2", Ready: true, TrafficPercent: 20},
					{Name: "v3", Ready: false, TrafficPercent: 30},
				},
			},
		}
		httpRoute := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{BackendRefs: []gwapiv1.HTTPBackendRef{
						{BackendRef: gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{
							Kind: ptr.To(gwapiv1.Kind(constants.ServiceKind)),
							Name: "my-model-predictor",
							Port: ptr.To(int32(80)),
						}}},
					}},
				},
			},
		}

		applyCanaryWeights(isvc, httpRoute)

		backends := httpRoute.Spec.Rules[0].BackendRefs
		g.Expect(backends).To(HaveLen(2))
		g.Expect(*backends[0].Weight).To(Equal(int32(80)))
		g.Expect(string(backends[0].Name)).To(Equal("my-model-predictor"))
		g.Expect(*backends[1].Weight).To(Equal(int32(20)))
		g.Expect(string(backends[1].Name)).To(Equal("my-model-v2-predictor"))
	})

	t.Run("no canary statuses - all canaries excluded", func(t *testing.T) {
		g := NewGomegaWithT(t)
		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-model", Namespace: "default"},
			Spec: v1beta1.InferenceServiceSpec{
				Canary: []v1beta1.CanarySpec{
					{TrafficPercent: 20, Predictor: v1beta1.PredictorSpec{Name: "v2"}},
				},
			},
		}
		httpRoute := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{BackendRefs: []gwapiv1.HTTPBackendRef{
						{BackendRef: gwapiv1.BackendRef{BackendObjectReference: gwapiv1.BackendObjectReference{
							Kind: ptr.To(gwapiv1.Kind(constants.ServiceKind)),
							Name: "my-model-predictor",
							Port: ptr.To(int32(80)),
						}}},
					}},
				},
			},
		}

		applyCanaryWeights(isvc, httpRoute)

		backends := httpRoute.Spec.Rules[0].BackendRefs
		g.Expect(backends).To(HaveLen(1))
		g.Expect(*backends[0].Weight).To(Equal(int32(100)))
		g.Expect(string(backends[0].Name)).To(Equal("my-model-predictor"))
	})

	t.Run("skips explainer and transformer rules", func(t *testing.T) {
		g := NewGomegaWithT(t)

		isvc := &v1beta1.InferenceService{
			ObjectMeta: metav1.ObjectMeta{Name: "my-model", Namespace: "default"},
			Spec: v1beta1.InferenceServiceSpec{
				Predictor: v1beta1.PredictorSpec{},
				Canary: []v1beta1.CanarySpec{
					{
						Predictor:      v1beta1.PredictorSpec{Name: "v2"},
						TrafficPercent: 20,
					},
				},
			},
			Status: v1beta1.InferenceServiceStatus{
				CanaryStatuses: []v1beta1.CanaryStatus{
					{Name: "v2", Ready: true, TrafficPercent: 20},
				},
			},
		}

		httpRoute := &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{
					{
						BackendRefs: []gwapiv1.HTTPBackendRef{
							{
								BackendRef: gwapiv1.BackendRef{
									BackendObjectReference: gwapiv1.BackendObjectReference{
										Name: "my-model-explainer",
										Port: ptr.To(gwapiv1.PortNumber(80)),
									},
								},
							},
						},
					},
					{
						BackendRefs: []gwapiv1.HTTPBackendRef{
							{
								BackendRef: gwapiv1.BackendRef{
									BackendObjectReference: gwapiv1.BackendObjectReference{
										Name: "my-model-transformer",
										Port: ptr.To(gwapiv1.PortNumber(80)),
									},
								},
							},
						},
					},
					{
						BackendRefs: []gwapiv1.HTTPBackendRef{
							{
								BackendRef: gwapiv1.BackendRef{
									BackendObjectReference: gwapiv1.BackendObjectReference{
										Name: "my-model-predictor",
										Port: ptr.To(gwapiv1.PortNumber(80)),
									},
								},
							},
						},
					},
				},
			},
		}

		applyCanaryWeights(isvc, httpRoute)

		// Explainer rule: unchanged
		g.Expect(httpRoute.Spec.Rules[0].BackendRefs).To(HaveLen(1))
		g.Expect(string(httpRoute.Spec.Rules[0].BackendRefs[0].Name)).To(Equal("my-model-explainer"))
		g.Expect(httpRoute.Spec.Rules[0].BackendRefs[0].Weight).To(BeNil())

		// Transformer rule: unchanged
		g.Expect(httpRoute.Spec.Rules[1].BackendRefs).To(HaveLen(1))
		g.Expect(string(httpRoute.Spec.Rules[1].BackendRefs[0].Name)).To(Equal("my-model-transformer"))
		g.Expect(httpRoute.Spec.Rules[1].BackendRefs[0].Weight).To(BeNil())

		// Predictor rule: canary weights applied
		g.Expect(httpRoute.Spec.Rules[2].BackendRefs).To(HaveLen(2))
		g.Expect(*httpRoute.Spec.Rules[2].BackendRefs[0].Weight).To(Equal(int32(80)))
		g.Expect(string(httpRoute.Spec.Rules[2].BackendRefs[0].Name)).To(Equal("my-model-predictor"))
		g.Expect(*httpRoute.Spec.Rules[2].BackendRefs[1].Weight).To(Equal(int32(20)))
		g.Expect(string(httpRoute.Spec.Rules[2].BackendRefs[1].Name)).To(Equal("my-model-v2-predictor"))
	})
}

func TestSemanticHttpRouteEquals_BackendRefCount(t *testing.T) {
	g := NewGomegaWithT(t)

	makeRoute := func(backendCount int) *gwapiv1.HTTPRoute {
		backends := make([]gwapiv1.HTTPBackendRef, backendCount)
		for i := range backends {
			w := int32(100 / backendCount) //nolint:gosec // test-only, backendCount is always small
			backends[i] = gwapiv1.HTTPBackendRef{
				BackendRef: gwapiv1.BackendRef{
					BackendObjectReference: gwapiv1.BackendObjectReference{
						Name: gwapiv1.ObjectName("svc"),
						Port: ptr.To(int32(80)),
					},
					Weight: &w,
				},
			}
		}
		return &gwapiv1.HTTPRoute{
			Spec: gwapiv1.HTTPRouteSpec{
				Rules: []gwapiv1.HTTPRouteRule{{BackendRefs: backends}},
			},
		}
	}

	t.Run("different backend count is not equal", func(t *testing.T) {
		g.Expect(semanticHttpRouteEquals(makeRoute(1), makeRoute(2))).To(BeFalse())
	})

	t.Run("same backend count is equal", func(t *testing.T) {
		g.Expect(semanticHttpRouteEquals(makeRoute(2), makeRoute(2))).To(BeTrue())
	})
}

func TestCreateRawPathHTTPRouteCustomExplainerModelName(t *testing.T) {
	g := NewGomegaWithT(t)
	isvc := newPathTestIsvc(false, true)
	isvc.Spec.Explainer.PodSpec = v1beta1.PodSpec{Containers: []corev1.Container{{Args: []string{"--model_name", "my-model"}}}}
	route, err := createRawPathHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), isvc, newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}"), &v1beta1.InferenceServicesConfig{})
	g.Expect(err).ToNot(HaveOccurred())
	explain := route.Spec.Rules[0]
	g.Expect(*explain.Matches[0].Path.Value).To(Equal("/serving/default/test-isvc/v1/models/my-model:explain"))
	g.Expect(*explain.Filters[1].URLRewrite.Path.ReplaceFullPath).To(Equal("/v1/models/my-model:explain"))
}

func TestCreateRawPathHTTPRouteCanaryAndDualProtocol(t *testing.T) {
	g := NewGomegaWithT(t)
	ingressConfig := newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}")

	t.Run("applies canary weights to the path rule", func(t *testing.T) {
		isvc := newPathTestIsvc(false, false)
		isvc.Spec.Canary = []v1beta1.CanarySpec{{TrafficPercent: 20, Predictor: v1beta1.PredictorSpec{Name: "v2"}}}
		isvc.Status.CanaryStatuses = []v1beta1.CanaryStatus{{Name: "v2", Ready: true, TrafficPercent: 20}}
		route, err := createRawPathHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), isvc, ingressConfig, &v1beta1.InferenceServicesConfig{})
		g.Expect(err).ToNot(HaveOccurred())
		backends := route.Spec.Rules[0].BackendRefs
		g.Expect(backends).To(HaveLen(2))
		g.Expect(string(backends[0].Name)).To(Equal("test-isvc-predictor"))
		g.Expect(*backends[0].Weight).To(Equal(int32(80)))
		g.Expect(string(backends[1].Name)).To(Equal("test-isvc-v2-predictor"))
		g.Expect(*backends[1].Weight).To(Equal(int32(20)))
	})

	t.Run("uses the REST port when the service exposes REST and gRPC", func(t *testing.T) {
		svc := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "test-isvc-predictor", Namespace: "default"},
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{
				{Name: "http", Port: 8080},
				{Name: "grpc", Port: 8081},
			}},
		}
		c := fake.NewClientBuilder().WithObjects(svc).Build()
		route, err := createRawPathHTTPRoute(t.Context(), c, newPathTestIsvc(false, false), ingressConfig, &v1beta1.InferenceServicesConfig{})
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(*route.Spec.Rules[0].BackendRefs[0].Port).To(Equal(gwapiv1.PortNumber(8080)))
	})

	t.Run("omits timeouts when disableHTTPRouteTimeout is set", func(t *testing.T) {
		cfg := newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}")
		cfg.DisableHTTPRouteTimeout = true
		route, err := createRawPathHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), newPathTestIsvc(false, true), cfg, &v1beta1.InferenceServicesConfig{})
		g.Expect(err).ToNot(HaveOccurred())
		for _, rule := range route.Spec.Rules {
			g.Expect(rule.Timeouts).To(BeNil())
		}
	})
}

// newConflictTestIsvc returns a ready predictor-only InferenceService with a unique UID.
func newConflictTestIsvc(name string) *v1beta1.InferenceService {
	isvc := &v1beta1.InferenceService{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: "InferenceService"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID(name + "-uid")},
		Spec:       v1beta1.InferenceServiceSpec{Predictor: v1beta1.PredictorSpec{}},
	}
	isvc.Status.SetCondition(v1beta1.PredictorReady, &apis.Condition{Type: v1beta1.PredictorReady, Status: corev1.ConditionTrue})
	return isvc
}

func TestRawHTTPRouteReconciler_RouteNameConflict(t *testing.T) {
	s := scheme.Scheme
	_ = gwapiv1.Install(s)
	_ = v1beta1.AddToScheme(s)
	ingressConfig := newPathTestIngressConfig("/serving/{{ .Namespace }}/{{ .Name }}")
	isvcConfig := &v1beta1.InferenceServicesConfig{}
	sharedKey := types.NamespacedName{Name: "foo-path", Namespace: "default"}

	expectConflict := func(g *WithT, err error, isvc *v1beta1.InferenceService, route string) {
		g.Expect(err).To(HaveOccurred())
		var conflict *httpRouteConflictError
		g.Expect(errors.As(err, &conflict)).To(BeTrue())
		cond := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
		g.Expect(cond.Reason).To(Equal(HTTPRouteConflict))
		g.Expect(cond.Message).To(ContainSubstring("HTTPRoute " + route + " is owned by another InferenceService"))
	}
	expectOwnedBy := func(g *WithT, c client.Client, key types.NamespacedName, owner *v1beta1.InferenceService) *gwapiv1.HTTPRoute {
		route := &gwapiv1.HTTPRoute{}
		g.Expect(c.Get(t.Context(), key, route)).To(Succeed())
		ctrlRef := metav1.GetControllerOf(route)
		g.Expect(ctrlRef).NotTo(BeNil())
		g.Expect(ctrlRef.UID).To(Equal(owner.UID))
		return route
	}

	t.Run("foo-path cannot take the path route of foo", func(t *testing.T) {
		g := NewGomegaWithT(t)
		c := fake.NewClientBuilder().WithScheme(s).Build()
		r := NewRawHTTPRouteReconciler(c, s, ingressConfig, isvcConfig)
		foo, fooPath := newConflictTestIsvc("foo"), newConflictTestIsvc("foo-path")

		g.Expect(r.reconcilePathHTTPRoute(t.Context(), foo)).To(Succeed())
		before := expectOwnedBy(g, c, sharedKey, foo)

		expectConflict(g, r.reconcileTopLevelHTTPRoute(t.Context(), fooPath), fooPath, "foo-path")

		// The first owner's route is left untouched and keeps working.
		after := expectOwnedBy(g, c, sharedKey, foo)
		g.Expect(after.ResourceVersion).To(Equal(before.ResourceVersion))
		g.Expect(after.Spec.Hostnames).To(Equal([]gwapiv1.Hostname{"example.com"}))
		g.Expect(r.reconcilePathHTTPRoute(t.Context(), foo)).To(Succeed())
	})

	t.Run("foo cannot take the top level route of foo-path", func(t *testing.T) {
		g := NewGomegaWithT(t)
		c := fake.NewClientBuilder().WithScheme(s).Build()
		r := NewRawHTTPRouteReconciler(c, s, ingressConfig, isvcConfig)
		foo, fooPath := newConflictTestIsvc("foo"), newConflictTestIsvc("foo-path")

		g.Expect(r.reconcileTopLevelHTTPRoute(t.Context(), fooPath)).To(Succeed())
		before := expectOwnedBy(g, c, sharedKey, fooPath)

		expectConflict(g, r.reconcilePathHTTPRoute(t.Context(), foo), foo, "foo-path")

		after := expectOwnedBy(g, c, sharedKey, fooPath)
		g.Expect(after.ResourceVersion).To(Equal(before.ResourceVersion))
		g.Expect(after.Spec.Hostnames).To(Equal([]gwapiv1.Hostname{"foo-path-default.example.com"}))
	})

	t.Run("Reconcile surfaces the conflict on the InferenceService", func(t *testing.T) {
		g := NewGomegaWithT(t)
		c := fake.NewClientBuilder().WithScheme(s).Build()
		r := NewRawHTTPRouteReconciler(c, s, ingressConfig, isvcConfig)
		foo, fooPath := newConflictTestIsvc("foo"), newConflictTestIsvc("foo-path")

		g.Expect(r.reconcilePathHTTPRoute(t.Context(), foo)).To(Succeed())
		_, err := r.Reconcile(t.Context(), fooPath)
		expectConflict(g, err, fooPath, "foo-path")
	})

	t.Run("older -predictor name collision is detected", func(t *testing.T) {
		g := NewGomegaWithT(t)
		c := fake.NewClientBuilder().WithScheme(s).Build()
		r := NewRawHTTPRouteReconciler(c, s, newPathTestIngressConfig(""), isvcConfig)
		foo, fooPredictor := newConflictTestIsvc("foo"), newConflictTestIsvc("foo-predictor")

		g.Expect(r.reconcilePredictorHTTPRoute(t.Context(), foo)).To(Succeed())
		expectConflict(g, r.reconcileTopLevelHTTPRoute(t.Context(), fooPredictor), fooPredictor, "foo-predictor")
		expectOwnedBy(g, c, types.NamespacedName{Name: "foo-predictor", Namespace: "default"}, foo)
	})

	t.Run("an existing route without a controller is still adopted", func(t *testing.T) {
		g := NewGomegaWithT(t)
		unowned := &gwapiv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "foo-path", Namespace: "default"}}
		c := fake.NewClientBuilder().WithScheme(s).WithObjects(unowned).Build()
		r := NewRawHTTPRouteReconciler(c, s, ingressConfig, isvcConfig)
		foo := newConflictTestIsvc("foo")

		g.Expect(r.reconcilePathHTTPRoute(t.Context(), foo)).To(Succeed())
		route := expectOwnedBy(g, c, sharedKey, foo)
		g.Expect(route.Spec.Hostnames).To(Equal([]gwapiv1.Hostname{"example.com"}))
	})
}

func TestCreateRawPathHTTPRouteRootPathTemplate(t *testing.T) {
	for _, pathTemplate := range []string{"/", "//"} {
		t.Run(pathTemplate, func(t *testing.T) {
			g := NewGomegaWithT(t)
			route, err := createRawPathHTTPRoute(t.Context(), fake.NewClientBuilder().Build(), newPathTestIsvc(false, false),
				newPathTestIngressConfig(pathTemplate), &v1beta1.InferenceServicesConfig{})
			g.Expect(err).To(MatchError(ContainSubstring("must render a non-root path")))
			g.Expect(route).To(BeNil())
		})
	}
}

func TestHTTPRouteKeepsFailedPredictorReasonOnReady(t *testing.T) {
	const podMessage = "0/1 nodes are available: 1 Insufficient nvidia.com/gpu. 50% tainted: %s"
	newISVC := func() *v1beta1.InferenceService {
		isvc := &v1beta1.InferenceService{ObjectMeta: metav1.ObjectMeta{Name: "blocked", Namespace: "default"}}
		isvc.Status.InitializeConditions()
		isvc.Status.PropagateRawStatus(v1beta1.PredictorComponent, nil, nil, v1beta1.WithBlockedPod(corev1.PodReasonUnschedulable, podMessage))
		return isvc
	}
	expectConditions := func(g *WithT, isvc *v1beta1.InferenceService, ingressReason, ingressMessage string) {
		for _, conditionType := range []apis.ConditionType{v1beta1.PredictorReady, apis.ConditionReady} {
			condition := isvc.Status.GetCondition(conditionType)
			g.Expect(condition).NotTo(BeNil(), string(conditionType))
			g.Expect(condition.Status).To(Equal(corev1.ConditionFalse), string(conditionType))
			g.Expect(condition.Reason).To(Equal(corev1.PodReasonUnschedulable), string(conditionType))
			g.Expect(condition.Message).To(Equal(podMessage), string(conditionType))
		}
		ingress := isvc.Status.GetCondition(v1beta1.IngressReady)
		g.Expect(ingress).NotTo(BeNil())
		g.Expect(ingress.Status).To(Equal(corev1.ConditionFalse))
		g.Expect(ingress.Reason).To(Equal(ingressReason))
		g.Expect(ingress.Message).To(Equal(ingressMessage))
	}

	t.Run("predictor route not created", func(t *testing.T) {
		g := NewGomegaWithT(t)
		isvc := newISVC()
		route, err := createRawPredictorHTTPRoute(t.Context(), nil, isvc, nil, nil)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(route).To(BeNil())
		expectConditions(g, isvc, "Predictor ingress not created", "")
	})

	t.Run("top-level route not created", func(t *testing.T) {
		g := NewGomegaWithT(t)
		isvc := newISVC()
		route, err := createRawTopLevelHTTPRoute(t.Context(), nil, isvc, nil, nil)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(route).To(BeNil())
		expectConditions(g, isvc, "Predictor ingress not created", "")
	})

	s := scheme.Scheme
	s.AddKnownTypes(schema.GroupVersion{Group: gwapiv1.GroupVersion.Group, Version: gwapiv1.GroupVersion.Version},
		&gwapiv1.HTTPRoute{})
	for name, tc := range map[string]struct {
		route       *gwapiv1.HTTPRoute
		wantReason  string
		wantMessage string
	}{
		"route missing": {
			wantReason: "Predictor Deployment NotReady", wantMessage: "Predictor HTTPRoute not created",
		},
		"route not accepted": {
			route: &gwapiv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Name: constants.PredictorServiceName("blocked"), Namespace: "default"},
				Status: gwapiv1.HTTPRouteStatus{RouteStatus: gwapiv1.RouteStatus{
					Parents: []gwapiv1.RouteParentStatus{{Conditions: []metav1.Condition{{
						Type: string(gwapiv1.RouteConditionAccepted), Status: metav1.ConditionFalse,
						Reason: "NotAccepted", Message: "gateway 50% unavailable",
					}}}},
				}},
			},
			wantReason: "NotAccepted", wantMessage: "Predictor gateway 50% unavailable",
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			builder := fake.NewClientBuilder().WithScheme(s)
			if tc.route != nil {
				builder = builder.WithObjects(tc.route)
			}
			reconciler := &RawHTTPRouteReconciler{client: builder.Build(), ingressConfig: &v1beta1.IngressConfig{}}
			isvc := newISVC()

			result, err := reconciler.reconcileHTTPRouteStatus(t.Context(), isvc)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(result.RequeueAfter).NotTo(BeZero())
			expectConditions(g, isvc, tc.wantReason, tc.wantMessage)

			want := isvc.Status.DeepCopy()
			_, err = reconciler.reconcileHTTPRouteStatus(t.Context(), isvc)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(&isvc.Status).To(Equal(want))
		})
	}
}
