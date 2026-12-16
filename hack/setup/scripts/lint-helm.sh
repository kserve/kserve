#!/usr/bin/env bash

# lint-helm.sh
#
# Purpose: Run Helm lint on all charts to validate their structure and syntax.
#
# What it checks:
#   - Chart.yaml is well-formed
#   - Templates are valid YAML
#   - Disabling ClusterStorageContainer leaves the other CRDs in the chart
#   - Required fields are present
#   - No syntax errors in Go templates
#   - The llmisvc CRD charts point the conversion webhook at the release namespace or webhookNamespace
#
# Usage: bash hack/setup/scripts/lint-helm.sh
#
# Exit codes:
#   0 - All charts pass linting
#   1 - One or more charts failed linting

set -euo pipefail

echo "Linting Helm charts..."

exit_code=0
crd='  name: clusterstoragecontainers.serving.kserve.io'
for chart in charts/kserve{,-llmisvc}-crd{,-minimal}; do
  enabled=$(helm template t "$chart" | grep '^  name: ')
  disabled=$(helm template t "$chart" --set clusterStorageContainerCRD.install=false | grep '^  name: ')
  if [[ $(grep -Fxc "$crd" <<<"$enabled") -ne 1 || "$disabled" != "$(grep -Fxv "$crd" <<<"$enabled")" ]]; then
    echo "✗ $chart must render ClusterStorageContainer once by default and omit only that CRD when disabled"
    exit_code=1
  fi
done

for chart in charts/*; do
  if [[ -f "$chart/Chart.yaml" ]]; then
    echo "→ Linting $(basename "$chart")..."
    if ! helm lint "$chart" --quiet 2>&1; then
      echo "✗ Linting failed for $(basename "$chart")"
      exit_code=1
    fi
  fi
done

# expect_llmisvc_webhook_ns <chart> <namespace> <helm template args...>
expect_llmisvc_webhook_ns() {
  local chart=$1 ns=$2 out
  shift 2
  out=$(helm template t "$chart" "$@")
  if [[ $(grep -cE "inject-ca-from: '?${ns}/llmisvc-serving-cert'?$" <<<"$out") -ne 2 ]] ||
    [[ $(grep -cE "^ +namespace: '?${ns}'?$" <<<"$out") -ne 2 ]]; then
    echo "✗ $(basename "$chart") does not send CRD conversion to ${ns} ($*)"
    exit_code=1
  fi
}
for chart in charts/kserve-llmisvc-crd charts/kserve-llmisvc-crd-minimal; do
  expect_llmisvc_webhook_ns "$chart" llmisvc-a --namespace llmisvc-a
  expect_llmisvc_webhook_ns "$chart" llmisvc-b --namespace llmisvc-a --set webhookNamespace=llmisvc-b
done

if [ $exit_code -eq 0 ]; then
  echo "✓ All charts passed lint"
else
  echo ""
  echo "ERROR: One or more charts failed linting!"
  echo "Run 'helm lint charts/<chart-name>' for detailed error messages."
fi

exit $exit_code
