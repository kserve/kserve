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
import signal
import subprocess
import sys
import threading
from concurrent.futures import ThreadPoolExecutor
from unittest.mock import AsyncMock, Mock

import numpy as np
import pytest
from kserve import Model, ModelRepository, ModelServer, model_server
from kserve.protocol.grpc.server import GRPCServer
from kserve.protocol.rest.server import RESTServer
from kserve.utils import utils

UNKNOWN_MODEL_TYPE_ERR_MESSAGE = "Unknown model collection type"


def test_model_server_json_response_without_orjson(monkeypatch):
    monkeypatch.setattr("fastapi.responses.orjson", None, raising=False)
    response = model_server.app.router.default_response_class(
        content={
            1: np.array([2, 3], dtype=np.int32),
            2: np.array([0.1], dtype=np.float32),
        }
    )

    assert response.headers["content-type"] == "application/json"
    assert response.body == b'{"1":[2,3],"2":[0.1]}'


def test_model_server_start_no_models():
    server = ModelServer()

    with pytest.raises(RuntimeError) as exc:
        server.start(models=None)

    assert exc.value.args[0] == UNKNOWN_MODEL_TYPE_ERR_MESSAGE


@pytest.mark.parametrize("configured_workers", [1, 2, None])
def test_start_configures_executor_on_serving_loop(monkeypatch, configured_workers):
    monkeypatch.delenv("ASYNC_MODEL_WORKERS", raising=False)
    monkeypatch.setattr(Model, "_shared_executor", None)
    monkeypatch.setattr(Model, "_max_workers", None)
    monkeypatch.setattr(model_server.utils, "cpu_count", lambda: 0)
    expected_workers = configured_workers if configured_workers is not None else 4
    count = expected_workers + 1
    release = threading.Event()
    submitted = []
    state_lock = threading.Lock()
    active = peak = 0
    serving_loop = None
    started = None
    all_submitted = None
    original_submit = ThreadPoolExecutor.submit

    class BlockingModel(Model):
        def predict(self, payload, headers=None):
            nonlocal active, peak
            with state_lock:
                active += 1
                peak = max(peak, active)
                if active >= expected_workers:
                    serving_loop.call_soon_threadsafe(started.set)
            try:
                if not release.wait(timeout=5):
                    raise TimeoutError("prediction was never released")
                return payload
            finally:
                with state_lock:
                    active -= 1

    def submit(executor, fn, *args, **kwargs):
        future = original_submit(executor, fn, *args, **kwargs)
        submitted.append(future)
        if len(submitted) == count:
            all_submitted.set()
        return future

    model = BlockingModel("blocking", offload_sync_predict=True)
    model.ready = True
    previous_config = model_server.kserve_context.get_predictor_config()
    server = ModelServer(max_asyncio_workers=configured_workers, enable_grpc=False)
    handler = Mock()
    server.register_exception_handler(handler)
    monkeypatch.setattr(server, "register_signal_handler", Mock())

    async def serve():
        nonlocal serving_loop, started, all_submitted
        serving_loop = asyncio.get_running_loop()
        started, all_submitted = asyncio.Event(), asyncio.Event()
        tasks = [asyncio.create_task(model({"value": i})) for i in range(count)]
        try:
            await asyncio.wait_for(all_submitted.wait(), timeout=2)
            await asyncio.wait_for(started.wait(), timeout=2)
            assert sum(future.running() for future in submitted) == expected_workers
            assert serving_loop.get_exception_handler() is handler
        finally:
            release.set()
            results = await asyncio.wait_for(asyncio.gather(*tasks), timeout=5)
        assert [result[0] for result in results] == [{"value": i} for i in range(count)]

    monkeypatch.setattr(ThreadPoolExecutor, "submit", submit)
    monkeypatch.setattr(
        model_server, "RESTServer", Mock(return_value=Mock(start=serve))
    )
    # start() must configure asyncio.run's loop, not this pre-existing one.
    previous_loop = asyncio.new_event_loop()
    asyncio.set_event_loop(previous_loop)
    try:
        server.start([model])
        assert serving_loop is not previous_loop
        assert peak <= expected_workers
        assert Model._shared_executor is None
    finally:
        release.set()
        previous_loop.run_until_complete(previous_loop.shutdown_default_executor())
        previous_loop.close()
        asyncio.set_event_loop(None)
        model_server.kserve_context.set_predictor_config(previous_config)


def test_model_server_ssl_switches_to_https_port():
    server = ModelServer(
        ssl_certfile="/etc/tls/private/tls.crt",
        ssl_keyfile="/etc/tls/private/tls.key",
    )
    assert server.http_port == 8443


def test_model_server_ssl_keeps_explicit_port():
    server = ModelServer(
        http_port=9000,
        ssl_certfile="/etc/tls/private/tls.crt",
        ssl_keyfile="/etc/tls/private/tls.key",
    )
    assert server.http_port == 9000


def test_model_server_ssl_keeps_explicit_default_http_port():
    server = ModelServer(
        http_port=8080,
        ssl_certfile="/etc/tls/private/tls.crt",
        ssl_keyfile="/etc/tls/private/tls.key",
    )
    assert server.http_port == 8080


def test_model_server_no_ssl_keeps_default_port():
    server = ModelServer()
    assert server.http_port == 8080


@pytest.mark.parametrize(
    "ssl_certfile,ssl_keyfile",
    [
        ("/etc/tls/private/tls.crt", None),
        (None, "/etc/tls/private/tls.key"),
    ],
)
def test_model_server_rejects_partial_ssl_configuration(ssl_certfile, ssl_keyfile):
    with pytest.raises(
        ValueError, match="ssl_certfile and ssl_keyfile must be configured together"
    ):
        ModelServer(ssl_certfile=ssl_certfile, ssl_keyfile=ssl_keyfile)


class _RecordingModel(Model):
    def __init__(self, name, events):
        super().__init__(name)
        self.events = events
        self.ready = True

    def stop(self):
        self.events.append("model stopped")
        super().stop()


class _DrainingServer:
    def __init__(self, events, drain):
        self.events = events
        self.drain = drain

    async def stop(self, sig):
        self.events.append("drain started")
        await self.drain.wait()
        self.events.append("drain finished")


async def _wait_until(predicate):
    for _ in range(50):
        if predicate():
            return
        await asyncio.sleep(0.01)


@pytest.mark.asyncio
@pytest.mark.parametrize("server_attr", ["_rest_multiprocess_server", "_grpc_server"])
async def test_model_server_stop_unloads_models_after_drain(server_attr):
    events = []
    drain = asyncio.Event()
    server = ModelServer(registered_models=ModelRepository())
    server.register_model(_RecordingModel("test-model", events))
    setattr(server, server_attr, _DrainingServer(events, drain))

    server.stop(signal.SIGTERM)
    await asyncio.sleep(0.1)
    # In-flight requests may still use the model while the server drains.
    assert events == ["drain started"]

    drain.set()
    await _wait_until(lambda: "model stopped" in events)
    assert events == ["drain started", "drain finished", "model stopped"]


@pytest.mark.asyncio
async def test_model_server_stop_unloads_models_when_server_stop_fails():
    events = []

    class FailingGRPCServer:
        async def stop(self, sig):
            raise RuntimeError("grpc stop failed")

    server = ModelServer(registered_models=ModelRepository())
    server.register_model(_RecordingModel("test-model", events))
    server._grpc_server = FailingGRPCServer()

    server.stop(signal.SIGTERM)
    await _wait_until(lambda: "model stopped" in events)
    assert events == ["model stopped"]


def test_parser_grace_period_default():
    parsed = model_server.parser.parse_args([])
    assert parsed.grace_period == 30


@pytest.mark.parametrize("raw_value,expected", [("0", 0), ("1", 1), ("60", 60)])
def test_non_negative_int_accepts_valid_strings(raw_value, expected):
    assert utils.non_negative_int(raw_value) == expected


@pytest.mark.parametrize("raw_value", ["-1", "-30", "1.5", "abc", "", None, True, 1.5])
def test_non_negative_int_rejects_invalid_values(raw_value):
    with pytest.raises(ValueError):
        utils.non_negative_int(raw_value)


@pytest.mark.parametrize("raw_value,expected", [("0", 0), ("1", 1), ("60", 60)])
def test_parser_grace_period_accepts_non_negative_int(raw_value, expected):
    parsed = model_server.parser.parse_args(["--grace_period", raw_value])
    assert parsed.grace_period == expected


@pytest.mark.parametrize("raw_value", ["-1", "-30", "1.5", "abc", ""])
def test_parser_grace_period_rejects_invalid_values(raw_value, capsys):
    with pytest.raises(SystemExit) as exc:
        model_server.parser.parse_args(["--grace_period", raw_value])
    assert exc.value.code == 2
    assert "argument --grace_period:" in capsys.readouterr().err


@pytest.mark.parametrize("grace_period", [0, 30, 60])
def test_model_server_accepts_non_negative_grace_period(grace_period):
    server = ModelServer(grace_period=grace_period)
    assert server.grace_period == grace_period


def test_model_server_default_grace_period():
    server = ModelServer()
    assert server.grace_period == 30


@pytest.mark.parametrize("invalid", [-1, -30, 1.5, "30", None, True, False])
def test_model_server_rejects_invalid_grace_period(invalid):
    with pytest.raises(ValueError, match="grace_period must be a non-negative integer"):
        ModelServer(grace_period=invalid)


def test_cli_grace_period_sets_model_server_default_and_preserves_explicit_override():
    script = (
        "from kserve import ModelServer; "
        "assert ModelServer().grace_period == 60; "
        "assert ModelServer(grace_period=15).grace_period == 15"
    )
    # -P prevents python/ (CI's cwd) from shadowing the installed kserve package.
    result = subprocess.run(
        [sys.executable, "-P", "-c", script, "--grace_period", "60"],
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr


def test_cli_negative_grace_period_fails_on_import():
    result = subprocess.run(
        [sys.executable, "-P", "-c", "import kserve", "--grace_period", "-1"],
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 2
    assert "--grace_period" in result.stderr


@pytest.mark.parametrize("workers", [1, 2])
@pytest.mark.parametrize("grace_period", [0, 60])
def test_model_server_start_passes_grace_period_to_http_and_grpc(
    monkeypatch, workers, grace_period
):
    captured = {}

    class _DummyServer:
        def __init__(self, key):
            self.key = key

        def __call__(self, *args, **kwargs):
            captured[self.key] = kwargs["grace_period"]
            return Mock(start=Mock(return_value=None))

    http_attr = "RESTServerMultiProcess" if workers > 1 else "RESTServer"
    monkeypatch.setattr(model_server, http_attr, _DummyServer("http"))
    monkeypatch.setattr(model_server, "GRPCServer", _DummyServer("grpc"))
    monkeypatch.setattr(model_server.asyncio, "run", lambda coro: coro.close())

    model = Model("test-model")
    model.ready = True
    server = ModelServer(
        workers=workers,
        grace_period=grace_period,
        enable_grpc=True,
        registered_models=ModelRepository(),
    )
    monkeypatch.setattr(server, "register_signal_handler", Mock())

    server.start([model])

    assert captured == {"http": grace_period, "grpc": grace_period}


@pytest.mark.asyncio
@pytest.mark.parametrize("grace_period", [0, 60])
async def test_grace_period_reaches_uvicorn_and_grpc_stop(monkeypatch, grace_period):
    monkeypatch.setattr(RESTServer, "create_application", lambda self: None)
    rest = RESTServer(
        app="dummy:app",
        data_plane=Mock(),
        model_repository_extension=Mock(),
        http_port=8080,
        grace_period=grace_period,
    )
    assert rest.config.timeout_graceful_shutdown == grace_period

    grpc_server = GRPCServer(
        port=8081,
        data_plane=Mock(),
        model_repository_extension=Mock(),
        kwargs={},
        grace_period=grace_period,
    )
    underlying = Mock(stop=AsyncMock())
    grpc_server._server = underlying
    await grpc_server.stop()
    underlying.stop.assert_awaited_once_with(grace=grace_period)
