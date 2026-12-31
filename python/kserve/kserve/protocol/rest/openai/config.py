# Copyright 2023 The KServe Authors.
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

from typing import Optional

from fastapi import FastAPI

from ....model import Model
from ....model_repository import ModelRepository


class _OpenAIModelRepository(ModelRepository):
    """Read-through view exposing only OpenAI models from a backing ModelRepository."""

    def __init__(self, repository: ModelRepository):
        self._repository = repository
        self.models_dir = repository.models_dir

    @property
    def models(self) -> dict[str, Model]:
        return get_open_ai_models(self._repository)

    def get_model(self, name: str) -> Optional[Model]:
        from .openai_model import OpenAIModel

        model = self._repository.get_model(name)
        return model if isinstance(model, OpenAIModel) else None

    def get_models(self) -> dict[str, Model]:
        return get_open_ai_models(self._repository)

    def update(self, model: Model, name: Optional[str] = None):
        raise NotImplementedError("OpenAI model repository view is read-only")

    def unload(self, name: str):
        raise NotImplementedError("OpenAI model repository view is read-only")


def get_open_ai_models(repository: ModelRepository) -> dict[str, Model]:
    """Retrieve all models in the repository that implement the OpenAI interface"""
    from .openai_model import OpenAIModel

    return {
        name: model
        for name, model in repository.get_models().items()
        if isinstance(model, OpenAIModel)
    }


def maybe_register_openai_endpoints(app: FastAPI, model_registry: ModelRepository):
    open_ai_models = get_open_ai_models(model_registry)
    # If no OpenAI models then no need to add the endpoints
    if len(open_ai_models) == 0:
        return
    from .dataplane import OpenAIDataPlane
    from .endpoints import register_openai_endpoints

    # Expose a live filtered view so unloads from the main registry take effect immediately.
    openai_model_registry = _OpenAIModelRepository(model_registry)

    # Add the OpenAI completion and chat completion endpoints.
    register_openai_endpoints(app, OpenAIDataPlane(openai_model_registry))
