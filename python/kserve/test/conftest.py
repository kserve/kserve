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
from typing import Any, Callable, Generator, Optional, Union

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
        response_factory: Optional[Callable[[], httpx2.Response]] = None,
        exception: Optional[Exception] = None,
        is_reusable: bool = False,
    ):
        self.url = url
        self.method = method.upper() if method is not None else None
        self.response_factory = response_factory
        self.exception = exception
        self.is_reusable = is_reusable
        self.matched = False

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
        is_reusable: bool = False,
    ) -> None:
        def _build_response() -> httpx2.Response:
            return httpx2.Response(
                status_code=status_code,
                json=json,
                content=content,
                headers=headers,
            )

        self._entries.append(
            _MockEntry(
                url=url,
                method=method,
                response_factory=_build_response,
                is_reusable=is_reusable,
            )
        )

    def add_exception(
        self,
        exception: Exception,
        url: Optional[Union[str, re.Pattern]] = None,
        method: Optional[str] = None,
        is_reusable: bool = False,
    ) -> None:
        self._entries.append(
            _MockEntry(
                url=url,
                method=method,
                exception=exception,
                is_reusable=is_reusable,
            )
        )

    def get_requests(self) -> list[httpx2.Request]:
        return list(self._requests)

    def get_request(self) -> Optional[httpx2.Request]:
        if len(self._requests) == 1:
            return self._requests[0]
        if not self._requests:
            return None
        raise AssertionError(f"Expected at most 1 request, got {len(self._requests)}")

    def _match(self, request: httpx2.Request) -> Optional[_MockEntry]:
        for idx, entry in enumerate(self._entries):
            if entry.matches(request):
                entry.matched = True
                self._requests.append(request)
                if entry.is_reusable:
                    return entry
                return self._entries.pop(idx)
        return None

    def _assert_all_matched(self) -> None:
        unmatched = [
            f"{entry.method or 'ANY'} {entry.url.pattern if isinstance(entry.url, re.Pattern) else (entry.url or '*')}"
            for entry in self._entries
            if not entry.matched
        ]
        if unmatched:
            raise AssertionError(f"Unused httpx2_mock entries: {', '.join(unmatched)}")


@pytest.fixture
def httpx2_mock(
    monkeypatch: pytest.MonkeyPatch,
) -> Generator[HTTPXMock, None, None]:
    mock = HTTPXMock()

    def _resolve(request: httpx2.Request) -> httpx2.Response:
        entry = mock._match(request)
        if entry is None:
            raise AssertionError(
                f"Unexpected {request.method} request to {request.url}"
            )
        if entry.exception is not None:
            raise entry.exception
        assert entry.response_factory is not None
        return entry.response_factory()

    def mocked_handle_request(
        transport: httpx2.HTTPTransport, request: httpx2.Request
    ) -> httpx2.Response:
        return _resolve(request)

    async def mocked_handle_async_request(
        transport: httpx2.AsyncHTTPTransport, request: httpx2.Request
    ) -> httpx2.Response:
        return _resolve(request)

    monkeypatch.setattr(httpx2.HTTPTransport, "handle_request", mocked_handle_request)
    monkeypatch.setattr(
        httpx2.AsyncHTTPTransport,
        "handle_async_request",
        mocked_handle_async_request,
    )
    yield mock
    mock._assert_all_matched()
