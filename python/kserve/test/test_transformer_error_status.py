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

import grpc
import httpx2
import pytest
from fastapi.testclient import TestClient
from grpc.aio import AioRpcError, Metadata
from pytest_httpx2 import HTTPXMock

from kserve import Model
from kserve import context as kserve_context
from kserve.model_server import app as kserve_app
from kserve.predictor_config import PredictorConfig
from kserve.utils.inference_client_factory import InferenceClientFactory

MODEL_NAME = "transformer"
PREDICTOR_V1_URL = f"http://predictor.test/v1/models/{MODEL_NAME}:predict"
PREDICTOR_V2_URL = f"http://predictor.test/v2/models/{MODEL_NAME}/infer"
V2_REQUEST = {"inputs": [{"name": "x", "shape": [1], "datatype": "INT32", "data": [1]}]}


class PassThroughTransformer(Model):
    """A transformer that sends requests to the predictor unchanged."""

    def __init__(self, name):
        super().__init__(name)
        self.ready = True


class GRPCFailingModel(Model):
    def __init__(self, name, code):
        super().__init__(name)
        self.code = code
        self.ready = True

    async def predict(self, payload, headers=None):
        raise AioRpcError(
            self.code, Metadata(), Metadata(), details="predictor said no"
        )


def _client(server, monkeypatch, model, protocol="v1"):
    monkeypatch.setattr(InferenceClientFactory, "_instance", None)
    kserve_context.set_predictor_config(
        PredictorConfig(predictor_host="predictor.test", predictor_protocol=protocol)
    )
    server.register_model(model)
    return TestClient(kserve_app, raise_server_exceptions=False)


@pytest.fixture
def cleanup(server):
    yield
    server.dataplane.model_registry.unload(MODEL_NAME)
    kserve_context.set_predictor_config(None)


@pytest.mark.parametrize("status", [400, 404, 422, 429, 503])
def test_v1_predictor_error_status_is_returned(
    server, monkeypatch, cleanup, httpx2_mock: HTTPXMock, status
):
    client = _client(server, monkeypatch, PassThroughTransformer(MODEL_NAME))
    httpx2_mock.add_response(
        method="POST",
        url=PREDICTOR_V1_URL,
        status_code=status,
        json={"error": "predictor rejected the request"},
    )
    resp = client.post(f"/v1/models/{MODEL_NAME}:predict", json={"instances": [[1]]})
    assert resp.status_code == status
    assert "predictor rejected the request" in resp.json()["error"]


@pytest.mark.parametrize("status", [400, 503])
def test_v2_predictor_error_status_is_returned(
    server, monkeypatch, cleanup, httpx2_mock: HTTPXMock, status
):
    client = _client(
        server, monkeypatch, PassThroughTransformer(MODEL_NAME), protocol="v2"
    )
    httpx2_mock.add_response(
        method="POST",
        url=PREDICTOR_V2_URL,
        status_code=status,
        json={"error": "predictor rejected the request"},
    )
    resp = client.post(f"/v2/models/{MODEL_NAME}/infer", json=V2_REQUEST)
    assert resp.status_code == status
    assert "predictor rejected the request" in resp.json()["error"]


def test_predictor_timeout_returns_504(
    server, monkeypatch, cleanup, httpx2_mock: HTTPXMock
):
    client = _client(server, monkeypatch, PassThroughTransformer(MODEL_NAME))
    httpx2_mock.add_exception(httpx2.ReadTimeout("read timed out"), url=PREDICTOR_V1_URL)
    resp = client.post(f"/v1/models/{MODEL_NAME}:predict", json={"instances": [[1]]})
    assert resp.status_code == 504
    assert "read timed out" in resp.json()["error"]


def test_unreachable_predictor_returns_502(
    server, monkeypatch, cleanup, httpx2_mock: HTTPXMock
):
    client = _client(server, monkeypatch, PassThroughTransformer(MODEL_NAME))
    httpx2_mock.add_exception(
        httpx2.ConnectError("connection refused"), url=PREDICTOR_V1_URL
    )
    resp = client.post(f"/v1/models/{MODEL_NAME}:predict", json={"instances": [[1]]})
    assert resp.status_code == 502
    assert "connection refused" in resp.json()["error"]


@pytest.mark.parametrize(
    ("code", "status"),
    [
        (grpc.StatusCode.INVALID_ARGUMENT, 400),
        (grpc.StatusCode.NOT_FOUND, 404),
        (grpc.StatusCode.RESOURCE_EXHAUSTED, 429),
        (grpc.StatusCode.UNAVAILABLE, 503),
        (grpc.StatusCode.DEADLINE_EXCEEDED, 504),
        (grpc.StatusCode.INTERNAL, 500),
    ],
)
def test_grpc_predictor_error_status_is_mapped(
    server, monkeypatch, cleanup, code, status
):
    client = _client(server, monkeypatch, GRPCFailingModel(MODEL_NAME, code))
    resp = client.post(f"/v1/models/{MODEL_NAME}:predict", json={"instances": [[1]]})
    assert resp.status_code == status
    assert resp.json()["error"] == f"{code.name}: predictor said no"
