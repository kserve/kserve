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
import ipaddress
import socket
from datetime import datetime, timedelta, timezone
from unittest.mock import patch

import grpc
import grpc_testing
import numpy as np
import pandas as pd
import pytest
from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import rsa
from cryptography.x509.oid import NameOID
from google.protobuf.json_format import MessageToDict

from kserve import Model, ModelServer
from kserve.errors import InvalidInput
from kserve.protocol.grpc import (
    grpc_predict_v2_pb2,
    grpc_predict_v2_pb2_grpc,
    servicer,
)
from kserve.protocol.grpc.server import GRPCProcess, GRPCServer
from kserve.protocol.infer_type import serialize_byte_tensor, InferResponse
from kserve.utils.utils import get_predict_response


class DummyModel(Model):
    def __init__(self, name):
        super().__init__(name)
        self.name = name
        self.ready = False

    def load(self):
        self.ready = True

    async def predict(self, request, headers=None):
        outputs = pd.DataFrame(
            {
                "fp32_output": request.get_input_by_name("fp32_input")
                .as_numpy()
                .flatten(),
                "int32_output": request.get_input_by_name("int32_input")
                .as_numpy()
                .flatten(),
                "string_output": request.get_input_by_name("string_input")
                .as_numpy()
                .flatten(),
                "uint8_output": request.get_input_by_name("uint8_input")
                .as_numpy()
                .flatten(),
                "bool_input": request.get_input_by_name("bool_input")
                .as_numpy()
                .flatten(),
            }
        )
        # Fixme: Gets only the 1st element of the input
        # inputs = get_predict_input(request)
        infer_response = get_predict_response(request, outputs, self.name)
        if request.parameters:
            infer_response.parameters = request.parameters
        if request.inputs[0].parameters:
            infer_response.outputs[0].parameters = request.inputs[0].parameters
        return infer_response


class DummyFP16OutputModel(Model):
    def __init__(self, name):
        super().__init__(name)
        self.name = name
        self.ready = False

    def load(self):
        self.ready = True

    async def predict(self, request, headers=None):
        outputs = pd.DataFrame(
            {
                "fp16_output": request.get_input_by_name("fp32_input")
                .as_numpy()
                .astype(np.float16)
                .flatten(),
                "fp32_output": request.get_input_by_name("fp32_input")
                .as_numpy()
                .flatten(),
            }
        )
        # Fixme: Gets only the 1st element of the input
        # inputs = get_predict_input(request)
        infer_response = get_predict_response(request, outputs, self.name)
        if request.parameters:
            infer_response.parameters = request.parameters
        if request.inputs[0].parameters:
            infer_response.outputs[0].parameters = request.inputs[0].parameters
        return infer_response


class DummyFP16InputModel(Model):
    def __init__(self, name):
        super().__init__(name)
        self.name = name
        self.ready = False

    def load(self):
        self.ready = True

    async def predict(self, request, headers=None):
        outputs = pd.DataFrame(
            {
                "int32_output": np.array([1, 2, 3, 4, 5, 6, 7, 8]),
                "fp16_output": request.get_input_by_name("fp16_input")
                .as_numpy()
                .flatten(),
            }
        )
        # Fixme: Gets only the 1st element of the input
        # inputs = get_predict_input(request)
        infer_response = get_predict_response(request, outputs, self.name)
        if request.parameters:
            infer_response.parameters = request.parameters
        if request.inputs[0].parameters:
            infer_response.outputs[0].parameters = request.inputs[0].parameters
        return infer_response


@pytest.fixture(scope="class")
def server():
    server = ModelServer()
    model = DummyModel("TestModel")
    model.load()
    server.register_model(model)
    fp16_output_model = DummyFP16OutputModel("FP16OutputModel")
    fp16_output_model.load()
    server.register_model(fp16_output_model)
    fp16_input_model = DummyFP16InputModel("FP16InputModel")
    fp16_input_model.load()
    server.register_model(fp16_input_model)
    servicers = {
        grpc_predict_v2_pb2.DESCRIPTOR.services_by_name[
            "GRPCInferenceService"
        ]: servicer.InferenceServicer(
            server.dataplane, server.model_repository_extension
        )
    }
    test_server = grpc_testing.server_from_dictionary(
        servicers,
        grpc_testing.strict_real_time(),
    )
    return test_server


@pytest.mark.asyncio
@patch(
    "kserve.protocol.grpc.servicer.to_headers", return_value=[]
)  # To avoid NotImplementedError from trailing_metadata function
async def test_grpc_inputs(mock_to_headers, server):
    request = grpc_predict_v2_pb2.ModelInferRequest(
        model_name="TestModel",
        id="123",
        inputs=[
            {
                "name": "fp32_input",
                "shape": [2, 4],
                "datatype": "FP32",
                "contents": {"fp32_contents": [6.8, 2.8, 4.8, 1.4, 6.0, 3.4, 4.5, 1.6]},
            },
            {
                "name": "int32_input",
                "shape": [2, 4],
                "datatype": "INT32",
                "contents": {"int_contents": [6, 2, 4, 1, 6, 3, 4, 1]},
            },
            {
                "name": "string_input",
                "shape": [8],
                "datatype": "BYTES",
                "contents": {
                    "bytes_contents": [
                        b"Cat",
                        b"Dog",
                        b"Wolf",
                        b"Cat",
                        b"Dog",
                        b"Wolf",
                        b"Dog",
                        b"Wolf",
                    ]
                },
            },
            {
                "name": "uint8_input",
                "shape": [2, 4],
                "datatype": "UINT8",
                "contents": {"uint_contents": [6, 2, 4, 1, 6, 3, 4, 1]},
            },
            {
                "name": "bool_input",
                "shape": [8],
                "datatype": "BOOL",
                "contents": {
                    "bool_contents": [
                        True,
                        False,
                        True,
                        False,
                        True,
                        False,
                        True,
                        False,
                    ]
                },
            },
        ],
    )

    model_infer_method = server.invoke_unary_unary(
        method_descriptor=(
            grpc_predict_v2_pb2.DESCRIPTOR.services_by_name[
                "GRPCInferenceService"
            ].methods_by_name["ModelInfer"]
        ),
        invocation_metadata={},
        request=request,
        timeout=20,
    )

    response, _, code, _ = model_infer_method.termination()
    response = await response
    response_dict = MessageToDict(
        response,
        preserving_proto_field_name=True,
    )
    assert code == grpc.StatusCode.OK
    assert response_dict == {
        "model_name": "TestModel",
        "id": "123",
        "outputs": [
            {
                "name": "fp32_output",
                "datatype": "FP32",
                "shape": ["8"],
                "contents": {"fp32_contents": [6.8, 2.8, 4.8, 1.4, 6.0, 3.4, 4.5, 1.6]},
            },
            {
                "name": "int32_output",
                "datatype": "INT32",
                "shape": ["8"],
                "contents": {"int_contents": [6, 2, 4, 1, 6, 3, 4, 1]},
            },
            {
                "name": "string_output",
                "datatype": "BYTES",
                "shape": ["8"],
                "contents": {
                    "bytes_contents": [
                        "Q2F0",
                        "RG9n",
                        "V29sZg==",
                        "Q2F0",
                        "RG9n",
                        "V29sZg==",
                        "RG9n",
                        "V29sZg==",
                    ]
                },
            },
            {
                "name": "uint8_output",
                "datatype": "UINT8",
                "shape": ["8"],
                "contents": {"uint_contents": [6, 2, 4, 1, 6, 3, 4, 1]},
            },
            {
                "name": "bool_input",
                "datatype": "BOOL",
                "shape": ["8"],
                "contents": {
                    "bool_contents": [
                        True,
                        False,
                        True,
                        False,
                        True,
                        False,
                        True,
                        False,
                    ]
                },
            },
        ],
    }


@pytest.mark.asyncio
@patch(
    "kserve.protocol.grpc.servicer.to_headers", return_value=[]
)  # To avoid NotImplementedError from trailing_metadata function
async def test_grpc_raw_inputs(mock_to_headers, server):
    """
    If we receive raw inputs then, the response also should be in raw output format.
    """
    fp32_data = np.array([6.8, 2.8, 4.8, 1.4, 6.0, 3.4, 4.5, 1.6], dtype=np.float32)
    int32_data = np.array([6, 2, 4, 1, 6, 3, 4, 1], dtype=np.int32)
    str_data = np.array(
        [b"Cat", b"Dog", b"Wolf", b"Cat", b"Dog", b"Wolf", b"Dog", b"Wolf"],
        dtype=np.object_,
    )
    uint8_data = np.array([6, 2, 4, 1, 6, 3, 4, 1], dtype=np.uint8)
    bool_data = np.array(
        [True, False, True, False, True, False, True, False], dtype=np.bool_
    )
    raw_input_contents = [
        fp32_data.tobytes(),
        int32_data.tobytes(),
        serialize_byte_tensor(str_data).item(),
        uint8_data.tobytes(),
        bool_data.tobytes(),
    ]
    request = grpc_predict_v2_pb2.ModelInferRequest(
        model_name="TestModel",
        id="123",
        inputs=[
            {
                "name": "fp32_input",
                "shape": [2, 4],
                "datatype": "FP32",
            },
            {
                "name": "int32_input",
                "shape": [2, 4],
                "datatype": "INT32",
            },
            {
                "name": "string_input",
                "shape": [8],
                "datatype": "BYTES",
            },
            {
                "name": "uint8_input",
                "shape": [2, 4],
                "datatype": "UINT8",
            },
            {
                "name": "bool_input",
                "shape": [8],
                "datatype": "BOOL",
            },
        ],
        raw_input_contents=raw_input_contents,
    )

    model_infer_method = server.invoke_unary_unary(
        method_descriptor=(
            grpc_predict_v2_pb2.DESCRIPTOR.services_by_name[
                "GRPCInferenceService"
            ].methods_by_name["ModelInfer"]
        ),
        invocation_metadata={},
        request=request,
        timeout=20,
    )

    response, _, code, _ = model_infer_method.termination()
    response = await response
    response_dict = MessageToDict(
        response,
        preserving_proto_field_name=True,
    )
    assert code == grpc.StatusCode.OK
    assert response_dict == {
        "model_name": "TestModel",
        "id": "123",
        "outputs": [
            {
                "name": "fp32_output",
                "datatype": "FP32",
                "shape": ["8"],
                "parameters": {"binary_data_size": {"int64_param": "32"}},
            },
            {
                "name": "int32_output",
                "datatype": "INT32",
                "shape": ["8"],
                "parameters": {"binary_data_size": {"int64_param": "32"}},
            },
            {
                "name": "string_output",
                "datatype": "BYTES",
                "shape": ["8"],
                "parameters": {"binary_data_size": {"int64_param": "59"}},
            },
            {
                "name": "uint8_output",
                "datatype": "UINT8",
                "shape": ["8"],
                "parameters": {"binary_data_size": {"int64_param": "8"}},
            },
            {
                "name": "bool_input",
                "datatype": "BOOL",
                "shape": ["8"],
                "parameters": {"binary_data_size": {"int64_param": "8"}},
            },
        ],
        "raw_output_contents": [
            "mpnZQDMzM0CamZlAMzOzPwAAwECamVlAAACQQM3MzD8=",
            "BgAAAAIAAAAEAAAAAQAAAAYAAAADAAAABAAAAAEAAAA=",
            "AwAAAENhdAMAAABEb2cEAAAAV29sZgMAAABDYXQDAAAARG9nBAAAAFdvbGYDAAAARG9nBAAAAFdvbGY=",
            "BgIEAQYDBAE=",
            "AQABAAEAAQA=",
        ],
    }
    infer_response = InferResponse.from_grpc(response)
    assert np.array_equal(infer_response.outputs[0].as_numpy(), fp32_data)
    assert np.array_equal(infer_response.outputs[1].as_numpy(), int32_data)
    assert np.array_equal(infer_response.outputs[2].as_numpy(), str_data)
    assert np.array_equal(infer_response.outputs[3].as_numpy(), uint8_data)
    assert np.array_equal(infer_response.outputs[4].as_numpy(), bool_data)


@pytest.mark.asyncio
@patch(
    "kserve.protocol.grpc.servicer.to_headers", return_value=[]
)  # To avoid NotImplementedError from trailing_metadata function
async def test_grpc_fp16_output(mock_to_headers, server):
    """
    If the output contains FP16 datatype, then the outputs should be returned as raw outputs.
    """
    fp32_data = [6.8, 2.8, 4.8, 1.4, 6.0, 3.4, 4.5, 1.6]
    request = grpc_predict_v2_pb2.ModelInferRequest(
        model_name="FP16OutputModel",
        id="123",
        inputs=[
            {
                "name": "fp32_input",
                "shape": [2, 4],
                "datatype": "FP32",
                "contents": {"fp32_contents": fp32_data},
            },
        ],
    )

    model_infer_method = server.invoke_unary_unary(
        method_descriptor=(
            grpc_predict_v2_pb2.DESCRIPTOR.services_by_name[
                "GRPCInferenceService"
            ].methods_by_name["ModelInfer"]
        ),
        invocation_metadata={},
        request=request,
        timeout=20,
    )

    response, _, code, _ = model_infer_method.termination()
    response = await response
    response_dict = MessageToDict(
        response,
        preserving_proto_field_name=True,
    )
    assert code == grpc.StatusCode.OK
    assert response_dict == {
        "model_name": "FP16OutputModel",
        "id": "123",
        "outputs": [
            {
                "name": "fp16_output",
                "datatype": "FP16",
                "shape": ["8"],
                "parameters": {"binary_data_size": {"int64_param": "16"}},
            },
            {
                "name": "fp32_output",
                "datatype": "FP32",
                "shape": ["8"],
                "parameters": {"binary_data_size": {"int64_param": "32"}},
            },
        ],
        "raw_output_contents": [
            "zUaaQc1Emj0ARs1CgERmPg==",
            "mpnZQDMzM0CamZlAMzOzPwAAwECamVlAAACQQM3MzD8=",
        ],
    }
    infer_response = InferResponse.from_grpc(response)
    assert np.array_equal(
        infer_response.outputs[0].as_numpy(), np.array(fp32_data, dtype=np.float16)
    )
    assert np.array_equal(
        infer_response.outputs[1].as_numpy(), np.array(fp32_data, dtype=np.float32)
    )


@pytest.mark.asyncio
@patch(
    "kserve.protocol.grpc.servicer.to_headers", return_value=[]
)  # To avoid NotImplementedError from trailing_metadata function
async def test_grpc_fp16_input(mock_to_headers, server):
    fp16_data = np.array([6.8, 2.8, 4.8, 1.4, 6.0, 3.4, 4.5, 1.6], dtype=np.float16)
    raw_input_contents = [fp16_data.tobytes()]
    request = grpc_predict_v2_pb2.ModelInferRequest(
        model_name="FP16InputModel",
        id="123",
        inputs=[
            {
                "name": "fp16_input",
                "shape": [2, 4],
                "datatype": "FP16",
            },
        ],
        raw_input_contents=raw_input_contents,
    )

    model_infer_method = server.invoke_unary_unary(
        method_descriptor=(
            grpc_predict_v2_pb2.DESCRIPTOR.services_by_name[
                "GRPCInferenceService"
            ].methods_by_name["ModelInfer"]
        ),
        invocation_metadata={},
        request=request,
        timeout=20,
    )

    response, _, code, _ = model_infer_method.termination()
    response = await response
    response_dict = MessageToDict(
        response,
        preserving_proto_field_name=True,
    )
    assert code == grpc.StatusCode.OK
    assert response_dict == {
        "model_name": "FP16InputModel",
        "id": "123",
        "outputs": [
            {
                "name": "int32_output",
                "datatype": "INT64",
                "shape": ["8"],
                "parameters": {"binary_data_size": {"int64_param": "64"}},
            },
            {
                "name": "fp16_output",
                "datatype": "FP16",
                "shape": ["8"],
                "parameters": {"binary_data_size": {"int64_param": "16"}},
            },
        ],
        "raw_output_contents": [
            "AQAAAAAAAAACAAAAAAAAAAMAAAAAAAAABAAAAAAAAAAFAAAAAAAAAAYAAAAAAAAABwAAAAAAAAAIAAAAAAAAAA==",
            "zUaaQc1Emj0ARs1CgERmPg==",
        ],
    }
    infer_response = InferResponse.from_grpc(response)
    assert np.array_equal(infer_response.outputs[1].as_numpy(), fp16_data)


@pytest.mark.asyncio
@patch(
    "kserve.protocol.grpc.servicer.to_headers", return_value=[]
)  # To avoid NotImplementedError from trailing_metadata function
async def test_grpc_raw_inputs_with_missing_input_data(mock_to_headers, server):
    """
    Server should raise InvalidInput if raw_input_contents missing some input data.
    """
    raw_input_contents = [
        np.array([6.8, 2.8, 4.8, 1.4, 6.0, 3.4, 4.5, 1.6], dtype=np.float32).tobytes(),
        np.array([6, 2, 4, 1, 6, 3, 4, 1], dtype=np.int32).tobytes(),
    ]
    request = grpc_predict_v2_pb2.ModelInferRequest(
        model_name="TestModel",
        id="123",
        inputs=[
            {
                "name": "fp32_input",
                "shape": [2, 4],
                "datatype": "FP32",
            },
            {
                "name": "int32_input",
                "shape": [2, 4],
                "datatype": "INT32",
            },
            {
                "name": "string_input",
                "shape": [8],
                "datatype": "BYTES",
            },
        ],
        raw_input_contents=raw_input_contents,
    )

    model_infer_method = server.invoke_unary_unary(
        method_descriptor=(
            grpc_predict_v2_pb2.DESCRIPTOR.services_by_name[
                "GRPCInferenceService"
            ].methods_by_name["ModelInfer"]
        ),
        invocation_metadata={},
        request=request,
        timeout=20,
    )

    with pytest.raises(InvalidInput):
        response, _, _, _ = model_infer_method.termination()
        _ = await response


@pytest.mark.asyncio
@patch(
    "kserve.protocol.grpc.servicer.to_headers", return_value=[]
)  # To avoid NotImplementedError from trailing_metadata function
async def test_grpc_raw_inputs_with_contents_specified(mock_to_headers, server):
    """
    Server should raise InvalidInput if both contents and raw_input_contents specified.
    """
    raw_input_contents = [
        np.array([6.8, 2.8, 4.8, 1.4, 6.0, 3.4, 4.5, 1.6], dtype=np.float32).tobytes(),
        np.array([6, 2, 4, 1, 6, 3, 4, 1], dtype=np.int32).tobytes(),
        serialize_byte_tensor(
            np.array(
                [b"Cat", b"Dog", b"Wolf", b"Cat", b"Dog", b"Wolf", b"Dog", b"Wolf"],
                dtype=np.object_,
            )
        ).item(),
        np.array([6, 2, 4, 1, 6, 3, 4, 1], dtype=np.uint8).tobytes(),
        np.array(
            [True, False, True, False, True, False, True, False], dtype=np.bool_
        ).tobytes(),
    ]
    request = grpc_predict_v2_pb2.ModelInferRequest(
        model_name="TestModel",
        id="123",
        inputs=[
            {
                "name": "fp32_input",
                "shape": [2, 4],
                "datatype": "FP32",
            },
            {
                "name": "int32_input",
                "shape": [2, 4],
                "datatype": "INT32",
            },
            {
                "name": "string_input",
                "shape": [8],
                "datatype": "BYTES",
            },
            {
                "name": "uint8_input",
                "shape": [2, 4],
                "datatype": "UINT8",
                "contents": {
                    "uint_contents": [6, 2, 4, 1, 6, 3, 4, 1],
                },
            },
            {
                "name": "bool_input",
                "shape": [8],
                "datatype": "BOOL",
            },
        ],
        raw_input_contents=raw_input_contents,
    )

    model_infer_method = server.invoke_unary_unary(
        method_descriptor=(
            grpc_predict_v2_pb2.DESCRIPTOR.services_by_name[
                "GRPCInferenceService"
            ].methods_by_name["ModelInfer"]
        ),
        invocation_metadata={},
        request=request,
        timeout=20,
    )

    with pytest.raises(InvalidInput):
        response, _, _, _ = model_infer_method.termination()
        _ = await response


def _write_tls_certificate(tmp_path):
    key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "localhost")])
    now = datetime.now(timezone.utc)
    certificate = (
        x509.CertificateBuilder()
        .subject_name(name)
        .issuer_name(name)
        .public_key(key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - timedelta(minutes=5))
        .not_valid_after(now + timedelta(hours=1))
        .add_extension(
            x509.SubjectAlternativeName(
                [
                    x509.DNSName("localhost"),
                    x509.IPAddress(ipaddress.ip_address("127.0.0.1")),
                ]
            ),
            critical=False,
        )
        .sign(key, hashes.SHA256())
    )
    cert_path = tmp_path / "tls.crt"
    key_path = tmp_path / "tls.key"
    cert_path.write_bytes(certificate.public_bytes(serialization.Encoding.PEM))
    key_path.write_bytes(
        key.private_bytes(
            serialization.Encoding.PEM,
            serialization.PrivateFormat.TraditionalOpenSSL,
            serialization.NoEncryption(),
        )
    )
    return cert_path, key_path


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
async def test_grpc_server_serves_tls_when_configured(tmp_path):
    """A configured certificate and key move the gRPC server to a secure port:
    a client trusting the certificate reaches it, a plaintext client does not."""
    cert_path, key_path = _write_tls_certificate(tmp_path)
    model_server = ModelServer()
    port = _free_port()
    server = GRPCServer(
        port,
        model_server.dataplane,
        model_server.model_repository_extension,
        kwargs={
            "grpc_max_send_message_length": 8 * 1024 * 1024,
            "grpc_max_receive_message_length": 8 * 1024 * 1024,
        },
        grace_period=0,
        ssl_certfile=str(cert_path),
        ssl_keyfile=str(key_path),
    )
    task = asyncio.create_task(server.start(1))

    credentials = grpc.ssl_channel_credentials(root_certificates=cert_path.read_bytes())
    channel = grpc.aio.secure_channel(
        f"127.0.0.1:{port}",
        credentials,
        options=[("grpc.ssl_target_name_override", "localhost")],
    )
    try:
        response = await _wait_until_live(
            grpc_predict_v2_pb2_grpc.GRPCInferenceServiceStub(channel)
        )
        assert response.live

        insecure = grpc.aio.insecure_channel(f"127.0.0.1:{port}")
        try:
            with pytest.raises(grpc.aio.AioRpcError):
                await grpc_predict_v2_pb2_grpc.GRPCInferenceServiceStub(
                    insecure
                ).ServerLive(grpc_predict_v2_pb2.ServerLiveRequest(), timeout=2)
        finally:
            await insecure.close()
    finally:
        await channel.close()
        await server.stop()
        await task


def _write_mtls_certificates(tmp_path):
    now = datetime.now(timezone.utc)
    ca_key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    ca_name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "test-ca")])
    ca_cert = (
        x509.CertificateBuilder()
        .subject_name(ca_name)
        .issuer_name(ca_name)
        .public_key(ca_key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - timedelta(minutes=5))
        .not_valid_after(now + timedelta(hours=1))
        .add_extension(x509.BasicConstraints(ca=True, path_length=None), critical=True)
        .sign(ca_key, hashes.SHA256())
    )

    def leaf(common_name, subject_alt_name=None):
        key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
        builder = (
            x509.CertificateBuilder()
            .subject_name(
                x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, common_name)])
            )
            .issuer_name(ca_name)
            .public_key(key.public_key())
            .serial_number(x509.random_serial_number())
            .not_valid_before(now - timedelta(minutes=5))
            .not_valid_after(now + timedelta(hours=1))
            .add_extension(
                x509.BasicConstraints(ca=False, path_length=None), critical=True
            )
        )
        if subject_alt_name is not None:
            builder = builder.add_extension(subject_alt_name, critical=False)
        return builder.sign(ca_key, hashes.SHA256()), key

    def write(name, certificate, key):
        cert_path = tmp_path / f"{name}.crt"
        key_path = tmp_path / f"{name}.key"
        cert_path.write_bytes(certificate.public_bytes(serialization.Encoding.PEM))
        key_path.write_bytes(
            key.private_bytes(
                serialization.Encoding.PEM,
                serialization.PrivateFormat.TraditionalOpenSSL,
                serialization.NoEncryption(),
            )
        )
        return cert_path, key_path

    server_cert, server_key = leaf(
        "localhost",
        x509.SubjectAlternativeName(
            [
                x509.DNSName("localhost"),
                x509.IPAddress(ipaddress.ip_address("127.0.0.1")),
            ]
        ),
    )
    client_cert, client_key = leaf("client")
    ca_cert_path, _ = write("ca", ca_cert, ca_key)
    server_cert_path, server_key_path = write("server", server_cert, server_key)
    client_cert_path, client_key_path = write("client", client_cert, client_key)
    return {
        "ca": ca_cert_path,
        "server_cert": server_cert_path,
        "server_key": server_key_path,
        "client_cert": client_cert_path,
        "client_key": client_key_path,
    }


@pytest.mark.asyncio
async def test_grpc_server_requires_a_client_certificate_when_a_ca_is_configured(
    tmp_path,
):
    """A configured client CA makes the gRPC server reject a client that
    presents no certificate, and accept one signed by the CA."""
    paths = _write_mtls_certificates(tmp_path)
    model_server = ModelServer()
    port = _free_port()
    server = GRPCServer(
        port,
        model_server.dataplane,
        model_server.model_repository_extension,
        kwargs={
            "grpc_max_send_message_length": 8 * 1024 * 1024,
            "grpc_max_receive_message_length": 8 * 1024 * 1024,
        },
        grace_period=0,
        ssl_certfile=str(paths["server_cert"]),
        ssl_keyfile=str(paths["server_key"]),
        ssl_ca_cert=str(paths["ca"]),
    )
    task = asyncio.create_task(server.start(1))

    ca = paths["ca"].read_bytes()
    client_credentials = grpc.ssl_channel_credentials(
        root_certificates=ca,
        private_key=paths["client_key"].read_bytes(),
        certificate_chain=paths["client_cert"].read_bytes(),
    )
    channel = grpc.aio.secure_channel(
        f"127.0.0.1:{port}",
        client_credentials,
        options=[("grpc.ssl_target_name_override", "localhost")],
    )
    anonymous = grpc.aio.secure_channel(
        f"127.0.0.1:{port}",
        grpc.ssl_channel_credentials(root_certificates=ca),
        options=[("grpc.ssl_target_name_override", "localhost")],
    )
    try:
        response = await _wait_until_live(
            grpc_predict_v2_pb2_grpc.GRPCInferenceServiceStub(channel)
        )
        assert response.live

        with pytest.raises(grpc.aio.AioRpcError):
            await grpc_predict_v2_pb2_grpc.GRPCInferenceServiceStub(
                anonymous
            ).ServerLive(grpc_predict_v2_pb2.ServerLiveRequest(), timeout=2)
    finally:
        await channel.close()
        await anonymous.close()
        await server.stop()
        await task


def test_grpc_server_rejects_partial_tls_configuration():
    """Direct callers get the same certificate, key and CA checks as the CLI,
    so a partial configuration cannot fall back to an insecure port."""
    with pytest.raises(ValueError, match="ssl_certfile and ssl_keyfile"):
        GRPCServer(8081, None, None, kwargs={}, ssl_certfile="server.crt")
    with pytest.raises(ValueError, match="ssl_certfile and ssl_keyfile"):
        GRPCProcess(8081, 1, None, None, kwargs={}, ssl_keyfile="server.key")
    with pytest.raises(ValueError, match="requires ssl_certfile"):
        GRPCServer(8081, None, None, kwargs={}, ssl_ca_cert="ca.crt")


@pytest.mark.asyncio
async def test_grpc_server_reloads_a_rotated_certificate(tmp_path):
    """A replaced certificate is used on the next handshake, and when the
    replacement cannot be read the last good certificate keeps serving."""
    cert_path, key_path = _write_tls_certificate(tmp_path)
    model_server = ModelServer()
    port = _free_port()
    server = GRPCServer(
        port,
        model_server.dataplane,
        model_server.model_repository_extension,
        kwargs={
            "grpc_max_send_message_length": 8 * 1024 * 1024,
            "grpc_max_receive_message_length": 8 * 1024 * 1024,
        },
        grace_period=0,
        ssl_certfile=str(cert_path),
        ssl_keyfile=str(key_path),
    )
    task = asyncio.create_task(server.start(1))

    def secure_channel(certificate: bytes):
        return grpc.aio.secure_channel(
            f"127.0.0.1:{port}",
            grpc.ssl_channel_credentials(root_certificates=certificate),
            options=[("grpc.ssl_target_name_override", "localhost")],
        )

    first = secure_channel(cert_path.read_bytes())
    try:
        response = await _wait_until_live(
            grpc_predict_v2_pb2_grpc.GRPCInferenceServiceStub(first)
        )
        assert response.live

        # Rotate the certificate in place: a fresh channel must trust the new one.
        rotated_cert_path, rotated_key_path = _write_tls_certificate(tmp_path)
        rotated_certificate = rotated_cert_path.read_bytes()
        second = secure_channel(rotated_certificate)
        try:
            response = await _wait_until_live(
                grpc_predict_v2_pb2_grpc.GRPCInferenceServiceStub(second)
            )
            assert response.live
        finally:
            await second.close()

        # An unreadable replacement keeps the last good certificate serving.
        rotated_cert_path.unlink()
        rotated_key_path.unlink()
        third = secure_channel(rotated_certificate)
        try:
            response = await _wait_until_live(
                grpc_predict_v2_pb2_grpc.GRPCInferenceServiceStub(third)
            )
            assert response.live
        finally:
            await third.close()
    finally:
        await first.close()
        await server.stop()
        await task


@pytest.mark.asyncio
async def test_grpc_server_treats_an_empty_ca_as_no_client_auth(tmp_path):
    """An empty CA string means no client authentication, matching the
    validation that already treats it as unset."""
    cert_path, key_path = _write_tls_certificate(tmp_path)
    model_server = ModelServer()
    port = _free_port()
    server = GRPCServer(
        port,
        model_server.dataplane,
        model_server.model_repository_extension,
        kwargs={
            "grpc_max_send_message_length": 8 * 1024 * 1024,
            "grpc_max_receive_message_length": 8 * 1024 * 1024,
        },
        grace_period=0,
        ssl_certfile=str(cert_path),
        ssl_keyfile=str(key_path),
        ssl_ca_cert="",
    )
    task = asyncio.create_task(server.start(1))
    channel = grpc.aio.secure_channel(
        f"127.0.0.1:{port}",
        grpc.ssl_channel_credentials(root_certificates=cert_path.read_bytes()),
        options=[("grpc.ssl_target_name_override", "localhost")],
    )
    try:
        response = await _wait_until_live(
            grpc_predict_v2_pb2_grpc.GRPCInferenceServiceStub(channel)
        )
        assert response.live
    finally:
        await channel.close()
        await server.stop()
        await task
