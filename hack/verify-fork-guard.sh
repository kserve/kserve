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

# Fails when a push or schedule workflow has a top-level job (no needs:) without
# the fork guard below. The guard keeps those jobs from running in forks, where
# they already ran upstream and the publishers lack secrets. A fork opts back in
# by setting the repository variable ENABLE_FORK_CI to 'true'.
#
# Usage: YQ=bin/yq hack/verify-fork-guard.sh

set -o errexit
set -o nounset
set -o pipefail

YQ="${YQ:-yq}"
GUARD="github.repository == 'kserve/kserve' || vars.ENABLE_FORK_CI == 'true' || (github.event_name != 'push' && github.event_name != 'schedule')"

missing="$(GUARD="${GUARD}" "${YQ}" -N ea '
  select(.on | [(select(tag == "!!str")), (select(tag == "!!seq") | .[]), (select(tag == "!!map") | keys | .[])] | any_c(. == "push" or . == "schedule"))
  | .jobs | to_entries | .[] | select(.value.needs == null and .value.if != strenv(GUARD))
  | filename + ": " + .key' .github/workflows/*.yml .github/workflows/*.yaml)"

if [ -n "${missing}" ]; then
  echo "${missing}" >&2
  echo "These push/schedule jobs need: if: ${GUARD}" >&2
  exit 1
fi
