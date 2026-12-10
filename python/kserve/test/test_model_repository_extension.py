# Copyright 2022 The KServe Authors.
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
import pickle
import time

import pytest
from kserve.errors import ModelNotFound, ModelNotReady
from kserve.protocol.model_repository_extension import ModelRepositoryExtension
from kserve.model_repository import ModelRepository
from test.test_server import DummyModel, DummyModelRepository


@pytest.mark.asyncio
class TestModelRepositoryExtension:
    MODEL_NAME = "TestModel"

    @pytest.fixture()
    def model_repo_ext(self) -> ModelRepositoryExtension:
        model_repo_ext = ModelRepositoryExtension(model_registry=ModelRepository())
        model = DummyModel(self.MODEL_NAME)
        model.load()
        model_repo_ext._model_registry.update(model)
        return model_repo_ext

    async def test_index(self, model_repo_ext):
        result = await model_repo_ext.index()
        assert result == [{"name": self.MODEL_NAME, "reason": "", "state": "Ready"}]

        # Deploy another model

        model = DummyModel("TestModel_2")
        # model.load()  # TestModel_2 is not loaded i.e. NotReady
        model_repo_ext._model_registry.update(model)
        result = await model_repo_ext.index()
        assert result == [
            {"name": self.MODEL_NAME, "reason": "", "state": "Ready"},
            {"name": "TestModel_2", "reason": "", "state": "NotReady"},
        ]

        # List only ready models
        result = await model_repo_ext.index(filter_ready=True)
        assert result == [{"name": self.MODEL_NAME, "reason": "", "state": "Ready"}]

    async def test_load(self):
        model_repo_ext = ModelRepositoryExtension(
            model_registry=DummyModelRepository(test_load_success=True)
        )
        await model_repo_ext.load(self.MODEL_NAME)
        model = model_repo_ext._model_registry.get_model(self.MODEL_NAME)
        assert model.name == self.MODEL_NAME

    async def test_load_fail(self):
        model_repo_ext = ModelRepositoryExtension(
            model_registry=DummyModelRepository(test_load_success=False)
        )
        with pytest.raises(ModelNotReady) as e:
            await model_repo_ext.load(self.MODEL_NAME)
        assert e.value.model_name == self.MODEL_NAME
        assert e.value.error_msg == f"Model with name {self.MODEL_NAME} is not ready."

    async def test_load_fail_with_exception(self):
        model_repo_ext = ModelRepositoryExtension(
            model_registry=DummyModelRepository(
                test_load_success=False, fail_with_exception=True
            )
        )
        with pytest.raises(ModelNotReady) as e:
            await model_repo_ext.load(self.MODEL_NAME)
        assert e.value.model_name == self.MODEL_NAME
        assert (
            e.value.error_msg == f"Model with name {self.MODEL_NAME} is not ready. "
            f"Error type: <class 'Exception'> error "
            f"msg: Could not load model {self.MODEL_NAME}."
        )

    async def test_unload(self, model_repo_ext):
        await model_repo_ext.unload(self.MODEL_NAME)
        assert model_repo_ext._model_registry.get_models() == {}

    async def test_unload_fail(self, model_repo_ext):
        with pytest.raises(ModelNotFound) as e:
            await model_repo_ext.unload("FAKE_NAME")
        assert e.value.reason == "Model with name FAKE_NAME does not exist."


class SlowLoadingModelRepository(ModelRepository):
    """A repository that loads a model the way the built-in runtimes do: with a
    blocking ``load_model`` (joblib.load, xgboost.Booster.load_model, ...)."""

    LOAD_SECONDS = 0.5

    def __init__(self):
        super().__init__()
        self.loading = 0
        self.max_concurrent_loads = 0
        self.load_calls = 0

    def load_model(self, name: str) -> bool:
        self.load_calls += 1
        self.loading += 1
        self.max_concurrent_loads = max(self.max_concurrent_loads, self.loading)
        time.sleep(self.LOAD_SECONDS)
        self.loading -= 1
        model = DummyModel(name)
        model.load()
        self.update(model)
        return model.ready


class SyncLoadModelRepository(SlowLoadingModelRepository):
    def load(self, name: str) -> bool:
        return self.load_model(name)


async def _max_event_loop_stall(coro) -> float:
    """Run coro and return the longest time the event loop could not run
    another task meanwhile."""
    stalls = []
    done = asyncio.Event()

    async def heartbeat():
        while not done.is_set():
            start = time.monotonic()
            await asyncio.sleep(0.01)
            stalls.append(time.monotonic() - start)

    beat = asyncio.create_task(heartbeat())
    await asyncio.sleep(0)
    try:
        await coro
    finally:
        done.set()
        await beat
    return max(stalls)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "repository_cls", [SlowLoadingModelRepository, SyncLoadModelRepository]
)
async def test_load_does_not_block_event_loop(repository_cls):
    model_repo_ext = ModelRepositoryExtension(model_registry=repository_cls())
    stall = await _max_event_loop_stall(model_repo_ext.load("slow-model"))
    assert model_repo_ext._model_registry.get_model("slow-model").ready
    # The loop kept serving other requests (health probes, inference for
    # other models) while the model loaded.
    assert stall < SlowLoadingModelRepository.LOAD_SECONDS / 2


@pytest.mark.asyncio
async def test_concurrent_loads_of_one_model_run_one_at_a_time():
    registry = SlowLoadingModelRepository()
    model_repo_ext = ModelRepositoryExtension(model_registry=registry)
    await asyncio.gather(
        model_repo_ext.load("slow-model"), model_repo_ext.load("slow-model")
    )
    assert registry.max_concurrent_loads == 1
    assert registry.get_model("slow-model").ready


@pytest.mark.asyncio
async def test_cancelled_load_keeps_the_lock_until_the_load_finishes():
    registry = SlowLoadingModelRepository()
    model_repo_ext = ModelRepositoryExtension(model_registry=registry)
    # A gRPC caller hits its deadline mid-load, then retries.
    first = asyncio.create_task(model_repo_ext.load("slow-model"))
    await asyncio.sleep(0.1)
    first.cancel()
    with pytest.raises(asyncio.CancelledError):
        await first
    await model_repo_ext.load("slow-model")
    assert registry.max_concurrent_loads == 1
    assert registry.get_model("slow-model").ready


@pytest.mark.asyncio
async def test_unload_during_load_leaves_the_model_unloaded():
    registry = SlowLoadingModelRepository()
    model_repo_ext = ModelRepositoryExtension(model_registry=registry)
    load = asyncio.create_task(model_repo_ext.load("slow-model"))
    await asyncio.sleep(0.1)
    # The unload waits for the load in progress instead of running before it
    # registers the model.
    await model_repo_ext.unload("slow-model")
    await load
    assert registry.get_model("slow-model") is None


@pytest.mark.asyncio
async def test_model_locks_are_released_after_loads_and_unloads():
    model_repo_ext = ModelRepositoryExtension(
        model_registry=DummyModelRepository(test_load_success=False)
    )
    for i in range(3):
        with pytest.raises(ModelNotReady):
            await model_repo_ext.load(f"missing-{i}")
    with pytest.raises(ModelNotFound):
        await model_repo_ext.unload("missing-0")

    registry = SlowLoadingModelRepository()
    model_repo_ext_ok = ModelRepositoryExtension(model_registry=registry)
    await asyncio.gather(
        model_repo_ext_ok.load("slow-model"), model_repo_ext_ok.load("slow-model")
    )
    await model_repo_ext_ok.unload("slow-model")

    assert model_repo_ext._model_locks == {}
    assert model_repo_ext_ok._model_locks == {}


@pytest.mark.asyncio
async def test_retries_cancelled_while_waiting_do_not_load_later():
    registry = SlowLoadingModelRepository()
    model_repo_ext = ModelRepositoryExtension(model_registry=registry)
    first = asyncio.create_task(model_repo_ext.load("slow-model"))
    await asyncio.sleep(0.1)
    # Retries time out while the first load still holds the lock.
    for _ in range(3):
        with pytest.raises(asyncio.TimeoutError):
            await asyncio.wait_for(model_repo_ext.load("slow-model"), 0.05)
    await first
    start = time.monotonic()
    await model_repo_ext.unload("slow-model")
    # The unload didn't wait behind reloads nobody is waiting for.
    assert time.monotonic() - start < SlowLoadingModelRepository.LOAD_SECONDS / 2
    assert registry.load_calls == 1
    assert registry.get_model("slow-model") is None
    assert model_repo_ext._model_locks == {}


def test_get_models_is_a_snapshot_safe_during_registration():
    # A load finishing in a worker thread registers its model while readers
    # such as the model listing are iterating the registry.
    registry = ModelRepository()
    registry.update(DummyModel("a"))
    snapshot = registry.get_models()
    registry.update(DummyModel("b"))
    assert list(snapshot) == ["a"]


@pytest.mark.asyncio
async def test_drain_loads_waits_for_loads_in_progress():
    registry = SlowLoadingModelRepository()
    model_repo_ext = ModelRepositoryExtension(model_registry=registry)
    load = asyncio.create_task(model_repo_ext.load("slow-model"))
    await asyncio.sleep(0.1)
    await model_repo_ext.drain_loads(timeout=5)
    assert load.done()
    assert registry.get_model("slow-model").ready


@pytest.mark.asyncio
async def test_drain_loads_gives_up_after_the_timeout():
    registry = SlowLoadingModelRepository()
    model_repo_ext = ModelRepositoryExtension(model_registry=registry)
    load = asyncio.create_task(model_repo_ext.load("slow-model"))
    await asyncio.sleep(0.1)
    start = time.monotonic()
    await model_repo_ext.drain_loads(timeout=0.05)
    assert time.monotonic() - start < SlowLoadingModelRepository.LOAD_SECONDS / 2
    await load


@pytest.mark.asyncio
async def test_extension_can_be_pickled_while_a_load_is_in_flight():
    # A multi-worker REST server pickles the extension when it starts a
    # replacement worker; a load running at that moment must not break it.
    registry = SlowLoadingModelRepository()
    model_repo_ext = ModelRepositoryExtension(model_registry=registry)
    registry.update(DummyModel("other-model"))
    load = asyncio.create_task(model_repo_ext.load("slow-model"))
    await asyncio.sleep(0.1)

    copy = pickle.loads(pickle.dumps(model_repo_ext))

    # The copy keeps the registry but not the tasks and locks of this process.
    assert copy._model_registry.get_model("other-model") is not None
    assert copy._loads == set()
    assert copy._model_locks == {}
    await load
    # The original is unaffected.
    assert model_repo_ext._model_locks == {}
    await copy.load("slow-model")
