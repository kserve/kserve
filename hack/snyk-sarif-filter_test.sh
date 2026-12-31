#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

cat >"$work/input.json" <<'EOF'
{
  "runs": [
    {
      "results": [
        {
          "ruleId": "mixed",
          "fixes": [
            {"description": {"text": "valid"}, "artifactChanges": [{"replacements": [{"insertedContent": {"text": "false"}}]}]},
            {"description": {"text": "invalid"}, "artifactChanges": [{"replacements": [{"insertedContent": {"text": false}}]}]},
            {"description": {"text": "invalid-true"}, "artifactChanges": [{"replacements": [{"insertedContent": {"text": true}}]}]}
          ]
        },
        {"ruleId": "invalid-only", "fixes": [{"artifactChanges": [{"replacements": [{"insertedContent": {"text": false}}]}]}]},
        {"ruleId": "no-fixes"},
        {"ruleId": "binary", "fixes": [{"artifactChanges": [{"replacements": [{"insertedContent": {"binary": "AA=="}}]}]}]}
      ]
    },
    {
      "results": [
        {"ruleId": "multiple-replacements", "fixes": [{"artifactChanges": [{"replacements": [{"insertedContent": {"text": "valid"}}, {"insertedContent": {"text": 1}}]}]}]}
      ]
    },
    {}
  ]
}
EOF

jq -f "$here/snyk-sarif-filter.jq" "$work/input.json" >"$work/output.json"
jq 'del(.runs[0].results[0].fixes[1,2], .runs[0].results[1].fixes, .runs[1].results[0].fixes)' \
  "$work/input.json" | jq -S . >"$work/expected.json"
jq -S . "$work/output.json" >"$work/actual.json"
diff -u "$work/expected.json" "$work/actual.json"

if jq -f "$here/snyk-sarif-filter.jq" <<< '{' >/dev/null 2>&1; then
  echo "Malformed JSON should fail" >&2
  exit 1
fi

cat >"$work/sanitize.sarif" <<'EOF'
{"runs": [{"tool": {"driver": {"rules": [
  {"id": "license", "properties": {"security-severity": "undefined"}},
  {"id": "unknown", "properties": {"security-severity": "null"}},
  {"id": "cve", "properties": {"security-severity": "7.5"}}
]}}, "results": [
  {"ruleId": "cve", "fixes": [{"artifactChanges": [{"replacements": [{"insertedContent": {"text": false}}]}]}]}
]}]}
EOF
"$here/snyk-sarif-sanitize.sh" "$work/sanitize.sarif"
actual=$(jq -c '[.runs[0].tool.driver.rules[].properties."security-severity"], (.runs[0].results[0] | has("fixes"))' "$work/sanitize.sarif")
expected=$'["0","0","7.5"]\nfalse'
if [[ "$actual" != "$expected" ]]; then
  echo "sanitize: expected $expected, got $actual" >&2
  exit 1
fi

echo "Snyk SARIF filter tests passed"
