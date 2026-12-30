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

import os
import threading
import unittest.mock as mock
from pathlib import Path
from types import SimpleNamespace

import pytest
from huggingface_hub import HfApi, constants
from huggingface_hub.utils import disable_progress_bars, enable_progress_bars

from kserve_storage import Storage
from kserve_storage.huggingface_progress import get_huggingface_repo_files
from kserve_storage.logging import logger

# Real (self-signed, parse-valid) certificate: the combined bundle is
# validated with ssl before being exported, so the fixture must parse.
TEST_CA_PEM = """-----BEGIN CERTIFICATE-----
MIIBhjCCAS2gAwIBAgIUMyxVv2w1Wp1oKdnW+DOnMeesPi8wCgYIKoZIzj0EAwIw
GTEXMBUGA1UEAwwOa3NlcnZlLXRlc3QtY2EwHhcNMjYwNzAyMTYyMDQwWhcNMzYw
NjI5MTYyMDQwWjAZMRcwFQYDVQQDDA5rc2VydmUtdGVzdC1jYTBZMBMGByqGSM49
AgEGCCqGSM49AwEHA0IABBUFVi0qWbwEv/l+HcofdpTKfJbNoWqqa2VZzRTPwLVT
gRgM4IwCS/9BqOk/4kgtaDmwkgaPHezDeSn6+KXGJzqjUzBRMB0GA1UdDgQWBBR1
nfvZnSy6d6wdttlst48UzrMwPDAfBgNVHSMEGDAWgBR1nfvZnSy6d6wdttlst48U
zrMwPDAPBgNVHRMBAf8EBTADAQH/MAoGCCqGSM49BAMCA0cAMEQCIHvDmtj+mck4
EHZ0148y6DFcWpDIAaPyKz2rVv/I0rA2AiA+yiYFjmPwtUwvCOj8yQI6IYMgrjsS
mjrvDJwPyARHZg==
-----END CERTIFICATE-----
"""


@pytest.fixture(autouse=True)
def non_tty_stderr():
    with (
        mock.patch(
            "kserve_storage.kserve_storage.sys.stderr.isatty", return_value=False
        ),
        mock.patch.object(
            HfApi, "model_info", return_value=SimpleNamespace(siblings=[])
        ),
    ):
        yield


@mock.patch("huggingface_hub.snapshot_download")
def test_download_model(mock_snapshot_download):
    uri = "hf://example.com/model:hash_value"
    repo = "example.com"
    model = "model"
    revision = "hash_value"

    Storage.download(uri)

    mock_snapshot_download.assert_called_once_with(
        repo_id=f"{repo}/{model}",
        revision=revision,
        local_dir=mock.ANY,
        tqdm_class=mock.ANY,
    )


@mock.patch("huggingface_hub.snapshot_download")
def test_download_model_with_global_ca_bundle(mock_snapshot_download, tmp_path):
    ca_bundle_path = tmp_path / "cabundle.crt"
    ca_bundle_path.write_text(TEST_CA_PEM)
    env = {
        "CA_BUNDLE_CONFIGMAP_NAME": "cabundle",
        "CA_BUNDLE_VOLUME_MOUNT_POINT": str(tmp_path),
    }
    with mock.patch.dict(os.environ, env):
        os.environ.pop("REQUESTS_CA_BUNDLE", None)
        os.environ.pop("SSL_CERT_FILE", None)
        Storage.download("hf://example.com/model", out_dir=str(tmp_path / "out"))
        combined_path = os.environ["REQUESTS_CA_BUNDLE"]
        assert os.environ["SSL_CERT_FILE"] == combined_path
        assert ca_bundle_path.read_text() in Path(combined_path).read_text()

    mock_snapshot_download.assert_called_once()


@mock.patch("huggingface_hub.snapshot_download")
def test_download_model_with_allow_patterns(mock_snapshot_download):
    uri = "hf://example.com/model"

    Storage._download_hf(uri, "/tmp/out", allow_patterns=["*.safetensors", "*.json"])

    mock_snapshot_download.assert_called_once_with(
        repo_id="example.com/model",
        revision=None,
        local_dir="/tmp/out",
        allow_patterns=["*.safetensors", "*.json"],
        tqdm_class=mock.ANY,
    )


@mock.patch("huggingface_hub.snapshot_download")
def test_download_model_with_ignore_patterns(mock_snapshot_download):
    uri = "hf://example.com/model"

    Storage._download_hf(uri, "/tmp/out", ignore_patterns=["*.bin", "*.gguf"])

    mock_snapshot_download.assert_called_once_with(
        repo_id="example.com/model",
        revision=None,
        local_dir="/tmp/out",
        ignore_patterns=["*.bin", "*.gguf"],
        tqdm_class=mock.ANY,
    )


@mock.patch("huggingface_hub.snapshot_download")
def test_download_model_with_both_patterns(mock_snapshot_download):
    uri = "hf://example.com/model"

    Storage._download_hf(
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
        tqdm_class=mock.ANY,
    )


@mock.patch("huggingface_hub.snapshot_download")
def test_download_model_no_patterns_omits_kwargs(mock_snapshot_download):
    uri = "hf://example.com/model"

    Storage._download_hf(uri, "/tmp/out")

    mock_snapshot_download.assert_called_once_with(
        repo_id="example.com/model",
        revision=None,
        local_dir="/tmp/out",
        tqdm_class=mock.ANY,
    )


@mock.patch("huggingface_hub.snapshot_download")
def test_download_model_in_tty_keeps_default_progress(mock_snapshot_download):
    with mock.patch(
        "kserve_storage.kserve_storage.sys.stderr.isatty", return_value=True
    ):
        Storage._download_hf("hf://example.com/model", "/tmp/out")

    assert "tqdm_class" not in mock_snapshot_download.call_args.kwargs


@pytest.mark.parametrize(
    "hf_transfer, fails", [(True, False), (False, False), (True, True)]
)
def test_download_model_logs_while_snapshot_is_running(
    monkeypatch, tmp_path, caplog, hf_transfer, fails
):
    revision = "a" * 40
    repo_info = SimpleNamespace(
        sha=revision,
        siblings=[SimpleNamespace(rfilename="model.safetensors", size=5)],
    )
    monkeypatch.setattr(constants, "HF_HUB_ENABLE_HF_TRANSFER", hf_transfer)
    monkeypatch.setattr(
        HfApi,
        "repo_info",
        lambda *args, **kwargs: repo_info,
    )
    monkeypatch.setattr("kserve_storage.huggingface_progress._HEARTBEAT_SECONDS", 0.01)
    heartbeat = threading.Event()
    downloading = threading.Event()
    log_info = logger.info

    def capture_info(message, *args, **kwargs):
        log_info(message, *args, **kwargs)
        if downloading.is_set() and message.endswith("0/1 files"):
            heartbeat.set()

    def download_file(repo_id, filename, *, local_dir, **kwargs):
        assert any(line.startswith("HF progress:") for line in caplog.messages)
        cache_dir = Path(local_dir) / ".cache" / "huggingface" / "download"
        cache_dir.mkdir(parents=True)
        partial_file = cache_dir / "model.incomplete"
        partial_file.write_bytes(b"mo")
        downloading.set()
        assert heartbeat.wait(timeout=5), "No periodic log during download"
        downloading.clear()
        if fails:
            raise RuntimeError("download failed")
        model_file = Path(local_dir) / filename
        partial_file.write_bytes(b"model")
        partial_file.rename(model_file)
        return str(model_file)

    monkeypatch.setattr(logger, "info", capture_info)
    monkeypatch.setattr(
        "huggingface_hub._snapshot_download.hf_hub_download", download_file
    )

    uri = f"hf://example/model:{revision}"
    with (
        caplog.at_level("INFO", logger="storage.initializer"),
        mock.patch.object(HfApi, "model_info", return_value=repo_info),
    ):
        if fails:
            with pytest.raises(RuntimeError, match="download failed"):
                Storage._download_hf(uri, str(tmp_path))
        else:
            Storage._download_hf(uri, str(tmp_path))

    terminal_status = "0/1 files, stopped" if fails else "1/1 files, complete"
    assert caplog.messages[-1].endswith(terminal_status)
    if not fails:
        assert "(100.0%)" in caplog.messages[-1]


@mock.patch("huggingface_hub.snapshot_download")
def test_download_model_logs_when_repo_metadata_is_unavailable(
    mock_snapshot_download, tmp_path, caplog
):
    with (
        caplog.at_level("INFO", logger="storage.initializer"),
        mock.patch.object(HfApi, "model_info", side_effect=RuntimeError("offline")),
    ):
        Storage._download_hf("hf://example/model", str(tmp_path))

    mock_snapshot_download.assert_called_once()
    assert caplog.messages[-1] == "HF progress: 0.00GB, 0/unknown files, complete"


@mock.patch("huggingface_hub.HfApi")
def test_get_huggingface_repo_files_applies_patterns(mock_hf_api):
    mock_hf_api.return_value.model_info.return_value.siblings = [
        SimpleNamespace(rfilename="config.json", size=1_000),
        SimpleNamespace(rfilename="model-00001.safetensors", size=4_000),
        SimpleNamespace(rfilename="model-00002.safetensors", size=5_000),
        SimpleNamespace(rfilename="pytorch_model.bin", size=6_000),
    ]

    repo_files = get_huggingface_repo_files(
        "example/model",
        revision="main",
        allow_patterns=["*.json", "*.safetensors"],
        ignore_patterns=["model-00002.safetensors"],
    )

    assert repo_files == {"config.json": 1_000, "model-00001.safetensors": 4_000}
    mock_hf_api.return_value.model_info.assert_called_once_with(
        repo_id="example/model",
        revision="main",
        files_metadata=True,
    )


@mock.patch("huggingface_hub.HfApi")
def test_get_huggingface_repo_files_returns_none_on_failure(mock_hf_api):
    mock_hf_api.return_value.model_info.side_effect = RuntimeError("metadata failed")

    assert get_huggingface_repo_files("example/model") is None


@mock.patch("huggingface_hub.snapshot_download")
def test_download_model_respects_disabled_progress_bars(mock_snapshot_download, caplog):
    disable_progress_bars()
    try:
        with caplog.at_level("INFO", logger="storage.initializer"):
            Storage._download_hf("hf://example/model", "/tmp/out")
    finally:
        enable_progress_bars()

    assert "tqdm_class" not in mock_snapshot_download.call_args.kwargs
    assert not caplog.messages


@mock.patch("huggingface_hub.snapshot_download")
def test_download_reads_env_patterns(mock_snapshot_download):
    uri = "hf://example.com/model"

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


@mock.patch("huggingface_hub.snapshot_download")
def test_explicit_patterns_override_env(mock_snapshot_download):
    uri = "hf://example.com/model"

    with mock.patch.dict(
        os.environ,
        {"STORAGE_ALLOW_PATTERNS": '["*.bin"]'},
    ):
        Storage.download(uri, out_dir="/tmp/out", allow_patterns=["*.safetensors"])

    call_kwargs = mock_snapshot_download.call_args[1]
    assert call_kwargs.get("allow_patterns") == ["*.safetensors"]


@mock.patch("huggingface_hub.snapshot_download")
@pytest.mark.parametrize(
    "invalid_uri, error_message",
    [
        (
            "hf://",
            "Invalid Hugging Face URI format",
        ),  # Missing repo and model
        (
            "hf://repo_only",
            "Invalid Hugging Face URI format",
        ),  # Missing model
        ("hf:///model_only", "repository owner cannot be empty"),  # Missing repo
        (
            "hf://repo/:hash_value",
            "model name cannot be empty",
        ),  # Missing model name, hash exists
    ],
)
def test_invalid_uri(mock_snapshot_download, invalid_uri, error_message):
    with pytest.raises(RuntimeError, match=error_message):
        Storage.download(invalid_uri)

    # Ensure that snapshot_download was never called
    mock_snapshot_download.assert_not_called()
