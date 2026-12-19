# Copyright 2026 The KServe Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

import runpy
import subprocess
import sys
from pathlib import Path
from unittest.mock import Mock

import pytest

from kserve_storage import Storage
from kserve_storage.kserve_storage import _VERSIONED_DOWNLOADERS

URI = "gs://models/iris/model.joblib"
VERSION = "9007199254740993"
TRAILER = '--kserve-storage-source-v1={"uri":"gs://models/iris/model.joblib","version":"9007199254740993"}'
ENTRYPOINT = (
    Path(__file__).resolve().parents[2]
    / "storage-initializer/scripts/initializer-entrypoint"
)


def run_initializer(monkeypatch, *args):
    monkeypatch.setattr(sys, "argv", [str(ENTRYPOINT), *args])
    monkeypatch.delenv("CONFIDENTIAL_ENABLED", raising=False)
    runpy.run_path(str(ENTRYPOINT), run_name="__main__")


@pytest.mark.parametrize(
    "error",
    [None, FileNotFoundError("version missing"), PermissionError("access denied")],
)
def test_versioned_initializer_dispatches_once(monkeypatch, tmp_path, error):
    provider = Mock(return_value=str(tmp_path), side_effect=error)
    legacy = Mock()
    monkeypatch.setitem(_VERSIONED_DOWNLOADERS, "gs", provider)
    monkeypatch.setattr(Storage, "_download_gcs", legacy)
    monkeypatch.setattr(Storage, "download_files", legacy)
    credentials = Mock()
    monkeypatch.setattr(Storage, "_update_with_storage_spec", credentials)

    dest = str(tmp_path / "models")
    if error is None:
        run_initializer(monkeypatch, URI, dest, TRAILER)
    else:
        with pytest.raises(SystemExit) as exc:
            run_initializer(monkeypatch, URI, dest, TRAILER)
        assert exc.value.code == 1

    provider.assert_called_once_with(URI, dest, VERSION)
    credentials.assert_called_once_with()
    legacy.assert_not_called()


@pytest.mark.parametrize(
    "trailer",
    [
        TRAILER,
        TRAILER.replace(URI, URI + ".other"),
        TRAILER.replace(f'"{VERSION}"', VERSION),
    ],
)
def test_versioned_initializer_refuses_unsupported_requests(
    monkeypatch, tmp_path, trailer
):
    legacy = Mock()
    monkeypatch.delitem(_VERSIONED_DOWNLOADERS, "gs", raising=False)
    monkeypatch.setattr(Storage, "_download_gcs", legacy)
    monkeypatch.setattr(Storage, "download_files", legacy)
    with pytest.raises(SystemExit) as exc:
        run_initializer(monkeypatch, URI, str(tmp_path), trailer)
    assert exc.value.code == 1
    legacy.assert_not_called()


@pytest.mark.parametrize(
    ("uri", "version"),
    [
        ("s3://models/model.joblib", VERSION),
        (URI + "?generation=1", VERSION),
        (URI + "/", VERSION),
        (URI, "9223372036854775808"),
        (URI, "+1"),
        (URI, ""),
    ],
)
def test_invalid_version_or_source_refused_before_dispatch(
    monkeypatch, tmp_path, uri, version
):
    provider = Mock()
    monkeypatch.setitem(_VERSIONED_DOWNLOADERS, "gs", provider)
    with pytest.raises(ValueError):
        Storage.download(uri, str(tmp_path), version=version)
    provider.assert_not_called()


def test_legacy_initializer_keeps_uri_and_destination_pairs(monkeypatch, tmp_path):
    legacy = Mock()
    monkeypatch.setattr(Storage, "download_files", legacy)
    first, second = str(tmp_path / "one"), str(tmp_path / "two")
    run_initializer(monkeypatch, URI, first, "s3://models/model.joblib", second)
    legacy.assert_called_once_with([URI, "s3://models/model.joblib"], [first, second])


def test_versioned_entrypoint_refuses_legacy_arguments(tmp_path):
    wrapper = ENTRYPOINT.with_name("versioned-initializer-entrypoint")
    result = subprocess.run(
        ["sh", str(wrapper), URI, str(tmp_path)], capture_output=True, check=False
    )
    assert result.returncode == 1
    assert b"Expected one versioned storage source" in result.stderr
