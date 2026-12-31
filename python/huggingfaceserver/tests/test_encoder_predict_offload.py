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
import threading
from types import SimpleNamespace

import pytest
import torch
from transformers import BatchEncoding, PretrainedConfig

from kserve import context as kserve_context

from huggingfaceserver import encoder_model as encoder_model_mod
from huggingfaceserver.encoder_model import HuggingfaceEncoderModel
from huggingfaceserver.task import MLTask


class _StubModel:
    def __init__(self, fn):
        self._fn = fn

    def __call__(self, **kwargs):
        return self._fn(**kwargs)


def _make_encoder(task: MLTask, fn) -> HuggingfaceEncoderModel:
    arch = (
        "BertModel"
        if task == MLTask.text_embedding
        else "BertForSequenceClassification"
    )
    model = HuggingfaceEncoderModel(
        model_name="test-encoder",
        model_id_or_path="unused",
        model_config=PretrainedConfig(architectures=[arch]),
        task=task,
    )
    model._device = torch.device("cpu")
    model._model = _StubModel(fn)
    return model


@pytest.mark.asyncio
async def test_predict_does_not_block_event_loop_and_runs_without_grad():
    entered = threading.Event()
    release = threading.Event()
    observed = {}

    def _forward(**kwargs):
        observed["thread_id"] = threading.get_ident()
        observed["grad_enabled"] = torch.is_grad_enabled()
        entered.set()
        assert release.wait(timeout=5.0)
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward)
    try:
        batch = BatchEncoding({"input_ids": torch.tensor([[1, 2, 3]])})
        predict_task = asyncio.create_task(encoder.predict(batch, {}))
        await asyncio.to_thread(entered.wait, 5.0)
        assert entered.is_set()

        # Simulate a concurrent liveness probe on the event loop while forward is blocked.
        async def _liveness():
            await asyncio.sleep(0)
            return {"status": "alive"}

        assert await asyncio.wait_for(_liveness(), timeout=1.0) == {"status": "alive"}
        assert not predict_task.done()

        release.set()
        out = await asyncio.wait_for(predict_task, timeout=5.0)
        assert torch.equal(out, torch.tensor([[1.0, 2.0, 3.0]]))
        assert observed["thread_id"] != threading.get_ident()
        assert observed["grad_enabled"] is False
    finally:
        release.set()
        encoder.stop()


@pytest.mark.asyncio
async def test_predict_serializes_concurrent_calls_on_single_worker():
    lock = threading.Lock()
    in_flight = 0
    max_in_flight = 0
    thread_ids = set()
    first_entered = threading.Event()
    release_first = threading.Event()

    def _forward(**kwargs):
        nonlocal in_flight, max_in_flight
        with lock:
            in_flight += 1
            max_in_flight = max(max_in_flight, in_flight)
            thread_ids.add(threading.get_ident())
            call_id = int(kwargs["input_ids"].item())
        try:
            if call_id == 0:
                first_entered.set()
                assert release_first.wait(timeout=5.0)
            return SimpleNamespace(logits=kwargs["input_ids"].float())
        finally:
            with lock:
                in_flight -= 1

    encoder = _make_encoder(MLTask.sequence_classification, _forward)
    try:
        t0 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[0]])}), {})
        )
        await asyncio.to_thread(first_entered.wait, 5.0)
        assert first_entered.is_set()
        t1 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[1]])}), {})
        )
        t2 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[2]])}), {})
        )
        await asyncio.sleep(0)
        release_first.set()
        results = await asyncio.wait_for(asyncio.gather(t0, t1, t2), timeout=5.0)
        assert [int(r.item()) for r in results] == [0, 1, 2]
        assert max_in_flight == 1
        assert len(thread_ids) == 1
        assert next(iter(thread_ids)) != threading.get_ident()
    finally:
        release_first.set()
        encoder.stop()


@pytest.mark.asyncio
async def test_predict_error_keeps_worker_alive_and_stop_allows_restart():
    calls = []

    def _forward(**kwargs):
        val = int(kwargs["input_ids"].item())
        calls.append(val)
        if val == 0:
            raise RuntimeError("boom")
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward)
    try:
        # Pre-existing `raise OpenAIError from e` in _predict_local raises TypeError
        # because OpenAIError requires `response`; verify it propagates without killing the worker.
        with pytest.raises(TypeError, match="response") as exc_info:
            await encoder.predict(BatchEncoding({"input_ids": torch.tensor([[0]])}), {})
        assert isinstance(exc_info.value.__context__, RuntimeError)

        out = await encoder.predict(
            BatchEncoding({"input_ids": torch.tensor([[1]])}), {}
        )
        assert int(out.item()) == 1

        encoder.stop()
        assert encoder._worker_thread is None
        assert encoder._request_queue is None

        out_after_restart = await encoder.predict(
            BatchEncoding({"input_ids": torch.tensor([[2]])}), {}
        )
        assert int(out_after_restart.item()) == 2
        assert calls == [0, 1, 2]
    finally:
        encoder.stop()


@pytest.mark.asyncio
async def test_predict_skips_cancelled_queued_request():
    first_entered = threading.Event()
    release_first = threading.Event()
    calls = []

    def _forward(**kwargs):
        val = int(kwargs["input_ids"].item())
        calls.append(val)
        if val == 0:
            first_entered.set()
            assert release_first.wait(timeout=5.0)
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward)
    try:
        t0 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[0]])}), {})
        )
        await asyncio.to_thread(first_entered.wait, 5.0)
        assert first_entered.is_set()
        t1 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[1]])}), {})
        )
        t2 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[2]])}), {})
        )
        await asyncio.sleep(0)
        t1.cancel()
        with pytest.raises(asyncio.CancelledError):
            await t1
        release_first.set()
        r0, r2 = await asyncio.wait_for(asyncio.gather(t0, t2), timeout=5.0)
        assert int(r0.item()) == 0
        assert int(r2.item()) == 2
        assert calls == [0, 2]
    finally:
        release_first.set()
        encoder.stop()


@pytest.mark.asyncio
async def test_predict_with_predictor_host_skips_worker_thread(monkeypatch):
    def _fail_if_called(**kwargs):
        raise AssertionError(
            "local model should not be called when predictor_host is set"
        )

    encoder = _make_encoder(MLTask.text_embedding, _fail_if_called)
    monkeypatch.setattr(
        kserve_context,
        "get_predictor_config",
        lambda: SimpleNamespace(predictor_host="http://triton:8000"),
    )

    async def _fake_super_predict(self, input_batch, context):
        return SimpleNamespace(outputs="remote")

    monkeypatch.setattr("kserve.Model.predict", _fake_super_predict)
    try:
        res = await encoder.predict(
            BatchEncoding({"input_ids": torch.tensor([[1]])}), {}
        )
        assert res.outputs == "remote"
        assert encoder._worker_thread is None
    finally:
        encoder.stop()


class _CustomBaseError(BaseException):
    pass


@pytest.mark.asyncio
async def test_predict_base_exception_keeps_worker_alive():
    calls = []

    def _forward(**kwargs):
        val = int(kwargs["input_ids"].item())
        calls.append(val)
        if val == 0:
            raise _CustomBaseError("fatal")
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward)
    try:
        with pytest.raises(_CustomBaseError, match="fatal"):
            await encoder.predict(BatchEncoding({"input_ids": torch.tensor([[0]])}), {})
        out = await encoder.predict(
            BatchEncoding({"input_ids": torch.tensor([[1]])}), {}
        )
        assert int(out.item()) == 1
        assert calls == [0, 1]
    finally:
        encoder.stop()


@pytest.mark.asyncio
async def test_stop_is_idempotent_and_drains_queued_requests():
    first_entered = threading.Event()
    release_first = threading.Event()

    def _forward(**kwargs):
        if int(kwargs["input_ids"].item()) == 0:
            first_entered.set()
            assert release_first.wait(timeout=5.0)
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward)
    # Stopping before any worker starts must be a safe no-op.
    encoder.stop()
    encoder.stop()
    try:
        t0 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[0]])}), {})
        )
        await asyncio.to_thread(first_entered.wait, 5.0)
        assert first_entered.is_set()
        t1 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[1]])}), {})
        )
        await asyncio.sleep(0)

        stop_task = asyncio.create_task(asyncio.to_thread(encoder.stop))
        await asyncio.sleep(0.02)
        release_first.set()
        r0, r1 = await asyncio.wait_for(asyncio.gather(t0, t1), timeout=5.0)
        await asyncio.wait_for(stop_task, timeout=5.0)
        encoder.stop()
        assert int(r0.item()) == 0
        assert int(r1.item()) == 1
        assert encoder._worker_thread is None
        assert encoder.ready is False
    finally:
        release_first.set()
        encoder.stop()


@pytest.mark.asyncio
async def test_stop_and_concurrent_restart_serialize_model_calls():
    lock = threading.Lock()
    in_flight = 0
    max_in_flight = 0
    first_entered = threading.Event()
    release_first = threading.Event()
    stop_started = threading.Event()

    def _forward(**kwargs):
        nonlocal in_flight, max_in_flight
        with lock:
            in_flight += 1
            max_in_flight = max(max_in_flight, in_flight)
            val = int(kwargs["input_ids"].item())
        try:
            if val == 0:
                first_entered.set()
                assert release_first.wait(timeout=5.0)
            return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())
        finally:
            with lock:
                in_flight -= 1

    encoder = _make_encoder(MLTask.text_embedding, _forward)
    encoder.ready = True
    try:
        t0 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[0]])}), {})
        )
        await asyncio.to_thread(first_entered.wait, 5.0)
        assert first_entered.is_set()

        def _stop():
            stop_started.set()
            encoder.stop()

        stop_thread = threading.Thread(target=_stop)
        stop_thread.start()
        await asyncio.to_thread(stop_started.wait, 5.0)
        # Wait until stop() has cleared the old worker slot before starting a new request.
        for _ in range(100):
            if encoder._worker_thread is None:
                break
            await asyncio.sleep(0.005)
        assert encoder._worker_thread is None

        t1 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[1]])}), {})
        )
        await asyncio.sleep(0)
        encoder.ready = True
        release_first.set()
        r0, r1 = await asyncio.wait_for(asyncio.gather(t0, t1), timeout=5.0)
        await asyncio.to_thread(stop_thread.join, 5.0)
        assert int(r0.item()) == 0
        assert int(r1.item()) == 1
        assert max_in_flight == 1
        assert encoder.ready is True
    finally:
        release_first.set()
        encoder.stop()


@pytest.mark.asyncio
async def test_worker_start_failure_leaves_clean_state(monkeypatch):
    def _boom(self):
        raise RuntimeError("thread limit")

    monkeypatch.setattr(encoder_model_mod.Thread, "start", _boom)
    encoder = _make_encoder(
        MLTask.text_embedding,
        lambda **kwargs: SimpleNamespace(last_hidden_state=kwargs["input_ids"].float()),
    )
    with pytest.raises(RuntimeError, match="thread limit"):
        await encoder.predict(BatchEncoding({"input_ids": torch.tensor([[1]])}), {})
    assert encoder._worker_thread is None
    assert encoder._request_queue is None
    encoder.stop()
