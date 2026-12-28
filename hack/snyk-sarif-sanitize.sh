#!/usr/bin/env bash
# Makes a Snyk SARIF file acceptable to github/codeql-action/upload-sarif.
set -euo pipefail

sarif=${1:?usage: $0 <sarif-file>}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# License findings carry "undefined"/"null" severity: https://github.com/github/codeql-action/issues/2187
# Remove once https://github.com/snyk/cli/pull/5409 is merged.
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
sed \
  -e 's/"security-severity": "undefined"/"security-severity": "0"/g' \
  -e 's/"security-severity": "null"/"security-severity": "0"/g' \
  "$sarif" | jq -f "$here/snyk-sarif-filter.jq" >"$tmp"
cp "$tmp" "$sarif"
