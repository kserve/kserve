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

import os
import stat
import threading
from pathlib import Path

from huggingface_hub.utils import tqdm

from kserve_storage.logging import logger

_HEARTBEAT_SECONDS = 60.0


def get_huggingface_repo_files(
    repo_id: str,
    revision: str | None = None,
    allow_patterns: list[str] | None = None,
    ignore_patterns: list[str] | None = None,
) -> dict[str, int | None] | None:
    from huggingface_hub import HfApi
    from huggingface_hub.utils import filter_repo_objects

    try:
        model_info = HfApi().model_info(
            repo_id=repo_id,
            revision=revision,
            files_metadata=True,
        )
    except Exception as error:
        logger.warning(
            "Unable to determine Hugging Face download size; "
            "continuing without percentage: %s",
            error,
        )
        return None

    if model_info.siblings is None:
        return None

    selected_files = filter_repo_objects(
        model_info.siblings,
        allow_patterns=allow_patterns,
        ignore_patterns=ignore_patterns,
        key=lambda sibling: sibling.rfilename,
    )
    return {sibling.rfilename: sibling.size for sibling in selected_files}


def _get_local_progress(
    local_dir: Path, repo_files: dict[str, int | None] | None
) -> tuple[int, int]:
    cache_dir = local_dir / ".cache" / "huggingface"
    total_bytes = 0
    completed_files = 0
    for directory, _, filenames in os.walk(local_dir):
        directory = Path(directory)
        in_cache = directory.is_relative_to(cache_dir)
        for filename in filenames:
            path = directory / filename
            # Hub stages downloads here and moves completed files to local_dir.
            if in_cache:
                if not filename.endswith(".incomplete"):
                    continue
            elif (
                repo_files is not None
                and path.relative_to(local_dir).as_posix() not in repo_files
            ):
                continue
            try:
                info = path.lstat()
            except OSError:
                continue
            if not stat.S_ISREG(info.st_mode):
                continue

            allocated_blocks = getattr(info, "st_blocks", None)
            total_bytes += (
                allocated_blocks * 512 if allocated_blocks is not None else info.st_size
            )
            if not in_cache:
                completed_files += 1
    return total_bytes, completed_files


class SilentSnapshotProgress(tqdm):
    def __init__(self, *args, **kwargs):
        kwargs["disable"] = True
        super().__init__(*args, **kwargs)


class HuggingFaceLogProgress:
    """Log snapshot progress while the download call is active."""

    def __init__(self, local_dir: str, repo_files: dict[str, int | None] | None):
        self.local_dir = Path(local_dir)
        self.repo_files = repo_files
        self.total_size_bytes = (
            sum(size for size in repo_files.values() if size is not None)
            if repo_files is not None and None not in repo_files.values()
            else None
        )
        self._heartbeat_stop = threading.Event()
        self._heartbeat_thread = threading.Thread(
            target=self._heartbeat,
            name="huggingface-download-progress",
            daemon=True,
        )

    def __enter__(self):
        self._emit_progress("started")
        self._heartbeat_thread.start()
        return self

    def __exit__(self, exc_type, exc_value, traceback):
        self._heartbeat_stop.set()
        self._heartbeat_thread.join()
        self._emit_progress("completed" if exc_type is None else "stopped")

    def _heartbeat(self):
        while not self._heartbeat_stop.wait(_HEARTBEAT_SECONDS):
            self._emit_progress("running")

    def _emit_progress(self, state: str):
        local_size_bytes, completed_files = _get_local_progress(
            self.local_dir, self.repo_files
        )
        local_size_gb = local_size_bytes / 1_000_000_000
        total_files = len(self.repo_files) if self.repo_files is not None else "unknown"

        if self.total_size_bytes:
            total_size_gb = self.total_size_bytes / 1_000_000_000
            progress_percent = min(
                local_size_bytes / self.total_size_bytes * 100,
                100.0,
            )
            if state == "completed":
                progress_percent = 100.0
            message = (
                f"HF progress: {local_size_gb:.2f}/{total_size_gb:.2f}GB "
                f"({progress_percent:.1f}%)"
            )
        else:
            message = f"HF progress: {local_size_gb:.2f}GB"

        message += f", {completed_files}/{total_files} files"
        if state == "completed":
            message += ", complete"
        elif state == "stopped":
            message += ", stopped"

        logger.info(message)
