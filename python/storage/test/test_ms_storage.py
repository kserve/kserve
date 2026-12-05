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
import unittest.mock as mock
import pytest

from kserve_storage import Storage


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_download_model(mock_snapshot_download):
    uri = "modelscope://example.com/model:hash_value"
    repo = "example.com"
    model = "model"
    revision = "hash_value"

    Storage.download(uri)

    mock_snapshot_download.assert_called_once_with(
        repo_id=f"{repo}/{model}",
        revision=revision,
        local_dir=mock.ANY,
    )


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_download_model_with_allow_patterns(mock_snapshot_download):
    uri = "modelscope://example.com/model"

    Storage._download_ms(uri, "/tmp/out", allow_patterns=["*.safetensors", "*.json"])

    mock_snapshot_download.assert_called_once_with(
        repo_id="example.com/model",
        revision=None,
        local_dir="/tmp/out",
        allow_patterns=["*.safetensors", "*.json"],
    )


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_download_model_with_ignore_patterns(mock_snapshot_download):
    uri = "modelscope://example.com/model"

    Storage._download_ms(uri, "/tmp/out", ignore_patterns=["*.bin", "*.gguf"])

    mock_snapshot_download.assert_called_once_with(
        repo_id="example.com/model",
        revision=None,
        local_dir="/tmp/out",
        ignore_patterns=["*.bin", "*.gguf"],
    )


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_download_model_with_both_patterns(mock_snapshot_download):
    uri = "modelscope://example.com/model"

    Storage._download_ms(
        uri,
        "/tmp/out",
        allow_patterns=["*.json"],
        ignore_patterns=["config.json"],
    )

    mock_snapshot_download.assert_called_once_with(
        repo_id="example.com/model",
        revision=None,
        local_dir="/tmp/out",
        allow_patterns=["*.json"],
        ignore_patterns=["config.json"],
    )


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_download_model_no_patterns_omits_kwargs(mock_snapshot_download):
    uri = "modelscope://example.com/model"

    Storage._download_ms(uri, "/tmp/out")

    mock_snapshot_download.assert_called_once_with(
        repo_id="example.com/model",
        revision=None,
        local_dir="/tmp/out",
    )


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_download_model_uses_modelscope_api_token(mock_snapshot_download):
    uri = "modelscope://example.com/model"

    with mock.patch.dict(
        os.environ,
        {"MODELSCOPE_API_TOKEN": "api-token"},
        clear=True,
    ):
        Storage._download_ms(uri, "/tmp/out")

    mock_snapshot_download.assert_called_once_with(
        repo_id="example.com/model",
        revision=None,
        local_dir="/tmp/out",
        token="api-token",
    )


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_download_reads_env_patterns(mock_snapshot_download):
    uri = "modelscope://example.com/model"

    with mock.patch.dict(
        os.environ,
        {
            "STORAGE_ALLOW_PATTERNS": '["*.safetensors"]',
            "STORAGE_IGNORE_PATTERNS": "*.bin,*.gguf",
        },
    ):
        Storage.download(uri, out_dir="/tmp/out")

    mock_snapshot_download.assert_called_once()
    call_kwargs = mock_snapshot_download.call_args[1]
    assert call_kwargs.get("allow_patterns") == ["*.safetensors"]
    assert call_kwargs.get("ignore_patterns") == ["*.bin", "*.gguf"]


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_explicit_patterns_override_env(mock_snapshot_download):
    uri = "modelscope://example.com/model"

    with mock.patch.dict(
        os.environ,
        {"STORAGE_ALLOW_PATTERNS": '["*.bin"]'},
    ):
        Storage.download(uri, out_dir="/tmp/out", allow_patterns=["*.safetensors"])

    call_kwargs = mock_snapshot_download.call_args[1]
    assert call_kwargs.get("allow_patterns") == ["*.safetensors"]


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
@pytest.mark.parametrize(
    "invalid_uri, error_message",
    [
        (
            "modelscope://",
            "Invalid ModelScope URI format",
        ),  # Missing repo and model
        (
            "modelscope://repo_only",
            "Invalid ModelScope URI format",
        ),  # Missing model
        (
            "modelscope:///model_only",
            "repository owner cannot be empty",
        ),  # Missing repo
        (
            "modelscope://repo/:hash_value",
            "model name cannot be empty",
        ),  # Missing model name, hash exists
    ],
)
def test_invalid_uri(mock_snapshot_download, invalid_uri, error_message):
    with pytest.raises(RuntimeError, match=error_message):
        Storage.download(invalid_uri)

    # Ensure that snapshot_download was never called
    mock_snapshot_download.assert_not_called()


def _compat_error(exc):
    """Raise ``exc`` the way modelscope_hub.compat does: wrapped in requests.HTTPError."""
    import requests

    def side_effect(**kwargs):
        try:
            raise exc
        except Exception as e:
            raise requests.exceptions.HTTPError(str(e)) from e

    return side_effect


@pytest.mark.parametrize(
    "error_name, message, expected",
    [
        (
            "NotExistError",
            "The model: repo/author-model has no revision: no-such-rev",
            "ModelScope resource 'repo/author-model' not found.",
        ),
        (
            "AuthenticationError",
            "Invalid token",
            "ModelScope authentication failed. Set MODELSCOPE_API_TOKEN or log in to ModelScope.",
        ),
        (
            "PermissionDeniedError",
            "Forbidden: repo/author-model",
            "Access denied to ModelScope resource 'repo/author-model'. Verify permissions.",
        ),
    ],
)
@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_compat_http_errors_are_mapped(
    mock_snapshot_download, error_name, message, expected, tmp_path
):
    from modelscope_hub import errors

    mock_snapshot_download.side_effect = _compat_error(
        getattr(errors, error_name)(message)
    )
    with pytest.raises(RuntimeError) as exc_info:
        Storage.download("modelscope://repo/author-model:no-such-rev", str(tmp_path))
    assert str(exc_info.value) == expected


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_hub_error_is_mapped(mock_snapshot_download):
    from modelscope_hub.errors import HubError

    mock_snapshot_download.side_effect = HubError("boom")
    with pytest.raises(RuntimeError, match="ModelScope error"):
        Storage._download_ms("modelscope://repo/model", "/tmp/models")


@mock.patch("kserve_storage.kserve_storage.ms_snapshot_download")
def test_plain_http_error_is_mapped(mock_snapshot_download):
    import requests

    mock_snapshot_download.side_effect = requests.exceptions.HTTPError(
        "502 Bad Gateway"
    )
    with pytest.raises(RuntimeError, match="ModelScope error: 502 Bad Gateway"):
        Storage._download_ms("modelscope://repo/model", "/tmp/models")
