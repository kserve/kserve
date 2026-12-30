# Copyright 2023 The KServe Authors.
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

from typing import List, Optional, Sequence

import torch
from transformers import StoppingCriteria


class StopSequenceStoppingCriteria(StoppingCriteria):
    """
    This class can be used to stop generation whenever a sequence is encountered in the generated output.

    Note: when processing batched requests we will stop if _any_ of the sequences in the batch match a stop sequence.
    """

    stop_sequences: List[torch.LongTensor]
    start_length: int
    triggered: bool = False
    matched_stop_lengths: List[int]

    def __init__(self, input_length: int, stop_sequences: List[torch.LongTensor]):
        self.input_length = input_length
        self.stop_sequences = stop_sequences
        self.triggered = False
        self.matched_stop_lengths = []

    def __call__(
        self, input_ids: torch.LongTensor, scores: torch.FloatTensor, **kwargs
    ) -> bool:
        generated_length = input_ids.shape[-1] - self.input_length
        matched_lengths = [0] * input_ids.shape[0]
        matched = False
        for seq in self.stop_sequences:
            seq_len = seq.shape[-1]
            # Make sure we have generated enough tokens to check this sequence against
            if seq_len == 0 or seq_len > generated_length:
                continue
            # If any of the sequences in the batch match the stop sequence we should
            # stop generation
            row_matches = torch.all(input_ids[:, -seq_len:] == seq, dim=1)
            if torch.any(row_matches):
                matched = True
                for i, is_match in enumerate(row_matches.tolist()):
                    if is_match and seq_len > matched_lengths[i]:
                        matched_lengths[i] = seq_len
        if matched:
            self.triggered = True
            self.matched_stop_lengths = matched_lengths
            return True
        return False


def truncate_at_stop_sequence(
    text: str, stop_sequences: Sequence[str], start: int = 0
) -> str:
    """
    Remove the first stop sequence found in ``text`` at or after ``start``, and everything after it.

    The OpenAI API does not include the stop sequence in the generated text. ``start`` skips text that is
    not generated (for example an echoed prompt), which must be returned unchanged.

    This searches anywhere in the generated text, so it is not used to remove a stop that was already
    matched on tokens. Use ``strip_trailing_stop_sequence`` for that.
    """
    cut: Optional[int] = None
    for seq in stop_sequences:
        if not seq:
            continue
        idx = text.find(seq, start)
        if idx != -1 and (cut is None or idx < cut):
            cut = idx
    return text if cut is None else text[:cut]


def stop_sequence_holdback(
    text: str, stop_sequences: Sequence[str], start: int = 0
) -> int:
    """
    Return how many trailing characters of a streamed ``text`` must be withheld.

    Those characters are the longest suffix of the generated part of ``text`` that is a prefix of a
    stop sequence, including a full stop sequence when it is itself that suffix. A matched stop ends
    generation, so a stop sequence that appears earlier in the text is left alone. Characters before
    ``start`` are never withheld.
    """
    searchable = text[start:]
    hold = 0
    for seq in stop_sequences:
        if not seq:
            continue
        max_k = min(len(seq), len(searchable))
        for k in range(max_k, 0, -1):
            if searchable.endswith(seq[:k]):
                hold = max(hold, k)
                break
    return hold


def strip_trailing_stop_sequence(
    text: str, stop_sequences: Sequence[str], start: int = 0
) -> str:
    """
    Remove a stop sequence from ``text`` only when it is the suffix of the generated text.

    The stopping criteria matches stop tokens at the end of the generated sequence, so the decoded
    stop is at the end of the text. The same characters earlier in the answer are kept. When more
    than one stop sequence is a suffix, the longest one is removed. ``start`` skips text that is not
    generated (for example an echoed prompt), which must be returned unchanged.
    """
    cut: Optional[int] = None
    for seq in stop_sequences:
        if not seq or len(seq) > len(text) - start:
            continue
        if text.endswith(seq):
            idx = len(text) - len(seq)
            if cut is None or idx < cut:
                cut = idx
    return text if cut is None else text[:cut]
