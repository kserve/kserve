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

import asyncio
import json
from pathlib import Path
from unittest.mock import MagicMock, patch

import pytest
from fastapi import FastAPI, Request, Response
from fastapi.exceptions import RequestValidationError
from fastapi.testclient import TestClient
from pydantic import BaseModel, ValidationError

from kserve.protocol.rest.openai.endpoints import (
    OPENAI_ROUTE_PREFIX,
    OpenAIEndpoints,
    register_openai_endpoints,
)

FIXTURES_PATH = Path(__file__).parent / "fixtures" / "openai"


async def _never_disconnect():
    await asyncio.Event().wait()


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "method_name,adapter_attr",
    [
        ("create_completion", "CreateCompletionRequestAdapter"),
        ("create_chat_completion", "ChatCompletionRequestAdapter"),
        ("create_embedding", "EmbeddingRequestAdapter"),
    ],
)
async def test_openai_endpoints_raise_request_validation_error_with_errors(
    method_name: str, adapter_attr: str
):
    endpoints = OpenAIEndpoints(MagicMock())
    raw_request = Request({"type": "http", "headers": []}, receive=_never_disconnect)
    response = Response()

    class _CheckModel(BaseModel):
        model: str

    with pytest.raises(ValidationError) as ve_info:
        _CheckModel.model_validate({})

    with patch(
        f"kserve.protocol.rest.openai.endpoints.{adapter_attr}.validate_python",
        side_effect=ve_info.value,
    ):
        with pytest.raises(RequestValidationError) as exc_info:
            await getattr(endpoints, method_name)(MagicMock(), raw_request, response)

    assert exc_info.value.errors() == ve_info.value.errors()
    assert exc_info.value.__cause__ is ve_info.value


@pytest.mark.parametrize(
    "path,adapter_attr,fixture_name",
    [
        (
            f"{OPENAI_ROUTE_PREFIX}/v1/completions",
            "CreateCompletionRequestAdapter",
            "completion_create_params.json",
        ),
        (
            f"{OPENAI_ROUTE_PREFIX}/v1/chat/completions",
            "ChatCompletionRequestAdapter",
            "chat_completion_create_params.json",
        ),
        (
            f"{OPENAI_ROUTE_PREFIX}/v1/embeddings",
            "EmbeddingRequestAdapter",
            "embedding_create_params.json",
        ),
    ],
)
def test_openai_endpoints_return_422_on_adapter_validation_error(
    path: str, adapter_attr: str, fixture_name: str
):
    app = FastAPI()
    register_openai_endpoints(app, MagicMock())
    client = TestClient(app)

    with open(FIXTURES_PATH / fixture_name) as fixture_file:
        request_body = json.load(fixture_file)

    class _CheckModel(BaseModel):
        model: str

    with pytest.raises(ValidationError) as ve_info:
        _CheckModel.model_validate({})

    with patch(
        f"kserve.protocol.rest.openai.endpoints.{adapter_attr}.validate_python",
        side_effect=ve_info.value,
    ):
        resp = client.post(path, json=request_body)

    assert resp.status_code == 422
    assert resp.json()["detail"][0]["loc"] == ["model"]
