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

import pytest
import pytest_asyncio
from kserve.utils.inference_client_factory import InferenceClientFactory
from kserve.inference_client import (
    InferenceRESTClient,
    RESTConfig,
)

pytestmark = pytest.mark.asyncio


@pytest_asyncio.fixture
async def factory():
    factory = InferenceClientFactory()
    factory._grpc_client = None
    factory._rest_v1_client = None
    factory._rest_v2_client = None
    yield factory
    try:
        await factory.close()
    except Exception:
        pass
    finally:
        factory._grpc_client = None
        factory._rest_v1_client = None
        factory._rest_v2_client = None


async def test_get_rest_client_v1(factory):
    config = RESTConfig(protocol="v1")
    client = factory.get_rest_client(config)
    assert client._config.protocol == "v1"
    assert factory._rest_v1_client is client


async def test_get_rest_cleint_v1_config_none(factory):
    client = factory.get_rest_client()
    assert isinstance(client, InferenceRESTClient)
    assert client._config.protocol == "v1"
    assert factory._rest_v1_client is client


async def test_get_rest_client_v2(factory):
    config = RESTConfig(protocol="v2")
    client = factory.get_rest_client(config)
    assert isinstance(client, InferenceRESTClient)
    assert client._config.protocol == "v2"
    assert factory._rest_v2_client is client


async def test_get_rest_client_v1_cached(factory):
    config = RESTConfig(protocol="v1")
    client1 = factory.get_rest_client(config)
    client2 = factory.get_rest_client(config)
    assert client1._config.protocol == "v1"
    assert client1 is client2


async def test_get_rest_client_v2_cached(factory):
    config = RESTConfig(protocol="v2")
    client1 = factory.get_rest_client(config)
    client2 = factory.get_rest_client(config)
    assert client1._config.protocol == "v2"
    assert client1 is client2


async def test_close_clears_cached_clients(factory):
    factory.get_grpc_client("localhost:9000")
    factory.get_rest_client(RESTConfig(protocol="v1"))
    factory.get_rest_client(RESTConfig(protocol="v2"))

    await factory.close()

    assert factory._grpc_client is None
    assert factory._rest_v1_client is None
    assert factory._rest_v2_client is None


async def test_clients_after_close_are_fresh_and_open(factory):
    old_grpc = factory.get_grpc_client("localhost:9000")
    old_rest = factory.get_rest_client(RESTConfig(protocol="v1"))
    await factory.close()

    new_grpc = factory.get_grpc_client("localhost:9000")
    new_rest = factory.get_rest_client(RESTConfig(protocol="v1"))

    assert new_grpc is not old_grpc
    assert new_rest is not old_rest
    assert old_grpc._channel.get_state(try_to_connect=False).name == "SHUTDOWN"
    assert old_rest._client.is_closed
    assert not new_rest._client.is_closed
    assert new_grpc._channel.get_state(try_to_connect=False).name != "SHUTDOWN"


async def test_close_is_idempotent(factory):
    factory.get_grpc_client("localhost:9000")
    factory.get_rest_client(RESTConfig(protocol="v1"))
    factory.get_rest_client(RESTConfig(protocol="v2"))

    await factory.close()
    await factory.close()

    assert factory._grpc_client is None
    assert factory._rest_v1_client is None
    assert factory._rest_v2_client is None


async def test_close_closes_remaining_clients_when_one_close_raises(factory):
    from unittest.mock import AsyncMock

    grpc_client = factory.get_grpc_client("localhost:9000")
    rest_v1_client = factory.get_rest_client(RESTConfig(protocol="v1"))
    rest_v2_client = factory.get_rest_client(RESTConfig(protocol="v2"))
    original_grpc_close = grpc_client.close
    grpc_client.close = AsyncMock(side_effect=RuntimeError("grpc close failed"))

    try:
        with pytest.raises(RuntimeError, match="grpc close failed"):
            await factory.close()

        assert rest_v1_client._client.is_closed
        assert rest_v2_client._client.is_closed
        assert factory._grpc_client is None
        assert factory._rest_v1_client is None
        assert factory._rest_v2_client is None
    finally:
        await original_grpc_close()
