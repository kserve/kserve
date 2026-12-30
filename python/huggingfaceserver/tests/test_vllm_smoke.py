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

import sys

import kserve
import pytest
from kserve.protocol.rest.openai.types import ChatCompletion, ChatCompletionRequest
from vllm.utils.argparse_utils import FlexibleArgumentParser

from huggingfaceserver.vllm.utils import maybe_add_vllm_cli_parser
from huggingfaceserver.vllm.vllm_model import VLLMModel

# test_model.py downloads the same model in the CPU CI job.
MODEL = "bigscience/bloom-560m"
MODEL_NAME = "bloom-560m"


@pytest.mark.asyncio
async def test_chat_completion_reuses_forwarded_prompt_token_ids(monkeypatch):
    # test_health_check.py leaves a MagicMock as sys.modules["ray"]. vLLM reads it as a
    # running Ray cluster and passes it to the engine core, which cannot unpickle it.
    monkeypatch.delitem(sys.modules, "ray", raising=False)
    parser = maybe_add_vllm_cli_parser(
        FlexibleArgumentParser(parents=[kserve.model_server.parser])
    )
    args = parser.parse_args(
        [
            f"--model={MODEL}",
            "--dtype=float32",
            "--max-model-len=512",
            # Without it vLLM sizes the CPU KV cache from host memory.
            "--kv-cache-memory-bytes=1G",
            "--enforce-eager",
            # bloom-560m ships no chat template.
            "--chat-template={% for m in messages %}{{ m['content'] }}{% endfor %}",
            "--enable-prompt-token-ids",
        ]
    )
    model = VLLMModel(MODEL_NAME, args)
    prompt_token_ids = list(range(100, 110))
    try:
        await model.start_engine()
        response = await model.create_chat_completion(
            ChatCompletionRequest(
                model=MODEL_NAME,
                messages=[{"role": "user", "content": "Hello"}],
                max_completion_tokens=1,
                kv_transfer_params={"prompt_token_ids": prompt_token_ids},
            )
        )
    finally:
        # engine_client stays unset when start_engine fails before the engine is built.
        if getattr(model, "engine_client", None) is not None:
            model.stop_engine()

    assert isinstance(response, ChatCompletion), response
    assert len(response.choices) == 1
    # Without --enable-prompt-token-ids on the renderer, vLLM renders "Hello" instead.
    assert response.usage.prompt_tokens == len(prompt_token_ids)
