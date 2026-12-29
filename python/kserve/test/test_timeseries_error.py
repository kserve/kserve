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

import json
from http import HTTPStatus

import pytest
from fastapi.responses import JSONResponse

from kserve.protocol.rest.timeseries.error import (
    TimeSeriesError,
    create_error_response,
    time_series_error_handler,
)


@pytest.mark.asyncio
async def test_time_series_error_handler_string_response():
    response = await time_series_error_handler(None, TimeSeriesError("bad input"))

    assert isinstance(response, JSONResponse)
    assert response.status_code == HTTPStatus.BAD_REQUEST
    payload = json.loads(response.body)
    assert payload == {
        "error": {
            "code": "400",
            "message": "bad input",
            "param": "",
            "type": "TimeSeriesError",
        }
    }


@pytest.mark.asyncio
async def test_time_series_error_handler_error_response():
    error_response = create_error_response(
        message="structured",
        status_code=HTTPStatus.UNPROCESSABLE_ENTITY,
    )
    response = await time_series_error_handler(None, TimeSeriesError(error_response))

    assert isinstance(response, JSONResponse)
    assert response.status_code == HTTPStatus.UNPROCESSABLE_ENTITY
    payload = json.loads(response.body)
    assert payload == error_response.model_dump()
    assert payload["error"]["code"] == "422"
    assert payload["error"]["message"] == "structured"
