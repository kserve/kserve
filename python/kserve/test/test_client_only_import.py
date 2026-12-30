# Copyright 2026 The KServe Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#    http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

import subprocess
import sys

CLIENT_ONLY = """
import sys

BLOCKED = {
    "cloudevents", "fastapi", "grpc", "meteorjson", "numpy", "opentelemetry",
    "pandas", "prometheus_client", "psutil", "starlette", "uvicorn",
}


class Block:
    def find_spec(self, name, path=None, target=None):
        if name.split(".")[0] in BLOCKED:
            raise ModuleNotFoundError(f"No module named {name!r}", name=name)


sys.meta_path.insert(0, Block())

import kserve
from kserve import ApiClient, KServeClient, V1beta1InferenceService, constants

KServeClient(config_dict={
    "apiVersion": "v1",
    "kind": "Config",
    "current-context": "c",
    "contexts": [{"name": "c", "context": {"cluster": "c", "user": "u"}}],
    "clusters": [{"name": "c", "cluster": {"server": "http://localhost"}}],
    "users": [{"name": "u", "user": {}}],
})

try:
    kserve.ModelServer
except ImportError as e:
    assert "model server dependencies" in str(e)
else:
    raise AssertionError("ModelServer should need the server dependencies")
"""


def test_client_works_without_server_dependencies():
    result = subprocess.run(
        [sys.executable, "-c", CLIENT_ONLY], capture_output=True, text=True
    )
    assert result.returncode == 0, result.stderr
