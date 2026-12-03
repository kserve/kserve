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
import multiprocessing
from concurrent import futures
from pathlib import Path

import grpc
from grpc import aio
from opentelemetry.instrumentation.grpc import aio_server_interceptor, filters

from kserve.logging import logger
from kserve.protocol.dataplane import DataPlane
from kserve.protocol.model_repository_extension import ModelRepositoryExtension
from kserve.protocol.tracing import get_tracer_provider

from . import grpc_predict_v2_pb2_grpc
from .interceptors import ExceptionToStatusInterceptor, LoggingInterceptor
from .servicer import InferenceServicer


def _validate_tls_config(
    ssl_certfile: str | None, ssl_keyfile: str | None, ssl_ca_cert: str | None
) -> None:
    """Reject a partial TLS configuration instead of serving plaintext.

    Callers other than ModelServer construct these classes directly, so the
    certificate, key and CA checks cannot live only in the CLI layer: without
    them a lone certificate or CA would fall back to an insecure port."""
    if bool(ssl_certfile) != bool(ssl_keyfile):
        raise ValueError(
            "grpc ssl_certfile and ssl_keyfile must be configured together"
        )
    if ssl_ca_cert and not ssl_certfile:
        raise ValueError("grpc ssl_ca_cert requires ssl_certfile and ssl_keyfile")


class GRPCServer:
    def __init__(
        self,
        port: int,
        data_plane: DataPlane,
        model_repository_extension: ModelRepositoryExtension,
        kwargs: dict,
        grace_period: int = 30,
        ssl_certfile: str | None = None,
        ssl_keyfile: str | None = None,
        ssl_ca_cert: str | None = None,
    ):
        _validate_tls_config(ssl_certfile, ssl_keyfile, ssl_ca_cert)
        self._port = port
        self._data_plane = data_plane
        self._model_repository_extension = model_repository_extension
        self._server = None
        self._grace_period = grace_period
        self._kwargs = kwargs
        self._ssl_certfile = ssl_certfile
        self._ssl_keyfile = ssl_keyfile
        self._ssl_ca_cert = ssl_ca_cert

    def _server_credentials(self) -> grpc.ServerCredentials | None:
        """TLS credentials for the gRPC server, or None to serve plaintext.

        Certificates are read again on every handshake, so a rotated certificate
        or key is used without restarting the server, as on the REST side. A
        failed reread keeps the last good credentials rather than taking the
        server down mid-rotation."""
        if not (self._ssl_certfile and self._ssl_keyfile):
            return None

        def read() -> grpc.ServerCertificateConfiguration:
            cert = Path(self._ssl_certfile).read_bytes()
            key = Path(self._ssl_keyfile).read_bytes()
            roots = Path(self._ssl_ca_cert).read_bytes() if self._ssl_ca_cert else None
            return grpc.ssl_server_certificate_configuration(
                [(key, cert)], root_certificates=roots
            )

        last = read()  # an unreadable certificate or key fails at startup

        def fetch() -> grpc.ServerCertificateConfiguration:
            nonlocal last
            try:
                last = read()
            except (OSError, ValueError) as e:
                logger.warning(
                    "Could not reload the gRPC TLS certificate, keeping the "
                    "previous one: %s",
                    e,
                )
            return last

        return grpc.dynamic_ssl_server_credentials(
            last, fetch, require_client_authentication=self._ssl_ca_cert is not None
        )

    async def start(self, max_workers):
        inference_servicer = InferenceServicer(
            self._data_plane, self._model_repository_extension
        )
        interceptors = [LoggingInterceptor(), ExceptionToStatusInterceptor()]
        if tracer_provider := get_tracer_provider():
            excluded_urls = filters.negate(
                filters.any_of(
                    filters.full_method_name(
                        "/inference.GRPCInferenceService/ServerLive"
                    ),
                    filters.full_method_name(
                        "/inference.GRPCInferenceService/ServerReady"
                    ),
                    filters.full_method_name(
                        "/inference.GRPCInferenceService/ModelReady"
                    ),
                )
            )
            interceptors.append(
                aio_server_interceptor(
                    tracer_provider=tracer_provider, filter_=excluded_urls
                )
            )
        self._server = aio.server(
            futures.ThreadPoolExecutor(max_workers=max_workers),
            interceptors=interceptors,
            options=[
                (
                    "grpc.max_send_message_length",
                    self._kwargs.get("grpc_max_send_message_length"),
                ),
                (
                    "grpc.max_receive_message_length",
                    self._kwargs.get("grpc_max_receive_message_length"),
                ),
            ],
        )
        grpc_predict_v2_pb2_grpc.add_GRPCInferenceServiceServicer_to_server(
            inference_servicer, self._server
        )

        listen_addr = f"[::]:{self._port}"
        credentials = self._server_credentials()
        if credentials is not None:
            self._server.add_secure_port(listen_addr, credentials)
            logger.info("Starting gRPC server with TLS on %s", listen_addr)
        else:
            self._server.add_insecure_port(listen_addr)
            logger.info("Starting gRPC server on %s", listen_addr)
        logger.info(f"Starting gRPC server with {max_workers} workers")
        await self._server.start()
        await self._server.wait_for_termination()

    async def stop(self, sig: int = None):
        if self._server:
            logger.info("Waiting for gRPC server shutdown")
            await self._server.stop(grace=self._grace_period)
            logger.info("gRPC server shutdown complete")


class GRPCProcess(multiprocessing.Process):
    def __init__(
        self,
        port: int,
        max_threads: int,
        data_plane: DataPlane,
        model_repository_extension: ModelRepositoryExtension,
        kwargs: dict,
        ssl_certfile: str | None = None,
        ssl_keyfile: str | None = None,
        ssl_ca_cert: str | None = None,
    ):
        super().__init__()
        _validate_tls_config(ssl_certfile, ssl_keyfile, ssl_ca_cert)
        self._data_plane = data_plane
        self._model_repository_extension = model_repository_extension
        self._port = port
        self._max_threads = max_threads
        self._server = None
        self._kwargs = kwargs
        self._ssl_certfile = ssl_certfile
        self._ssl_keyfile = ssl_keyfile
        self._ssl_ca_cert = ssl_ca_cert

    def stop(self):
        if self._server:
            self._server.stop()

    def run(self):
        self._server = GRPCServer(
            self._port,
            self._data_plane,
            self._model_repository_extension,
            kwargs=self._kwargs,
            ssl_certfile=self._ssl_certfile,
            ssl_keyfile=self._ssl_keyfile,
            ssl_ca_cert=self._ssl_ca_cert,
        )
        asyncio.run(self._server.start(self._max_threads))
