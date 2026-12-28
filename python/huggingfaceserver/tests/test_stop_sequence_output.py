import asyncio

import pytest

from huggingfaceserver.generative_model import CompletionStreamer
from huggingfaceserver.stop_sequence_stopping_criteria import (
    StopSequenceStoppingCriteria,
    stop_sequence_holdback,
    truncate_at_stop_sequence,
)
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


async def _stream(pieces, stop, triggered, generated_start=0):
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
    return [chunk.choices[0].text async for chunk in streamer]


@pytest.mark.asyncio
async def test_streamer_drops_stop_sequence_split_across_chunks():
    chunks = await _stream([" the", " largest", " city"], [" largest"], triggered=True)
    assert "".join(chunks) == " the"
    assert all("largest" not in c for c in chunks)


@pytest.mark.asyncio
async def test_streamer_flushes_held_text_when_stop_not_triggered():
    chunks = await _stream(["Paris is the ", "larg"], [" largest"], triggered=False)
    assert "".join(chunks) == "Paris is the larg"


@pytest.mark.asyncio
async def test_streamer_without_stop_is_unchanged():
    chunks = await _stream(["a", "b"], None, triggered=False)
    assert chunks == ["a", "b"]


@pytest.mark.asyncio
async def test_streamer_error_is_propagated():
    from huggingfaceserver.generative_model import _GenerateError
    from kserve.protocol.rest.openai.errors import OpenAIError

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
