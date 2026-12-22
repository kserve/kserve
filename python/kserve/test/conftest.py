# Copyright 2024 The KServe Authors.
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

import re
from typing import Any, Callable, Optional, Union

import httpx2
import pytest

from kserve import ModelServer, ModelRepository
from kserve.protocol.rest.server import RESTServer
from kserve.constants.constants import FASTAPI_APP_IMPORT_STRING


@pytest.fixture(scope="session")
def server():
    server = ModelServer(registered_models=ModelRepository())
    rest_server = RESTServer(
        FASTAPI_APP_IMPORT_STRING,
        server.dataplane,
        server.model_repository_extension,
        http_port=8080,
    )
    rest_server.create_application()
    yield server


class _MockEntry:
    def __init__(
        self,
        url: Optional[Union[str, re.Pattern]] = None,
        method: Optional[str] = None,
        response: Optional[httpx2.Response] = None,
        exception: Optional[Exception] = None,
    ):
        self.url = url
        self.method = method.upper() if method is not None else None
        self.response = response
        self.exception = exception

    def matches(self, request: httpx2.Request) -> bool:
        if self.method is not None and request.method.upper() != self.method:
            return False
        if self.url is not None:
            request_url = str(request.url)
            if isinstance(self.url, re.Pattern):
                if not self.url.match(request_url):
                    return False
            elif request_url != self.url:
                return False
        return True


class HTTPXMock:
    """Minimal in-repo replacement for pytest-httpx/httpx2-pytest."""

    def __init__(self) -> None:
        self._entries: list[_MockEntry] = []
        self._requests: list[httpx2.Request] = []

    def add_response(
        self,
        url: Optional[Union[str, re.Pattern]] = None,
        method: Optional[str] = None,
        status_code: int = 200,
        json: Any = None,
        content: Any = None,
        headers: Optional[dict[str, str]] = None,
    ) -> None:
        response = httpx2.Response(
            status_code=status_code,
            json=json,
            content=content,
            headers=headers,
        )
        self._entries.append(_MockEntry(url=url, method=method, response=response))

    def add_exception(
        self,
        exception: Exception,
        url: Optional[Union[str, re.Pattern]] = None,
        method: Optional[str] = None,
    ) -> None:
        self._entries.append(_MockEntry(url=url, method=method, exception=exception))

    def get_requests(self) -> list[httpx2.Request]:
        return list(self._requests)

    def get_request(self) -> Optional[httpx2.Request]:
        if len(self._requests) == 1:
            return self._requests[0]
        if not self._requests:
            return None
        raise AssertionError(
            f"Expected at most 1 request, got {len(self._requests)}"
        )

    def _match(self, request: httpx2.Request) -> Optional[_MockEntry]:
        for idx, entry in enumerate(self._entries):
            if entry.matches(request):
                self._requests.append(request)
                return self._entries.pop(idx)
        return None


@pytest.fixture
def httpx2_mock(monkeypatch: pytest.MonkeyPatch) -> HTTPXMock:
    mock = HTTPXMock()
    real_handle_request = httpx2.HTTPTransport.handle_request
    real_handle_async_request = httpx2.AsyncHTTPTransport.handle_async_request

    def _handle(
        transport: httpx2.HTTPTransport,
        request: httpx2.Request,
        fallback: Callable[..., httpx2.Response],
    ) -> httpx2.Response:
        entry = mock._match(request)
        if entry is None:
            return fallback(transport, request)
        if entry.exception is not None:
            raise entry.exception
        assert entry.response is not None
        return entry.response

    def mocked_handle_request(
        transport: httpx2.HTTPTransport, request: httpx2.Request
    ) -> httpx2.Response:
        return _handle(transport, request, real_handle_request)

    async def mocked_handle_async_request(
        transport: httpx2.AsyncHTTPTransport, request: httpx2.Request
    ) -> httpx2.Response:
        entry = mock._match(request)
        if entry is None:
            return await real_handle_async_request(transport, request)
        if entry.exception is not None:
            raise entry.exception
        assert entry.response is not None
        return entry.response

    monkeypatch.setattr(httpx2.HTTPTransport, "handle_request", mocked_handle_request)
    monkeypatch.setattr(
        httpx2.AsyncHTTPTransport,
        "handle_async_request",
        mocked_handle_async_request,
    )
    return mock
