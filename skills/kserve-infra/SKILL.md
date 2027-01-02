---
name: kserve-infra
description: Plan KServe controller installation and choose Standard or Knative Helm settings. Use kserve-workload for model YAML and kserve-platform for running endpoints.
---

# Plan the installation

1. Confirm context and namespace before accessing a cluster. Inspect existing Helm releases, CRDs, gateway and certificate management. Avoid taking ownership of shared resources.
2. Use [install modes](references/install-modes.md) to select a values overlay. Use matching chart versions for CRDs, resources and runtime configs.
3. From a KServe checkout render `helm template kserve charts/kserve-resources -n "$NS" -f "$VALUES"`. Check the resulting deployment mode and gateway names. Keep rendered secrets private.
4. For an authorized installation, validate prerequisites and CRDs first. Wait for CRDs to become Established before server-side dry runs of dependent resources. Review changes before applying them.

Verify controller availability and webhook endpoints before handing off to kserve-workload. For an existing deployment failure use kserve-platform.
