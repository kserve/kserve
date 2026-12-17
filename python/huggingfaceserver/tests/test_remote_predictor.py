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

import numpy as np
import pytest
import torch
from transformers import (
    BertConfig,
    BertForSequenceClassification,
    BertTokenizerFast,
)

from kserve import context as kserve_context
from kserve.predictor_config import PredictorConfig
from kserve.protocol.infer_type import InferOutput, InferRequest, InferResponse
from huggingfaceserver.encoder_model import HuggingfaceEncoderModel
from huggingfaceserver.task import MLTask

VOCAB = ["[PAD]", "[UNK]", "[CLS]", "[SEP]", "[MASK]", "hello", "world", "the", "cat"]


@pytest.fixture
def tiny_bert_dir(tmp_path):
    vocab_file = tmp_path / "vocab.txt"
    vocab_file.write_text("\n".join(VOCAB))
    BertTokenizerFast(str(vocab_file)).save_pretrained(tmp_path)
    config = BertConfig(
        vocab_size=len(VOCAB),
        hidden_size=8,
        num_hidden_layers=1,
        num_attention_heads=2,
        intermediate_size=16,
        max_position_embeddings=32,
        num_labels=3,
        architectures=["BertForSequenceClassification"],
    )
    torch.manual_seed(0)
    BertForSequenceClassification(config).save_pretrained(tmp_path)
    return tmp_path


@pytest.fixture
def remote_encoder(tiny_bert_dir):
    token = kserve_context._predictor_config_var.set(
        PredictorConfig("predictor:8081", "grpc-v2")
    )
    model = HuggingfaceEncoderModel(
        "tiny-bert", model_id_or_path=tiny_bert_dir, return_raw_logits=True
    )
    model.load()
    yield model
    kserve_context._predictor_config_var.reset(token)


@pytest.fixture
def remote_embedder(tiny_bert_dir):
    token = kserve_context._predictor_config_var.set(
        PredictorConfig("predictor:8081", "grpc-v2")
    )
    model = HuggingfaceEncoderModel(
        "tiny-bert", model_id_or_path=tiny_bert_dir, task=MLTask.text_embedding
    )
    model.load()
    yield model
    kserve_context._predictor_config_var.reset(token)


def _predictor_response(logits: np.ndarray, grpc: bool):
    output = InferOutput("logits", list(logits.shape), "FP32")
    if grpc:
        # A gRPC predictor answering raw inputs puts the tensor in raw_output_contents.
        output.set_data_from_numpy(logits, binary_data=True)
        response = InferResponse("1", "tiny-bert", [output], use_binary_outputs=True)
        return InferResponse.from_grpc(response.to_grpc())
    output.set_data_from_numpy(logits, binary_data=False)
    response = InferResponse("1", "tiny-bert", [output])
    rest_body, _ = response.to_rest()
    return InferResponse.from_rest(rest_body)


@pytest.mark.parametrize("grpc", [True, False], ids=["grpc", "rest"])
def test_postprocess_decodes_remote_predictor_response(remote_encoder, grpc):
    ctx = {}
    request = remote_encoder.preprocess({"instances": ["hello world", "the cat"]}, ctx)
    assert isinstance(request, InferRequest)
    logits = np.array([[0.5, -1.25, 2.0], [3.0, 0.25, -0.5]], dtype=np.float32)

    result = remote_encoder.postprocess(_predictor_response(logits, grpc), ctx)

    got = [[row[j] for j in range(3)] for row in result["predictions"]]
    np.testing.assert_allclose(got, logits)


@pytest.mark.parametrize("grpc", [True, False], ids=["grpc", "rest"])
def test_postprocess_pools_remote_embeddings(remote_embedder, grpc):
    ctx = {}
    request = remote_embedder.preprocess({"instances": ["hello world", "cat"]}, ctx)
    assert isinstance(request, InferRequest)
    mask = next(i for i in request.inputs if i.name == "attention_mask").as_numpy()
    assert mask.tolist() == [[1, 1, 1, 1], [1, 1, 1, 0]]
    rng = np.random.default_rng(0)
    hidden = rng.standard_normal((2, 4, 8)).astype(np.float32)

    result = remote_embedder.postprocess(_predictor_response(hidden, grpc), ctx)

    lengths = mask.sum(axis=1)
    expected = np.stack([hidden[i, : lengths[i]].mean(axis=0) for i in range(2)])
    expected /= np.linalg.norm(expected, axis=1, keepdims=True)
    np.testing.assert_allclose(result["predictions"], expected, rtol=1e-5)
