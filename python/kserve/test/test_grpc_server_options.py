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
import socket

import grpc
import pytest

from kserve import ModelServer
from kserve.protocol.grpc import grpc_predict_v2_pb2, grpc_predict_v2_pb2_grpc
from kserve.protocol.grpc.server import GRPCServer


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


async def _wait_until_live(stub, timeout: float = 10):
    deadline = asyncio.get_running_loop().time() + timeout
    while True:
        try:
            return await stub.ServerLive(
                grpc_predict_v2_pb2.ServerLiveRequest(), timeout=1
            )
        except grpc.aio.AioRpcError:
            if asyncio.get_running_loop().time() >= deadline:
                raise
            await asyncio.sleep(0.05)


@pytest.mark.asyncio
async def test_grpc_server_starts_without_message_length_limits():
    """Direct callers that pass no message length limits get the same defaults
    as the ModelServer CLI instead of crashing on a None server option."""
    model_server = ModelServer()
    port = _free_port()
    server = GRPCServer(
        port,
        model_server.dataplane,
        model_server.model_repository_extension,
        kwargs={},
        grace_period=0,
    )
    task = asyncio.create_task(server.start(1))
    channel = grpc.aio.insecure_channel(f"127.0.0.1:{port}")
    try:
        response = await _wait_until_live(
            grpc_predict_v2_pb2_grpc.GRPCInferenceServiceStub(channel)
        )
        assert response.live
    finally:
        await channel.close()
        await server.stop()
        await task
