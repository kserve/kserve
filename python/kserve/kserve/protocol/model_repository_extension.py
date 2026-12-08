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
import contextlib
import inspect
import sys
from typing import AsyncIterator, Dict, List, Optional, Set

from ..errors import ModelNotFound, ModelNotReady
from ..model_repository import ModelRepository


class _ModelLock:
    def __init__(self):
        self.lock = asyncio.Lock()
        self.users = 0


class ModelRepositoryExtension:
    """
    This is a class implements the 'Model Repository Extension' to the kserve Protocol V2 as
    described in 'https://github.com/triton-inference-server/server/blob/main/docs/protocol
    /extension_model_repository.md#model-repository-extension'

    Attributes:
        model_registry (ModelRepository): Backing model store
    """

    def __init__(self, model_registry: ModelRepository):
        self._model_registry = model_registry
        # One lock per model name, held by loads and unloads of that model and
        # removed once no request holds or waits for it.
        self._model_locks: Dict[str, _ModelLock] = {}
        self._loads: Set[asyncio.Task] = set()

    @contextlib.asynccontextmanager
    async def _model_lock(self, model_name: str) -> AsyncIterator[None]:
        entry = self._model_locks.get(model_name)
        if entry is None:
            entry = self._model_locks[model_name] = _ModelLock()
        entry.users += 1
        try:
            async with entry.lock:
                yield
        finally:
            entry.users -= 1
            if entry.users == 0:
                del self._model_locks[model_name]

    async def index(self, filter_ready: Optional[bool] = False) -> List[Dict[str, str]]:
        """Returns information about every model available in a model repository.

        Args:
            filter_ready: When set True, the function returns only the models that are ready

        Returns:
            List[Dict[str, str]]: list with metadata for models as below:

                {
                    name: model_name,
                    state: "Ready" or "NotReady"
                    reason: ""
                }
        """
        model_list = []
        for model_name in self._model_registry.get_models().keys():
            model_ready = await self._model_registry.is_model_ready(model_name)
            if model_ready or not filter_ready:
                # If model is ready or filter_ready is set to False
                model_list.append(
                    {
                        "name": model_name,
                        "state": ("Ready" if model_ready else "NotReady"),
                        "reason": "",
                    }
                )

        return model_list

    async def load(self, model_name: str) -> None:
        """Loads the specified model.

        Args:
            model_name (str): name of the model to load.

        Returns: None

        Raises:
            ModelNotReady: Exception if model loading fails.
        """
        # The load runs in its own task, which holds the model's lock until the
        # load really ends. If the caller is cancelled (a client deadline),
        # the worker thread keeps loading, and a retry must wait for it rather
        # than start a second copy.
        load = asyncio.ensure_future(self._locked_load(model_name))
        self._loads.add(load)
        load.add_done_callback(self._load_done)
        await asyncio.shield(load)

    def _load_done(self, load: asyncio.Task) -> None:
        self._loads.discard(load)
        if not load.cancelled():
            # Retrieve the error so an abandoned load doesn't log "exception
            # was never retrieved"; the caller that awaited it already got it.
            load.exception()

    async def _locked_load(self, model_name: str) -> None:
        async with self._model_lock(model_name):
            await self._load(model_name)
            is_ready = await self._model_registry.is_model_ready(model_name)
        if not is_ready:
            raise ModelNotReady(model_name)

    async def _load(self, model_name: str) -> None:
        try:
            if inspect.iscoroutinefunction(self._model_registry.load):
                await self._model_registry.load(model_name)
            else:
                # For backward compatibility, the synchronous `load` has been kept
                # here. It runs in a worker thread so it doesn't block the event loop.
                await asyncio.to_thread(self._model_registry.load, model_name)
        except Exception:
            ex_type, ex_value, ex_traceback = sys.exc_info()
            raise ModelNotReady(
                model_name, f"Error type: {ex_type} error msg: {ex_value}"
            )

    async def unload(self, model_name: str) -> None:
        """Unload the specified model.

        Args:
            model_name (str): Name of the model to unload.

        Returns: None

        Raises:
            ModelNotFound: Exception if the requested model is not found.
        """
        # Wait for a load in progress, so it can't register the model again
        # after the unload has returned.
        async with self._model_lock(model_name):
            try:
                self._model_registry.unload(model_name)
            except KeyError:
                raise ModelNotFound(model_name)
