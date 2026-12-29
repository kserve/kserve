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

from pathlib import Path

import pytest

from kserve.errors import ModelMissingError, ModelNotReady
from kserve.model_repository import ModelRepository
from kserve.protocol.model_repository_extension import ModelRepositoryExtension


class ModelRepositoryWithPathError(ModelRepository):
    def load(self, name: str) -> bool:
        raise ModelMissingError(Path("/models/missing"))


def test_model_missing_error_formats_pathlike():
    model_path = Path("/models/missing")

    assert str(ModelMissingError(model_path)) == str(model_path)


@pytest.mark.asyncio
async def test_model_repository_extension_handles_pathlike_missing_error():
    extension = ModelRepositoryExtension(ModelRepositoryWithPathError())

    with pytest.raises(ModelNotReady) as error:
        await extension.load("model")

    assert str(error.value) == (
        "Model with name model is not ready. "
        "Error type: <class 'kserve.errors.ModelMissingError'> "
        "error msg: /models/missing"
    )
