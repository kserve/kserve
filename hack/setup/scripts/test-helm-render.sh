#!/usr/bin/env bash

# test-helm-render.sh
#
# Purpose: Render the resource charts with `helm template` and check that each controller
#          container's resources come from values only.
#
# Background: The charts deep-merge a values-driven patch over a base manifest generated
#             from config/ (see docs/MANIFESTS_GUIDE.md). The merge keeps base-only keys, so
#             a `null` in values cannot remove a key the base still carries. The chart
#             overlays in config/overlays/charts-* strip the controllers' resources from the
#             base for this reason; these tests fail if a generator or base change brings
#             them back.
#
# What it checks, for every container listed in CASES:
#   - With default values, the rendered resources equal <values path>.resources from the
#     chart's values.yaml.
#   - With --set <values path>.resources.limits.cpu=null, the render is the default render
#     with only that container's limits.cpu removed: every other resource value, and every
#     other manifest in the chart, stays the same.
#
# Adding coverage: when a chart gains a container whose resources are set from values, add
#                  a line to CASES. A case whose default has no CPU limit fails, so the
#                  null-removal check cannot pass vacuously.
#
# Usage: bash hack/setup/scripts/test-helm-render.sh
#
# Exit codes:
#   0 - All render checks pass
#   1 - One or more render checks failed

set -euo pipefail

# chart | workload kind | workload name | container | values path of the container's settings
CASES=(
  "kserve-resources|Deployment|kserve-controller-manager|manager|kserve.controller"
  "kserve-resources|Deployment|kserve-controller-manager|kube-rbac-proxy|kserve.controller.rbacProxy"
  "kserve-llmisvc-resources|Deployment|llmisvc-controller-manager|manager|kserve.llmisvc.controller"
  "kserve-localmodel-resources|Deployment|kserve-localmodel-controller-manager|manager|kserve.localmodel.controller"
  "kserve-localmodel-resources|DaemonSet|kserve-localmodelnode-agent|manager|kserve.localmodelnode.controller"
  "kserve-localmodel-resources|DaemonSet|kserve-kernelcachenode-agent|manager|kserve.kernelcachenode.controller"
)

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

exit_code=0
fail() {
  echo "✗ $*"
  exit_code=1
}

echo "Testing Helm chart renders..."

for case in "${CASES[@]}"; do
  IFS='|' read -r chart kind name container path <<<"$case"
  label="${chart}: ${kind}/${name} ${container}"
  # yq expression selecting the container in a multi-document render.
  sel="select(.kind == \"${kind}\" and .metadata.name == \"${name}\") | .spec.template.spec.containers[] | select(.name == \"${container}\")"

  helm template t "charts/${chart}" >"${tmp}/default.yaml"
  helm template t "charts/${chart}" --set "${path}.resources.limits.cpu=null" >"${tmp}/nulled.yaml"

  expected=$(yq -o json -I0 ".${path}.resources // {} | sort_keys(..)" "charts/${chart}/values.yaml")
  if [[ $(yq -o json -I0 ".limits.cpu // \"\"" <<<"$expected") == '""' ]]; then
    fail "${label}: ${path}.resources.limits.cpu has no default, so the null case tests nothing"
    continue
  fi

  rendered=$(yq -o json -I0 "${sel} | .resources | sort_keys(..)" "${tmp}/default.yaml")
  if [[ -z $rendered ]]; then
    fail "${label}: container not found in the default render"
    continue
  fi
  if [[ $rendered != "$expected" ]]; then
    fail "${label}: default resources differ from values.yaml"
    echo "    expected: ${expected}"
    echo "    rendered: ${rendered}"
  fi

  # The null render must be the default render minus exactly this one field. Both sides go
  # through yq so that only content, not helm's whitespace, is compared.
  yq "del(${sel} | .resources.limits.cpu)" "${tmp}/default.yaml" >"${tmp}/want.yaml"
  yq '.' "${tmp}/nulled.yaml" >"${tmp}/got.yaml"
  if ! diff -u "${tmp}/want.yaml" "${tmp}/got.yaml" >"${tmp}/diff.txt"; then
    fail "${label}: --set ${path}.resources.limits.cpu=null changed more or less than that CPU limit"
    head -n 40 "${tmp}/diff.txt" | sed 's/^/    /'
  fi
done

if [ $exit_code -eq 0 ]; then
  echo "✓ All chart render tests passed (${#CASES[@]} containers)"
else
  echo ""
  echo "ERROR: One or more chart render tests failed!"
  echo "See the header of hack/setup/scripts/test-helm-render.sh for what each check expects."
fi

exit $exit_code
