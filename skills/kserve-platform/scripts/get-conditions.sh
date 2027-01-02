#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 4 || -z $1 || -z $2 || ! $4 =~ ^[a-z0-9][a-z0-9.-]*$ ]]; then
  echo "Usage: $0 CONTEXT NAMESPACE KIND NAME" >&2
  exit 2
fi
case "$3" in
  inferenceservice|llminferenceservice|inferencegraph) ;;
  *) echo "Unsupported KServe resource" >&2; exit 2 ;;
esac
kubectl --context="$1" --namespace="$2" --request-timeout=15s get "$3.serving.kserve.io" "$4" \
  -o 'custom-columns=NAME:.metadata.name,GENERATION:.metadata.generation,OBSERVED:.status.observedGeneration,CONDITIONS:.status.conditions[*].type,STATUS:.status.conditions[*].status,REASONS:.status.conditions[*].reason'
