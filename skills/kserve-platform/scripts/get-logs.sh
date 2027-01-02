#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 4 || -z $1 || -z $2 || ! $3 =~ ^[a-z0-9][a-z0-9.-]*$ || ! $4 =~ ^[a-z0-9][a-z0-9-]*$ ]]; then
  echo "Usage: $0 CONTEXT NAMESPACE POD CONTAINER" >&2
  exit 2
fi
kubectl --context="$1" --namespace="$2" --request-timeout=15s logs "$3" \
  --container="$4" --tail=60 --since=10m
