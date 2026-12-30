# Copyright 2021 The KServe Authors.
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

import atexit
import asyncio
import contextvars
import functools
import inspect
import math
import os
import time
import threading
from concurrent.futures import ThreadPoolExecutor
from time import perf_counter
from abc import ABC, abstractmethod
from enum import Enum
from typing import Any, AsyncIterator, Awaitable, Dict, List, Optional, Union

from cloudevents.http import CloudEvent

from . import context as kserve_context
from .predictor_config import PredictorConfig
from .constants.constants import (
    PredictorProtocol,
    EXPLAINER_BASE_URL_FORMAT,
)
from .errors import InvalidInput
from .inference_client import RESTConfig, InferenceRESTClient, InferenceGRPCClient
from .logging import logger, trace_logger
from .metrics import (
    EXPLAIN_HIST_TIME,
    POST_HIST_TIME,
    PRE_HIST_TIME,
    PREDICT_HIST_TIME,
    get_labels,
)
from .protocol.grpc.grpc_predict_v2_pb2 import ModelInferRequest
from .protocol.infer_type import InferRequest, InferResponse
from .utils.inference_client_factory import InferenceClientFactory

# Headers allowed to be forwarded from incoming requests to predictor/explainer.
_FORWARDABLE_HEADERS = frozenset({"x-request-id", "x-b3-traceid", "authorization"})


def append_forwardable_headers(
    headers: Optional[Dict[str, str]],
    base: Optional[Dict[str, str]] = None,
) -> Dict[str, str]:
    """Build a header dict by forwarding allowed headers from the incoming request.

    Args:
        headers: Incoming request headers (may be None).
        base: Base headers to include (e.g. Content-Type). Defaults to empty dict.

    Returns:
        Dict containing base headers plus any forwardable headers found in the input.
    """
    result = dict(base) if base else {}
    if headers is not None:
        for key in _FORWARDABLE_HEADERS:
            if key in headers:
                result[key] = headers[key]
    return result


class BaseKServeModel(ABC):
    """
    A base class to inherit all of the kserve models from.

    This class implements the expectations of model repository and model server.
    """

    @abstractmethod
    def __init__(self, name: str):
        """
        Adds the required attributes

        Args:
            name: The name of the model.
        """
        self.name = name
        self.ready = False
        self.engine = False

    async def healthy(self) -> bool:
        """
        Check the health of this model. By default returns `self.ready`.

        Returns:
            True if healthy, false otherwise
        """
        return self.ready

    def load(self) -> bool:
        """Load handler can be overridden to load the model from storage.
        The `self.ready` should be set to True after the model is loaded. The flag is used for model health check.

        Returns:
            bool: True if model is ready, False otherwise
        """
        self.ready = True
        return self.ready

    def start(self):
        """Start handler can be overridden to perform model setup"""
        self.ready = True

    async def start_engine(self):
        """Certain models may require an engine to be started before they can be used"""
        self.ready = True

    def stop(self):
        """Stop handler can be overridden to perform model teardown"""
        self.ready = False

    def stop_engine(self):
        """Stop Engine handler can be overridden to perform the engine shutdown"""
        self.ready = False


class InferenceVerb(Enum):
    EXPLAIN = 1
    PREDICT = 2


InferReturnValueTypes = Union[Dict, InferResponse, List[str]]
InferReturnType = Union[InferReturnValueTypes, Awaitable[InferReturnValueTypes]]


class InferenceModel(BaseKServeModel):
    """
    Abstract class representing a model that supports standard inference and prediction.
    """

    @abstractmethod
    def __call__(
        self,
        body: Union[Dict, CloudEvent, InferRequest],
        headers: Optional[Dict[str, str]] = None,
        verb: InferenceVerb = InferenceVerb.PREDICT,
    ) -> InferReturnType:
        pass

    def get_input_types(self) -> List[Dict]:
        # Override this function to return appropriate input format expected by your model.
        # Refer https://kserve.github.io/website/0.9/modelserving/inference_api/#model-metadata-response-json-object

        # Eg.
        # return [{ "name": "", "datatype": "INT32", "shape": [1,5], }]
        return []

    def get_output_types(self) -> List[Dict]:
        # Override this function to return appropriate output format returned by your model.
        # Refer https://kserve.github.io/website/0.9/modelserving/inference_api/#model-metadata-response-json-object

        # Eg.
        # return [{ "name": "", "datatype": "INT32", "shape": [1,5], }]
        return []


def is_v2(protocol: PredictorProtocol) -> bool:
    return protocol != PredictorProtocol.REST_V1


def get_latency_ms(start: float, end: float) -> float:
    return round((end - start) * 1000, 9)


class Model(InferenceModel):
    _shared_executor: Optional[ThreadPoolExecutor] = None
    _max_workers: Optional[int] = None
    _cleanup_registered: bool = False
    _executor_lock = threading.Lock()

    @staticmethod
    def _cleanup_executor():
        with Model._executor_lock:
            if Model._shared_executor is not None:
                Model._shared_executor.shutdown(wait=False, cancel_futures=True)
                Model._shared_executor = None

    @staticmethod
    def _get_executor() -> Optional[ThreadPoolExecutor]:
        # State belongs to Model, not to the subclass invoking this method.
        # Serialize first use across model classes and event-loop threads.
        with Model._executor_lock:
            if Model._shared_executor is not None:
                return Model._shared_executor

            if Model._max_workers is None:
                env_workers = os.getenv("ASYNC_MODEL_WORKERS")
                if env_workers:
                    try:
                        Model._max_workers = int(env_workers)
                    except ValueError:
                        Model._max_workers = -1

            if Model._max_workers and Model._max_workers > 0:
                Model._shared_executor = ThreadPoolExecutor(
                    max_workers=Model._max_workers
                )
                if not Model._cleanup_registered:
                    atexit.register(Model._cleanup_executor)
                    Model._cleanup_registered = True
                return Model._shared_executor

            return None

    def __init__(
        self,
        name: str,
        return_response_headers: bool = False,
        *,
        offload_sync_predict: bool = False,
        sync_predict_warning_threshold_ms: float = 100.0,
        sync_predict_warning_interval_seconds: float = 60.0,
    ):
        """KServe Model Public Interface

        Model is intended to be subclassed to implement the model handlers.

        Args:
            name: The name of the model.
            offload_sync_predict: Run synchronous predict handlers in a worker thread
                during request handling. Defaults to False. Async handlers and direct
                predict() calls are unchanged. Enable only for thread-safe models.
                Positive ASYNC_MODEL_WORKERS limits a shared process-wide pool;
                otherwise ModelServer's max_asyncio_workers controls the loop pool.
            sync_predict_warning_threshold_ms: Warn when inline synchronous prediction
                exceeds this duration. Zero disables measurement. Defaults to 100 ms.
            sync_predict_warning_interval_seconds: Minimum interval between warnings
                for this model instance. Zero warns on every slow call. Defaults to 60 s.
        """
        super().__init__(name)

        for setting, value in (
            ("sync_predict_warning_threshold_ms", sync_predict_warning_threshold_ms),
            (
                "sync_predict_warning_interval_seconds",
                sync_predict_warning_interval_seconds,
            ),
        ):
            if not math.isfinite(value) or value < 0:
                raise ValueError(f"{setting} must be finite and non-negative")
        self.sync_predict_warning_threshold_ms = sync_predict_warning_threshold_ms
        self.sync_predict_warning_interval_seconds = (
            sync_predict_warning_interval_seconds
        )
        self._last_sync_predict_warning: Optional[float] = None

        self.explainer_host = None
        self._http_client_instance = None
        self._grpc_client_stub = None
        self.enable_latency_logging = False
        self.required_response_headers = return_response_headers
        self.offload_sync_predict = offload_sync_predict

    @property
    def predictor_config(self) -> Optional[PredictorConfig]:
        # Return predictor config from context, may be None
        return kserve_context.get_predictor_config()

    def _predict_inline(self, *args):
        if self.sync_predict_warning_threshold_ms == 0:
            return self.predict(*args)
        started = perf_counter()
        try:
            return self.predict(*args)
        finally:
            finished = perf_counter()
            elapsed_ms = (finished - started) * 1000
            if elapsed_ms > self.sync_predict_warning_threshold_ms and (
                self._last_sync_predict_warning is None
                or finished - self._last_sync_predict_warning
                >= self.sync_predict_warning_interval_seconds
            ):
                self._last_sync_predict_warning = finished
                try:
                    handler = getattr(
                        self.predict, "__qualname__", type(self.predict).__qualname__
                    )
                    logger.warning(
                        "Synchronous predict for model %s (%s) occupied the event-loop "
                        "thread for %.3f ms (threshold: %.3f ms). Consider an async "
                        "handler or offload_sync_predict=True for thread-safe "
                        "blocking I/O. See "
                        "https://github.com/kserve/kserve/tree/master/docs/"
                        "samples/sync-predict-diagnostics",
                        self.name,
                        handler,
                        elapsed_ms,
                        self.sync_predict_warning_threshold_ms,
                    )
                except Exception:
                    # Diagnostics must not replace prediction results or exceptions.
                    pass

    async def __call__(
        self,
        body: Union[Dict, CloudEvent, InferRequest],
        headers: Optional[Dict[str, str]] = None,
        verb: InferenceVerb = InferenceVerb.PREDICT,
    ) -> InferReturnType:
        """Method to call predictor or explainer with the given input.

        Args:
            body: Request body.
            verb: The inference verb for predict/generate/explain
            headers: Request headers.

        Returns:
            Response output from preprocess -> predict/generate/explain -> postprocess
        """
        request_id = headers.get("x-request-id", "N.A.") if headers else "N.A."

        # latency vars
        preprocess_ms = 0
        explain_ms = 0
        predict_ms = 0
        postprocess_ms = 0
        prom_labels = get_labels(self.name)
        response_headers = {}

        with PRE_HIST_TIME.labels(**prom_labels).time():
            start = time.time()
            payload = (
                await self.preprocess(body, headers)
                if inspect.iscoroutinefunction(self.preprocess)
                else self.preprocess(body, headers)
            )
            preprocess_ms = get_latency_ms(start, time.time())
        payload = self.validate(payload)
        if verb == InferenceVerb.EXPLAIN:
            with EXPLAIN_HIST_TIME.labels(**prom_labels).time():
                start = time.time()
                response = (
                    (await self.explain(payload, headers))
                    if inspect.iscoroutinefunction(self.explain)
                    else self.explain(payload, headers)
                )
                explain_ms = get_latency_ms(start, time.time())
        elif verb == InferenceVerb.PREDICT:
            with PREDICT_HIST_TIME.labels(**prom_labels).time():
                start = time.time()
                args = (
                    (payload, headers, response_headers)
                    if self.required_response_headers
                    else (payload, headers)
                )
                if inspect.iscoroutinefunction(self.predict):
                    response = await self.predict(*args)
                elif self.offload_sync_predict:
                    context = contextvars.copy_context()
                    response = await asyncio.get_running_loop().run_in_executor(
                        Model._get_executor(),
                        context.run,
                        functools.partial(self.predict, *args),
                    )
                else:
                    response = self._predict_inline(*args)
                predict_ms = get_latency_ms(start, time.time())
        else:
            raise NotImplementedError

        with POST_HIST_TIME.labels(**prom_labels).time():
            start = time.time()
            if self.required_response_headers:
                response = (
                    await self.postprocess(response, headers, response_headers)
                    if inspect.iscoroutinefunction(self.postprocess)
                    else self.postprocess(response, headers, response_headers)
                )
            else:
                response = (
                    await self.postprocess(response, headers)
                    if inspect.iscoroutinefunction(self.postprocess)
                    else self.postprocess(response, headers)
                )
            postprocess_ms = get_latency_ms(start, time.time())

        if self.enable_latency_logging is True:
            trace_logger.info(
                f"requestId: {request_id}, preprocess_ms: {preprocess_ms}, "
                f"explain_ms: {explain_ms}, predict_ms: {predict_ms}, "
                f"postprocess_ms: {postprocess_ms}"
            )

        return response, response_headers

    @property
    def _http_client(self) -> InferenceRESTClient:
        predictor_config = self.predictor_config
        if predictor_config is None:
            raise RuntimeError(
                "PredictorConfig is required to create HTTP client but is None."
            )
        if self._http_client_instance is None and self.predictor_config.predictor_host:
            # When REQUESTS_CA_BUNDLE is set (e.g. by the controller for
            # transformer→predictor TLS), use it as the CA bundle for httpx.
            # httpx/certifi do not honour this env var automatically.
            ca_bundle = os.environ.get("REQUESTS_CA_BUNDLE") or os.environ.get(
                "CURL_CA_BUNDLE"
            )
            config = RESTConfig(
                protocol=self.predictor_config.protocol,
                timeout=self.predictor_config.timeout,
                retries=self.predictor_config.retries,
                verify=ca_bundle if ca_bundle else True,
            )
            self._http_client_instance = InferenceClientFactory().get_rest_client(
                config=config
            )
        return self._http_client_instance

    @property
    def _grpc_client(self) -> InferenceGRPCClient:
        predictor_config = self.predictor_config
        if predictor_config is None:
            raise RuntimeError(
                "PredictorConfig is required to create GRPC client but is None."
            )
        if self._grpc_client_stub is None and self.predictor_config.predictor_host:
            self._grpc_client_stub = InferenceClientFactory().get_grpc_client(
                url=self.predictor_config.predictor_host,
                use_ssl=self.predictor_config.use_ssl,
                timeout=self.predictor_config.timeout,
                retries=self.predictor_config.retries,
            )
        return self._grpc_client_stub

    def validate(self, payload):
        if isinstance(payload, ModelInferRequest):
            return payload
        if isinstance(payload, InferRequest):
            return payload
        # TODO: validate the request if self.get_input_types() defines the input types.
        predictor_config = self.predictor_config
        if predictor_config is not None:
            if predictor_config.protocol == PredictorProtocol.REST_V2.value:
                if "inputs" in payload and not isinstance(payload["inputs"], list):
                    raise InvalidInput('Expected "inputs" to be a list')
            elif predictor_config.protocol == PredictorProtocol.REST_V1.value:
                if (
                    isinstance(payload, Dict)
                    and "instances" in payload
                    and not isinstance(payload["instances"], list)
                ):
                    raise InvalidInput('Expected "instances" to be a list')
        # If predictor_config is None, skip protocol-specific validation
        return payload

    def load(self) -> bool:
        """Load handler can be overridden to load the model from storage.
        The `self.ready` should be set to True after the model is loaded. The flag is used for model health check.

        Returns:
            bool: True if model is ready, False otherwise
        """
        self.ready = True
        return self.ready

    async def preprocess(
        self, payload: Union[Dict, InferRequest], headers: Dict[str, str] = None
    ) -> Union[Dict, InferRequest]:
        """`preprocess` handler can be overridden for data or feature transformation.
        The model decodes the request body to `Dict` for v1 endpoints and `InferRequest` for v2 endpoints.

        Args:
            payload: Payload of the request.
            headers: Request headers.

        Returns:
            A Dict or InferRequest in KServe Model Transformer mode which is transmitted on the wire to predictor.
            Tensors in KServe Predictor mode which is passed to predict handler for performing the inference.
        """

        return payload

    async def postprocess(
        self,
        result: Union[Dict, InferResponse],
        headers: Dict[str, str] = None,
        response_headers: Dict[str, str] = None,
    ) -> Union[Dict, InferResponse]:
        """The `postprocess` handler can be overridden for inference result or response transformation.
        The predictor sends back the inference result in `Dict` for v1 endpoints and `InferResponse` for v2 endpoints.

        Args:
            result: The inference result passed from `predict` handler or the HTTP response from predictor.
            headers: Request headers.

        Returns:
            A Dict or InferResponse after post-process to return back to the client.
        """
        return result

    async def _http_predict(
        self,
        payload: Union[Dict, InferRequest],
        headers: Dict[str, str] = None,
        response_headers: Dict[str, str] = None,
    ) -> Union[Dict, InferResponse]:
        predict_headers = append_forwardable_headers(
            headers, {"Content-Type": "application/json"}
        )

        response = await self._http_client.infer(
            self.predictor_config.predictor_base_url,
            model_name=self.name,
            data=payload,
            headers=predict_headers,
            response_headers=response_headers,
        )

        return response

    async def _grpc_predict(
        self,
        payload: Union[ModelInferRequest, InferRequest],
        headers: Dict[str, str] = None,
    ) -> InferResponse:
        if isinstance(payload, ModelInferRequest):
            payload = InferRequest.from_grpc(payload)
        filtered = append_forwardable_headers(headers)
        metadata = [("request_type", "grpc_v2"), ("response_type", "grpc_v2")]
        metadata.extend((k, v) for k, v in filtered.items())
        async_result = await self._grpc_client.infer(
            infer_request=payload,
            headers=tuple(metadata),
        )
        return async_result

    async def predict(
        self,
        payload: Union[Dict, InferRequest, ModelInferRequest],
        headers: Dict[str, str] = None,
        response_headers: Dict[str, str] = None,
    ) -> Union[Dict, InferResponse, AsyncIterator[Any]]:
        """The `predict` handler can be overridden for performing the inference.
            By default, the predict handler makes call to predictor for the inference step.

        Args:
            payload: Model inputs passed from `preprocess` handler.
            headers: Request headers.

        Returns:
            Inference result or a Response from the predictor.

        Raises:
            HTTPStatusError when getting back an error response from the predictor.
        """
        predictor_config = self.predictor_config
        if predictor_config is None:
            raise NotImplementedError("Could not find PredictorConfig.")
        if not self.predictor_config.predictor_host:
            raise NotImplementedError("Could not find predictor_host.")
        if self.predictor_config.protocol == PredictorProtocol.GRPC_V2.value:
            return await self._grpc_predict(payload, headers)
        else:
            return await self._http_predict(payload, headers, response_headers)

    async def explain(self, payload: Dict, headers: Dict[str, str] = None) -> Dict:
        """`explain` handler can be overridden to implement the model explanation.
        The default implementation calls ``explainer_host`` using the predictor's TLS configuration.

        Args:
            payload: Explainer model inputs passed from preprocess handler.
            headers: Request headers.

        Returns:
            An Explanation for the inference result.

        Raises:
            HTTPStatusError when getting back an error response from the explainer.
        """
        if self.explainer_host is None:
            raise NotImplementedError("Could not find explainer_host.")
        predictor_config: Optional[PredictorConfig] = self.predictor_config
        if predictor_config is None:
            raise NotImplementedError("Could not find PredictorConfig.")

        base = {"content-type": "application/json"}
        if headers is not None and "content-type" in headers:
            base["content-type"] = headers["content-type"]
        explain_headers = append_forwardable_headers(headers, base)

        protocol = "https" if predictor_config.use_ssl else "http"
        # Currently explainer only supports the kserve v1 endpoints
        explain_base_url = EXPLAINER_BASE_URL_FORMAT.format(
            protocol, self.explainer_host
        )
        response = await self._http_client.explain(
            explain_base_url,
            model_name=self.name,
            data=payload,
            headers=explain_headers,
        )
        return response
