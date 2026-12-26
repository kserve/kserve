# Copyright 2021 The KServe Authors.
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

import gzip
import io
import json
import os
import socket
import tempfile
import binascii
import unittest.mock as mock
import mimetypes
from pathlib import Path

import certifi
import pytest
import requests

from kserve_storage import Storage
from kserve_storage.kserve_storage import (
    _assert_http_storage_uri_allowed,
    _is_under_prefix,
    _parse_host_http_headers,
    _parse_patterns_from_env,
    _pinned_http_get,
    _should_download,
)

STORAGE_MODULE = "kserve_storage.kserve_storage"
HTTPS_URI_TARGZ = "https://foo.bar/model.tar.gz"
HTTPS_URI_TARGZ_WITH_QUERY = HTTPS_URI_TARGZ + "?foo=bar"

# *.tar.gz contains a single empty file model.pth
FILE_TAR_GZ_RAW = binascii.unhexlify(
    "1f8b0800bac550600003cbcd4f49cdd12b28c960a01d3030303033315100d1e666a660dac008c28"
    "701054313a090a189919981998281a1b1b1a1118382010ddd0407a5c525894540a754656466e464e"
    "2560754969686c71ca83fe0f4281805a360140c7200009f7e1bb400060000"
)
# *.zip contains a single empty file model.pth
FILE_ZIP_RAW = binascii.unhexlify(
    "504b030414000800080035b67052000000000000000000000000090020006d6f64656c2e70746855540"
    "d000786c5506086c5506086c5506075780b000104f501000004140000000300504b07080000000002000"
    "00000000000504b0102140314000800080035b6705200000000020000000000000009002000000000000"
    "0000000a481000000006d6f64656c2e70746855540d000786c5506086c5506086c5506075780b000104f"
    "50100000414000000504b0506000000000100010057000000590000000000"
)


@pytest.fixture(autouse=True)
def mock_public_http_dns(monkeypatch):
    """Keep HTTP unit tests independent from the host's DNS availability."""
    monkeypatch.setattr(
        f"{STORAGE_MODULE}.socket.getaddrinfo",
        lambda *_args: [(2, 1, 6, "", ("93.184.216.34", 443))],
    )


@pytest.mark.parametrize(
    "uri",
    [
        "http://127.0.0.1/model",
        "http://[::1]/model",
        "http://169.254.169.254/latest/meta-data",
        "http://10.0.0.1/model",
        "http://100.64.0.1/model",
        "http://100.127.255.254/model",
        "https://kubernetes.default.svc/api",
        "http://metadata.google.internal/computeMetadata/v1",
    ],
)
def test_http_storage_uri_rejects_internal_targets(uri):
    with pytest.raises(RuntimeError, match="blocked host or IP"):
        _assert_http_storage_uri_allowed(uri)


def test_http_storage_uri_rejects_private_dns(monkeypatch):
    monkeypatch.setattr(
        f"{STORAGE_MODULE}.socket.getaddrinfo",
        lambda *_args: [(2, 1, 6, "", ("169.254.169.254", 443))],
    )
    with pytest.raises(RuntimeError, match="blocked host or IP"):
        _assert_http_storage_uri_allowed("https://evil.example/model")


def test_http_storage_uri_fails_closed_when_dns_resolution_fails(monkeypatch):
    def fail_resolution(*_args):
        raise socket.gaierror(-3, "Temporary failure in name resolution")

    monkeypatch.setattr(
        f"{STORAGE_MODULE}.socket.getaddrinfo",
        fail_resolution,
    )
    with pytest.raises(RuntimeError, match="Unable to safely resolve"):
        _assert_http_storage_uri_allowed("https://unresolved.example/model")


def test_http_storage_uri_rejects_redirect_to_internal_target(monkeypatch, tmp_path):
    monkeypatch.setattr(
        f"{STORAGE_MODULE}.socket.getaddrinfo",
        lambda *_args: [(2, 1, 6, "", ("93.184.216.34", 443))],
    )
    response = mock.MagicMock()
    response.status_code = 302
    response.headers = {"Location": "http://169.254.169.254/latest/meta-data"}
    monkeypatch.setattr(
        f"{STORAGE_MODULE}.requests.Session.get", mock.Mock(return_value=response)
    )

    with pytest.raises(RuntimeError, match="blocked host or IP"):
        Storage._download_from_uri("https://example.com/model", str(tmp_path))
    response.close.assert_called_once()


def test_http_storage_uri_strips_sensitive_headers_on_cross_origin_redirect(
    monkeypatch, tmp_path
):
    redirect = mock.MagicMock()
    redirect.status_code = 302
    redirect.headers = {"Location": "https://other.example/model"}
    success = MockHttpResponse(
        status_code=200,
        raw=b"model",
        content_type="application/octet-stream",
    )
    request = mock.Mock(side_effect=[redirect, success])
    monkeypatch.setattr(f"{STORAGE_MODULE}.requests.Session.get", request)
    headers = {
        "Authorization": "Bearer secret",
        "Cookie": "session=secret",
        "Proxy-Authorization": "Basic secret",
        "X-Model-Header": "preserved",
    }

    with mock.patch.dict(
        os.environ,
        {"example.com-headers": json.dumps(headers)},
    ):
        Storage._download_from_uri("https://example.com/model", str(tmp_path))

    redirected_headers = request.call_args_list[1].kwargs["headers"]
    assert redirected_headers == {"X-Model-Header": "preserved"}
    redirect.close.assert_called_once()


def test_parse_host_http_headers_valid_dict():
    headers = {"Authorization": "Bearer token", "X-Custom": "value"}
    with mock.patch.dict(os.environ, {"example.com-headers": json.dumps(headers)}):
        assert _parse_host_http_headers("example.com") == headers


def test_parse_host_http_headers_defaults_when_unset():
    with mock.patch.dict(os.environ, {}, clear=True):
        assert _parse_host_http_headers("example.com") == {}


@pytest.mark.parametrize("host", [None, ""])
def test_parse_host_http_headers_ignores_missing_host(host):
    with mock.patch.dict(os.environ, {"None-headers": "{bad json"}):
        assert _parse_host_http_headers(host) == {}


@pytest.mark.parametrize(
    "raw_json",
    ["{bad json", "not-json"],
)
def test_parse_host_http_headers_malformed_json(raw_json):
    with mock.patch.dict(os.environ, {"example.com-headers": raw_json}):
        with pytest.raises(
            RuntimeError,
            match=r"Invalid JSON in environment variable 'example\.com-headers'",
        ):
            _parse_host_http_headers("example.com")


@pytest.mark.parametrize(
    "raw_json,json_type",
    [
        ("[]", "list"),
        ('"abc"', "str"),
        ("123", "int"),
        ("null", "NoneType"),
    ],
)
def test_parse_host_http_headers_non_dict_json(raw_json, json_type):
    with mock.patch.dict(os.environ, {"example.com-headers": raw_json}):
        with pytest.raises(
            RuntimeError,
            match=rf"example\.com-headers.*JSON object.*{json_type}",
        ):
            _parse_host_http_headers("example.com")


def test_download_from_uri_rejects_malformed_host_headers_env(tmp_path):
    with mock.patch.dict(os.environ, {"example.com-headers": "{bad json"}):
        with pytest.raises(RuntimeError, match=r"example\.com-headers"):
            Storage._download_from_uri("https://example.com/model", str(tmp_path))


def test_http_storage_uri_pins_validated_ip_against_dns_rebinding(monkeypatch):
    lookups = 0

    def changing_dns(*_args):
        nonlocal lookups
        lookups += 1
        address = "93.184.216.34" if lookups == 1 else "10.0.0.1"
        return [(socket.AF_INET, socket.SOCK_STREAM, 6, "", (address, 443))]

    captured = {}

    def fake_adapter_send(adapter, request, *args, **kwargs):
        captured["url"] = request.url
        captured["host"] = request.headers["Host"]
        _, pool_kwargs = adapter.build_connection_pool_key_attributes(request, True)
        captured["server_hostname"] = pool_kwargs["server_hostname"]
        captured["assert_hostname"] = pool_kwargs["assert_hostname"]
        return MockHttpResponse(
            status_code=200,
            raw=b"model",
            content_type="application/octet-stream",
        )

    def fake_session_get(session, uri, **kwargs):
        request = requests.Request("GET", uri, headers=kwargs.get("headers")).prepare()
        return session.adapters["https://"].send(request)

    monkeypatch.setattr(f"{STORAGE_MODULE}.socket.getaddrinfo", changing_dns)
    monkeypatch.setattr(requests.adapters.HTTPAdapter, "send", fake_adapter_send)
    monkeypatch.setattr(requests.Session, "get", fake_session_get)

    _pinned_http_get("https://rebind.example/model", stream=True, timeout=30)

    assert lookups == 1
    assert captured == {
        "url": "https://93.184.216.34/model",
        "host": "rebind.example",
        "server_hostname": "rebind.example",
        "assert_hostname": "rebind.example",
    }


def test_http_storage_uri_rejects_private_dns_before_git_dispatch(
    monkeypatch, tmp_path
):
    monkeypatch.setattr(
        f"{STORAGE_MODULE}.socket.getaddrinfo",
        lambda *_args: [(2, 1, 6, "", ("10.0.0.1", 443))],
    )
    clone = mock.Mock()
    monkeypatch.setattr("dulwich.porcelain.clone", clone)

    with pytest.raises(RuntimeError, match="blocked host or IP"):
        Storage.download("https://evil.example/repository.git", str(tmp_path))
    clone.assert_not_called()


def test_storage_local_path():
    abs_path = "file:///"
    relative_path = "file://."
    assert Storage.download(abs_path) == abs_path.replace("file://", "", 1)
    assert Storage.download(relative_path) == relative_path.replace("file://", "", 1)


def test_storage_local_path_exception():
    not_exist_path = "file:///some/random/path"
    with pytest.raises(Exception):
        Storage.download(not_exist_path)


def test_no_prefix_local_path():
    abs_path = "/"
    relative_path = "."
    assert Storage.download(abs_path) == abs_path
    assert Storage.download(relative_path) == relative_path


def test_local_path_with_out_dir_exist():
    abs_path = "file:///tmp"
    out_dir = "/tmp"
    assert Storage.download(abs_path, out_dir=out_dir) == out_dir


def test_local_path_with_out_dir_not_exist():
    abs_path = "file:///tmp"
    out_dir = "/tmp/test-abc"
    assert Storage.download(abs_path, out_dir=out_dir) == out_dir


class MockHttpResponse(object):
    def __init__(self, status_code=404, raw=b"", content_type=""):
        self.status_code = status_code
        self.raw = io.BytesIO(raw)
        self.headers = {"Content-Type": content_type}

    def __enter__(self):
        return self

    def __exit__(self, ex_type, ex_val, traceback):
        pass


@mock.patch(
    "requests.Session.get",
    return_value=MockHttpResponse(
        status_code=200, content_type="application/octet-stream"
    ),
)
def test_http_uri_path(_):
    http_uri = "http://foo.bar/model.joblib"
    http_with_query_uri = "http://foo.bar/model.joblib?foo=bar"
    out_dir = "."
    assert Storage.download(http_uri, out_dir=out_dir) == out_dir
    assert Storage.download(http_with_query_uri, out_dir=out_dir) == out_dir
    os.remove("./model.joblib")


@mock.patch(
    "requests.Session.get",
    return_value=MockHttpResponse(
        status_code=200, content_type="application/octet-stream"
    ),
)
def test_https_uri_path(_):
    https_uri = "https://foo.bar/model.joblib"
    https_with_query_uri = "https://foo.bar/model.joblib?foo=bar"
    out_dir = "."
    assert Storage.download(https_uri, out_dir=out_dir) == out_dir
    assert Storage.download(https_with_query_uri, out_dir=out_dir) == out_dir
    os.remove("./model.joblib")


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


@mock.patch(
    "requests.Session.get",
    return_value=MockHttpResponse(
        status_code=200, content_type="application/octet-stream"
    ),
)
def test_https_uri_path_without_global_ca_bundle(_):
    with mock.patch.dict(os.environ):
        os.environ.pop("CA_BUNDLE_CONFIGMAP_NAME", None)
        os.environ.pop("REQUESTS_CA_BUNDLE", None)
        os.environ.pop("SSL_CERT_FILE", None)
        assert Storage.download("https://foo.bar/model.joblib", out_dir=".") == "."
        assert "REQUESTS_CA_BUNDLE" not in os.environ
        assert "SSL_CERT_FILE" not in os.environ
    os.remove("./model.joblib")


@mock.patch(
    "requests.Session.get",
    return_value=MockHttpResponse(
        status_code=200, content_type="application/octet-stream"
    ),
)
def test_https_uri_path_with_global_ca_bundle(_, tmp_path):
    ca_bundle_path = tmp_path / "cabundle.crt"
    ca_bundle_path.write_text(TEST_CA_PEM)
    env = {
        "CA_BUNDLE_CONFIGMAP_NAME": "cabundle",
        "CA_BUNDLE_VOLUME_MOUNT_POINT": str(tmp_path),
    }
    with mock.patch.dict(os.environ, env):
        os.environ.pop("REQUESTS_CA_BUNDLE", None)
        os.environ.pop("SSL_CERT_FILE", None)
        assert Storage.download("https://foo.bar/model.joblib", out_dir=".") == "."
        combined_path = os.environ["REQUESTS_CA_BUNDLE"]
        assert os.environ["SSL_CERT_FILE"] == combined_path
        combined = Path(combined_path).read_text()
        # The combined bundle keeps the default trust store and adds the
        # mounted CA bundle.
        assert TEST_CA_PEM in combined
        assert Path(certifi.where()).read_text() in combined
    os.remove("./model.joblib")


@mock.patch(
    "requests.Session.get",
    return_value=MockHttpResponse(
        status_code=200, content_type="application/octet-stream"
    ),
)
def test_https_uri_path_keeps_existing_ca_bundle_env(_, tmp_path):
    ca_bundle_path = tmp_path / "cabundle.crt"
    ca_bundle_path.write_text(TEST_CA_PEM)
    env = {
        "CA_BUNDLE_CONFIGMAP_NAME": "cabundle",
        "CA_BUNDLE_VOLUME_MOUNT_POINT": str(tmp_path),
        "REQUESTS_CA_BUNDLE": "/pre/existing/bundle.crt",
        "SSL_CERT_FILE": "/pre/existing/cert-file.crt",
    }
    with mock.patch.dict(os.environ, env):
        assert Storage.download("https://foo.bar/model.joblib", out_dir=".") == "."
        assert os.environ["REQUESTS_CA_BUNDLE"] == "/pre/existing/bundle.crt"
        assert os.environ["SSL_CERT_FILE"] == "/pre/existing/cert-file.crt"
    os.remove("./model.joblib")


@mock.patch(
    "requests.Session.get",
    return_value=MockHttpResponse(
        status_code=200, content_type="application/octet-stream"
    ),
)
def test_https_uri_path_fills_unset_ca_bundle_env(_, tmp_path):
    ca_bundle_path = tmp_path / "cabundle.crt"
    ca_bundle_path.write_text(TEST_CA_PEM)
    env = {
        "CA_BUNDLE_CONFIGMAP_NAME": "cabundle",
        "CA_BUNDLE_VOLUME_MOUNT_POINT": str(tmp_path),
        "SSL_CERT_FILE": "/pre/existing/cert-file.crt",
    }
    with mock.patch.dict(os.environ, env):
        os.environ.pop("REQUESTS_CA_BUNDLE", None)
        assert Storage.download("https://foo.bar/model.joblib", out_dir=".") == "."
        # The pre-set variable is preserved, the unset one is still filled.
        assert os.environ["SSL_CERT_FILE"] == "/pre/existing/cert-file.crt"
        assert TEST_CA_PEM in Path(os.environ["REQUESTS_CA_BUNDLE"]).read_text()
    os.remove("./model.joblib")


@mock.patch(
    "requests.Session.get",
    return_value=MockHttpResponse(
        status_code=200, content_type="application/octet-stream"
    ),
)
def test_https_uri_path_with_malformed_global_ca_bundle(_, tmp_path):
    ca_bundle_path = tmp_path / "cabundle.crt"
    ca_bundle_path.write_text(
        "-----BEGIN CERTIFICATE-----\nnot-a-cert\n-----END CERTIFICATE-----\n"
    )
    env = {
        "CA_BUNDLE_CONFIGMAP_NAME": "cabundle",
        "CA_BUNDLE_VOLUME_MOUNT_POINT": str(tmp_path),
    }
    with mock.patch.dict(os.environ, env):
        os.environ.pop("REQUESTS_CA_BUNDLE", None)
        os.environ.pop("SSL_CERT_FILE", None)
        # A bundle that does not parse must not poison the trust store or
        # break the download; the default trust store stays in effect.
        assert Storage.download("https://foo.bar/model.joblib", out_dir=".") == "."
        assert "REQUESTS_CA_BUNDLE" not in os.environ
        assert "SSL_CERT_FILE" not in os.environ
    os.remove("./model.joblib")


@mock.patch(f"{STORAGE_MODULE}.Storage._download_hdfs", return_value="/out")
@pytest.mark.parametrize("uri", ["hdfs://host/model", "webhdfs://host/model"])
def test_hdfs_uri_path_keeps_own_tls_configuration(_, uri, tmp_path):
    ca_bundle_path = tmp_path / "cabundle.crt"
    ca_bundle_path.write_text(TEST_CA_PEM)
    env = {
        "CA_BUNDLE_CONFIGMAP_NAME": "cabundle",
        "CA_BUNDLE_VOLUME_MOUNT_POINT": str(tmp_path),
    }
    with mock.patch.dict(os.environ, env):
        os.environ.pop("REQUESTS_CA_BUNDLE", None)
        os.environ.pop("SSL_CERT_FILE", None)
        # The hdfs session pins verify from TLS_CA / TLS_SKIP_VERIFY and
        # REQUESTS_CA_BUNDLE would override it, so the global CA bundle
        # must not be exported for hdfs downloads.
        Storage.download(uri, out_dir=str(tmp_path / "out"))
        assert "REQUESTS_CA_BUNDLE" not in os.environ
        assert "SSL_CERT_FILE" not in os.environ


@mock.patch(
    "requests.Session.get",
    return_value=MockHttpResponse(
        status_code=200, content_type="application/octet-stream"
    ),
)
def test_https_uri_path_with_missing_global_ca_bundle_file(_, tmp_path):
    env = {
        "CA_BUNDLE_CONFIGMAP_NAME": "cabundle",
        "CA_BUNDLE_VOLUME_MOUNT_POINT": str(tmp_path),
    }
    with mock.patch.dict(os.environ, env):
        os.environ.pop("REQUESTS_CA_BUNDLE", None)
        os.environ.pop("SSL_CERT_FILE", None)
        # A configured but missing bundle must not break the download; the
        # default trust store stays in effect.
        assert Storage.download("https://foo.bar/model.joblib", out_dir=".") == "."
        assert "REQUESTS_CA_BUNDLE" not in os.environ
        assert "SSL_CERT_FILE" not in os.environ
    os.remove("./model.joblib")


http_uri_path_testparams = [
    (
        HTTPS_URI_TARGZ,
        MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/x-tar"),
        None,
    ),
    (
        HTTPS_URI_TARGZ,
        MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/x-gtar"),
        None,
    ),
    (
        HTTPS_URI_TARGZ,
        MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/x-gzip"),
        None,
    ),
    (HTTPS_URI_TARGZ, MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/gzip"), None),
    (
        HTTPS_URI_TARGZ,
        MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/zip"),
        RuntimeError,
    ),
    (
        HTTPS_URI_TARGZ_WITH_QUERY,
        MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/x-tar"),
        None,
    ),
    (
        HTTPS_URI_TARGZ_WITH_QUERY,
        MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/x-gtar"),
        None,
    ),
    (
        HTTPS_URI_TARGZ_WITH_QUERY,
        MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/x-gzip"),
        None,
    ),
    (
        HTTPS_URI_TARGZ_WITH_QUERY,
        MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/gzip"),
        None,
    ),
    (
        "https://foo.bar/model.zip",
        MockHttpResponse(200, FILE_ZIP_RAW, "application/zip"),
        None,
    ),
    (
        "https://foo.bar/model.zip",
        MockHttpResponse(200, FILE_ZIP_RAW, "application/x-zip-compressed"),
        None,
    ),
    (
        "https://foo.bar/model.zip",
        MockHttpResponse(200, FILE_ZIP_RAW, "application/zip-compressed"),
        None,
    ),
    (
        "https://foo.bar/model.zip?foo=bar",
        MockHttpResponse(200, FILE_ZIP_RAW, "application/zip"),
        None,
    ),
    (
        "https://foo.bar/model.zip?foo=bar",
        MockHttpResponse(200, FILE_ZIP_RAW, "application/x-zip-compressed"),
        None,
    ),
    (
        "https://foo.bar/model.zip?foo=bar",
        MockHttpResponse(200, FILE_ZIP_RAW, "application/zip-compressed"),
        None,
    ),
    ("https://theabyss.net/model.joblib", MockHttpResponse(404), RuntimeError),
    (
        "https://some.site.com/test.model",
        MockHttpResponse(status_code=200, content_type="text/html"),
        RuntimeError,
    ),
    ("https://foo.bar/test/", MockHttpResponse(200), RuntimeError),
    (
        "https://foo.bar/download?path=/20210530/model.zip",
        MockHttpResponse(200, FILE_ZIP_RAW, "application/zip"),
        None,
    ),
    (
        "https://foo.bar/download?path=/20210530/model.zip",
        MockHttpResponse(200, FILE_ZIP_RAW, "application/x-zip-compressed"),
        None,
    ),
    (
        "https://foo.bar/download?path=/20210530/model.zip",
        MockHttpResponse(200, FILE_ZIP_RAW, "application/zip-compressed"),
        None,
    ),
]


@pytest.mark.parametrize("uri,response,expected_error", http_uri_path_testparams)
def test_http_uri_paths(uri, response, expected_error):
    if expected_error:

        def test(_):
            with pytest.raises(expected_error):
                Storage.download(uri)

    else:

        def test(_):
            with tempfile.TemporaryDirectory() as out_dir:
                assert Storage.download(uri, out_dir=out_dir) == out_dir
                assert os.path.exists(os.path.join(out_dir, "model.pth"))

    mock.patch("requests.Session.get", return_value=response)(test)()


@pytest.mark.parametrize(
    "content_type",
    [
        "application/octet-stream",
        "application/gzip",
        "application/x-gzip",
        "application/gzip; name=model.joblib.gz",
    ],
)
@pytest.mark.parametrize(
    "uri,expected_file",
    [
        ("https://foo.bar/model.joblib.gz", "model.joblib"),
        ("https://foo.bar/weights.bin.gz", "weights.bin"),
        ("https://foo.bar/download?file=model.joblib.gz", "download"),
    ],
)
def test_http_uri_gzipped_single_file(uri, expected_file, content_type):
    payload = b"model bytes"
    response = MockHttpResponse(200, gzip.compress(payload), content_type)
    with mock.patch("requests.Session.get", return_value=response):
        with tempfile.TemporaryDirectory() as out_dir:
            assert Storage.download(uri, out_dir=out_dir) == out_dir
            assert os.listdir(out_dir) == [expected_file]
            with open(os.path.join(out_dir, expected_file), "rb") as f:
                assert f.read() == payload


@pytest.mark.parametrize(
    "filename,content_type",
    [
        ("model.joblib", "application/gzip"),
        ("model.zip", "application/gzip"),
        ("model.joblib.gz", "application/zip"),
        ("model.joblib.gz", "application/gzip-extra"),
    ],
)
def test_http_uri_rejects_mismatched_gzip_content_type(
    tmp_path, filename, content_type
):
    response = MockHttpResponse(200, gzip.compress(b"model bytes"), content_type)
    with mock.patch("requests.Session.get", return_value=response):
        with pytest.raises(RuntimeError, match="Content-Type"):
            Storage.download(f"https://foo.bar/{filename}", out_dir=str(tmp_path))


@pytest.mark.parametrize(
    "uri",
    [
        "https://foo.bar/model.tar.gz",
        "https://foo.bar/model.tgz",
        "https://foo.bar/download?file=model.tar.gz",
    ],
)
def test_http_uri_gzipped_tarball(uri):
    response = MockHttpResponse(200, FILE_TAR_GZ_RAW, "application/x-tar")
    with mock.patch("requests.Session.get", return_value=response):
        with tempfile.TemporaryDirectory() as out_dir:
            assert Storage.download(uri, out_dir=out_dir) == out_dir
            # The archive is unpacked and the intermediate .tar is removed.
            assert os.listdir(out_dir) == ["model.pth"]


def test_storage_blob_exception():
    blob_path = "https://localhost:1/container/some/blob/"
    with pytest.raises(Exception):
        Storage.download(blob_path)


def test_unpack_tar_file():
    out_dir = "."
    tar_file = os.path.join(out_dir, "model.tgz")
    Path(tar_file).write_bytes(FILE_TAR_GZ_RAW)
    mimetype, _ = mimetypes.guess_type(tar_file)
    Storage._unpack_archive_file(tar_file, mimetype, out_dir)
    assert os.path.exists(os.path.join(out_dir, "model.pth"))
    os.remove(os.path.join(out_dir, "model.pth"))


def test_unpack_zip_file():
    out_dir = "."
    tar_file = os.path.join(out_dir, "model.zip")
    Path(tar_file).write_bytes(FILE_ZIP_RAW)
    mimetype, _ = mimetypes.guess_type(tar_file)
    Storage._unpack_archive_file(tar_file, mimetype, out_dir)
    assert os.path.exists(os.path.join(out_dir, "model.pth"))
    os.remove(os.path.join(out_dir, "model.pth"))


@mock.patch(STORAGE_MODULE + ".Storage._download_azure_blob")
def test_download_azure_blob_called_with_matching_uri(mock_download_azure_blob):
    azure_blob_uris = [
        "https://accountname.blob.core.windows.net/container/some/blob/",
        "https://accountname.z20.blob.storage.azure.net/container/some/blob/",
        "https://accountname.z2.blob.storage.azure.net/container/some/blob/",
    ]

    for uri in azure_blob_uris:
        Storage.download(uri, out_dir="dest_path")

    expected_calls = [
        mock.call(uri, "dest_path", None, None) for uri in azure_blob_uris
    ]
    mock_download_azure_blob.assert_has_calls(expected_calls)


@mock.patch(STORAGE_MODULE + ".Storage._download_azure_file_share")
def test_download_azure_file_share_called_with_matching_uri(
    mock_download_azure_file_share,
):
    azure_file_uris = [
        "https://accountname.file.core.windows.net/container/some/blob",
        "https://accountname.z20.file.storage.azure.net/container/some/blob",
        "https://accountname.z2.file.storage.azure.net/container/some/blob",
    ]

    for uri in azure_file_uris:
        Storage.download(uri, out_dir="dest_path")

    expected_calls = [
        mock.call(uri, "dest_path", None, None) for uri in azure_file_uris
    ]
    mock_download_azure_file_share.assert_has_calls(expected_calls)


git_repo_test_params = [
    # (uri, username_in_url, username_env, password_env, expected_clean_uri)
    (
        "https://github.com/user/repo.git",
        None,
        None,
        None,
        "https://github.com/user/repo.git",
    ),
    (
        "https://username@github.com/user/repo.git",
        "username",
        None,
        None,
        "https://github.com/user/repo.git",
    ),
    (
        "https://github.com/user/repo.git",
        None,
        "env_username",
        "env_password",
        "https://github.com/user/repo.git",
    ),
    (
        "https://username@github.com/user/repo.git",
        "username",
        None,
        "env_password",
        "https://github.com/user/repo.git",
    ),
]


@pytest.mark.parametrize(
    "uri,username_in_url,username_env,password_env,expected_clean_uri",
    git_repo_test_params,
)
@mock.patch("dulwich.porcelain.clone")
def test_git_repo_download_success(
    mock_clone, uri, username_in_url, username_env, password_env, expected_clean_uri
):
    """Test successful git repository downloads with HTTPS authentication."""
    out_dir = "/tmp/test_model"

    env_vars = {}
    if username_env:
        env_vars["GIT_USERNAME"] = username_env
    if password_env:
        env_vars["GIT_PASSWORD"] = password_env

    with mock.patch.dict(os.environ, env_vars):
        result = Storage.download(uri, out_dir=out_dir)

    assert result == out_dir

    # Verify dulwich.porcelain.clone was called with correct arguments
    mock_clone.assert_called_once()
    call_args = mock_clone.call_args

    # Check URI (should be clean URI without username)
    assert call_args[0][0] == expected_clean_uri
    assert call_args[0][1] == out_dir

    # Check keyword arguments
    kwargs = call_args[1]
    assert kwargs["depth"] == 1

    # Check username (from URL or env var)
    expected_username = username_in_url or username_env
    if expected_username:
        assert kwargs["username"] == expected_username
    else:
        assert "username" not in kwargs

    # Check password (from env var)
    if password_env:
        assert kwargs["password"] == password_env
    else:
        assert "password" not in kwargs


@mock.patch("dulwich.porcelain.clone")
def test_git_repo_download_git_protocol_error(mock_clone):
    from dulwich.errors import GitProtocolError

    uri = "https://github.com/user/nonexistent.git"
    out_dir = "/tmp/test_model"

    mock_clone.side_effect = GitProtocolError("Authentication failed")

    with pytest.raises(RuntimeError) as exc_info:
        Storage.download(uri, out_dir=out_dir)

    # Unified error handling produces user-friendly messages
    assert "Git" in str(exc_info.value)
    assert "authentication" in str(exc_info.value).lower()


git_error_test_params = [
    (Exception("Repository not found"), "not found"),
    (Exception("Authentication failed"), "authentication"),
    (Exception("Network error"), "git"),
]


@pytest.mark.parametrize("exception,expected_message", git_error_test_params)
@mock.patch("dulwich.porcelain.clone")
def test_git_repo_download_errors(mock_clone, exception, expected_message):
    uri = "https://github.com/user/nonexistent.git"
    out_dir = "/tmp/test_model"

    mock_clone.side_effect = exception

    with pytest.raises(RuntimeError) as exc_info:
        Storage.download(uri, out_dir=out_dir)

    # Unified error handling produces user-friendly messages
    assert expected_message in str(exc_info.value).lower()


@mock.patch("dulwich.porcelain.clone")
def test_git_repo_download_public_repo_no_auth(mock_clone):
    uri = "https://github.com/user/public-repo.git"
    out_dir = "/tmp/test_model"

    result = Storage.download(uri, out_dir=out_dir)

    assert result == out_dir
    mock_clone.assert_called_once()
    call_args = mock_clone.call_args
    kwargs = call_args[1]
    assert kwargs["depth"] == 1
    # No username or password should be passed for public repos
    assert "username" not in kwargs
    assert "password" not in kwargs

    # Dulwich/urllib3 re-enters this pool manager for every redirect. A
    # redirected request is rejected before urllib3 opens a connection.
    with pytest.raises(RuntimeError, match="blocked host or IP"):
        kwargs["pool_manager"].urlopen("GET", "http://169.254.169.254/latest/meta-data")


@pytest.mark.parametrize(
    "key,prefix,expected",
    [
        ("models/bert/config.json", "models/bert", True),
        ("models/bert/a/b/model.pt", "models/bert", True),
        ("models/bert-v2/weights", "models/bert", False),
        ("models/bert/config.json", "models/bert/", True),
        ("models/bert-v2/weights", "models/bert/", False),
        ("models/model.pt", "models/model.pt", True),
        ("models/model.pt.bak", "models/model.pt", False),
        ("models/bert/config.json", "", True),
    ],
)
def test_is_under_prefix(key, prefix, expected):
    assert _is_under_prefix(key, prefix) is expected


# Tests for _should_download and _parse_patterns_from_env


class TestShouldDownload:
    def test_no_patterns_allows_all(self):
        assert _should_download("model.safetensors") is True
        assert _should_download("subdir/model.bin") is True

    def test_allow_patterns_match(self):
        assert (
            _should_download("model.safetensors", allow_patterns=["*.safetensors"])
            is True
        )
        assert _should_download("model.bin", allow_patterns=["*.safetensors"]) is False

    def test_allow_patterns_multiple(self):
        patterns = ["*.safetensors", "*.json"]
        assert _should_download("model.safetensors", allow_patterns=patterns) is True
        assert _should_download("config.json", allow_patterns=patterns) is True
        assert _should_download("model.bin", allow_patterns=patterns) is False

    def test_ignore_patterns_match(self):
        assert _should_download("model.safetensors", ignore_patterns=["*.bin"]) is True
        assert _should_download("model.bin", ignore_patterns=["*.bin"]) is False

    def test_ignore_patterns_multiple(self):
        patterns = ["*.bin", "*.gguf"]
        assert _should_download("model.safetensors", ignore_patterns=patterns) is True
        assert _should_download("model.bin", ignore_patterns=patterns) is False
        assert _should_download("model.gguf", ignore_patterns=patterns) is False

    def test_both_patterns(self):
        allow = ["*.safetensors", "*.json"]
        ignore = ["config.json"]
        assert _should_download("model.safetensors", allow, ignore) is True
        assert _should_download("config.json", allow, ignore) is False
        assert _should_download("tokenizer.json", allow, ignore) is True
        assert _should_download("model.bin", allow, ignore) is False

    def test_subdirectory_matching(self):
        assert (
            _should_download(
                "subdir/model.safetensors", allow_patterns=["*.safetensors"]
            )
            is True
        )
        assert (
            _should_download("deep/nested/model.bin", ignore_patterns=["*.bin"])
            is False
        )

    def test_empty_patterns_treated_as_none(self):
        assert _should_download("model.bin", allow_patterns=[]) is True
        assert _should_download("model.bin", ignore_patterns=[]) is True


class TestParsePatterns:
    def test_not_set(self):
        with mock.patch.dict(os.environ, {}, clear=True):
            assert _parse_patterns_from_env("STORAGE_ALLOW_PATTERNS") is None

    def test_empty_string(self):
        with mock.patch.dict(os.environ, {"STORAGE_ALLOW_PATTERNS": ""}):
            assert _parse_patterns_from_env("STORAGE_ALLOW_PATTERNS") is None

    def test_json_array(self):
        with mock.patch.dict(
            os.environ,
            {"STORAGE_ALLOW_PATTERNS": '["*.safetensors", "*.json"]'},
        ):
            result = _parse_patterns_from_env("STORAGE_ALLOW_PATTERNS")
            assert result == ["*.safetensors", "*.json"]

    def test_comma_separated(self):
        with mock.patch.dict(
            os.environ, {"STORAGE_ALLOW_PATTERNS": "*.safetensors,*.json"}
        ):
            result = _parse_patterns_from_env("STORAGE_ALLOW_PATTERNS")
            assert result == ["*.safetensors", "*.json"]

    def test_single_pattern(self):
        with mock.patch.dict(os.environ, {"STORAGE_ALLOW_PATTERNS": "*.safetensors"}):
            result = _parse_patterns_from_env("STORAGE_ALLOW_PATTERNS")
            assert result == ["*.safetensors"]

    def test_json_single_string(self):
        with mock.patch.dict(os.environ, {"STORAGE_ALLOW_PATTERNS": '"*.safetensors"'}):
            result = _parse_patterns_from_env("STORAGE_ALLOW_PATTERNS")
            assert result == ["*.safetensors"]
