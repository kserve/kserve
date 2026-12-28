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

import asyncio
from types import SimpleNamespace

import pytest
import torch

from huggingfaceserver.generative_model import (
    CompletionStreamer,
    HuggingfaceGenerativeModel,
    _GenerateError,
)
from huggingfaceserver.stop_sequence_stopping_criteria import (
    StopSequenceStoppingCriteria,
    stop_sequence_holdback,
    strip_trailing_stop_sequence,
    truncate_at_stop_sequence,
)
from kserve.constants.constants import LLM_STATS_KEY
from kserve.metrics import LLMStats
from kserve.protocol.rest.openai.errors import OpenAIError
from kserve.protocol.rest.openai.types import CompletionRequest


def test_truncate_at_stop_sequence_removes_first_stop_and_rest():
    assert (
        truncate_at_stop_sequence(" Paris. Paris is the largest", [" largest"])
        == " Paris. Paris is the"
    )
    assert truncate_at_stop_sequence("abcXYZdef", ["def", "XYZ"]) == "abc"
    assert truncate_at_stop_sequence("no stop here", ["zzz"]) == "no stop here"
    assert truncate_at_stop_sequence("abc", [""]) == "abc"


def test_truncate_at_stop_sequence_keeps_echoed_prompt():
    text = "stop here please stop"
    # "stop" occurs in the echoed prompt (first 16 chars) and must be kept.
    assert truncate_at_stop_sequence(text, ["stop"], start=16) == "stop here please "
    assert truncate_at_stop_sequence(text, ["stop"]) == ""


def test_stop_sequence_holdback():
    assert stop_sequence_holdback("Paris is the ", [" largest"]) == 1
    assert stop_sequence_holdback("Paris is the largest", [" largest"]) == len(
        " largest"
    )
    assert stop_sequence_holdback("Paris", [" largest"]) == 0
    assert stop_sequence_holdback("ab", ["abcd", "b"]) == 2


def test_stopping_criteria_records_matched_lengths_per_batch_item():
    stop_seq = torch.tensor([3, 5681], dtype=torch.long)
    empty_seq = torch.tensor([], dtype=torch.long)
    criteria = StopSequenceStoppingCriteria(
        input_length=1, stop_sequences=[empty_seq, stop_seq]
    )
    input_ids = torch.tensor([[0, 558, 3, 5681], [0, 558, 10, 20]], dtype=torch.long)
    assert criteria(input_ids, torch.empty(0)) is True
    assert criteria.triggered is True
    assert criteria.matched_stop_lengths == [2, 0]


async def _stream_chunks(pieces, stop, triggered, generated_start=0):
    queue: asyncio.Queue = asyncio.Queue()
    for piece in pieces:
        queue.put_nowait(piece)
    queue.put_nowait(None)
    criteria = None
    if stop is not None:
        criteria = StopSequenceStoppingCriteria(input_length=0, stop_sequences=[])
        criteria.triggered = triggered
    streamer = CompletionStreamer(
        request=CompletionRequest(model="m", prompt="p"),
        generate_queue=queue,
        stop_sequence_stopping_criteria=criteria,
        stop_sequences=stop,
        generated_start=generated_start,
    )
    return [chunk async for chunk in streamer]


@pytest.mark.asyncio
async def test_streamer_drops_stop_sequence_split_across_chunks():
    chunks = await _stream_chunks(
        [" the", " larg", "est"], [" largest"], triggered=True
    )
    texts = [chunk.choices[0].text for chunk in chunks]
    assert "".join(texts) == " the"
    assert all("largest" not in text for text in texts)
    assert chunks[-1].choices[0].finish_reason == "stop"


@pytest.mark.asyncio
async def test_streamer_emits_final_stop_chunk_when_stop_withheld_after_text():
    queue: asyncio.Queue = asyncio.Queue()
    criteria = StopSequenceStoppingCriteria(input_length=0, stop_sequences=[])
    streamer = CompletionStreamer(
        request=CompletionRequest(model="m", prompt="p"),
        generate_queue=queue,
        stop_sequence_stopping_criteria=criteria,
        stop_sequences=["END"],
    )
    # Emit visible text before stop triggers (finish_reason is still "length").
    queue.put_nowait("hello ")
    first = await streamer.__anext__()
    assert first.choices[0].text == "hello "
    assert first.choices[0].finish_reason == "length"

    # Now the stop sequence arrives, is withheld, and the stream ends with stop triggered.
    queue.put_nowait("END")
    criteria.triggered = True
    queue.put_nowait(None)
    final = await streamer.__anext__()
    assert final.choices[0].text == ""
    assert final.choices[0].finish_reason == "stop"

    with pytest.raises(StopAsyncIteration):
        await streamer.__anext__()


@pytest.mark.asyncio
async def test_streamer_flushes_held_text_when_stop_not_triggered():
    chunks = await _stream_chunks(
        ["Paris is the ", "larg"], [" largest"], triggered=False
    )
    assert "".join(c.choices[0].text for c in chunks) == "Paris is the larg"
    assert chunks[-1].choices[0].finish_reason == "length"


@pytest.mark.asyncio
async def test_streamer_without_stop_is_unchanged():
    chunks = await _stream_chunks(["a", "b"], None, triggered=False)
    assert [c.choices[0].text for c in chunks] == ["a", "b"]


@pytest.mark.asyncio
async def test_streamer_preserves_echoed_prompt_split_across_chunks():
    prompt = "Say STOP now: "
    chunks = await _stream_chunks(
        ["Say ", "STOP now: hello ST", "OP"],
        ["STOP"],
        triggered=True,
        generated_start=len(prompt),
    )
    assert "".join(c.choices[0].text for c in chunks) == "Say STOP now: hello "
    assert chunks[-1].choices[0].finish_reason == "stop"


@pytest.mark.asyncio
async def test_streamer_buffer_discards_emitted_text():
    queue: asyncio.Queue = asyncio.Queue()
    stop_seq = "Observation:"
    criteria = StopSequenceStoppingCriteria(input_length=0, stop_sequences=[])
    streamer = CompletionStreamer(
        request=CompletionRequest(model="m", prompt="p"),
        generate_queue=queue,
        stop_sequence_stopping_criteria=criteria,
        stop_sequences=[stop_seq],
    )
    emitted = []
    for _ in range(50):
        queue.put_nowait("token text ")
        chunk = await streamer.__anext__()
        emitted.append(chunk.choices[0].text)
        # Pending buffer only holds the unsent tail, never the full stream history.
        assert len(streamer._pending) < len(stop_seq)
    queue.put_nowait(None)
    with pytest.raises(StopAsyncIteration):
        await streamer.__anext__()
    assert "".join(emitted) == "token text " * 50


@pytest.mark.asyncio
async def test_streamer_error_is_propagated():
    queue: asyncio.Queue = asyncio.Queue()
    queue.put_nowait("hello ")
    queue.put_nowait(_GenerateError(RuntimeError("boom")))
    streamer = CompletionStreamer(
        request=CompletionRequest(model="m", prompt="p"),
        generate_queue=queue,
        stop_sequences=["END"],
    )
    with pytest.raises(OpenAIError):
        _ = [chunk async for chunk in streamer]


def test_batched_echo_preserves_each_prompt_individually():
    # Batch with two prompts of different lengths where the second prompt contains "STOP".
    vocab = {0: "", 1: "Hi", 2: "Say STOP now", 3: " there", 4: " STOP", 5: " ok"}

    class StubTokenizer:
        def batch_decode(self, sequences, skip_special_tokens=True):
            return [
                "".join(vocab[int(tok)] for tok in seq if int(tok) != 0)
                for seq in sequences
            ]

    stub_self = SimpleNamespace(_tokenizer=StubTokenizer())
    input_ids = torch.tensor([[0, 1], [0, 2]], dtype=torch.long)
    request = CompletionRequest(
        model="test-model",
        prompt=["Hi", "Say STOP now"],
        echo=True,
        stop=["STOP"],
    )
    echoed_lengths = HuggingfaceGenerativeModel._echoed_prompt_lengths(
        stub_self, request, input_ids
    )
    assert echoed_lengths == [len("Hi"), len("Say STOP now")]

    outputs = ["Hi there STOP", "Say STOP now ok STOP"]
    truncated = [
        truncate_at_stop_sequence(text, ["STOP"], start)
        for text, start in zip(outputs, echoed_lengths, strict=True)
    ]
    assert truncated == ["Hi there ", "Say STOP now ok "]


@pytest.mark.asyncio
async def test_non_streaming_strips_tokenizer_normalized_stop_sequence():
    # Simulate SentencePiece/T5 where "setzen " encodes to [3, 5681] and decodes without
    # the trailing space as "setzen" (so "wir setzen" does not contain "setzen ").
    class StubSentencePieceTokenizer:
        def decode(self, token_ids, skip_special_tokens=True):
            ids = [int(t) for t in token_ids if int(t) != 0]
            mapping = {
                (3, 5681): "setzen",
                (558, 3, 5681): "wir setzen",
                (558,): "wir",
            }
            return mapping[tuple(ids)]

        def batch_decode(self, sequences, skip_special_tokens=True):
            return [
                self.decode(seq, skip_special_tokens=skip_special_tokens)
                for seq in sequences
            ]

        def encode(self, seq, return_tensors=None, add_special_tokens=False):
            return [558]

    stop_tokens = torch.tensor([3, 5681], dtype=torch.long)
    criteria = StopSequenceStoppingCriteria(
        input_length=0, stop_sequences=[stop_tokens]
    )

    class StubModel:
        def generate(self, **kwargs):
            generated = torch.tensor([[0, 558, 3, 5681]], dtype=torch.long)
            for sc in kwargs["stopping_criteria"]:
                sc(generated, torch.empty(0))
            return generated

    tokenizer = StubSentencePieceTokenizer()
    stub_self = SimpleNamespace(
        _tokenizer=tokenizer,
        _model=StubModel(),
        is_encoder_decoder=True,
    )
    assert HuggingfaceGenerativeModel._build_stop_sequences(
        stub_self, ["setzen "], [stop_tokens]
    ) == ["setzen ", "setzen", " setzen"]

    response_queue: asyncio.Queue = asyncio.Queue()
    loop = asyncio.get_running_loop()
    request = CompletionRequest(
        model="t5-small",
        prompt="translate",
        stop=["setzen "],
        stream=False,
    )
    req = {
        "response_queue": response_queue,
        "kwargs": {
            "input_ids": torch.tensor([[10, 11]], dtype=torch.long),
            "stopping_criteria": [criteria],
        },
        "request": request,
        "loop": loop,
        "context": {LLM_STATS_KEY: LLMStats()},
    }
    HuggingfaceGenerativeModel._handle_request(stub_self, req)
    outputs = await response_queue.get()
    assert outputs == ["wir"]


class _StubInputs(dict):
    def to(self, device):
        return self


class StubSentencePieceTokenizer:
    # SentencePiece/T5: "setzen " encodes to [3, 5681] and decodes as "setzen".
    vocab = {
        0: "",
        3: "",
        10: "translate",
        11: "",
        36: "be",
        558: "wir",
        537: "den",
        5681: "setzen",
        700: " ok",
        1448: "word",
    }

    def decode(self, token_ids, skip_special_tokens=True):
        return "".join(self.vocab[int(t)] for t in token_ids)

    def batch_decode(self, sequences, skip_special_tokens=True):
        return [
            self.decode(seq, skip_special_tokens=skip_special_tokens)
            for seq in sequences
        ]

    def encode(self, seq, return_tensors=None, add_special_tokens=False):
        mapping = {"setzen ": [3, 5681], "setzen": [3, 5681], "word": [1448]}
        ids = mapping[seq]
        if return_tensors == "pt":
            return torch.tensor([ids], dtype=torch.long)
        return ids

    def __call__(
        self, prompts, padding=True, return_attention_mask=True, return_tensors=None
    ):
        ids = torch.tensor([[10, 11]] * len(prompts), dtype=torch.long)
        return _StubInputs({"input_ids": ids, "attention_mask": torch.ones_like(ids)})


def _stub_completion_model(generated, is_encoder_decoder=True):
    tokenizer = StubSentencePieceTokenizer()

    class StubModel:
        def generate(self, **kwargs):
            for sc in kwargs["stopping_criteria"] or []:
                sc(generated, torch.empty(0))
            return generated

    model = SimpleNamespace(
        _tokenizer=tokenizer,
        _model=StubModel(),
        _device=torch.device("cpu"),
        is_encoder_decoder=is_encoder_decoder,
        max_length=128,
        request_logger=None,
        system_fingerprint=None,
    )

    def _submit_request(kwargs, request, context):
        response_queue: asyncio.Queue = asyncio.Queue()
        req = {
            "response_queue": response_queue,
            "kwargs": kwargs,
            "request": request,
            "loop": asyncio.get_running_loop(),
            "context": context,
        }
        HuggingfaceGenerativeModel._handle_request(model, req)
        return response_queue

    model._submit_request = _submit_request
    model._log_request = lambda request, raw_request=None: None
    model._echoed_prompt_lengths = (
        lambda request, input_ids: HuggingfaceGenerativeModel._echoed_prompt_lengths(
            model, request, input_ids
        )
    )
    model._build_stop_sequences = (
        lambda stop, tokenized: HuggingfaceGenerativeModel._build_stop_sequences(
            model, stop, tokenized
        )
    )
    model.validate_supported_completion_params = (
        lambda request: HuggingfaceGenerativeModel.validate_supported_completion_params(
            model, request
        )
    )
    model.build_generation_config = lambda request: None
    return model


async def _complete(model, **kwargs):
    kwargs.setdefault("prompt", "translate")
    request = CompletionRequest(model="t5-small", **kwargs)
    return await HuggingfaceGenerativeModel.create_completion(model, request)


def test_strip_trailing_stop_sequence_keeps_earlier_substring():
    assert (
        strip_trailing_stop_sequence("besetzenden wir setzen", ["setzen ", "setzen"])
        == "besetzenden wir "
    )
    assert (
        strip_trailing_stop_sequence("besetzenden", ["setzen ", "setzen"])
        == "besetzenden"
    )


def test_holdback_ignores_stop_sequence_before_the_end():
    assert stop_sequence_holdback("besetzenden", ["setzen"]) == 0
    assert stop_sequence_holdback("wir setzen", ["setzen"]) == len("setzen")
    assert stop_sequence_holdback("wir setz", ["setzen"]) == len("setz")


@pytest.mark.asyncio
async def test_non_streaming_keeps_earlier_text_containing_decoded_stop():
    # "besetzenden" contains the decoded stop "setzen", but the matched stop tokens are
    # the trailing [3, 5681]. Only those tokens should be removed.
    generated = torch.tensor([[0, 36, 5681, 537, 558, 3, 5681]], dtype=torch.long)
    model = _stub_completion_model(generated)
    response = await _complete(model, stop=["setzen "], stream=False)
    assert response.choices[0].text == "besetzendenwir"
    assert response.choices[0].finish_reason == "stop"


@pytest.mark.asyncio
async def test_non_streaming_batch_row_without_stop_match_is_unchanged():
    generated = torch.tensor(
        [
            [0, 558, 3, 5681],
            [36, 5681, 537, 700],
        ],
        dtype=torch.long,
    )
    model = _stub_completion_model(generated)
    response = await _complete(
        model, prompt=["translate", "translate"], stop=["setzen "], stream=False
    )
    assert [choice.text for choice in response.choices] == ["wir", "besetzenden ok"]
    assert response.choices[0].finish_reason == "stop"


@pytest.mark.asyncio
async def test_non_streaming_removes_stop_when_decoded_form_drops_trailing_space():
    generated = torch.tensor([[0, 558, 3, 5681]], dtype=torch.long)
    model = _stub_completion_model(generated)
    response = await _complete(model, stop=["setzen "], stream=False)
    assert response.choices[0].text == "wir"
    assert response.choices[0].finish_reason == "stop"


@pytest.mark.asyncio
async def test_streamer_does_not_cut_valid_substring_of_decoded_stop():
    chunks = await _stream_chunks(
        ["be", "setzen", "den", " wir ", "setzen"],
        ["setzen ", "setzen"],
        triggered=True,
    )
    texts = [chunk.choices[0].text for chunk in chunks]
    assert "".join(texts) == "besetzenden wir "
    assert chunks[-1].choices[0].finish_reason == "stop"


@pytest.mark.asyncio
async def test_streamer_removes_trailing_decoded_stop_without_trailing_space():
    chunks = await _stream_chunks(
        ["wir ", "setzen"],
        ["setzen ", "setzen", " setzen"],
        triggered=True,
    )
    assert "".join(chunk.choices[0].text for chunk in chunks) == "wir"
    assert chunks[-1].choices[0].finish_reason == "stop"
