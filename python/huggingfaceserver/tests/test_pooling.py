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

"""Model-free tests for the text embedding pooling mode."""

import json

import pytest
import torch

from huggingfaceserver.utils import _pooling, get_pooling_mode


def _write_sentence_transformers_model(path, pooling_config, module_type=None):
    modules = [
        {"idx": 0, "name": "0", "path": "", "type": "Transformer"},
        {
            "idx": 1,
            "name": "1",
            "path": "1_Pooling",
            "type": module_type or "sentence_transformers.models.Pooling",
        },
        {"idx": 2, "name": "2", "path": "2_Normalize", "type": "Normalize"},
    ]
    (path / "modules.json").write_text(json.dumps(modules))
    (path / "1_Pooling").mkdir()
    (path / "1_Pooling" / "config.json").write_text(json.dumps(pooling_config))


def _legacy_config(**modes):
    config = {
        "word_embedding_dimension": 4,
        "pooling_mode_cls_token": False,
        "pooling_mode_mean_tokens": False,
        "pooling_mode_max_tokens": False,
        "pooling_mode_mean_sqrt_len_tokens": False,
        "pooling_mode_weightedmean_tokens": False,
        "pooling_mode_lasttoken": False,
    }
    config.update(modes)
    return config


@pytest.mark.parametrize(
    "config, expected",
    [
        # BGE, mxbai-embed-large, granite-embedding
        (_legacy_config(pooling_mode_cls_token=True), "cls"),
        # all-MiniLM-L6-v2, e5
        (_legacy_config(pooling_mode_mean_tokens=True), "mean"),
        # Qwen3-Embedding, e5-mistral
        (_legacy_config(pooling_mode_lasttoken=True), "lasttoken"),
        (_legacy_config(pooling_mode_max_tokens=True), "max"),
        # sentence-transformers >= 6 writes a single pooling_mode key
        ({"embedding_dimension": 4, "pooling_mode": "cls"}, "cls"),
        # Unsupported or combined modes fall back to mean pooling
        (_legacy_config(pooling_mode_weightedmean_tokens=True), "mean"),
        ({"embedding_dimension": 4, "pooling_mode": ["cls", "mean"]}, "mean"),
    ],
)
def test_get_pooling_mode(tmp_path, config, expected):
    _write_sentence_transformers_model(tmp_path, config)
    assert get_pooling_mode(tmp_path) == expected


def test_get_pooling_mode_new_module_type(tmp_path):
    _write_sentence_transformers_model(
        tmp_path,
        {"embedding_dimension": 4, "pooling_mode": "lasttoken"},
        module_type="sentence_transformers.sentence_transformer.modules.Pooling",
    )
    assert get_pooling_mode(tmp_path) == "lasttoken"


def test_get_pooling_mode_without_sentence_transformers_config(tmp_path):
    assert get_pooling_mode(tmp_path) == "mean"


@pytest.fixture
def token_embeddings():
    # [batch=2, seq_len=3, hidden=2]; the second sequence has one padding token.
    return torch.tensor(
        [
            [[1.0, 2.0], [3.0, 0.0], [5.0, 4.0]],
            [[2.0, 1.0], [4.0, 6.0], [9.0, 9.0]],
        ]
    )


@pytest.mark.parametrize(
    "mode, attention_mask, expected",
    [
        ("cls", [[1, 1, 1], [1, 1, 0]], [[1.0, 2.0], [2.0, 1.0]]),
        ("mean", [[1, 1, 1], [1, 1, 0]], [[3.0, 2.0], [3.0, 3.5]]),
        ("max", [[1, 1, 1], [1, 1, 0]], [[5.0, 4.0], [4.0, 6.0]]),
        ("lasttoken", [[1, 1, 1], [1, 1, 0]], [[5.0, 4.0], [4.0, 6.0]]),
        # left padding
        ("lasttoken", [[1, 1, 1], [0, 1, 1]], [[5.0, 4.0], [9.0, 9.0]]),
    ],
)
def test_pooling(token_embeddings, mode, attention_mask, expected):
    pooled = _pooling(token_embeddings, torch.tensor(attention_mask), mode)
    assert torch.allclose(pooled, torch.tensor(expected))


@pytest.mark.parametrize("mode", ["mean", "cls", "max", "lasttoken"])
def test_pooling_sequence_without_tokens(token_embeddings, mode):
    # Empty text tokenized without special tokens is a fully padded row.
    attention_mask = torch.tensor([[0, 0, 0], [1, 1, 0]])
    pooled = _pooling(token_embeddings, attention_mask, mode)
    assert torch.equal(pooled[0], torch.zeros(2))
    normalized = torch.nn.functional.normalize(pooled, p=2, dim=1)
    assert torch.isfinite(normalized).all()


@pytest.mark.parametrize("mode", ["mean", "cls", "max", "lasttoken"])
def test_pooling_accepts_numpy_attention_mask(token_embeddings, mode):
    # With a remote predictor the tokenizer returns NumPy arrays.
    import numpy as np

    mask = [[1, 1, 1], [1, 1, 0]]
    pooled = _pooling(token_embeddings, np.array(mask), mode)
    assert torch.equal(pooled, _pooling(token_embeddings, torch.tensor(mask), mode))


def test_text_embedding_uses_model_pooling_mode(token_embeddings):
    from types import SimpleNamespace

    from huggingfaceserver.encoder_model import HuggingfaceEncoderModel

    stub_self = SimpleNamespace(_pooling_mode="cls")
    embeddings = HuggingfaceEncoderModel._process_text_embedding(
        stub_self, token_embeddings, torch.tensor([[1, 1, 1], [1, 1, 0]])
    )
    expected = torch.nn.functional.normalize(torch.tensor([[1.0, 2.0], [2.0, 1.0]]))
    assert torch.allclose(torch.tensor(embeddings), expected)
