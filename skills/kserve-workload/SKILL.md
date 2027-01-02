---
name: kserve-workload
description: Generate and validate KServe model workloads and inference graphs. Use kserve-platform for live failures and kserve-infra for controller installation.
---

# Prepare a workload

1. Use the requested context and namespace. Check served versions with `kubectl api-resources --api-group=serving.kserve.io` and inspect existing resources before choosing names.
2. Choose a [resource](references/resource-types.md) and [runtime](references/runtime-selection.md). Copy only the matching asset into the user's project.
3. Adapt storage and resource requests using the [field guide](references/api-reference.md). Keep credentials out of YAML and use only trusted model artifacts.
4. With cluster access authorized, run `kubectl --context "$CTX" -n "$NS" apply --dry-run=server -f "$FILE"`. Report admission errors. Apply only when deployment was requested and validation passed.

A successful dry run cannot establish model readiness. Hand off to kserve-platform after deployment.
