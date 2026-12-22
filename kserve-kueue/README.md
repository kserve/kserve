# kserve-kueue

`kserve-kueue` is a standalone controller manager that will let Kueue admit a KServe
`InferenceService` or `LLMInferenceService` as one workload. It does not reconcile anything yet:
the Kueue controllers and webhooks follow.

The manager is a separate Go module, so Kueue and its dependencies stay out of the root `go.mod`.
It requires the root module through `replace github.com/kserve/kserve => ../`, so the root
module's dependency versions are the minimum versions here.

## Layout

| Path | Contents |
|------|----------|
| `cmd/` | The manager binary. |
| `importgate_test.go` | Limits the root-module packages this module may import. |

This module may import from the root module only `pkg/apis/...` and the packages listed in
`importgate_test.go`.

## Development

Run from the repository root:

```
make test-kueue   # unit tests and the import gate
docker build -f kserve-kueue-controller.Dockerfile -t kserve-kueue-controller .
```
