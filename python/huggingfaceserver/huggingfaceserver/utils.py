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

import torch
import os
from transformers import PretrainedConfig
from typing import Optional, Union, List, Any

from kserve.logging import logger


ALLOW_LONG_MAX_MODEL_LEN = "ALLOW_LONG_MAX_MODEL_LEN"


def _is_rope_parameters_nested(rope_parameters: dict) -> bool:
    """Whether the RoPE parameters are keyed by attention layer type."""
    return all(isinstance(value, dict) for value in rope_parameters.values())


# "This implementation is based on vLLM's _get_and_verify_max_len "
# "https://github.com/vllm-project/vllm/blob/2ac6d0e75bc846998da56b50bf4f8853cb36d484/vllm/config.py#L1870"
def _get_and_verify_max_len(
    hf_config: PretrainedConfig,
    max_model_len: Optional[int],
    disable_sliding_window: bool = False,
    sliding_window_len: Optional[Union[int, List[Optional[int]]]] = None,
    spec_target_max_model_len: Optional[int] = None,
    encoder_config: Optional[Any] = None,
) -> int:
    """Get and verify the model's maximum length."""
    derived_max_model_len = float("inf")
    possible_keys = [
        # OPT
        "max_position_embeddings",
        # GPT-2
        "n_positions",
        # MPT
        "max_seq_len",
        # ChatGLM2
        "seq_length",
        # Command-R
        "model_max_length",
        # Others
        "max_sequence_length",
        "max_seq_length",
        "seq_len",
    ]
    # Choose the smallest "max_length" from the possible keys.
    max_len_key = None
    for key in possible_keys:
        max_len = getattr(hf_config, key, None)
        if max_len is not None:
            max_len_key = key if max_len < derived_max_model_len else max_len_key
            derived_max_model_len = min(derived_max_model_len, max_len)

    # If sliding window is manually disabled, max_length should be less
    # than the sliding window length in the model config.
    if disable_sliding_window and sliding_window_len is not None:
        sliding_window_len_min = get_min_sliding_window(sliding_window_len)
        max_len_key = (
            "sliding_window"
            if sliding_window_len_min < derived_max_model_len
            else max_len_key
        )
        derived_max_model_len = min(derived_max_model_len, sliding_window_len_min)

    # If none of the keys were found in the config, use a default and
    # log a warning.
    if derived_max_model_len == float("inf"):
        if max_model_len is not None:
            # If max_model_len is specified, we use it.
            return max_model_len

        if spec_target_max_model_len is not None:
            # If this is a speculative draft model, we use the max model len
            # from the target model.
            return spec_target_max_model_len

        default_max_len = 2048
        logger.warning(
            "The model's config.json does not contain any of the following "
            "keys to determine the original maximum length of the model: "
            "%s. Assuming the model's maximum length is %d.",
            possible_keys,
            default_max_len,
        )
        derived_max_model_len = default_max_len

    rope_scaling = getattr(hf_config, "rope_scaling", None)
    # In transformers v5, models with a RoPE per attention layer type (Gemma 3,
    # ModernBERT, ...) hold one set of parameters per layer type, e.g.
    # {"full_attention": {...}, "sliding_attention": {...}}.
    if rope_scaling and not _is_rope_parameters_nested(rope_scaling):
        rope_scaling = {"": rope_scaling}

    # Gemma 3's max_position_embeddings (128K) is already scaled by its RoPE
    # scaling, so the factor must not be applied again.
    if rope_scaling and "gemma3" not in getattr(hf_config, "model_type", ""):
        scaling_factor = 1.0
        for rope_parameters in rope_scaling.values():
            # No need to consider "type" key because of patch_rope_scaling when
            # loading HF config
            rope_type = rope_parameters["rope_type"]

            if rope_type not in ("su", "longrope", "llama3"):
                if disable_sliding_window:
                    # TODO(robertgshaw): Find a model that supports rope_scaling
                    # with sliding window to see if this case should be allowed.
                    raise NotImplementedError(
                        "Disabling sliding window is not supported for models "
                        "with rope_scaling. Please raise an issue so we can "
                        "investigate."
                    )

                # NOTE: rope_type == "default" does not define factor
                # https://github.com/huggingface/transformers/blob/v4.45.2/src/transformers/modeling_rope_utils.py
                # All layer types are assumed to share one scaling factor.
                scaling_factor = rope_parameters.get("factor") or scaling_factor

                if rope_type == "yarn":
                    derived_max_model_len = rope_parameters[
                        "original_max_position_embeddings"
                    ]
        derived_max_model_len *= scaling_factor

    if encoder_config and "max_seq_length" in encoder_config:
        derived_max_model_len = encoder_config["max_seq_length"]

    # If the user specified a max length, make sure it is smaller than the
    # derived length from the HF model config.
    if max_model_len is None:
        max_model_len = int(derived_max_model_len)
    elif max_model_len > derived_max_model_len:
        # Some models might have a separate key for specifying model_max_length
        # that will be bigger than derived_max_model_len. We compare user input
        # with model_max_length and allow this override when it's smaller.
        model_max_length = getattr(hf_config, "model_max_length", None)
        if model_max_length is not None and max_model_len <= model_max_length:
            if disable_sliding_window:
                # TODO(robertgshaw): Find a model that has model_max_length
                # with sliding window to see if this case should be allowed.
                raise NotImplementedError(
                    "Disabling sliding window is not supported for models "
                    "model_max_length in the config. Please raise an issue "
                    "so we can investigate."
                )
        else:
            msg = (
                f"User-specified max_model_len ({max_model_len}) is greater "
                f"than the derived max_model_len ({max_len_key}="
                f"{derived_max_model_len} or model_max_length="
                f"{model_max_length} in model's config.json). This may lead "
                "to incorrect model outputs or CUDA errors."
            )
            if int(os.environ.get(ALLOW_LONG_MAX_MODEL_LEN, 0)) == 1:
                logger.warning(
                    "%s Make sure the value is correct and within the "
                    "model context size.",
                    msg,
                )
            else:
                raise ValueError(
                    f"{msg} To allow overriding this maximum, set "
                    "the env var ALLOW_LONG_MAX_MODEL_LEN=1"
                )
    return int(max_model_len)


def get_min_sliding_window(sliding_window: Union[int, List[Optional[int]]]) -> int:
    if isinstance(sliding_window, list):
        return min(s for s in sliding_window if s is not None)

    return sliding_window


def _mean_pooling(outputs, attention_mask: "torch.Tensor|None") -> "torch.Tensor":
    # Get token embeddings: [batch, seq_len, hidden]
    if isinstance(outputs, torch.Tensor):
        token_embeddings = outputs
    elif hasattr(outputs, "last_hidden_state"):
        token_embeddings = outputs.last_hidden_state
    elif isinstance(outputs, (tuple, list)):
        token_embeddings = outputs[0]
    else:
        raise TypeError(f"Unsupported outputs type for mean pooling: {type(outputs)}")

    # If no attention_mask is provided, default to all ones (same device & dtype)
    if attention_mask is None:
        attention_mask = torch.ones(
            token_embeddings.size()[:-1],
            device=token_embeddings.device,
            dtype=token_embeddings.dtype,
        )
    else:
        # Align device and dtype with embeddings (avoid cuda/cpu mismatch and fp16 issues)
        attention_mask = attention_mask.to(
            device=token_embeddings.device, dtype=token_embeddings.dtype
        )

    # Expand mask dimensions to match token embeddings
    input_mask_expanded = attention_mask.unsqueeze(-1).expand_as(token_embeddings)

    # Weighted mean pooling (clamp denominator to avoid division by zero)
    sum_embeddings = (token_embeddings * input_mask_expanded).sum(dim=1)
    sum_mask = attention_mask.sum(dim=1).clamp(min=1e-9).unsqueeze(-1)
    return sum_embeddings / sum_mask
