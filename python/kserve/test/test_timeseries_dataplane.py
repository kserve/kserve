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

import pytest
from fastapi import Request, Response
from starlette.datastructures import Headers

from kserve.model import BaseKServeModel
from kserve.model_repository import ModelRepository
from kserve.protocol.rest.timeseries.dataplane import TimeSeriesDataPlane
from kserve.protocol.rest.timeseries.types import (
    ErrorResponse,
    ForecastOptions,
    ForecastRequest,
    Frequency,
    TimeSeriesInput,
    TimeSeriesType,
)


class HuggingFaceTimeSeriesModel(BaseKServeModel):
    def __init__(self, name: str):
        super().__init__(name)
        self.ready = True


class DummyNonTimeSeriesModel(BaseKServeModel):
    def __init__(self, name: str):
        super().__init__(name)
        self.ready = True


@pytest.mark.asyncio
async def test_forecast_non_timeseries_model_returns_501_error_response():
    registry = ModelRepository()
    non_ts_model = DummyNonTimeSeriesModel("non-ts-model")
    registry.update(non_ts_model)
    dataplane = TimeSeriesDataPlane(model_registry=registry)

    request_body = ForecastRequest(
        model="non-ts-model",
        inputs=[
            TimeSeriesInput(
                type=TimeSeriesType.UNIVARIATE,
                name="series-1",
                series=[1.0, 2.0, 3.0],
                frequency=Frequency.DAY,
            )
        ],
        options=ForecastOptions(horizon=2),
    )
    raw_request = Request({"type": "http", "headers": []})

    result = await dataplane.forecast(
        request_body=request_body,
        raw_request=raw_request,
        headers=Headers({}),
        response=Response(),
    )

    assert isinstance(result, ErrorResponse)
    assert result.error.code == "501"
    assert result.error.type == "not_implemented"
    assert "non-ts-model" in result.error.message


@pytest.mark.asyncio
async def test_models_returns_huggingface_timeseries_models_only():
    registry = ModelRepository()
    ts_model = HuggingFaceTimeSeriesModel("ts-model")
    other_model = DummyNonTimeSeriesModel("other-model")
    registry.update(ts_model)
    registry.update(other_model)
    dataplane = TimeSeriesDataPlane(model_registry=registry)

    models = await dataplane.models()

    assert models == [ts_model]
