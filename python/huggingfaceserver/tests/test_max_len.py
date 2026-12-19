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

"""Model-free tests for _get_and_verify_max_len with transformers v5 RoPE configs."""

import pytest
from transformers import Gemma3TextConfig, LlamaConfig, ModernBertConfig

from huggingfaceserver.utils import _get_and_verify_max_len


def test_rope_parameters_per_layer_type():
    # ModernBERT keeps one set of RoPE parameters per attention layer type.
    config = ModernBertConfig(max_position_embeddings=8192)
    assert set(config.rope_scaling) == {"full_attention", "sliding_attention"}
    assert _get_and_verify_max_len(config, None) == 8192


def test_gemma3_scaled_rope_is_not_applied_twice():
    # Gemma 3 4B and larger scale full attention layers by 8, and their
    # max_position_embeddings already includes that scaling.
    config = Gemma3TextConfig(
        max_position_embeddings=131072,
        rope_parameters={
            "full_attention": {
                "rope_type": "linear",
                "factor": 8.0,
                "rope_theta": 1000000.0,
            },
            "sliding_attention": {"rope_type": "default", "rope_theta": 10000.0},
        },
    )
    assert _get_and_verify_max_len(config, None) == 131072


@pytest.mark.parametrize(
    "rope_parameters, expected",
    [
        ({"rope_type": "default", "rope_theta": 10000.0}, 4096),
        ({"rope_type": "linear", "factor": 2.0, "rope_theta": 10000.0}, 8192),
        (
            {
                "rope_type": "yarn",
                "factor": 4.0,
                "original_max_position_embeddings": 4096,
                "rope_theta": 10000.0,
            },
            16384,
        ),
    ],
)
def test_single_rope_parameters(rope_parameters, expected):
    config = LlamaConfig(max_position_embeddings=4096, rope_parameters=rope_parameters)
    assert _get_and_verify_max_len(config, None) == expected
