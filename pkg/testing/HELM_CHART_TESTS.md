# Helm chart render tests

The Go tests in this directory render the Helm charts under `charts/` with
`helm template` and assert on the resulting manifests. They cover behavior
that is otherwise only visible after installation, such as how chart values
are merged into the base manifests through the overlay patches in each
chart `files/` directory.

## Controller resource overrides

`helm_controller_resources_test.go` covers every manager container that
exposes resource settings through chart values:

- `kserve-resources`: the KServe controller manager
- `kserve-llmisvc-resources`: the LLMInferenceService controller manager
- `kserve-localmodel-resources`: the LocalModel controller manager and the
  localmodelnode and kernelcachenode agent managers

For each manager the tests assert that:

1. Rendering with default values produces the current default `resources`.
2. Setting `resources.limits.cpu` to `null` in a values file omits only the
   CPU limit from the rendered container; the memory limit and both requests
   remain. A values file is used instead of `--set` so the `null` is a YAML
   null that Helm coalescing deletes from the chart defaults. The overlay
   patches emit an explicit `null` for a removed cpu/memory field and the
   `deepMerge` helper in `charts/_common/_utils.tpl` deletes null patch
   values from the base manifest, so the base value does not leak back in.

3. Setting `resources` itself to `null` renders successfully and removes
   every cpu/memory limit and request. Helm coalescing deletes the whole
   map from the defaults, so the overlay patches start from an empty dict
   (`default dict`) instead of copying a nil map.

When a new manager container exposes resource settings, add it to the
`controllerManagers` table in the test with its chart, workload, values
path, and default resources. Do not edit the synced helper copies under
`charts/*/templates/` by hand; edit `charts/_common/` and copy the helper
to each chart that carries it.

## Running

Helm must be on `PATH`; the tests skip when it is not. The existing Go CI
workflow installs Helm and runs these tests as part of `make test-only`
(`./pkg/...`), so no separate manual validation step is needed.

```bash
go test ./pkg/testing/ -run TestHelmControllerResources -v -count=1
```
