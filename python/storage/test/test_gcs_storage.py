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

import unittest.mock as mock
import pytest
from kserve_storage import Storage

STORAGE_MODULE = "kserve_storage.kserve_storage"


def get_call_args(call_args_list):
    arg_list = []
    for call in call_args_list:
        args, _ = call
        arg_list.append(args)
    return arg_list


def create_mock_dir(name):
    mock_dir = mock.MagicMock()
    mock_dir.name = name
    return mock_dir


def create_mock_dir_with_file(dir_name, file_name):
    mock_obj = mock.MagicMock()
    mock_obj.name = f"{dir_name}/{file_name}"
    return mock_obj


@mock.patch("google.cloud.storage.Client")
def test_gcs_with_empty_dir(mock_client):
    gcs_path = "gs://foo/bar"
    mock_bucket = mock.MagicMock()

    mock_bucket.list_blobs().__iter__.return_value = [create_mock_dir("bar/")]
    mock_client.return_value.bucket.return_value = mock_bucket

    with pytest.raises(Exception):
        Storage.download(gcs_path)


@mock.patch("google.cloud.storage.Client")
def test_mock_gcs(mock_client):
    gcs_path = "gs://foo/bar"
    mock_root_dir = create_mock_dir("bar/")
    mock_file = create_mock_dir_with_file("bar", "mock.object")

    mock_bucket = mock.MagicMock()
    mock_bucket.list_blobs().__iter__.return_value = [mock_root_dir, mock_file]
    mock_client.return_value.bucket.return_value = mock_bucket
    assert Storage.download(gcs_path)


@mock.patch("google.cloud.storage.Client")
def test_gcs_with_nested_sub_dir(mock_client):
    gcs_path = "gs://foo/bar/test"

    mock_root_dir = create_mock_dir("bar/")
    mock_sub_dir = create_mock_dir("test/")
    mock_file = create_mock_dir_with_file("test", "mock.object")

    mock_bucket = mock.MagicMock()
    mock_bucket.list_blobs().__iter__.return_value = [
        mock_root_dir,
        mock_sub_dir,
        mock_file,
    ]
    mock_client.return_value.bucket.return_value = mock_bucket

    Storage.download(gcs_path)

    arg_list = get_call_args(mock_file.download_to_filename.call_args_list)
    assert "test/mock.object" in arg_list[0][0]


@mock.patch("google.cloud.storage.Client")
def test_download_model_from_gcs(mock_client):
    gcs_path = "gs://foo/bar"

    mock_dir = create_mock_dir("bar/")
    mock_file = create_mock_dir_with_file("bar", "mock.object")

    mock_bucket = mock.MagicMock()
    mock_bucket.list_blobs().__iter__.return_value = [
        mock_dir,
        mock_file,
    ]
    mock_client.return_value.bucket.return_value = mock_bucket

    Storage.download(gcs_path)

    arg_list = get_call_args(mock_file.download_to_filename.call_args_list)
    assert "/mock.object" in arg_list[0][0]


@mock.patch("google.cloud.storage.Client")
def test_download_model_from_gcs_as_single_file(mock_client):
    gcs_path = "gs://foo/bar/mock.object"
    mock_file = create_mock_dir_with_file("bar", "mock.object")

    mock_bucket = mock.MagicMock()
    mock_bucket.blob.return_value = mock_file
    mock_file.exists.return_value = True
    mock_client.return_value.bucket.return_value = mock_bucket

    Storage.download(gcs_path)
    arg_list = get_call_args(mock_file.download_to_filename.call_args_list)

    assert "/mock.object" in arg_list[0][0]


@mock.patch("os.remove")
@mock.patch("os.mkdir")
@mock.patch("zipfile.ZipFile")
@mock.patch("google.cloud.storage.Client")
def test_gcs_model_unpack_archive_file(
    mock_client, MockZipFile, mock_create, mock_remove
):
    gcs_path = "gs://foo/bar"
    output_dir = "test/out_dir"

    mock_dir = create_mock_dir("bar/")
    mock_file = create_mock_dir_with_file("bar", "mock.zip")

    # Properly set up the mock zipfile context manager
    mock_zipfile = mock.MagicMock()
    MockZipFile.return_value = mock_zipfile
    mock_zipfile.__enter__.return_value = mock_zipfile

    mock_bucket = mock.MagicMock()
    mock_bucket.list_blobs().__iter__.return_value = [
        mock_dir,
        mock_file,
    ]
    mock_client.return_value.bucket.return_value = mock_bucket

    Storage.download(gcs_path, output_dir)

    download_arg_list = get_call_args(mock_file.download_to_filename.call_args_list)

    # Check that extractall was called on the zipfile mock
    assert len(download_arg_list) > 0, "download_to_filename was never called"
    assert "/mock.zip" in download_arg_list[0][0]
    assert mock_zipfile.extractall.called
    assert output_dir == mock_zipfile.extractall.call_args[0][0]
    assert mock_remove.called


@mock.patch("google.cloud.storage.Client")
def test_gcs_allow_patterns(mock_client):
    gcs_path = "gs://foo/bar"

    mock_dir = create_mock_dir("bar/")
    mock_safetensors = create_mock_dir_with_file("bar", "weights.safetensors")
    mock_bin = create_mock_dir_with_file("bar", "weights.bin")
    mock_json = create_mock_dir_with_file("bar", "config.json")

    mock_bucket = mock.MagicMock()
    mock_bucket.list_blobs().__iter__.return_value = [
        mock_dir,
        mock_safetensors,
        mock_bin,
        mock_json,
    ]
    mock_client.return_value.bucket.return_value = mock_bucket

    Storage._download_gcs(
        gcs_path, "/tmp/dest", allow_patterns=["*.safetensors", "*.json"]
    )

    # safetensors and json should be downloaded, bin should not
    assert mock_safetensors.download_to_filename.called
    assert mock_json.download_to_filename.called
    assert not mock_bin.download_to_filename.called


@mock.patch("google.cloud.storage.Client")
def test_gcs_ignore_patterns(mock_client):
    gcs_path = "gs://foo/bar"

    mock_dir = create_mock_dir("bar/")
    mock_safetensors = create_mock_dir_with_file("bar", "weights.safetensors")
    mock_bin = create_mock_dir_with_file("bar", "weights.bin")
    mock_json = create_mock_dir_with_file("bar", "config.json")

    mock_bucket = mock.MagicMock()
    mock_bucket.list_blobs().__iter__.return_value = [
        mock_dir,
        mock_safetensors,
        mock_bin,
        mock_json,
    ]
    mock_client.return_value.bucket.return_value = mock_bucket

    Storage._download_gcs(gcs_path, "/tmp/dest", ignore_patterns=["*.bin"])

    # bin should not be downloaded, others should
    assert mock_safetensors.download_to_filename.called
    assert mock_json.download_to_filename.called
    assert not mock_bin.download_to_filename.called


@mock.patch("google.cloud.storage.Client")
def test_gcs_no_patterns_downloads_all(mock_client):
    gcs_path = "gs://foo/bar"

    mock_dir = create_mock_dir("bar/")
    mock_safetensors = create_mock_dir_with_file("bar", "weights.safetensors")
    mock_bin = create_mock_dir_with_file("bar", "weights.bin")
    mock_json = create_mock_dir_with_file("bar", "config.json")

    mock_bucket = mock.MagicMock()
    mock_bucket.list_blobs().__iter__.return_value = [
        mock_dir,
        mock_safetensors,
        mock_bin,
        mock_json,
    ]
    mock_client.return_value.bucket.return_value = mock_bucket

    Storage._download_gcs(gcs_path, "/tmp/dest")

    # all files should be downloaded
    assert mock_safetensors.download_to_filename.called
    assert mock_bin.download_to_filename.called
    assert mock_json.download_to_filename.called


def test_gcs_prefix_download_lists_each_page_once(tmp_path):
    from google.cloud import storage

    def list_page(**kwargs):
        if kwargs["query_params"].get("pageToken") == "second-page":
            return {"items": [{"name": "model/weights.bin", "bucket": "example"}]}
        return {
            "items": [{"name": "model/config.json", "bucket": "example"}],
            "nextPageToken": "second-page",
        }

    client = storage.Client.create_anonymous_client()
    with (
        mock.patch("google.cloud.storage.Client", return_value=client),
        mock.patch.object(
            client._connection,
            "api_request",
            side_effect=list_page,
        ) as list_objects,
        mock.patch.object(
            storage.Blob, "download_to_filename", autospec=True
        ) as download,
    ):
        Storage.download("gs://example/model", str(tmp_path))

    assert list_objects.call_count == 2
    assert [(call.args[0].name, call.args[1]) for call in download.call_args_list] == [
        ("model/config.json", str(tmp_path / "config.json")),
        ("model/weights.bin", str(tmp_path / "weights.bin")),
    ]

@mock.patch.object(Storage, "_unpack_archive_file", return_value="unpacked")
@mock.patch("google.cloud.storage.Client")
def test_gcs_single_file_after_filter_ignores_skipped_archive(
    mock_client, mock_unpack, tmp_path
):
    mock_json = create_mock_dir_with_file("bar", "config.json")
    mock_zip = create_mock_dir_with_file("bar", "weights.zip")

    mock_bucket = mock.MagicMock()
    mock_bucket.list_blobs().__iter__.return_value = [
        create_mock_dir("bar/"),
        mock_json,
        mock_zip,
    ]
    mock_client.return_value.bucket.return_value = mock_bucket

    out_dir = Storage._download_gcs(
        "gs://foo/bar", str(tmp_path), allow_patterns=["*.json"]
    )

    # Only config.json was downloaded, so it must not be unpacked as weights.zip.
    assert mock_json.download_to_filename.called
    assert not mock_zip.download_to_filename.called
    assert not mock_unpack.called
    assert out_dir == str(tmp_path)


@mock.patch.object(Storage, "_unpack_archive_file", return_value="unpacked")
@mock.patch("google.cloud.storage.Client")
def test_gcs_single_archive_after_filter_is_unpacked(
    mock_client, mock_unpack, tmp_path
):
    mock_zip = create_mock_dir_with_file("bar", "model.zip")
    mock_txt = create_mock_dir_with_file("bar", "README.txt")

    mock_bucket = mock.MagicMock()
    mock_bucket.list_blobs().__iter__.return_value = [
        create_mock_dir("bar/"),
        mock_zip,
        mock_txt,
    ]
    mock_client.return_value.bucket.return_value = mock_bucket

    out_dir = Storage._download_gcs(
        "gs://foo/bar", str(tmp_path), ignore_patterns=["*.txt"]
    )

    # The downloaded file is model.zip, so it is unpacked even though the last blob was skipped.
    assert not mock_txt.download_to_filename.called
    mock_unpack.assert_called_once_with(
        str(tmp_path / "model.zip"), "application/zip", str(tmp_path)
    )
    assert out_dir == "unpacked"
