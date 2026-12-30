#!/bin/bash

# Copyright 2026 The KServe Contributors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Reports whether a newer stable vllm/vllm-openai image exists than the one
# pinned in config/runtimes/kustomization.yaml.
#
# Since external images are pinned instead of retagged on release (#6712), a
# pinned version only moves when someone bumps it. This prints the pinned and
# latest stable tags, and writes them to $GITHUB_OUTPUT when it is set, so the
# scheduled workflow can tell maintainers when a bump is due.
#
# Only vX.Y.Z tags count as stable; nightly, rc and model-specific tags are
# ignored. Exits non-zero if either tag cannot be determined.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
KUSTOMIZATION="${KUSTOMIZATION:-${REPO_ROOT}/config/runtimes/kustomization.yaml}"
IMAGE_NAME="${IMAGE_NAME:-vllmserver}"
DOCKERHUB_REPO="${DOCKERHUB_REPO:-vllm/vllm-openai}"
# Every page is read, since a stable tag can sit behind newer nightly ones.
# The cap only guards against a runaway loop; hitting it is an error.
MAX_PAGES="${MAX_PAGES:-50}"

# The newTag of the images entry whose name is $IMAGE_NAME.
pinned=$(awk -v name="${IMAGE_NAME}" '
  /^- name:/ { in_entry = ($3 == name); next }
  in_entry && /^[[:space:]]+newTag:/ { print $2; exit }
' "${KUSTOMIZATION}")

if [[ -z "${pinned}" ]]; then
  echo "error: no newTag for image ${IMAGE_NAME} in ${KUSTOMIZATION}" >&2
  exit 1
fi

url="https://hub.docker.com/v2/repositories/${DOCKERHUB_REPO}/tags?page_size=100&name=v&ordering=last_updated"
tags=""
for ((page = 1; page <= MAX_PAGES; page++)); do
  body=$(curl -fsSL --retry 3 "${url}")
  tags+=$(jq -r '.results[].name' <<<"${body}")$'\n'
  url=$(jq -r '.next // empty' <<<"${body}")
  [[ -z "${url}" ]] && break
done

if [[ -n "${url}" ]]; then
  echo "error: more than ${MAX_PAGES} pages of tags for ${DOCKERHUB_REPO}; raise MAX_PAGES" >&2
  exit 1
fi

latest=$(grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' <<<"${tags}" | sort -V | tail -n 1 || true)

if [[ -z "${latest}" ]]; then
  echo "error: no stable vX.Y.Z tag found for ${DOCKERHUB_REPO}" >&2
  exit 1
fi

# A newer tag sorts last; equal tags are not an update.
update_available=false
if [[ "${pinned}" != "${latest}" ]] &&
  [[ "$(printf '%s\n%s\n' "${pinned}" "${latest}" | sort -V | tail -n 1)" == "${latest}" ]]; then
  update_available=true
fi

echo "pinned=${pinned}"
echo "latest=${latest}"
echo "update_available=${update_available}"

if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
  {
    echo "pinned=${pinned}"
    echo "latest=${latest}"
    echo "update_available=${update_available}"
  } >>"${GITHUB_OUTPUT}"
fi
