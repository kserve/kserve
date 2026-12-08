# InferenceService E2E tests

Tests are organized by component (for example, `predictor/`, `transformer/`,
and `graph/`). Pytest markers select execution groups independently of those
directories. The CI jobs reuse `test/scripts/gh-actions/run-e2e-tests.sh`.

## Standard-mode tracing

The four generic tracing cases are part of the existing `raw` execution group:

- `predictor/test_tracing.py`: canary predictor-variant attributes and omitted
  tracing (no OTEL environment, response headers, or Jaeger spans).
- `transformer/test_tracing.py`: connected transformer/predictor spans and
  preservation of an inbound sampled `traceparent`, including ancestry.
- `common/tracing.py`: shared Jaeger queries, trace assertions, and bounded
  startup diagnostics. Regression tests for these common helpers are unmarked
  and do not join the raw execution group.

The canary network-layer guard checks use the `tracing_scope` marker. They
exercise the layer-selection helper without a cluster, while the canary trace
test remains the cluster-level coverage.

All four cases carry both `raw` and `tracing`. CI runs them with the other raw
tests using the existing six-worker invocation, and reruns them when the
Gateway API entries enable path-based routing. The guard checks run in a
separate focused invocation; there is no tracing-only job. Helm/Kustomize
selection follows the existing raw installation-method matrix.

### Prerequisites and network support

The raw job enables Jaeger through the existing dependency action. Tests query
Jaeger through the Kubernetes service proxy; missing Jaeger is a failure, not
a reason to skip coverage.

The canary case routes 100% of requests to variant `v2` and checks its span
attributes. This requires Gateway API's weighted HTTPRoute backends. CI
collects the case across the raw network-layer matrix. It runs on
`envoy-gatewayapi` and `istio-gatewayapi`, and skips at runtime on layers
without Gateway API, including `istio-ingress`. The other three cases run on
all three layers. Tracing uses the same pytest exit status, JUnit reports, and
result uploads as the other raw tests; there is no tracing-specific result
checker.

The models use the existing SeaweedFS iris model at
`s3://example-models/sklearn/` and default-service-account S3 credentials.
The custom transformer image runs `custom_transformer.trace_transformer`,
which inherits the production V1 HTTP forwarding path. Shared model seeding
is unchanged, including the OPT-125m download used by other suites.

The tests use the shared `test_namespace` fixture for per-worker namespaces.
Service names are unique per test; transformer fixtures are function-scoped
for xdist isolation. Requests, Jaeger queries, diagnostics, and cleanup use
the fixture's namespace. Setup failures collect service status, related events,
and bounded current/previous container logs before cleanup.

### Focused selection and verification

For an already-provisioned Standard-mode environment, the existing runner
accepts the marker expression `"raw and tracing"`. The canary case skips
automatically on layers without Gateway API because weighted routing is
unavailable there. Selecting only `tracing` additionally includes existing
Knative, dual-protocol, and LLMISvc tracing coverage.

Run only the non-cluster network-layer guard checks with
`./test/scripts/gh-actions/run-e2e-tests.sh tracing_scope 1 istio-ingress`.

For this change, local verification is limited to `make precommit`; runtime
verification takes place in the updated PR's CI. Native-vLLM integration and
InferenceGraph router tracing are separate scope.
