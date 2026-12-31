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
import contextlib
import gc
import sys
import threading
import weakref
from http import HTTPStatus
from types import SimpleNamespace

import pytest
import torch
from fastapi import FastAPI
from transformers import BatchEncoding, PretrainedConfig

from kserve import context as kserve_context
from kserve.errors import ModelNotFound
from kserve.model import BaseKServeModel
from kserve.model_repository import ModelRepository
from kserve.protocol.model_repository_extension import ModelRepositoryExtension
from kserve.protocol.rest.openai import config as openai_config_mod
from kserve.protocol.rest.openai.errors import OpenAIError

from huggingfaceserver import encoder_model as encoder_model_mod
from huggingfaceserver.encoder_model import HuggingfaceEncoderModel
from huggingfaceserver.task import MLTask


class _StubModel:
    def __init__(self, fn):
        self._fn = fn
        self._no_split_modules = None

    def eval(self):
        return self

    def resize_token_embeddings(self, _size):
        return None

    def __call__(self, **kwargs):
        return self._fn(**kwargs)


def _stub_load_deps(monkeypatch, forward_fn) -> None:
    stub_model = _StubModel(forward_fn)
    stub_model_cls = SimpleNamespace(
        from_config=lambda *_args, **_kwargs: stub_model,
        from_pretrained=lambda *_args, **_kwargs: stub_model,
    )
    stub_tokenizer = SimpleNamespace(pad_token="[PAD]")
    monkeypatch.setattr(encoder_model_mod, "init_empty_weights", contextlib.nullcontext)
    monkeypatch.setattr(
        encoder_model_mod,
        "_get_and_verify_max_len",
        lambda _cfg, max_len: max_len or 16,
    )
    monkeypatch.setattr(
        encoder_model_mod, "get_model_class_for_task", lambda _task: stub_model_cls
    )
    monkeypatch.setattr(
        encoder_model_mod.AutoTokenizer,
        "from_pretrained",
        staticmethod(lambda *_args, **_kwargs: stub_tokenizer),
    )
    monkeypatch.setattr(kserve_context, "get_predictor_config", lambda: None)


def _make_encoder(task: MLTask, fn, **kwargs) -> HuggingfaceEncoderModel:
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
        **kwargs,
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
async def test_predict_error_keeps_worker_alive_and_stop_allows_restart(monkeypatch):
    calls = []

    def _forward(**kwargs):
        val = int(kwargs["input_ids"].item())
        calls.append(val)
        if val == 0:
            raise RuntimeError("boom")
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    _stub_load_deps(monkeypatch, _forward)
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
        assert encoder.ready is False

        with pytest.raises(OpenAIError) as stop_exc:
            await encoder.predict(BatchEncoding({"input_ids": torch.tensor([[2]])}), {})
        assert int(stop_exc.value.response.error.code) == HTTPStatus.SERVICE_UNAVAILABLE
        assert encoder._worker_thread is None

        assert encoder.load() is True
        assert encoder._stopping is False
        assert encoder.ready is True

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
async def test_stop_is_idempotent_and_drains_queued_requests(monkeypatch):
    first_entered = threading.Event()
    release_first = threading.Event()

    def _forward(**kwargs):
        if int(kwargs["input_ids"].item()) == 0:
            first_entered.set()
            assert release_first.wait(timeout=5.0)
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    _stub_load_deps(monkeypatch, _forward)
    encoder = _make_encoder(MLTask.text_embedding, _forward)
    # Stopping before any worker starts must be a safe no-op and block new requests until reload.
    encoder.stop()
    encoder.stop()
    with pytest.raises(OpenAIError) as stop_exc:
        await encoder.predict(BatchEncoding({"input_ids": torch.tensor([[0]])}), {})
    assert int(stop_exc.value.response.error.code) == HTTPStatus.SERVICE_UNAVAILABLE
    assert encoder.load() is True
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

        # While stop() drains t0, requests arriving (e.g. via OpenAI registry) must be
        # rejected with 503 and must not spawn a replacement worker.
        with pytest.raises(OpenAIError) as drain_exc:
            await encoder.predict(BatchEncoding({"input_ids": torch.tensor([[1]])}), {})
        assert (
            int(drain_exc.value.response.error.code) == HTTPStatus.SERVICE_UNAVAILABLE
        )
        assert encoder._worker_thread is None
        assert encoder.ready is False

        # Even if a concurrent reload resets _stopping while t0 is still draining,
        # _inference_lock must still serialize self._model calls.
        with encoder._worker_lock:
            encoder._stopping = False
            encoder._ensure_worker_locked()
            encoder.ready = True

        t1 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[1]])}), {})
        )
        await asyncio.sleep(0)
        release_first.set()
        r0, r1 = await asyncio.wait_for(asyncio.gather(t0, t1), timeout=5.0)
        await asyncio.to_thread(stop_thread.join, 5.0)
        assert not stop_thread.is_alive()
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


@pytest.mark.asyncio
async def test_worker_releases_output_tensor_after_completion():
    def _forward(**kwargs):
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float().clone())

    encoder = _make_encoder(MLTask.text_embedding, _forward)
    try:
        out = await encoder.predict(
            BatchEncoding({"input_ids": torch.tensor([[1, 2, 3]])}), {}
        )
        out_ref = weakref.ref(out)
        worker = encoder._worker_thread
        assert worker is not None and worker.is_alive()

        del out
        # Poll until the worker exits _process_one_request and parks in queue.get().
        for _ in range(200):
            gc.collect()
            if out_ref() is None:
                break
            await asyncio.sleep(0.005)
        assert out_ref() is None
        assert worker.is_alive()
    finally:
        encoder.stop()


@pytest.mark.asyncio
async def test_model_repository_unload_does_not_block_event_loop():
    entered = threading.Event()
    release = threading.Event()

    def _forward(**kwargs):
        entered.set()
        assert release.wait(timeout=5.0)
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward)
    repo = ModelRepository()
    repo.update(encoder)
    ext = ModelRepositoryExtension(repo)
    try:
        predict_task = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[7]])}), {})
        )
        await asyncio.to_thread(entered.wait, 5.0)
        assert entered.is_set()

        unload_task = asyncio.create_task(ext.unload("test-encoder"))
        await asyncio.sleep(0)

        async def _liveness():
            await asyncio.sleep(0)
            return {"status": "alive"}

        assert await asyncio.wait_for(_liveness(), timeout=1.0) == {"status": "alive"}
        assert not unload_task.done()

        release.set()
        out = await asyncio.wait_for(predict_task, timeout=5.0)
        await asyncio.wait_for(unload_task, timeout=5.0)
        assert int(out.item()) == 7
        assert "test-encoder" not in repo.get_models()

        with pytest.raises(ModelNotFound):
            await ext.unload("missing-model")
    finally:
        release.set()
        encoder.stop()


@pytest.mark.asyncio
async def test_predict_queue_limit_rejects_excess_and_stop_drains():
    with pytest.raises(ValueError, match="max_queue_size"):
        _make_encoder(
            MLTask.text_embedding,
            lambda **kwargs: SimpleNamespace(
                last_hidden_state=kwargs["input_ids"].float()
            ),
            max_queue_size=-1,
        )

    first_entered = threading.Event()
    release_first = threading.Event()

    def _forward(**kwargs):
        if int(kwargs["input_ids"].item()) == 0:
            first_entered.set()
            assert release_first.wait(timeout=5.0)
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward, max_queue_size=1)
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

        with pytest.raises(OpenAIError) as exc_info:
            await asyncio.wait_for(
                encoder.predict(BatchEncoding({"input_ids": torch.tensor([[2]])}), {}),
                timeout=1.0,
            )
        assert int(exc_info.value.response.error.code) == HTTPStatus.TOO_MANY_REQUESTS

        stop_task = asyncio.create_task(asyncio.to_thread(encoder.stop))
        await asyncio.sleep(0.02)
        release_first.set()
        r0, r1 = await asyncio.wait_for(asyncio.gather(t0, t1), timeout=5.0)
        await asyncio.wait_for(stop_task, timeout=5.0)
        assert int(r0.item()) == 0
        assert int(r1.item()) == 1
        assert encoder._worker_thread is None
    finally:
        release_first.set()
        encoder.stop()


@pytest.mark.asyncio
async def test_create_embedding_preserves_429_when_queue_full():
    first_entered = threading.Event()
    release_first = threading.Event()

    def _forward(**kwargs):
        if int(kwargs["input_ids"].item()) == 0:
            first_entered.set()
            assert release_first.wait(timeout=5.0)
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward, max_queue_size=1)
    encoder._tokenizer = lambda instances, **kw: BatchEncoding(
        {"input_ids": torch.tensor([[0]]), "attention_mask": torch.tensor([[1]])}
    )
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

        with pytest.raises(OpenAIError) as exc_info:
            await encoder.create_embedding(
                SimpleNamespace(input=["overflow"], model="test-encoder")
            )
        assert int(exc_info.value.response.error.code) == HTTPStatus.TOO_MANY_REQUESTS

        release_first.set()
        await asyncio.wait_for(asyncio.gather(t0, t1), timeout=5.0)
    finally:
        release_first.set()
        encoder.stop()


@pytest.mark.asyncio
async def test_predict_queue_limit_zero_is_unbounded():
    first_entered = threading.Event()
    release_first = threading.Event()

    def _forward(**kwargs):
        if int(kwargs["input_ids"].item()) == 0:
            first_entered.set()
            assert release_first.wait(timeout=5.0)
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward, max_queue_size=0)
    try:
        t0 = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[0]])}), {})
        )
        await asyncio.to_thread(first_entered.wait, 5.0)
        assert first_entered.is_set()
        queued = [
            asyncio.create_task(
                encoder.predict(BatchEncoding({"input_ids": torch.tensor([[i]])}), {})
            )
            for i in range(1, 5)
        ]
        await asyncio.sleep(0)
        release_first.set()
        results = await asyncio.wait_for(asyncio.gather(t0, *queued), timeout=5.0)
        assert [int(r.item()) for r in results] == [0, 1, 2, 3, 4]
    finally:
        release_first.set()
        encoder.stop()


@pytest.mark.asyncio
async def test_unload_concurrency_index_and_stop_engine_loop_affinity():
    stop_entered = threading.Event()
    release_stop = threading.Event()
    healthy_entered = asyncio.Event()
    release_healthy = asyncio.Event()
    stop_calls = []
    stop_engine_threads = []
    loop_thread_id = threading.get_ident()

    class _TrackedModel:
        def __init__(self, name, *, pause_healthy: bool = False):
            self.name = name
            self.ready = True
            self.engine = True
            self._pause_healthy = pause_healthy

        def stop(self):
            stop_calls.append(self.name)
            stop_entered.set()
            assert release_stop.wait(timeout=5.0)

        def stop_engine(self):
            stop_engine_threads.append(threading.get_ident())

        async def healthy(self):
            if self._pause_healthy:
                healthy_entered.set()
                await release_healthy.wait()
            return self.ready

    class _DefaultStopModel(BaseKServeModel):
        def __init__(self, name):
            super().__init__(name)
            self.ready = True

    repo = ModelRepository()
    repo.update(_TrackedModel("m1"))
    repo.update(_TrackedModel("m2", pause_healthy=True))
    repo.update(_TrackedModel("m3"))
    default_model = _DefaultStopModel("m_default")
    repo.update(default_model)
    instance_stopped = []

    async def _always_ready():
        return True

    instance_model = SimpleNamespace(
        name="m_instance",
        engine=False,
        healthy=_always_ready,
        stop=lambda: instance_stopped.append(threading.get_ident()),
    )
    repo.update(instance_model)
    ext = ModelRepositoryExtension(repo)
    try:
        unload_1 = asyncio.create_task(ext.unload("m1"))
        await asyncio.to_thread(stop_entered.wait, 5.0)
        assert stop_entered.is_set()

        # Duplicate concurrent unload must see m1 already popped and raise ModelNotFound.
        with pytest.raises(ModelNotFound):
            await ext.unload("m1")

        # Mutate repo.models while index() is suspended across await is_model_ready().
        index_task = asyncio.create_task(ext.index())
        await asyncio.wait_for(healthy_entered.wait(), timeout=5.0)
        unload_3 = asyncio.create_task(ext.unload("m3"))
        await asyncio.sleep(0)
        release_healthy.set()
        listing = await asyncio.wait_for(index_task, timeout=5.0)
        assert [entry["name"] for entry in listing] == [
            "m2",
            "m3",
            "m_default",
            "m_instance",
        ]

        release_stop.set()
        await asyncio.wait_for(asyncio.gather(unload_1, unload_3), timeout=5.0)
        assert sorted(stop_calls) == ["m1", "m3"]
        assert stop_engine_threads == [loop_thread_id, loop_thread_id]
        assert "m1" not in repo.get_models()
        assert "m3" not in repo.get_models()

        await ext.unload("m_default")
        assert default_model.ready is False
        assert "m_default" not in repo.get_models()

        await ext.unload("m_instance")
        assert len(instance_stopped) == 1
        assert instance_stopped[0] != loop_thread_id
        assert "m_instance" not in repo.get_models()
    finally:
        release_healthy.set()
        release_stop.set()


@pytest.mark.asyncio
async def test_load_worker_start_failure_after_stop_keeps_stopping_set(monkeypatch):
    def _forward(**kwargs):
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    _stub_load_deps(monkeypatch, _forward)
    encoder = _make_encoder(MLTask.text_embedding, _forward)
    orig_start = encoder_model_mod.Thread.start
    try:
        assert encoder.load() is True
        assert encoder.ready is True
        assert encoder._stopping is False
        assert encoder._worker_thread is not None and encoder._worker_thread.is_alive()

        out = await encoder.predict(
            BatchEncoding({"input_ids": torch.tensor([[3]])}), {}
        )
        assert int(out.item()) == 3

        encoder.stop()
        assert encoder._stopping is True
        assert encoder.ready is False
        assert encoder._worker_thread is None

        def _boom(self):
            raise RuntimeError("thread limit")

        monkeypatch.setattr(encoder_model_mod.Thread, "start", _boom)
        with pytest.raises(RuntimeError, match="thread limit"):
            encoder.load()
        assert encoder._stopping is True
        assert encoder.ready is False
        assert encoder._worker_thread is None
        assert encoder._request_queue is None

        with pytest.raises(OpenAIError) as stop_exc:
            await encoder.predict(BatchEncoding({"input_ids": torch.tensor([[4]])}), {})
        assert int(stop_exc.value.response.error.code) == HTTPStatus.SERVICE_UNAVAILABLE

        monkeypatch.setattr(encoder_model_mod.Thread, "start", orig_start)
        assert encoder.load() is True
        assert encoder._stopping is False
        assert encoder.ready is True
        assert encoder._worker_thread is not None and encoder._worker_thread.is_alive()

        out2 = await encoder.predict(
            BatchEncoding({"input_ids": torch.tensor([[4]])}), {}
        )
        assert int(out2.item()) == 4
    finally:
        monkeypatch.setattr(encoder_model_mod.Thread, "start", orig_start)
        encoder.stop()


@pytest.mark.asyncio
async def test_openai_registry_reflects_unload_immediately_while_stop_drains(
    monkeypatch,
):
    entered = threading.Event()
    release = threading.Event()
    load_calls = 0

    def _forward(**kwargs):
        entered.set()
        assert release.wait(timeout=5.0)
        return SimpleNamespace(last_hidden_state=kwargs["input_ids"].float())

    encoder = _make_encoder(MLTask.text_embedding, _forward)
    encoder.ready = True

    def _spy_load():
        nonlocal load_calls
        load_calls += 1
        return True

    monkeypatch.setattr(encoder, "load", _spy_load)

    class _PlainModel(BaseKServeModel):
        def __init__(self, name):
            super().__init__(name)

    repo = ModelRepository()
    repo.update(encoder)
    repo.update(_PlainModel("plain"))
    ext = ModelRepositoryExtension(repo)

    captured = {}

    def _capture_register(_app, dataplane):
        captured["dataplane"] = dataplane

    monkeypatch.setitem(
        sys.modules,
        "kserve.protocol.rest.openai.endpoints",
        SimpleNamespace(register_openai_endpoints=_capture_register),
    )
    openai_config_mod.maybe_register_openai_endpoints(FastAPI(), repo)
    openai_dp = captured["dataplane"]

    assert openai_dp.model_registry.get_model("test-encoder") is encoder
    assert openai_dp.model_registry.get_model("plain") is None
    assert await openai_dp.models() == [encoder]
    with pytest.raises(NotImplementedError):
        openai_dp.model_registry.update(encoder)
    with pytest.raises(NotImplementedError):
        openai_dp.model_registry.unload("test-encoder")

    try:
        predict_task = asyncio.create_task(
            encoder.predict(BatchEncoding({"input_ids": torch.tensor([[9]])}), {})
        )
        await asyncio.to_thread(entered.wait, 5.0)
        assert entered.is_set()

        unload_task = asyncio.create_task(ext.unload("test-encoder"))
        await asyncio.sleep(0)
        assert not unload_task.done()

        with pytest.raises(ModelNotFound):
            await openai_dp.model_ready("test-encoder")
        with pytest.raises(ModelNotFound):
            await openai_dp.get_model("test-encoder")
        assert await openai_dp.models() == []
        assert load_calls == 0

        # Wait until the offloaded stop() enters drain before testing a pre-unload reference.
        for _ in range(100):
            if encoder._worker_thread is None:
                break
            await asyncio.sleep(0.005)
        assert encoder._worker_thread is None
        assert encoder._stopping is True

        # Even a caller holding a pre-unload reference must get 503 and spawn no worker.
        with pytest.raises(OpenAIError) as stop_exc:
            await encoder.predict(
                BatchEncoding({"input_ids": torch.tensor([[10]])}), {}
            )
        assert int(stop_exc.value.response.error.code) == HTTPStatus.SERVICE_UNAVAILABLE
        assert encoder._worker_thread is None

        release.set()
        out = await asyncio.wait_for(predict_task, timeout=5.0)
        await asyncio.wait_for(unload_task, timeout=5.0)
        assert int(out.item()) == 9
        assert load_calls == 0
        assert encoder.ready is False
        assert encoder._worker_thread is None
    finally:
        release.set()
        encoder.stop()
