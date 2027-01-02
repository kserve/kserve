#!/usr/bin/env bash
set -euo pipefail
# Use an existing local port forward. Never send a model request or credentials.
if [[ $# != 2 || ! $1 =~ ^[1-9][0-9]{0,4}$ || $1 -gt 65535 || ! $2 =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]*$ ]]; then
  echo "Usage: $0 LOCAL_PORT V2_MODEL_NAME" >&2
  exit 2
fi
status=$(curl -q --noproxy '*' --silent --show-error --max-time 10 \
  --output /dev/null --write-out '%{http_code}' "http://127.0.0.1:$1/v2/models/$2/ready")
echo "Model readiness HTTP $status"
[[ $status == 200 ]]
