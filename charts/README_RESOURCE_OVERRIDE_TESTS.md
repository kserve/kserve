# Helm Controller Resource Override Tests

`charts/helm_render_test.go` verifies that the KServe Helm charts (`kserve-resources`, `kserve-llmisvc-resources`, and `kserve-localmodel-resources`):

1. Render cleanly with default values.
2. Support setting `resources.limits.cpu=null` on controller manager containers without breaking manifest rendering.

Run locally or in CI with `helm` installed:

```bash
go test -v ./charts/...
```
