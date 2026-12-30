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

import asyncio
import os

import pytest
import pytest_asyncio
import httpx2
import kserve
from kubernetes import client
from kserve import KServeClient, InferenceRESTClient, RESTConfig
from kserve.constants.constants import PredictorProtocol
from kserve.logging import logger, KSERVE_LOG_CONFIG

from .common.http_retry import (
    DEFAULT_RETRY_BACKOFF_FACTOR,
    DEFAULT_RETRY_STATUS_CODES,
    DEFAULT_RETRY_TOTAL,
)
from .common.namespace import (
    cleanup_isvcs,
    create_namespace,
    delete_namespace,
    get_core_api,
    provision_secrets,
    provision_serving_runtimes,
    skip_resource_deletion,
    wait_pods_terminated,
    worker_namespace_name,
)


@pytest.fixture(scope="session", autouse=True)
def configure_logger():
    KSERVE_LOG_CONFIG["loggers"]["kserve"]["propagate"] = True
    KSERVE_LOG_CONFIG["loggers"]["kserve.trace"]["propagate"] = True
    kserve.logging.configure_logging(KSERVE_LOG_CONFIG)
    logger.info("Logger configured")


@pytest.fixture(scope="session")
def event_loop():
    """Provide a dedicated loop for session-scoped async E2E fixtures."""
    loop = asyncio.get_event_loop_policy().new_event_loop()
    try:
        yield loop
    finally:
        loop.close()


class _RetryTransport(httpx2.AsyncBaseTransport):
    """Async transport that retries transient HTTP statuses and network errors."""

    def __init__(
        self,
        transport: httpx2.AsyncBaseTransport,
        *,
        total: int = DEFAULT_RETRY_TOTAL,
        backoff_factor: float = DEFAULT_RETRY_BACKOFF_FACTOR,
        allowed_methods: tuple[str, ...] = ("GET", "POST"),
        status_forcelist: frozenset[int] = frozenset(DEFAULT_RETRY_STATUS_CODES),
        retry_on_exceptions: tuple[type[BaseException], ...] = (
            httpx2.TimeoutException,
            httpx2.NetworkError,
            httpx2.RemoteProtocolError,
        ),
    ):
        self._transport = transport
        self._total = total
        self._backoff_factor = backoff_factor
        self._allowed_methods = {m.upper() for m in allowed_methods}
        self._status_forcelist = status_forcelist
        self._retry_on_exceptions = retry_on_exceptions

    async def handle_async_request(self, request: httpx2.Request) -> httpx2.Response:
        if request.method.upper() not in self._allowed_methods:
            return await self._transport.handle_async_request(request)

        attempt = 0
        while True:
            try:
                response = await self._transport.handle_async_request(request)
            except self._retry_on_exceptions:
                if attempt >= self._total:
                    raise
            else:
                if (
                    response.status_code not in self._status_forcelist
                    or attempt >= self._total
                ):
                    return response
                await response.aclose()

            await asyncio.sleep(self._backoff_factor * (2**attempt))
            attempt += 1

    async def aclose(self) -> None:
        await self._transport.aclose()


def _build_retry_transport():
    """Build an httpx2 transport with retry logic and optional CA cert verification."""
    ca_cert_path = os.environ.get("REQUESTS_CA_BUNDLE")
    verify = ca_cert_path if ca_cert_path else True
    http_transport = httpx2.AsyncHTTPTransport(verify=verify)
    return _RetryTransport(http_transport)


@pytest_asyncio.fixture(scope="session")
async def rest_v1_client():
    transport = _build_retry_transport()
    v1_client = InferenceRESTClient(
        config=RESTConfig(
            transport=transport,
            timeout=180,
            verbose=False,
            protocol=PredictorProtocol.REST_V1,
        )
    )
    yield v1_client
    await v1_client.close()


@pytest_asyncio.fixture(scope="session")
async def rest_v2_client():
    transport = _build_retry_transport()
    v2_client = InferenceRESTClient(
        config=RESTConfig(
            transport=transport,
            timeout=180,
            verbose=False,
            protocol=PredictorProtocol.REST_V2,
        )
    )
    yield v2_client
    await v2_client.close()


@pytest.fixture(scope="session")
def kserve_client():
    return KServeClient(config_file=os.environ.get("KUBECONFIG", "~/.kube/config"))


def pytest_addoption(parser):
    parser.addoption(
        "--network-layer",
        default="istio",
        type=str,
        help="Network layer to used for testing. Default is istio. Allowed values are istio, istio-ingress, envoy-gatewayapi, istio-gatewayapi, openshift-route, gateway-api",
    )


@pytest.fixture(scope="session")
def network_layer(request):
    return request.config.getoption("--network-layer")


@pytest.fixture(scope="session")
def _e2e_worker_id(request):
    workerinput = getattr(request.config, "workerinput", None)
    if workerinput:
        return workerinput["workerid"]
    return "master"


@pytest.fixture(scope="session")
def test_namespace_session(_e2e_worker_id):
    """One namespace per xdist worker. Per-test namespaces starve Knative/Istio ingress."""
    core_v1 = get_core_api()
    ns_name = worker_namespace_name(_e2e_worker_id)

    try:
        create_namespace(core_v1, ns_name)
        provision_secrets(core_v1, ns_name)
        provision_serving_runtimes(client.CustomObjectsApi(), ns_name)
        yield ns_name
    finally:
        if skip_resource_deletion():
            logger.info("Preserving namespace %s", ns_name)
        else:
            delete_namespace(core_v1, ns_name)


@pytest.fixture(scope="function")
def test_namespace(test_namespace_session):
    """Reuse the worker namespace; delete ISVCs and wait for pods after each test."""
    yield test_namespace_session
    if not skip_resource_deletion():
        cleanup_isvcs(test_namespace_session)
        wait_pods_terminated(get_core_api(), test_namespace_session)
