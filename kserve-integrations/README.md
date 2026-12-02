# kserve-integrations

`kserve-integrations` is a controller manager that hosts integrations between KServe workloads,
such as InferenceServices and LLMInferenceServices, and external systems. Each integration brings its own controllers and webhooks.
The manager runs only the integrations named in its `--integrations` flag.

The manager is a separate Go module, so the dependencies of an integration stay out of the root
`go.mod`. It requires the root module through `replace github.com/kserve/kserve => ../`, so the
root module's dependency versions are the minimum versions here.

## Layout

| Path | Contents |
|------|----------|
| `cmd/` | The manager binary. `integrations.go` lists the integrations compiled in. |
| `pkg/integration/` | The `Integration` interface and the registry. |
| `importgate_test.go` | Limits the root-module packages this module may import. |

## Adding an integration

1. Implement `integration.Integration` in `pkg/integrations/<name>/`.
2. Add it to the list in `cmd/integrations.go`.
3. Run it with `--integrations=<name>`.

An integration may import from the root module only `pkg/apis/...` and the packages listed in
`importgate_test.go`.

## Development

Run from the repository root:

```
make test-integrations   # unit tests and the import gate
docker build -f kserve-integrations/kserve-integrations.Dockerfile -t kserve-integrations .
```
