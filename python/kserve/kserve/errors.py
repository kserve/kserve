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

from http import HTTPStatus

import grpc
import httpx2
from fastapi.responses import JSONResponse

from .logging import logger


class ModelMissingError(Exception):
    def __init__(self, path):
        self.path = path

    def __str__(self):
        return str(self.path)


class InferenceError(RuntimeError):
    def __init__(self, reason, status=None, debug_details=None):
        self.reason = reason
        self.status = status
        self.debug_details = debug_details

    def __str__(self):
        msg = super().__str__() if self.reason is None else self.reason
        if self.status is not None:
            msg = "[" + self.status + "] " + msg
        return msg


class InvalidInput(ValueError):
    """
    Exception class indicating invalid input arguments.
    HTTP Servers should return HTTP_400 (Bad Request).
    """

    def __init__(self, reason):
        self.reason = reason

    def __str__(self):
        return self.reason


class ModelNotFound(Exception):
    """
    Exception class indicating requested model does not exist.
    HTTP Servers should return HTTP_404 (Not Found).
    """

    def __init__(self, model_name=None):
        self.reason = f"Model with name {model_name} does not exist."

    def __str__(self):
        return self.reason


class WorkersShouldBeLessThanMaxWorkersError(Exception):
    """
    Exception class indicating provided workers greater than the maximum workers allowed.
    HTTP Servers should return HTTP_404 (Not Found).
    """

    def __init__(self, max_workers=None):
        self.reason = f"Workers cannot be greater than {max_workers}"

    def __str__(self):
        return self.reason


class ModelNotReady(RuntimeError):
    def __init__(self, model_name: str, detail: str = None):
        self.model_name = model_name
        self.error_msg = f"Model with name {self.model_name} is not ready."
        if detail:
            self.error_msg = self.error_msg + " " + detail

    def __str__(self):
        return self.error_msg


class UnsupportedProtocol(Exception):
    """
    Exception class indicating requested protocol is not supported.
    """

    def __init__(self, protocol_version=None):
        self.reason = f"Unsupported protocol {protocol_version}."

    def __str__(self):
        return self.reason


class ServerNotReady(RuntimeError):
    def __init__(self, detail: str = None):
        self.error_msg = "Server is not ready."
        if detail:
            self.error_msg = self.error_msg + " " + detail

    def __str__(self):
        return self.error_msg


class ServerNotLive(RuntimeError):
    def __init__(self, detail: str = None):
        self.error_msg = "Server is not live."
        if detail:
            self.error_msg = self.error_msg + " " + detail

    def __str__(self):
        return self.error_msg


async def exception_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.INTERNAL_SERVER_ERROR, content={"error": str(exc)}
    )


async def invalid_input_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(status_code=HTTPStatus.BAD_REQUEST, content={"error": str(exc)})


async def inference_error_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.INTERNAL_SERVER_ERROR, content={"error": str(exc)}
    )


async def generic_exception_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.INTERNAL_SERVER_ERROR,
        content={"error": f"{type(exc).__name__} : {str(exc)}"},
    )


async def upstream_http_status_error_handler(_, exc: httpx2.HTTPStatusError):
    """Return the status of a failed call to an upstream service, such as a
    transformer's predictor, instead of turning every upstream error into a 500.
    """
    logger.error("Exception:", exc_info=exc)
    status = exc.response.status_code
    if not 400 <= status <= 599:
        status = HTTPStatus.BAD_GATEWAY
    return JSONResponse(status_code=status, content={"error": str(exc)})


async def upstream_timeout_handler(_, exc: httpx2.TimeoutException):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.GATEWAY_TIMEOUT,
        content={"error": f"Timed out waiting for upstream service: {exc}"},
    )


async def upstream_transport_error_handler(_, exc: httpx2.TransportError):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.BAD_GATEWAY,
        content={"error": f"Failed to reach upstream service: {exc}"},
    )


_GRPC_TO_HTTP_STATUS = {
    grpc.StatusCode.INVALID_ARGUMENT: HTTPStatus.BAD_REQUEST,
    grpc.StatusCode.OUT_OF_RANGE: HTTPStatus.BAD_REQUEST,
    grpc.StatusCode.FAILED_PRECONDITION: HTTPStatus.BAD_REQUEST,
    grpc.StatusCode.UNAUTHENTICATED: HTTPStatus.UNAUTHORIZED,
    grpc.StatusCode.PERMISSION_DENIED: HTTPStatus.FORBIDDEN,
    grpc.StatusCode.NOT_FOUND: HTTPStatus.NOT_FOUND,
    grpc.StatusCode.ALREADY_EXISTS: HTTPStatus.CONFLICT,
    grpc.StatusCode.ABORTED: HTTPStatus.CONFLICT,
    grpc.StatusCode.RESOURCE_EXHAUSTED: HTTPStatus.TOO_MANY_REQUESTS,
    grpc.StatusCode.CANCELLED: HTTPStatus.GATEWAY_TIMEOUT,
    grpc.StatusCode.DEADLINE_EXCEEDED: HTTPStatus.GATEWAY_TIMEOUT,
    grpc.StatusCode.UNIMPLEMENTED: HTTPStatus.NOT_IMPLEMENTED,
    grpc.StatusCode.UNAVAILABLE: HTTPStatus.SERVICE_UNAVAILABLE,
}


async def upstream_grpc_error_handler(_, exc: grpc.RpcError):
    """Map the status of a failed gRPC call to an upstream service, such as a
    transformer's predictor, to the matching HTTP status.
    """
    logger.error("Exception:", exc_info=exc)
    code = exc.code() if callable(getattr(exc, "code", None)) else None
    details = exc.details() if callable(getattr(exc, "details", None)) else None
    status = _GRPC_TO_HTTP_STATUS.get(code, HTTPStatus.INTERNAL_SERVER_ERROR)
    message = details or str(exc)
    if code is not None:
        message = f"{code.name}: {message}"
    return JSONResponse(status_code=status, content={"error": message})


async def model_not_found_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(status_code=HTTPStatus.NOT_FOUND, content={"error": str(exc)})


async def model_not_ready_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.SERVICE_UNAVAILABLE, content={"error": str(exc)}
    )


async def not_implemented_error_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.NOT_IMPLEMENTED, content={"error": str(exc)}
    )


async def unsupported_protocol_error_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.NOT_IMPLEMENTED, content={"error": str(exc)}
    )


async def server_not_ready_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.SERVICE_UNAVAILABLE, content={"error": str(exc)}
    )


async def server_not_live_handler(_, exc):
    logger.error("Exception:", exc_info=exc)
    return JSONResponse(
        status_code=HTTPStatus.SERVICE_UNAVAILABLE, content={"error": str(exc)}
    )


class NoModelReady(RuntimeError):
    def __init__(self, models: [], detail: str = None):
        self.models = models
        self.detail = detail

    def __str__(self):
        model_name_list = [model.name for model in self.models]
        if len(model_name_list) == 1:
            self.error_msg = f"Model with name {model_name_list[0]} is not ready."
        else:
            self.error_msg = (
                f"Models with names {','.join(model_name_list)} are not ready."
            )
        if self.detail:
            self.error_msg = self.error_msg + " " + self.detail
        return self.error_msg
