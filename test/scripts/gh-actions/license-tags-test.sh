#!/bin/bash

# Copyright 2026 The KServe Authors.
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

# Exercise the real license stage with a dependency gated by two build tags.
set -euo pipefail

work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT
context="${work}/context"
mkdir -p "${context}/cmd/manager" "${context}/pkg"
cp LICENSE go.sum "${context}/"
cat >"${context}/go.mod" <<'EOF'
module example.org/manager
go 1.22
require github.com/google/uuid v1.6.0
EOF
printf 'package main\nfunc main() {}\n' >"${context}/cmd/manager/main.go"
cat >"${context}/cmd/manager/tagged.go" <<'EOF'
//go:build tag1 && tag2

package main
import _ "github.com/google/uuid"
EOF

# Export only the licenses, without the builder filesystem or runtime image.
cat Dockerfile - >"${context}/Dockerfile" <<'EOF'

FROM scratch
COPY --from=license /third_party/library/ /
EOF

check_licenses() {
  local tags=$1 expected=$2 out actual
  out="$(mktemp -d "${work}/licenses.XXXXXX")"
  docker buildx build --build-arg "GOTAGS=${tags}" --output "type=local,dest=${out}" "${context}"
  test -s "${out}/example.org/manager/cmd/manager/LICENSE"
  if [[ -f "${out}/github.com/google/uuid/LICENSE" ]]; then
    actual=present
  else
    actual=absent
  fi
  if [[ "${actual}" != "${expected}" ]]; then
    echo "GOTAGS='${tags}' expected uuid license ${expected}, got ${actual}" >&2
    exit 1
  fi
}

check_licenses '' absent
check_licenses 'tag1' absent
check_licenses 'tag1,tag2' present
check_licenses 'tag1 tag2' present
