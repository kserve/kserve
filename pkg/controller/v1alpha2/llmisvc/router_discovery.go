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
	"net"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	"knative.dev/pkg/network"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

var wildcardHostname = constants.GetEnvOrDefault("GATEWAY_API_WILDCARD_HOSTNAME", "inference")

// DiscoveredURL pairs a URL with the networking resource that produced it.
type DiscoveredURL struct {
	URL    *apis.URL
	Origin *gwapiv1.ObjectReference
}

// ResolvedGateway contains a Gateway and its associated GatewayClass.
// ListenerSet is set when the route attaches to the Gateway through one.
type ResolvedGateway struct {
	Gateway      *gwapiv1.Gateway
	GatewayClass *gwapiv1.GatewayClass
	ParentRef    gwapiv1.ParentReference
	ListenerSet  *gwapiv1.ListenerSet
}

func isParentOfKind(ref gwapiv1.ParentReference, kind gwapiv1.Kind) bool {
	return ptr.Deref(ref.Group, gwapiv1.GroupName) == gwapiv1.GroupName &&
		ptr.Deref(ref.Kind, "Gateway") == kind
}

// unsupportedParentKindError reports a route parent that is neither a Gateway
// nor a ListenerSet, such as an Istio mesh Service.
type unsupportedParentKindError struct {
	Key       types.NamespacedName
	GroupKind schema.GroupKind
}

func (e *unsupportedParentKindError) Error() string {
	kind := e.GroupKind.String()
	if e.GroupKind.Group == "" {
		kind += " (core group)"
	}
	return fmt.Sprintf("parent %s of unsupported kind %s; only Gateway and ListenerSet parents are supported", e.Key, kind)
}

// parentKey returns the namespaced name of a parentRef, defaulting the
// namespace to the namespace of the object holding the reference.
func parentKey(ref gwapiv1.ParentReference, defaultNS string) types.NamespacedName {
	return types.NamespacedName{
		Namespace: string(ptr.Deref(ref.Namespace, gwapiv1.Namespace(defaultNS))),
		Name:      string(ref.Name),
	}
}

// listenerSetGatewayKey returns the Gateway a ListenerSet attaches to.
// spec.parentRef.namespace defaults to the ListenerSet's own namespace.
func listenerSetGatewayKey(ls *gwapiv1.ListenerSet) types.NamespacedName {
	return types.NamespacedName{
		Namespace: string(ptr.Deref(ls.Spec.ParentRef.Namespace, gwapiv1.Namespace(ls.Namespace))),
		Name:      string(ls.Spec.ParentRef.Name),
	}
}

// parentGatewayKey returns the Gateway a route parentRef attaches to, and the
// ListenerSet in between when the parent is one. A parent of another kind is
// reported as an *unsupportedParentKindError.
func parentGatewayKey(ctx context.Context, c client.Client, ref gwapiv1.ParentReference, routeNS string) (types.NamespacedName, *gwapiv1.ListenerSet, error) {
	key := parentKey(ref, routeNS)
	switch {
	case isParentOfKind(ref, "Gateway"):
		return key, nil, nil
	case isParentOfKind(ref, "ListenerSet"):
		listenerSet := &gwapiv1.ListenerSet{}
		if err := c.Get(ctx, key, listenerSet); err != nil {
			return key, nil, fmt.Errorf("failed to get ListenerSet %s: %w", key, err)
		}
		return listenerSetGatewayKey(listenerSet), listenerSet, nil
	default:
		return key, nil, &unsupportedParentKindError{Key: key, GroupKind: schema.GroupKind{
			Group: string(ptr.Deref(ref.Group, gwapiv1.GroupName)),
			Kind:  string(ptr.Deref(ref.Kind, "Gateway")),
		}}
	}
}

// DiscoverGateways finds and resolves all gateways referenced by an HTTPRoute
// It fetches the Gateway and GatewayClass resources to provide complete routing context.
func DiscoverGateways(ctx context.Context, c client.Client, route *gwapiv1.HTTPRoute) ([]ResolvedGateway, error) {
	gateways := make([]ResolvedGateway, 0)
	for _, parentRef := range route.Spec.ParentRefs {
		gwKey, listenerSet, err := parentGatewayKey(ctx, c, parentRef, route.Namespace)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve parent of route %s/%s: %w", route.Namespace, route.Name, err)
		}

		gateway := &gwapiv1.Gateway{}
		if err := c.Get(ctx, gwKey, gateway); err != nil {
			return nil, fmt.Errorf("failed to get Gateway %s for route %s/%s: %w", gwKey, route.Namespace, route.Name, err)
		}

		gatewayClass := &gwapiv1.GatewayClass{}
		if err := c.Get(ctx, types.NamespacedName{Name: string(gateway.Spec.GatewayClassName)}, gatewayClass); err != nil {
			return nil, fmt.Errorf("failed to get GatewayClass %q for gateway %s/%s: %w", string(gateway.Spec.GatewayClassName), gateway.Namespace, gateway.Name, err)
		}
		gateways = append(gateways, ResolvedGateway{
			Gateway:      gateway,
			GatewayClass: gatewayClass,
			ParentRef:    parentRef,
			ListenerSet:  listenerSet,
		})
	}
	return gateways, nil
}

// DiscoverGatewayService attempts to find the Service backing a Gateway.
// Returns nil if no backing service is found (not an error).
func DiscoverGatewayService(ctx context.Context, c client.Client, gateway *gwapiv1.Gateway) (*corev1.Service, error) {
	logger := log.FromContext(ctx)

	// Look for Service with known gateway label first
	svcList := &corev1.ServiceList{}
	if err := c.List(ctx, svcList,
		client.InNamespace(gateway.Namespace),
		client.MatchingLabels{
			"gateway.networking.k8s.io/gateway-name": gateway.Name,
		},
	); err != nil {
		return nil, fmt.Errorf("failed to list services for gateway %s/%s: %w", gateway.Namespace, gateway.Name, err)
	}
	if len(svcList.Items) > 0 {
		if len(svcList.Items) > 1 {
			logger.Info("Multiple services found with gateway label, using first alphabetically",
				"gateway", gateway.Name, "count", len(svcList.Items))
			slices.SortFunc(svcList.Items, func(a, b corev1.Service) int {
				return cmp.Compare(a.Name, b.Name)
			})
		}
		svc := &svcList.Items[0]
		logger.V(1).Info("Discovered gateway service via label", "gateway", gateway.Name, "service", svc.Name)
		return svc, nil
	}

	// Fallback: Look for Service with the same name as Gateway
	svc := &corev1.Service{}
	err := c.Get(ctx, types.NamespacedName{
		Namespace: gateway.Namespace,
		Name:      gateway.Name,
	}, svc)
	if err == nil {
		logger.V(1).Info("Discovered gateway service via name match", "gateway", gateway.Name, "service", svc.Name)
		return svc, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("failed to get service %s/%s: %w", gateway.Namespace, gateway.Name, err)
	}

	logger.V(1).Info("No backing service found for gateway", "gateway", fmt.Sprintf("%s/%s", gateway.Namespace, gateway.Name))
	return nil, nil
}

// DiscoverURLs extracts accessible URLs from an HTTPRoute by examining its gateways
// It constructs URLs based on gateway listeners and addresses, and also discovers
// internal URLs from backing services
func DiscoverURLs(ctx context.Context, c client.Client, gateways []ResolvedGateway, route *gwapiv1.HTTPRoute, cfg Config) ([]DiscoveredURL, error) {
	logger := log.FromContext(ctx)

	var urls []DiscoveredURL
	// One set per Gateway, kept across parents: a route reaching one Gateway both
	// directly and through a ListenerSet would otherwise list its URLs twice.
	seenByGateway := make(map[types.NamespacedName]map[string]struct{})

	for _, g := range gateways {
		listeners, err := selectListeners(parentListeners(g), parentDescription(g), g.ParentRef.SectionName, cfg.UrlScheme)
		if err != nil {
			return nil, fmt.Errorf("failed to select listeners for %s: %w", parentDescription(g), err)
		}

		origin := &gwapiv1.ObjectReference{
			Group:     gwapiv1.GroupName,
			Kind:      "Gateway",
			Name:      gwapiv1.ObjectName(g.Gateway.Name),
			Namespace: ptr.To(gwapiv1.Namespace(g.Gateway.Namespace)),
		}

		paths := extractRoutePaths(route, cfg.ModelBasedRoutingHeaderName)
		addresses := g.Gateway.Status.Addresses

		// Discover backing Service for internal URL generation (once per gateway).
		backingSvc, err := DiscoverGatewayService(ctx, c, g.Gateway)
		if err != nil {
			return nil, fmt.Errorf("failed to discover gateway backing service for %s/%s: %w", g.Gateway.Namespace, g.Gateway.Name, err)
		}

		gwKey := client.ObjectKeyFromObject(g.Gateway)
		seen, ok := seenByGateway[gwKey]
		if !ok {
			seen = make(map[string]struct{})
			seenByGateway[gwKey] = seen
		}

		for _, path := range paths {
			// Discover external URLs from Gateway status addresses (if available)
			if len(addresses) > 0 {
				for _, listener := range listeners {
					scheme, err := resolveScheme(listener)
					if err != nil {
						return nil, fmt.Errorf("failed to resolve scheme for gateway %s/%s listener %s: %w",
							g.Gateway.Namespace, g.Gateway.Name, listener.Name, err)
					}

					hostnames := extractHostnamesForListener(route, listener, addresses)
					gatewayURLs, err := combineIntoURLs(hostnames, scheme, listener.Port, path)
					if err != nil {
						return nil, fmt.Errorf("failed to combine URLs for Gateway %s/%s: %w", g.Gateway.Namespace, g.Gateway.Name, err)
					}
					for _, u := range gatewayURLs {
						// Listeners collide: two listeners sharing a port yield the same
						// URL whenever the hostname is listener-independent, which is the
						// case when the route pins spec.hostnames.
						if _, exists := seen[u.String()]; exists {
							continue
						}
						seen[u.String()] = struct{}{}
						urls = append(urls, DiscoveredURL{URL: u, Origin: origin})
					}
				}
			}

			// Generate internal URLs from the backing Service for each listener whose
			// port is confirmed on the Service. Unlike external URLs (derived from
			// authoritative gateway.status.addresses), internal URLs are discovered
			// heuristically from the backing Service, so we validate listener ports
			// against the Service's declared ports before emitting. When the Service
			// declares no ports, all listeners are assumed to match (backward compat).
			if backingSvc != nil {
				internalHost := network.GetServiceHostname(backingSvc.Name, backingSvc.Namespace)
				for _, listener := range listeners {
					if !listenerMatchesServicePorts(listener, backingSvc.Spec.Ports) {
						logger.V(1).Info("Skipping listener for internal URL: port not found on backing service",
							"gateway", fmt.Sprintf("%s/%s", g.Gateway.Namespace, g.Gateway.Name),
							"listener", listener.Name,
							"listenerPort", listener.Port,
							"service", fmt.Sprintf("%s/%s", backingSvc.Namespace, backingSvc.Name),
						)
						continue
					}

					candidateURLs, err := combineIntoURLs([]string{internalHost}, schemeForProtocol(listener.Protocol), listener.Port, path)
					if err != nil {
						return nil, fmt.Errorf("failed to build internal URL for Gateway %s/%s listener %s: %w",
							g.Gateway.Namespace, g.Gateway.Name, listener.Name, err)
					}
					for _, u := range candidateURLs {
						if _, exists := seen[u.String()]; exists {
							continue
						}
						seen[u.String()] = struct{}{}
						urls = append(urls, DiscoveredURL{URL: u, Origin: origin})
					}
				}
			}
		}
	}

	// Error only if no URLs discovered at all (neither external nor internal)
	if len(urls) == 0 && len(gateways) > 0 {
		g := gateways[0]
		return nil, &NoURLsDiscoveredError{
			GatewayNamespace: g.Gateway.Namespace,
			GatewayName:      g.Gateway.Name,
		}
	}

	return urls, nil
}

// extractHostnamesForListener determines the hostnames to use for URL generation
func extractHostnamesForListener(route *gwapiv1.HTTPRoute, listener *gwapiv1.Listener, addresses []gwapiv1.GatewayStatusAddress) []string {
	hostnames := extractRouteHostnames(route)
	// If Hostname is set in the spec, use the Hostname specified.
	// Using the LoadBalancer addresses in `Gateway.Status.Addresses` will return 404 in those cases.
	if len(hostnames) == 0 && listener.Hostname != nil && *listener.Hostname != "" {
		if host, isWildcard := strings.CutPrefix(string(*listener.Hostname), "*."); isWildcard {
			// Hostnames that are prefixed with a wildcard label (`*.`) are interpreted
			// as a suffix match. That means that a match for `*.example.com` would match
			// both `test.example.com`, and `foo.test.example.com`, but not `example.com`.
			hostnames = append(hostnames, fmt.Sprintf("%s.%s", wildcardHostname, host))
		} else {
			hostnames = []string{host}
		}
	}
	if len(hostnames) == 0 {
		hostnames = extractAddressValues(addresses)
	}
	return hostnames
}

// extractRoutePaths returns the distinct base URL paths from an HTTPRoute's rules.
// It considers two access methods independently:
//   - Path-based matches (no headers): the traditional /{namespace}/{name} routing
//   - Model-based routing matches (with the configured modelRoutingHeader): header-based routing
//
// For each access method, the shallowest path (fewest "/" segments) from
// Service-backed rules is preferred; InferencePool-backed paths are used as
// fallback. The results are merged and deduplicated.
//
// Matches with headers that do NOT match modelRoutingHeader are skipped so
// that user-provided header rules are not misidentified as model-based routing.
func extractRoutePaths(route *gwapiv1.HTTPRoute, modelRoutingHeader string) []string {
	type pathBucket struct {
		servicePaths []string
		otherPaths   []string
	}
	// Three buckets, one per access method. Each produces a different
	// base URL that lands in status, and mixing them would let the
	// shallower "/" from model-routing shadow the deeper path-based ones.
	var pathBased, publisherPath, modelRouting pathBucket

	for _, rule := range route.Spec.Rules {
		svc := hasServiceBackend(rule)
		for _, match := range rule.Matches {
			p := "/"
			if match.Path != nil {
				p = ptr.Deref(match.Path.Value, "/")
			}

			if len(match.Headers) == 0 {
				if strings.HasPrefix(p, "/publishers/") {
					// Publisher-qualified model path - stable across versions.
					// The /publishers/ prefix is reserved for controller-managed
					// model-level routes and must not be used for custom paths.
					if svc {
						publisherPath.servicePaths = append(publisherPath.servicePaths, p)
					} else {
						publisherPath.otherPaths = append(publisherPath.otherPaths, p)
					}
				} else {
					// Traditional path-only match - per-participant.
					if svc {
						pathBased.servicePaths = append(pathBased.servicePaths, p)
					} else {
						pathBased.otherPaths = append(pathBased.otherPaths, p)
					}
				}
			} else if isModelBasedRoutingMatch(match, modelRoutingHeader) {
				// Model-based routing match - collected only when the header
				// is our configured model-routing header so we don't
				// accidentally promote user-provided header rules to URLs.
				if svc {
					modelRouting.servicePaths = append(modelRouting.servicePaths, p)
				} else {
					modelRouting.otherPaths = append(modelRouting.otherPaths, p)
				}
			}
			// Matches with other headers are intentionally ignored: they may
			// be user-provided rules whose paths should not be advertised.
		}
	}

	// Pick the shallowest path from a bucket. Service-backed paths are
	// preferred because they represent the canonical entry-point; InferencePool
	// paths (which are sub-paths like /ns/name/v1/completions) are only used
	// as a fallback when no Service rule exists.
	shallowest := func(b pathBucket) string {
		paths := b.servicePaths
		if len(paths) == 0 {
			paths = b.otherPaths
		}
		if len(paths) == 0 {
			return ""
		}
		return slices.MinFunc(paths, func(a, b string) int {
			if d := strings.Count(a, "/") - strings.Count(b, "/"); d != 0 {
				return d
			}
			return len(a) - len(b)
		})
	}

	var result []string
	if p := shallowest(pathBased); p != "" {
		result = append(result, p)
	}
	if p := shallowest(publisherPath); p != "" {
		result = append(result, p)
	}
	if p := shallowest(modelRouting); p != "" {
		result = append(result, p)
	}

	if len(result) == 0 {
		return []string{"/"}
	}

	slices.SortFunc(result, func(a, b string) int {
		if d := strings.Count(a, "/") - strings.Count(b, "/"); d != 0 {
			return d
		}
		return len(a) - len(b)
	})

	return slices.Compact(result)
}

// isModelBasedRoutingMatch returns true if the match contains a header condition
// for the configured model-based routing header.
//
// This distinguishes controller-managed model-routing rules from arbitrary
// user-provided header rules. Only matches naming the configured
// modelRoutingHeader (e.g. "X-Gateway-Model-Name") are treated as
// model-routing endpoints. When modelRoutingHeader is empty (feature not
// configured), no match qualifies — so header-bearing rules are simply ignored
// during path extraction, preserving the pre-model-routing behavior.
func isModelBasedRoutingMatch(match gwapiv1.HTTPRouteMatch, modelRoutingHeader string) bool {
	for _, h := range match.Headers {
		if isModelRoutingHeader(h.Name, modelRoutingHeader) {
			return true
		}
	}
	return false
}

// isModelRoutingHeader reports whether name is the configured model-routing
// header. HTTP header names are case-insensitive and the API server keeps
// whatever spelling the author wrote, so every model-routing path compares
// through here: matching a case variant in one place but not another would
// make the same rule visible to expansion but invisible to stripping and URL
// discovery. An empty modelRoutingHeader disables the feature.
func isModelRoutingHeader(name gwapiv1.HTTPHeaderName, modelRoutingHeader string) bool {
	return modelRoutingHeader != "" && strings.EqualFold(string(name), modelRoutingHeader)
}

// hasServiceBackend returns true if the rule has at least one backendRef with Kind "Service"
// or with no Kind set (defaults to Service per Gateway API spec).
func hasServiceBackend(rule gwapiv1.HTTPRouteRule) bool {
	for _, ref := range rule.BackendRefs {
		kind := ptr.Deref(ref.Kind, gwapiv1.Kind("Service"))
		if kind == "Service" {
			return true
		}
	}
	return false
}

// schemeForProtocol returns the URL scheme for a Gateway API protocol.
// Returns empty string for protocols that don't support HTTP routing.
func schemeForProtocol(protocol gwapiv1.ProtocolType) string {
	switch protocol {
	case gwapiv1.HTTPProtocolType, gwapiv1.HTTPSProtocolType:
		return strings.ToLower(string(protocol))
	case gwapiv1.TLSProtocolType:
		return "https"
	default:
		return ""
	}
}

// parentListeners returns the listeners a route parent offers. A route
// attached through a ListenerSet attaches only to that ListenerSet's listeners.
func parentListeners(g ResolvedGateway) []gwapiv1.Listener {
	if g.ListenerSet == nil {
		return g.Gateway.Spec.Listeners
	}
	listeners := make([]gwapiv1.Listener, 0, len(g.ListenerSet.Spec.Listeners))
	for _, entry := range g.ListenerSet.Spec.Listeners {
		listeners = append(listeners, gwapiv1.Listener(entry))
	}
	return listeners
}

func parentDescription(g ResolvedGateway) string {
	if g.ListenerSet != nil {
		return fmt.Sprintf("listenerset %s/%s", g.ListenerSet.Namespace, g.ListenerSet.Name)
	}
	return fmt.Sprintf("gateway %s/%s", g.Gateway.Namespace, g.Gateway.Name)
}

// selectListeners returns the applicable listeners for URL generation.
// - If sectionName is provided, returns only that specific listener
// - Otherwise, returns ALL HTTP-capable listeners sorted by: preferredScheme first, then HTTPS, then HTTP
func selectListeners(available []gwapiv1.Listener, owner string, sectionName *gwapiv1.SectionName, preferredScheme string) ([]*gwapiv1.Listener, error) {
	// If sectionName provided, find exact match (single listener)
	if sectionName != nil {
		for i := range available {
			if available[i].Name == *sectionName {
				return []*gwapiv1.Listener{&available[i]}, nil
			}
		}
		return nil, fmt.Errorf("listener %q not found in %s", *sectionName, owner)
	}

	// Collect all HTTP-capable listeners
	var listeners []*gwapiv1.Listener
	for i := range available {
		if scheme := schemeForProtocol(available[i].Protocol); scheme != "" {
			listeners = append(listeners, &available[i])
		}
	}
	if len(listeners) == 0 {
		return nil, fmt.Errorf("no HTTP-capable listener found in %s", owner)
	}

	// Sort: preferredScheme first, then HTTPS before HTTP
	precedence := func(l *gwapiv1.Listener) int {
		scheme := schemeForProtocol(l.Protocol)
		if scheme == preferredScheme {
			return 0
		}
		if scheme == "https" {
			return 1
		}
		return 2
	}
	// Stable: precedence is only ever 0, 1 or 2, so every pair of same-scheme
	// listeners ties. An unstable sort would permute them and silently re-pick
	// which listener wins, so keep the gateway's declared listener order.
	slices.SortStableFunc(listeners, func(a, b *gwapiv1.Listener) int {
		return precedence(a) - precedence(b)
	})

	return listeners, nil
}

// listenerMatchesServicePorts checks port number only, not protocol. Gateway
// listeners use L7 protocols (HTTP, HTTPS) while Service ports are L4 (TCP) -
// they operate at different layers and are not directly comparable.
func listenerMatchesServicePorts(listener *gwapiv1.Listener, svcPorts []corev1.ServicePort) bool {
	if len(svcPorts) == 0 {
		return true
	}
	for _, sp := range svcPorts {
		if listener.Port == sp.Port {
			return true
		}
	}
	return false
}

// resolveScheme returns the URL scheme derived from the listener's protocol.
func resolveScheme(listener *gwapiv1.Listener) (string, error) {
	scheme := schemeForProtocol(listener.Protocol)
	if scheme == "" {
		return "", fmt.Errorf("listener %q uses unsupported protocol %s for HTTP routing", listener.Name, listener.Protocol)
	}
	return scheme, nil
}

// extractRouteHostnames extracts valid hostnames from an HTTPRoute specification
// It filters out empty strings and wildcard hostnames which cannot be used in URLs
func extractRouteHostnames(route *gwapiv1.HTTPRoute) []string {
	var hostnames []string
	for _, h := range route.Spec.Hostnames {
		host := string(h)
		// Skip empty hostnames and wildcards as they cannot form valid URLs
		if host != "" && host != "*" {
			hostnames = append(hostnames, host)
		}
	}
	return hostnames
}

// extractAddressValues extracts the address values from Gateway status addresses
// These addresses are typically IP addresses or hostnames where the Gateway is accessible
// Used as fallback when no specific hostnames are defined in the HTTPRoute
func extractAddressValues(addresses []gwapiv1.GatewayStatusAddress) []string {
	var values []string
	for _, addr := range addresses {
		// Only include non-empty address values
		if addr.Value != "" {
			values = append(values, addr.Value)
		}
	}
	return values
}

// combineIntoURLs constructs complete URLs from hostnames, scheme, port, and path components
// It handles standard ports (80 for HTTP, 443 for HTTPS) by omitting them from the URL
// Returns a sorted list of URLs for consistent ordering
func combineIntoURLs(hostnames []string, scheme string, port gwapiv1.PortNumber, path string) ([]*apis.URL, error) {
	urls := make([]*apis.URL, 0, len(hostnames))

	// Sort hostnames for consistent URL ordering
	sortedHostnames := make([]string, len(hostnames))
	copy(sortedHostnames, hostnames)
	slices.Sort(sortedHostnames)

	for _, hostname := range sortedHostnames {
		var urlStr string
		// Include port in URL only if it's not the standard port for the scheme
		if (scheme == "http" && port != 80) || (scheme == "https" && port != 443) {
			urlStr = fmt.Sprintf("%s://%s%s", scheme, joinHostPort(hostname, &port), path)
		} else {
			// Use standard port - omit from URL for cleaner appearance
			urlStr = fmt.Sprintf("%s://%s%s", scheme, joinHostPort(hostname, nil), path)
		}

		url, err := apis.ParseURL(urlStr)
		if err != nil {
			return nil, fmt.Errorf("failed to parse URL %s: %w", urlStr, err)
		}

		urls = append(urls, url)
	}

	return urls, nil
}

// joinHostPort safely combines a hostname and port into a host:port string
// Uses net.JoinHostPort to handle IPv6 addresses correctly with brackets
// Returns just the host if port is nil or zero (with IPv6 bracket wrapping)
func joinHostPort(host string, port *gwapiv1.PortNumber) string {
	if port != nil && *port != 0 {
		return net.JoinHostPort(host, strconv.Itoa(int(*port)))
	}
	// IPv6 addresses need brackets in URLs even without an explicit port
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// NoURLsDiscoveredError indicates that no URLs could be discovered for a Gateway
// (neither external addresses nor internal backing service found)
type NoURLsDiscoveredError struct {
	GatewayNamespace string
	GatewayName      string
}

func (e *NoURLsDiscoveredError) Error() string {
	return fmt.Sprintf("no URLs discovered for Gateway %s/%s (no external addresses and no backing service found)", e.GatewayNamespace, e.GatewayName)
}

// IgnoreNoURLsDiscovered converts NoURLsDiscoveredError to nil
// This is useful when URLs may not be immediately available during provisioning
func IgnoreNoURLsDiscovered(err error) error {
	if IsNoURLsDiscovered(err) {
		return nil
	}
	return err
}

// IsNoURLsDiscovered checks if an error is of type NoURLsDiscoveredError
func IsNoURLsDiscovered(err error) bool {
	var noURLsErr *NoURLsDiscoveredError
	return errors.As(err, &noURLsErr)
}

// EvaluateGatewayReadiness checks the readiness status of Gateways and returns those that are not ready
// This is used to determine if routing can proceed or if we need to wait for Gateway provisioning
func EvaluateGatewayReadiness(ctx context.Context, gateways []*gwapiv1.Gateway) []*gwapiv1.Gateway {
	logger := log.FromContext(ctx)
	notReadyGateways := make([]*gwapiv1.Gateway, 0)

	for _, gateway := range gateways {
		ready := IsGatewayReady(gateway)
		logger.Info("Gateway readiness evaluated", "gateway", fmt.Sprintf("%s/%s", gateway.Namespace, gateway.Name), "ready", ready)

		// Collect gateways that are not ready for status reporting
		if !ready {
			notReadyGateways = append(notReadyGateways, gateway)
		}
	}

	return notReadyGateways
}

// IsGatewayReady determines if a Gateway is ready based on its status conditions
// A Gateway is considered ready when it has a "Programmed" condition with status True
// The "Programmed" condition indicates that the Gateway has been configured and is operational
func IsGatewayReady(gateway *gwapiv1.Gateway) bool {
	// Check for the standard Gateway API "Programmed" condition
	for _, condition := range gateway.Status.Conditions {
		if condition.Type == string(gwapiv1.GatewayConditionProgrammed) {
			return condition.Status == metav1.ConditionTrue
		}
	}

	// If no Programmed condition is found, Gateway is considered not ready
	return false
}

// EvaluateHTTPRouteReadiness checks the readiness status of HTTPRoutes and returns those that are not ready
// This helps determine if traffic routing is functional or if there are configuration issues
func EvaluateHTTPRouteReadiness(ctx context.Context, routes []*gwapiv1.HTTPRoute) []*gwapiv1.HTTPRoute {
	logger := log.FromContext(ctx)
	notReadyRoutes := make([]*gwapiv1.HTTPRoute, 0)

	for _, route := range routes {
		ready := IsHTTPRouteReady(route)
		logger.Info("HTTPRoute readiness evaluated", "route", fmt.Sprintf("%s/%s", route.Namespace, route.Name), "ready", ready)

		// Collect routes that are not ready for status reporting
		if !ready {
			notReadyRoutes = append(notReadyRoutes, route)
		}
	}

	return notReadyRoutes
}

// IsHTTPRouteReady determines if an HTTPRoute is ready based on its status conditions
// An HTTPRoute is ready only when ALL parent Gateways have accepted it
// This ensures that traffic can flow through all configured paths
func IsHTTPRouteReady(route *gwapiv1.HTTPRoute) bool {
	if route == nil || len(route.Spec.ParentRefs) == 0 {
		return false
	}

	// Check that every spec ParentRef has at least one corresponding status entry.
	// Multiple controllers may write separate status entries for the same ParentRef,
	// so we only require that at least one entry exists per spec ref.
	for _, specRef := range route.Spec.ParentRefs {
		if !hasMatchingParentStatus(specRef, route.Status.Parents, gwapiv1.Namespace(route.Namespace)) {
			return false
		}
	}

	return areGatewayConditionsReady(route)
}

// hasMatchingParentStatus checks whether at least one RouteParentStatus entry
// corresponds to the given spec ParentReference and was written by a gateway
// controller (i.e., has the Accepted condition set). Policy or extension
// controllers may also write status entries for the same ParentRef but without
// setting the Accepted condition, so those entries alone are not sufficient.
func hasMatchingParentStatus(specRef gwapiv1.ParentReference, parents []gwapiv1.RouteParentStatus, defaultNS gwapiv1.Namespace) bool {
	for i := range parents {
		if parentRefMatches(specRef, parents[i].ParentRef, defaultNS) &&
			meta.FindStatusCondition(parents[i].Conditions, string(gwapiv1.RouteConditionAccepted)) != nil {
			return true
		}
	}
	return false
}

// parentRefMatches returns true when two ParentReferences identify the same parent,
// applying Gateway API defaulting rules for optional fields.
// defaultNS is used when Namespace is omitted (nil) from a ParentReference, which
// per Gateway API spec defaults to the route's own namespace.
func parentRefMatches(a, b gwapiv1.ParentReference, defaultNS gwapiv1.Namespace) bool {
	return a.Name == b.Name &&
		ptr.Deref(a.Group, gwapiv1.GroupName) == ptr.Deref(b.Group, gwapiv1.GroupName) &&
		ptr.Deref(a.Kind, "Gateway") == ptr.Deref(b.Kind, "Gateway") &&
		ptr.Deref(a.Namespace, defaultNS) == ptr.Deref(b.Namespace, defaultNS) &&
		ptr.Deref(a.SectionName, "") == ptr.Deref(b.SectionName, "") &&
		ptr.Deref(a.Port, 0) == ptr.Deref(b.Port, 0)
}

// areGatewayConditionsReady reports whether all gateway controller entries in the
// HTTPRoute's status have Accepted and ResolvedRefs set to True and up-to-date.
// Status entries without the Accepted condition (e.g. from policy controllers) are skipped.
// A condition is stale when its ObservedGeneration is less than the route's Generation.
func areGatewayConditionsReady(route *gwapiv1.HTTPRoute) bool {
	if route == nil || len(route.Status.Parents) == 0 {
		return false
	}
	for _, parent := range route.Status.Parents {
		acceptedCond := meta.FindStatusCondition(parent.Conditions, string(gwapiv1.RouteConditionAccepted))
		if acceptedCond == nil {
			continue
		}
		stale := acceptedCond.ObservedGeneration > 0 && acceptedCond.ObservedGeneration < route.Generation
		if acceptedCond.Status != metav1.ConditionTrue || stale {
			return false
		}
		resolvedRefCond := meta.FindStatusCondition(parent.Conditions, string(gwapiv1.RouteConditionResolvedRefs))
		if resolvedRefCond == nil {
			return false
		}
		stale = resolvedRefCond.ObservedGeneration > 0 && resolvedRefCond.ObservedGeneration < route.Generation
		if resolvedRefCond.Status != metav1.ConditionTrue || stale {
			return false
		}
	}
	return true
}

// findNonReadyGatewayCondition returns the first non-ready or stale condition from a
// gateway controller entry in the HTTPRoute's status, or nil if none found.
// Status entries without the Accepted condition (e.g. from policy controllers) are skipped.
func findNonReadyGatewayCondition(route *gwapiv1.HTTPRoute) *metav1.Condition {
	if route == nil {
		return nil
	}
	for _, parent := range route.Status.Parents {
		acceptedCond := meta.FindStatusCondition(parent.Conditions, string(gwapiv1.RouteConditionAccepted))
		if acceptedCond == nil {
			continue
		}
		stale := acceptedCond.ObservedGeneration > 0 && acceptedCond.ObservedGeneration < route.Generation
		if acceptedCond.Status != metav1.ConditionTrue || stale {
			return acceptedCond
		}
		resolvedRefCond := meta.FindStatusCondition(parent.Conditions, string(gwapiv1.RouteConditionResolvedRefs))
		if resolvedRefCond == nil {
			// ResolvedRefs not yet reported — areGatewayConditionsReady treats this as not-ready,
			// so surface a synthesized condition for diagnostics.
			return &metav1.Condition{
				Type:    string(gwapiv1.RouteConditionResolvedRefs),
				Status:  metav1.ConditionUnknown,
				Reason:  "ConditionMissing",
				Message: "ResolvedRefs condition not yet reported by gateway controller",
			}
		}
		stale = resolvedRefCond.ObservedGeneration > 0 && resolvedRefCond.ObservedGeneration < route.Generation
		if resolvedRefCond.Status != metav1.ConditionTrue || stale {
			return resolvedRefCond
		}
	}
	return nil
}

// IsInferencePoolReady checks if an InferencePool has been accepted by all parents.
// An InferencePool is only considered ready when at least one Gateway has claimed it
// and all parent conditions report Accepted=True. If no parents have been set
// (no Gateway controller has reconciled the pool yet), it is not ready.
func IsInferencePoolReady(pool *igwapi.InferencePool) bool {
	if pool == nil {
		return false
	}

	// No Gateway has claimed this pool yet - not ready for traffic
	if len(pool.Status.Parents) == 0 {
		return false
	}

	// Check for any non-ready conditions across all parents
	if cond, missing := nonReadyInferencePoolTopLevelCondition(pool); cond != nil || missing {
		return false
	}

	return true
}

// nonReadyInferencePoolTopLevelCondition checks for any non-ready conditions in an InferencePool
// Similar to HTTPRoute validation but uses InferencePool-specific condition types
// Returns the first problematic condition or indicates missing conditions
func nonReadyInferencePoolTopLevelCondition(pool *igwapi.InferencePool) (*metav1.Condition, bool) {
	if pool == nil {
		return nil, true
	}

	for _, parent := range pool.Status.Parents {
		// Look for the "Accepted" condition specific to InferencePools
		cond := meta.FindStatusCondition(parent.Conditions, string(igwapi.InferencePoolConditionAccepted))
		if cond == nil {
			// Missing condition indicates the pool is not ready
			return nil, true
		}
		// Check if condition is stale (based on older generation)
		staleCondition := cond.ObservedGeneration > 0 && cond.ObservedGeneration < pool.Generation
		if cond.Status != metav1.ConditionTrue || staleCondition {
			return cond, false
		}
	}

	return nil, false
}

// IsInferencePoolReadyForGateways checks if an InferencePool is ready, considering only
// parents that correspond to the given gateways. When gateway refs change on an
// LLMInferenceService, the gateway controller may leave stale parent entries in the pool's
// status for gateways that are no longer referenced. Without filtering, a rejected parent
// from an old gateway blocks readiness even though the current gateway accepts the pool.
//
// When gateways is empty, the pool is not ready.
func IsInferencePoolReadyForGateways(pool *igwapi.InferencePool, gateways []types.NamespacedName) bool {
	if pool == nil || len(gateways) == 0 {
		return false
	}

	relevant := filterRelevantV1Parents(pool.Status.Parents, gateways, pool.Namespace)
	if len(relevant) == 0 {
		return false
	}

	for _, gw := range gateways {
		if !hasMatchingV1PoolParent(gw, relevant, pool.Namespace) {
			return false
		}
	}

	for _, parent := range relevant {
		cond := meta.FindStatusCondition(parent.Conditions, string(igwapi.InferencePoolConditionAccepted))
		if cond == nil {
			return false
		}
		staleCondition := cond.ObservedGeneration > 0 && cond.ObservedGeneration < pool.Generation
		if cond.Status != metav1.ConditionTrue || staleCondition {
			return false
		}
	}

	return true
}

// resolvedGatewayKeys extracts gateway name+namespace pairs from resolved gateways,
// resolving nil parentRef namespaces to the gateway object's actual namespace.
// Gateway controllers differ on the InferencePool parent of a ListenerSet-attached route:
// Istio names the ListenerSet, agentgateway its Gateway. A ListenerSet parent is keyed by
// the ListenerSet when listed reports the pool names it, and by its Gateway otherwise.
func resolvedGatewayKeys(resolved []ResolvedGateway, listed func(types.NamespacedName) bool) []types.NamespacedName {
	keys := make([]types.NamespacedName, 0, len(resolved))
	for _, rg := range resolved {
		if rg.ListenerSet != nil {
			key := client.ObjectKeyFromObject(rg.ListenerSet)
			if !listed(key) {
				key = client.ObjectKeyFromObject(rg.Gateway)
			}
			keys = append(keys, key)
			continue
		}
		ns := rg.Gateway.Namespace
		if rg.ParentRef.Namespace != nil {
			ns = string(*rg.ParentRef.Namespace)
		}
		keys = append(keys, types.NamespacedName{Name: string(rg.ParentRef.Name), Namespace: ns})
	}
	return keys
}

// v1GatewayKeys returns the resolvedGatewayKeys to match against the parents of pool.
func v1GatewayKeys(pool *igwapi.InferencePool, resolved []ResolvedGateway) []types.NamespacedName {
	return resolvedGatewayKeys(resolved, func(key types.NamespacedName) bool {
		return slices.ContainsFunc(pool.Status.Parents, func(parent igwapi.ParentStatus) bool {
			return v1ParentKey(parent, pool.Namespace) == key &&
				!isGatewayAPIGateway(string(ptr.Deref(parent.ParentRef.Group, "")), string(parent.ParentRef.Kind))
		})
	})
}

// isGatewayAPIGateway reports whether a pool parent's group and kind, empty meaning the
// default, are those of a Gateway API Gateway. Such an entry never names a ListenerSet:
// Istio, which puts ListenerSet names under kind Gateway, uses group networking.istio.io.
func isGatewayAPIGateway(group, kind string) bool {
	return cmp.Or(group, gwapiv1.GroupName) == gwapiv1.GroupName && cmp.Or(kind, "Gateway") == "Gateway"
}

func gatewaySet(gateways []types.NamespacedName) map[types.NamespacedName]struct{} {
	set := make(map[types.NamespacedName]struct{}, len(gateways))
	for _, gw := range gateways {
		set[gw] = struct{}{}
	}
	return set
}

// poolVerdict is what a gateway's parent entry says about one copy of an InferencePool,
// ordered from accepted to rejected.
type poolVerdict int

const (
	poolAccepted poolVerdict = iota
	poolStale
	poolPending
	poolRejected
)

// poolParent is the parent entry a gateway in scope holds on one copy of the pool.
type poolParent struct {
	gateway types.NamespacedName
	// group is the API group of the copy the entry is on.
	group   string
	verdict poolVerdict
	// detail is the Accepted condition behind a stale or rejected verdict.
	detail *metav1.Condition
}

func newPoolParent(gateway types.NamespacedName, group string, conditions []metav1.Condition, conditionType string, generation int64) poolParent {
	p := poolParent{gateway: gateway, group: group}
	cond := meta.FindStatusCondition(conditions, conditionType)
	switch {
	case cond == nil:
		p.verdict = poolPending
	case cond.Status != metav1.ConditionTrue:
		p.verdict, p.detail = poolRejected, cond
	case cond.ObservedGeneration > 0 && cond.ObservedGeneration < generation:
		p.verdict, p.detail = poolStale, cond
	default:
		p.verdict = poolAccepted
	}
	return p
}

// allAccepted reports whether a gateway in scope lists the copy and every such entry accepts it.
func allAccepted(parents []poolParent) bool {
	for _, p := range parents {
		if p.verdict != poolAccepted {
			return false
		}
	}
	return len(parents) > 0
}

// decidingParent returns the entry that decides readiness, or false when no gateway in scope
// lists any copy. A gateway serves one copy, so it is judged by its best entry and an entry it
// left on the copy it no longer serves does not count. The worst gateway decides.
func decidingParent(copies ...[]poolParent) (poolParent, bool) {
	var byGateway []poolParent
	index := make(map[types.NamespacedName]int)
	for _, parents := range copies {
		for _, p := range parents {
			i, seen := index[p.gateway]
			switch {
			case !seen:
				index[p.gateway] = len(byGateway)
				byGateway = append(byGateway, p)
			case p.verdict < byGateway[i].verdict:
				byGateway[i] = p
			}
		}
	}
	if len(byGateway) == 0 {
		return poolParent{}, false
	}
	worst := byGateway[0]
	for _, p := range byGateway[1:] {
		if p.verdict > worst.verdict {
			worst = p
		}
	}
	return worst, true
}

func v1PoolParents(pool *igwapi.InferencePool, inScope map[types.NamespacedName]struct{}) []poolParent {
	var parents []poolParent
	for _, parent := range pool.Status.Parents {
		key := v1ParentKey(parent, pool.Namespace)
		if _, ok := inScope[key]; ok {
			parents = append(parents, newPoolParent(key, constants.InferencePoolV1APIGroupName,
				parent.Conditions, string(igwapi.InferencePoolConditionAccepted), pool.Generation))
		}
	}
	return parents
}

func v1ParentKey(parent igwapi.ParentStatus, defaultNS string) types.NamespacedName {
	key := types.NamespacedName{Name: string(parent.ParentRef.Name), Namespace: defaultNS}
	if parent.ParentRef.Namespace != "" {
		key.Namespace = string(parent.ParentRef.Namespace)
	}
	return key
}

// uniqueResolvedGateways keeps the first entry for each Gateway and ListenerSet pair.
// A Gateway reached through several parentRefs or gateway refs, one per listener,
// resolves once per reference, but readiness evaluation must see it only once. Each
// ListenerSet stays, since a pool can list every one of them as a parent.
func uniqueResolvedGateways(resolved []ResolvedGateway) []ResolvedGateway {
	type parent struct{ gateway, listenerSet types.NamespacedName }
	seen := make(map[parent]struct{}, len(resolved))
	unique := make([]ResolvedGateway, 0, len(resolved))
	for _, rg := range resolved {
		key := parent{gateway: client.ObjectKeyFromObject(rg.Gateway)}
		if rg.ListenerSet != nil {
			key.listenerSet = client.ObjectKeyFromObject(rg.ListenerSet)
		}
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			unique = append(unique, rg)
		}
	}
	return unique
}

// resolveSpecRefGateways resolves the Gateways named in spec.router.gateway.refs into the
// ResolvedGateway shape DiscoverGateways produces for HTTPRoute parents, with a synthetic
// ParentReference so downstream consumers cannot tell the two apart.
//
// Gateways that no longer exist are skipped rather than failing resolution -
// validateRouterReferences already reports missing refs via the RefsInvalid condition,
// and failing here would mask that clearer message. GatewayClass is left unset because
// nothing consumes it.
func (r *LLMISVCReconciler) resolveSpecRefGateways(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) ([]ResolvedGateway, error) {
	if llmSvc.Spec.Router == nil || !llmSvc.Spec.Router.Gateway.HasRefs() {
		return nil, nil
	}

	logger := log.FromContext(ctx)
	resolved := make([]ResolvedGateway, 0, len(llmSvc.Spec.Router.Gateway.Refs))

	for _, ref := range llmSvc.Spec.Router.Gateway.Refs {
		ns := string(ref.Namespace)
		if ns == "" {
			ns = llmSvc.GetNamespace()
		}

		gateway := &gwapiv1.Gateway{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: string(ref.Name)}, gateway); err != nil {
			if apierrors.IsNotFound(err) {
				logger.V(2).Info("Referenced Gateway not found, skipping", "gateway", ns+"/"+string(ref.Name))
				continue
			}
			return nil, fmt.Errorf("failed to get Gateway %s/%s: %w", ns, string(ref.Name), err)
		}

		resolved = append(resolved, ResolvedGateway{
			Gateway: gateway,
			ParentRef: gwapiv1.ParentReference{
				Group:       ptr.To(gwapiv1.Group(gwapiv1.GroupName)),
				Kind:        ptr.To(gwapiv1.Kind("Gateway")),
				Name:        ref.Name,
				Namespace:   ptr.To(gwapiv1.Namespace(ns)),
				SectionName: ref.SectionName,
			},
		})
	}

	return resolved, nil
}

func filterRelevantV1Parents(parents []igwapi.ParentStatus, gateways []types.NamespacedName, defaultNS string) []igwapi.ParentStatus {
	relevant := make([]igwapi.ParentStatus, 0, len(parents))
	for _, parent := range parents {
		ns := string(parent.ParentRef.Namespace)
		if ns == "" {
			ns = defaultNS
		}
		key := types.NamespacedName{Name: string(parent.ParentRef.Name), Namespace: ns}
		if matchesAnyGateway(key, gateways) {
			relevant = append(relevant, parent)
		}
	}
	return relevant
}

// allParentsAccepted returns true only when every parent has an Accepted condition set to True
// with a current ObservedGeneration.
func allParentsAccepted(parents []igwapi.ParentStatus, generation int64) bool {
	for _, parent := range parents {
		cond := meta.FindStatusCondition(parent.Conditions, string(igwapi.InferencePoolConditionAccepted))
		if cond == nil {
			return false
		}
		stale := cond.ObservedGeneration > 0 && cond.ObservedGeneration < generation
		if cond.Status != metav1.ConditionTrue || stale {
			return false
		}
	}
	return true
}

func findNonReadyCondition(parents []igwapi.ParentStatus, conditionType string, generation int64) *metav1.Condition {
	for _, parent := range parents {
		cond := meta.FindStatusCondition(parent.Conditions, conditionType)
		if cond == nil {
			continue
		}
		stale := cond.ObservedGeneration > 0 && cond.ObservedGeneration < generation
		if cond.Status != metav1.ConditionTrue || stale {
			return cond
		}
	}
	return nil
}

func matchesAnyGateway(key types.NamespacedName, gateways []types.NamespacedName) bool {
	for _, gw := range gateways {
		if key == gw {
			return true
		}
	}
	return false
}

func hasMatchingV1PoolParent(gw types.NamespacedName, parents []igwapi.ParentStatus, defaultNS string) bool {
	for _, parent := range parents {
		ns := string(parent.ParentRef.Namespace)
		if ns == "" {
			ns = defaultNS
		}
		if gw.Name == string(parent.ParentRef.Name) && gw.Namespace == ns {
			return true
		}
	}
	return false
}

// IsInferencePoolV1Supported checks if an HTTPRoute has been accepted by the Gateway, and it's using v1 InferencePool.
func IsInferencePoolV1Supported(route *gwapiv1.HTTPRoute) metav1.ConditionStatus {
	if isHTTPRouteUsingInferencePool(route, constants.InferencePoolV1APIGroupName) {
		return isBackendSupported(route)
	}
	return metav1.ConditionUnknown
}

// isBackendSupported only returns false if we're absolutely sure the backend is unsupported
func isBackendSupported(route *gwapiv1.HTTPRoute) metav1.ConditionStatus {
	if route == nil {
		return metav1.ConditionUnknown
	}

	parents := route.Status.Parents
	if len(parents) == 0 {
		return metav1.ConditionUnknown
	}

	hasInvalidKind := false
	for _, parent := range parents {
		if !routeParentStatusMatchesSpec(route, parent) {
			continue
		}

		cond := meta.FindStatusCondition(parent.Conditions, string(gwapiv1.RouteConditionResolvedRefs))
		if cond == nil {
			continue
		}
		if cond.Status == metav1.ConditionFalse && cond.Reason == string(gwapiv1.RouteReasonInvalidKind) {
			hasInvalidKind = true
			continue
		}
		return metav1.ConditionTrue
	}

	if hasInvalidKind {
		return metav1.ConditionFalse
	}

	return metav1.ConditionUnknown
}

func routeParentStatusMatchesSpec(route *gwapiv1.HTTPRoute, parent gwapiv1.RouteParentStatus) bool {
	if len(route.Spec.ParentRefs) == 0 {
		return true
	}

	defaultNS := gwapiv1.Namespace(route.Namespace)
	for _, specRef := range route.Spec.ParentRefs {
		if parentRefMatches(specRef, parent.ParentRef, defaultNS) {
			return true
		}
	}
	return false
}

func isHTTPRouteUsingInferencePool(route *gwapiv1.HTTPRoute, group string) bool {
	if route == nil {
		return false
	}

	for _, r := range route.Spec.Rules {
		for _, b := range r.BackendRefs {
			if b.Group != nil && string(*b.Group) == group &&
				b.Kind != nil && *b.Kind == "InferencePool" {
				return true
			}
		}
	}

	return false
}
