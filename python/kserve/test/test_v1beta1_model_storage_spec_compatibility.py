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

import inspect

import pytest

from kserve.configuration import Configuration
from kserve.models.v1beta1_model_storage_spec import V1beta1ModelStorageSpec


@pytest.mark.parametrize("version", [None, "9007199254740993"])
def test_previous_positional_constructor_signature_is_preserved(version):
    configuration = Configuration()
    parameters = {"region": "us-east-1"}
    kwargs = {} if version is None else {"version": version}

    storage = V1beta1ModelStorageSpec(
        "credentials", parameters, "model", "schema", configuration, **kwargs
    )

    assert storage.key == "credentials"
    assert storage.parameters == parameters
    assert storage.path == "model"
    assert storage.schema_path == "schema"
    assert storage.local_vars_configuration is configuration
    assert storage.to_dict()["version"] == version


def test_version_is_keyword_only():
    parameter = inspect.signature(V1beta1ModelStorageSpec).parameters["version"]

    assert parameter.kind is inspect.Parameter.KEYWORD_ONLY
    with pytest.raises(TypeError):
        V1beta1ModelStorageSpec(None, None, None, None, Configuration(), "version")
