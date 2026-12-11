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

"""Exercise the real GCS SDK against an in-memory HTTP transport."""

import base64
import hashlib
import io
import json
import zipfile
from urllib.parse import parse_qs, unquote, urlsplit

import google_crc32c
import pytest
import requests
from google.auth.credentials import AnonymousCredentials
from google.auth.transport.requests import AuthorizedSession
from google.cloud import storage
from requests.adapters import BaseAdapter
from urllib3.response import HTTPResponse

from kserve_storage import Storage


GENERATION = "9007199254740993"  # 2**53 + 1: cannot round-trip through a float.
BUCKET = "models"
OBJECT = "nested/model.bin"
URI = f"gs://{BUCKET}/{OBJECT}"
RETAINED = b"retained model bytes\x00\xff"
CURRENT = b"current model bytes"
PREVIOUS = b"previous local model"
LIST_PATH = f"/storage/v1/b/{BUCKET}/o"
MEDIA_PREFIX = f"/download/storage/v1/b/{BUCKET}/o/"


class GCSTransport(BaseAdapter):
    """Capture prepared requests without replacing Client, Bucket or Blob logic."""

    def __init__(self):
        self.requests = []
        self.handler = None

    def send(self, request, **kwargs):
        url = urlsplit(request.url)
        query = parse_qs(url.query, keep_blank_values=True)
        self.requests.append((request.method, unquote(url.path), query))
        assert self.handler is not None, f"Unexpected request: {request.url}"
        assert request.method == "GET"
        status, body, headers = self.handler(unquote(url.path), query)
        response = requests.Response()
        response.status_code = status
        response.url = request.url
        response.request = request
        response.headers.update(headers)
        response.headers["Content-Length"] = str(len(body))
        response.raw = HTTPResponse(
            body=io.BytesIO(body),
            headers=dict(response.headers),
            status=status,
            preload_content=False,
        )
        return response

    def close(self):
        pass


@pytest.fixture
def gcs_transport(monkeypatch):
    # Explicit credentials and a transport for both schemes prevent real
    # credential discovery and network traffic, including unexpected requests.
    monkeypatch.delenv("STORAGE_EMULATOR_HOST", raising=False)
    monkeypatch.delenv("STORAGE_HOST", raising=False)
    transport = GCSTransport()
    with AuthorizedSession(AnonymousCredentials()) as session:
        session.trust_env = False
        session.mount("https://", transport)
        session.mount("http://", transport)
        client = storage.Client(
            project="test-project",
            credentials=AnonymousCredentials(),
            _http=session,
        )
        # Keep a real client and all its SDK methods. Only supply our client
        # instead of constructing another with default credentials.
        monkeypatch.setattr(storage, "Client", lambda: client)
        yield transport


def json_response(status, payload):
    return status, json.dumps(payload).encode(), {"Content-Type": "application/json"}


def media_response(body, corrupt=False):
    md5 = hashlib.md5(body, usedforsecurity=False).digest()
    crc32c = google_crc32c.Checksum(body).digest()
    if corrupt:
        md5 = bytes(16)
        crc32c = bytes(4)
    hashes = ",".join(
        f"{name}={base64.b64encode(value).decode('ascii')}"
        for name, value in (("crc32c", crc32c), ("md5", md5))
    )
    return (
        200,
        body,
        {
            "Content-Type": "application/octet-stream",
            "X-Goog-Hash": hashes,
        },
    )


def pinned_handler(status=200, body=RETAINED, object_name=OBJECT, corrupt=False):
    def handle(path, query):
        assert path == MEDIA_PREFIX + object_name, f"Unexpected path: {path}"
        assert query.get("alt") == ["media"]
        assert query.get("generation") == [GENERATION]
        if status == 200:
            return media_response(body, corrupt=corrupt)
        return json_response(
            status,
            {"error": {"code": status, "message": "Pinned generation unavailable"}},
        )

    return handle


@pytest.mark.parametrize("status", [200, 403, 404])
def test_pinned_generation_http_request(gcs_transport, tmp_path, status):
    gcs_transport.handler = pinned_handler(status=status)
    destination = tmp_path / "model.bin"
    destination.write_bytes(PREVIOUS)

    if status == 200:
        assert Storage._download_gcs(URI, str(tmp_path), generation=GENERATION) == str(
            tmp_path
        )
        assert destination.read_bytes() == RETAINED
    else:
        with pytest.raises(RuntimeError):
            Storage._download_gcs(URI, str(tmp_path), generation=GENERATION)
        assert destination.read_bytes() == PREVIOUS

    # The handler also rejects listing, metadata requests and unpinned GETs.
    assert len(gcs_transport.requests) == 1
    assert sorted(p.name for p in tmp_path.iterdir()) == ["model.bin"]


def test_pinned_checksum_failure_preserves_local_model(gcs_transport, tmp_path):
    gcs_transport.handler = pinned_handler(corrupt=True)
    destination = tmp_path / "model.bin"
    destination.write_bytes(PREVIOUS)

    with pytest.raises(Exception) as exc_info:
        Storage._download_gcs(URI, str(tmp_path), generation=GENERATION)

    # SDK versions expose DataCorruption from different modules.
    assert type(exc_info.value).__name__ == "DataCorruption"
    assert len(gcs_transport.requests) == 1
    assert destination.read_bytes() == PREVIOUS
    assert sorted(p.name for p in tmp_path.iterdir()) == ["model.bin"]


@pytest.mark.parametrize(
    "uri,generation",
    [
        (URI, "0"),
        (URI, "-1"),
        (URI, "1e3"),
        (URI, "9223372036854775808"),
        (f"gs://{BUCKET}", GENERATION),
        (f"gs://{BUCKET}/nested/", GENERATION),
    ],
)
def test_invalid_pinned_request_sends_no_http(gcs_transport, tmp_path, uri, generation):
    with pytest.raises(ValueError):
        Storage._download_gcs(uri, str(tmp_path), generation=generation)

    assert gcs_transport.requests == []
    assert list(tmp_path.iterdir()) == []


@pytest.mark.parametrize("prefix_download", [False, True])
def test_unpinned_download_transport_regression(
    gcs_transport, tmp_path, prefix_download
):
    prefix = "nested/" if prefix_download else OBJECT + "/"
    objects = {OBJECT: CURRENT}
    if prefix_download:
        objects["nested/config.json"] = b'{"model": "current"}'
    downloaded = []

    def handle(path, query):
        assert "generation" not in query
        if path == LIST_PATH:
            assert query.get("prefix") == [prefix]
            items = (
                [{"bucket": BUCKET, "name": name} for name in objects]
                if prefix_download
                else []
            )
            return json_response(200, {"items": items})
        assert path.startswith(MEDIA_PREFIX)
        assert query.get("alt") == ["media"]
        name = path[len(MEDIA_PREFIX) :]
        assert name in objects
        downloaded.append(name)
        return media_response(objects[name])

    gcs_transport.handler = handle
    uri = f"gs://{BUCKET}/nested/" if prefix_download else URI
    assert Storage._download_gcs(uri, str(tmp_path)) == str(tmp_path)

    assert any(path == LIST_PATH for _, path, _ in gcs_transport.requests)
    assert sorted(downloaded) == sorted(objects)
    for name, content in objects.items():
        assert (tmp_path / name.rsplit("/", 1)[-1]).read_bytes() == content


def test_pinned_zip_download_and_extraction(gcs_transport, tmp_path):
    archive = io.BytesIO()
    with zipfile.ZipFile(archive, "w") as zip_file:
        zip_file.writestr("model.bin", RETAINED)
    object_name = "nested/model.zip"
    gcs_transport.handler = pinned_handler(
        body=archive.getvalue(), object_name=object_name
    )

    assert Storage._download_gcs(
        f"gs://{BUCKET}/{object_name}", str(tmp_path), generation=GENERATION
    ) == str(tmp_path)
    assert len(gcs_transport.requests) == 1
    assert (tmp_path / "model.bin").read_bytes() == RETAINED
    assert sorted(p.name for p in tmp_path.iterdir()) == ["model.bin"]


def test_pinned_composite_object_checksum_failure(gcs_transport, tmp_path):
    # Composite objects carry only a CRC32C hash, no MD5.
    def handle(path, query):
        status, body, headers = pinned_handler(corrupt=True)(path, query)
        headers["X-Goog-Hash"] = headers["X-Goog-Hash"].split(",")[0]
        return status, body, headers

    gcs_transport.handler = handle
    destination = tmp_path / "model.bin"
    destination.write_bytes(PREVIOUS)

    with pytest.raises(Exception) as exc_info:
        Storage._download_gcs(URI, str(tmp_path), generation=GENERATION)

    assert type(exc_info.value).__name__ == "DataCorruption"
    assert destination.read_bytes() == PREVIOUS
    assert sorted(p.name for p in tmp_path.iterdir()) == ["model.bin"]
