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

import asyncio
import base64
import fnmatch
from functools import partial
import glob
import gzip
import ipaddress
from itertools import chain
import json
import mimetypes
import multiprocessing
import os
import platform
import re
import shutil
import socket
import ssl
import tarfile
import tempfile
import time
from typing import List, Optional, TYPE_CHECKING
import zipfile
from pathlib import Path
from typing import Tuple
from urllib.error import HTTPError
from urllib.parse import parse_qs, urljoin, urlparse
from urllib.request import Request, urlopen
import certifi
import requests
import urllib3

if TYPE_CHECKING:
    # oras is imported lazily inside _download_oci; this guarded import makes the
    # "oras.client.OrasClient" annotation on _login_from_docker_config resolvable
    # for type checkers/linters without pulling oras in at module import time.
    import oras.client

from kserve_storage.logging import logger
from kserve_storage.storage_errors import (
    raise_storage_error,
    check_http_response,
)

# ModelScope imports - module level for testability
try:
    from modelscope_hub.compat import (
        snapshot_download as ms_snapshot_download,
    )
    from modelscope_hub.errors import HubError as MsHubError
except ImportError:
    ms_snapshot_download = None
    MsHubError = None

MODEL_MOUNT_DIRS = "/mnt/models"

_GCS_PREFIX = "gs://"
_S3_PREFIX = "s3://"
_HDFS_PREFIX = "hdfs://"
_WEBHDFS_PREFIX = "webhdfs://"
_AZURE_BLOB_RE = [
    "https://(.+?).blob.core.windows.net/(.+)",
    "https://(.+?).z[0-9]{1,2}.blob.storage.azure.net/(.+)",
]
_AZURE_FILE_RE = [
    "https://(.+?).file.core.windows.net/(.+)",
    "https://(.+?).z[0-9]{1,2}.file.storage.azure.net/(.+)",
]
_LOCAL_PREFIX = "file://"
_URI_RE = "https?://(.+)/(.+)"
_HTTP_PREFIX = "http(s)://"
_HEADERS_SUFFIX = "-headers"
_PVC_PREFIX = "/mnt/pvc"
_HF_PREFIX = "hf://"
_MS_PREFIX = "modelscope://"
_OCI_PREFIX = "oci://"
_GIT_RE = r"https://.+\.git"
# A pinned Git version must be a full SHA-1 commit ID. Branches, tags and short
# SHAs can move or become ambiguous, so they don't count as pinned.
_GIT_COMMIT_SHA_RE = re.compile(r"[0-9a-f]{40}")
_SHARED_ADDRESS_SPACE = ipaddress.ip_network("100.64.0.0/10")
_SENSITIVE_REDIRECT_HEADERS = {"authorization", "cookie", "proxy-authorization"}


def _resolve_http_storage_uri(uri: str) -> tuple[str, ...]:
    """Reject HTTP(S) model locations which target non-public networks."""
    parsed = urlparse(uri)
    if parsed.scheme.lower() not in ("http", "https"):
        return ()
    host = parsed.hostname
    normalized_host = (host or "").rstrip(".").lower()
    if (
        not normalized_host
        or normalized_host
        in {
            "localhost",
            "metadata",
            "metadata.google.internal",
            "kubernetes",
            "kubernetes.default",
            "kubernetes.default.svc",
            "kubernetes.default.svc.cluster.local",
            "host.docker.internal",
            "host.containers.internal",
        }
        or normalized_host.endswith(
            (".localhost", ".svc", ".cluster.local", ".internal")
        )
    ):
        raise RuntimeError(f"HTTP storage URI targets a blocked host or IP: {uri}")
    try:
        addresses = {ipaddress.ip_address(normalized_host)}
    except ValueError:
        try:
            addresses = {
                ipaddress.ip_address(result[4][0])
                for result in socket.getaddrinfo(normalized_host, parsed.port or 443)
            }
        except socket.gaierror as error:
            raise RuntimeError(
                f"Unable to safely resolve HTTP storage URI host: {uri}"
            ) from error

    if any(
        address.is_private
        or address.is_loopback
        or address.is_link_local
        or address.is_multicast
        or address.is_unspecified
        or address in _SHARED_ADDRESS_SPACE
        for address in addresses
    ):
        raise RuntimeError(f"HTTP storage URI targets a blocked host or IP: {uri}")
    return tuple(str(address) for address in addresses)


def _assert_http_storage_uri_allowed(uri: str) -> None:
    _resolve_http_storage_uri(uri)


class _PinnedHTTPAdapter(requests.adapters.HTTPAdapter):
    """Dial a validated IP while authenticating the original HTTP host."""

    def __init__(self, uri: str, address: str):
        parsed = urlparse(uri)
        self._original_host = parsed.hostname
        self._original_port = parsed.port
        self._address = address
        super().__init__()

    def send(self, request, *args, **kwargs):
        parsed = urlparse(request.url)
        address = f"[{self._address}]" if ":" in self._address else self._address
        port = f":{parsed.port}" if parsed.port is not None else ""
        request.url = parsed._replace(netloc=f"{address}{port}").geturl()

        original_host = self._original_host
        if ":" in original_host:
            original_host = f"[{original_host}]"
        original_port = (
            f":{self._original_port}" if self._original_port is not None else ""
        )
        request.headers["Host"] = f"{original_host}{original_port}"
        return super().send(request, *args, **kwargs)

    def build_connection_pool_key_attributes(self, request, verify, cert=None):
        host_params, pool_kwargs = super().build_connection_pool_key_attributes(
            request, verify, cert
        )
        if urlparse(request.url).scheme.lower() == "https":
            pool_kwargs["server_hostname"] = self._original_host
            pool_kwargs["assert_hostname"] = self._original_host
        return host_params, pool_kwargs


def _pinned_http_get(uri: str, **kwargs):
    addresses = _resolve_http_storage_uri(uri)
    last_error = None
    for address in addresses:
        try:
            with requests.Session() as session:
                session.mount(
                    f"{urlparse(uri).scheme.lower()}://",
                    _PinnedHTTPAdapter(uri, address),
                )
                return session.get(uri, **kwargs)
        except (
            requests.exceptions.ConnectionError,
            requests.exceptions.Timeout,
        ) as error:
            last_error = error
    if last_error is not None:
        raise last_error
    raise RuntimeError(f"Unable to safely resolve HTTP storage URI host: {uri}")


class _GitCommitError(RuntimeError):
    """A pinned Git commit could not be fetched or checked out."""


class _GuardedHTTPPoolMixin:
    """Validate every urllib3 request, including recursive redirects."""

    def urlopen(self, method, url, redirect=True, **kwargs):
        _assert_http_storage_uri_allowed(url)
        return super().urlopen(method, url, redirect=redirect, **kwargs)


class _GuardedHTTPPoolManager(_GuardedHTTPPoolMixin, urllib3.PoolManager):
    pass


class _GuardedHTTPProxyManager(_GuardedHTTPPoolMixin, urllib3.ProxyManager):
    pass


# Env var by which the Go webhook (ConfigureOciFetchToContainer) signals where it mounted
# the docker config.json. oras-py ignores DOCKER_CONFIG and only reads ~/.docker/config.json,
# so the handler reads this path and passes it as an explicit config_path.
_OCI_DOCKER_CONFIG_PATH_ENV = "KSERVE_OCI_DOCKER_CONFIG"
# Default docker config.json path if the env var is unset (e.g. direct CLI invocation).
# Must match credentials.OciFetchDockerConfigDir in pkg/credentials/oci_docker_config.go.
# It is under /mnt, not /root, because the storage-initializer runs as UID 1000.
_OCI_DOCKER_CONFIG_PATH = "/mnt/oci-fetch-auth/config.json"

# Env var by which the Go webhook and LocalModelCache download Job signal that the
# target registry should be treated as plain-HTTP/insecure (self-signed or no TLS).
# Defaults to secure (verified HTTPS) when unset -- this is an explicit opt-in,
# mirroring how CA_BUNDLE_VOLUME_MOUNT_POINT etc. are wired: Go-side config field ->
# env var on the init container -> read here.
_OCI_INSECURE_REGISTRY_ENV = "KSERVE_OCI_INSECURE_REGISTRY"


def _oci_insecure_registry_enabled() -> bool:
    return os.environ.get(_OCI_INSECURE_REGISTRY_ENV, "").strip().lower() in (
        "1",
        "true",
        "yes",
    )


def _oci_auth_backend_from_www_authenticate(header: str) -> str:
    """Map a Www-Authenticate challenge to oras-py's auth_backend.

    Bearer (Docker Hub, GHCR, quay.io) uses the token backend. Basic-only
    (Distribution htpasswd) uses basic. When both appear, prefer token so
    bearer-only registries keep working.
    """
    if not header:
        return "token"
    found = [m.lower() for m in re.findall(r"(?i)(?:^|,\s*)(Bearer|Basic)\b", header)]
    if "bearer" in found:
        return "token"
    if "basic" in found:
        return "basic"
    return "token"


def _oci_ssl_context_for_probe(url: str, insecure: bool) -> Optional[ssl.SSLContext]:
    """SSL context for the urllib /v2/ auth probe.

    urllib ignores REQUESTS_CA_BUNDLE (used by oras/requests after
    _setup_oci_tls), so custom-CA registries need an explicit context
    here or the probe fails TLS before seeing Www-Authenticate and we
    incorrectly fall back to token for Basic-only registries.
    """
    if not url.startswith("https://"):
        return None
    if insecure:
        return ssl._create_unverified_context()
    ca_bundle = os.environ.get("REQUESTS_CA_BUNDLE", "").strip()
    if ca_bundle and os.path.exists(ca_bundle):
        return ssl.create_default_context(cafile=ca_bundle)
    return None


def _oci_auth_backend_for_registry(registry: str, insecure: bool) -> str:
    """Probe GET /v2/ and select basic vs token from the 401 challenge.

    Probe failure defaults to token so imagePullSecrets against bearer
    registries do not break if /v2/ is unreachable. Call after
    _setup_oci_tls() so a mounted custom CA is visible via
    REQUESTS_CA_BUNDLE.
    """
    urls = []
    if insecure:
        urls.append("http://%s/v2/" % registry)
    urls.append("https://%s/v2/" % registry)
    for url in urls:
        try:
            ctx = _oci_ssl_context_for_probe(url, insecure)
            req = Request(url, method="GET")
            with urlopen(req, timeout=5, context=ctx) as resp:
                header = resp.headers.get("Www-Authenticate", "")
                backend = (
                    _oci_auth_backend_from_www_authenticate(header)
                    if header
                    else "token"
                )
                logger.info("Selected OCI auth backend %s for %s", backend, registry)
                return backend
        except HTTPError as err:
            header = err.headers.get("Www-Authenticate", "") if err.headers else ""
            if header:
                backend = _oci_auth_backend_from_www_authenticate(header)
                logger.info("Selected OCI auth backend %s for %s", backend, registry)
                return backend
        except Exception as err:  # noqa: BLE001
            logger.debug("OCI /v2/ probe failed for %s: %s", url, err)
            continue
    logger.info("Selected OCI auth backend token for %s (probe fallback)", registry)
    return "token"


# Prefix identifying the modelcar layout's model subtree within an OCI layer tar.
_OCI_MODELS_PREFIX = "models/"

# OCI image index (a.k.a. manifest list) media types. A pull target whose manifest is an
# index must be resolved to a per-platform image manifest before pulling, since oras-py
# does not select a platform from an index (it would otherwise extract zero layers).
_OCI_INDEX_MEDIA_TYPES = {
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
}

# Maps an OCI/Docker layer mediaType to the tarfile streaming-open mode used to read it.
# The layer's compression is declared by its mediaType, not guessable from the blob, so the
# streaming reader must be opened with the matching mode; a hardcoded "r|gz" mis-reads
# uncompressed and zstd layers. zstd (application/vnd.oci.image.layer.v1.tar+zstd) is common
# in newer containerd/buildx/GHCR/ECR: Python stdlib tarfile only gains native zstd support
# in 3.14 and the storage-initializer runs 3.11, so zstd layers are decompressed via the
# zstandard package (see _LAYER_ZSTD_MEDIA_TYPES) and then read as an uncompressed tar
# stream (mode "r|"). Any layer mediaType not in this map is a non-tar blob and is skipped.
_LAYER_MEDIA_TYPE_MODES = {
    "application/vnd.oci.image.layer.v1.tar+gzip": "r|gz",
    "application/vnd.docker.image.rootfs.diff.tar.gzip": "r|gz",
    "application/vnd.oci.image.layer.v1.tar": "r|",
    "application/vnd.oci.image.layer.v1.tar+zstd": "r|",
}

# Subset of _LAYER_MEDIA_TYPE_MODES whose blob is zstd-compressed and must be streamed
# through a zstandard decompressor before tarfile reads it (as mode "r|"). zstd is OCI-only:
# the Docker schema-2 media types were frozen before OCI added zstd (image-spec v1.1, 2022),
# so there is no application/vnd.docker.*+zstd equivalent to add here.
_LAYER_ZSTD_MEDIA_TYPES = {
    "application/vnd.oci.image.layer.v1.tar+zstd",
}

_HDFS_SECRET_DIRECTORY = "/var/secrets/kserve-hdfscreds"
_HDFS_FILE_SECRETS = ["KERBEROS_KEYTAB", "TLS_CERT", "TLS_KEY", "TLS_CA"]

# S3 parallel download configuration
_S3_MAX_FILE_CONCURRENCY = int(os.getenv("S3_MAX_FILE_CONCURRENCY", "4"))
# Global variable for S3 resource in worker processes
_worker_s3_resource = None
# Azure async download configuration
_AZURE_MAX_FILE_CONCURRENCY = int(os.getenv("AZURE_MAX_FILE_CONCURRENCY", "4"))
_AZURE_MAX_CHUNK_CONCURRENCY = int(os.getenv("AZURE_MAX_CHUNK_CONCURRENCY", "4"))


def _is_under_prefix(key: str, prefix: str) -> bool:
    """Match the prefix on a path boundary, so "models/bert" skips "models/bert-v2/"."""
    return (
        not prefix
        or key == prefix
        or key.startswith(prefix if prefix.endswith("/") else prefix + "/")
    )


def _should_download(
    relative_path: str,
    allow_patterns: Optional[List[str]] = None,
    ignore_patterns: Optional[List[str]] = None,
) -> bool:
    """Determine whether a file should be downloaded based on allow/ignore patterns.

    Uses fnmatch semantics consistent with huggingface_hub.snapshot_download.
    Matching is performed against the relative path of the file.

    Args:
        relative_path: The relative path of the file (e.g., "subdir/model.safetensors").
        allow_patterns: If set, only files matching at least one pattern are included.
        ignore_patterns: If set, files matching any pattern are excluded.

    Returns:
        True if the file should be downloaded, False otherwise.
    """
    if allow_patterns is not None and len(allow_patterns) > 0:
        if not any(fnmatch.fnmatch(relative_path, p) for p in allow_patterns):
            return False

    if ignore_patterns is not None and len(ignore_patterns) > 0:
        if any(fnmatch.fnmatch(relative_path, p) for p in ignore_patterns):
            return False

    return True


def _parse_patterns_from_env(env_var_name: str) -> Optional[List[str]]:
    """Parse allow/ignore patterns from an environment variable.

    Supports JSON array format: '["*.safetensors", "*.json"]'
    Falls back to comma-separated: '*.safetensors,*.json'

    Returns None if the env var is not set or empty.
    """
    value = os.environ.get(env_var_name, "").strip()
    if not value:
        return None

    try:
        parsed = json.loads(value)
        if isinstance(parsed, list):
            return [str(p).strip() for p in parsed if str(p).strip()]
        return [str(parsed).strip()] if str(parsed).strip() else None
    except (json.JSONDecodeError, TypeError):
        patterns = [p.strip() for p in value.split(",") if p.strip()]
        return patterns if patterns else None


def _detect_goarch() -> str:
    """Map platform.machine() to the Go GOARCH used in OCI image-index platform
    entries, so the right per-architecture manifest is selected. Unknown values
    pass through unchanged."""
    machine = platform.machine().lower()
    return {
        "x86_64": "amd64",
        "amd64": "amd64",
        "aarch64": "arm64",
        "arm64": "arm64",
    }.get(machine, machine)


def _pick_platform(manifests: list, arch: str, os_name: str) -> Optional[dict]:
    """Return the first index entry matching linux/<arch>, or None. Attestation and
    "unknown" entries (architecture/os == "unknown") are naturally skipped."""
    for entry in manifests:
        platform_info = entry.get("platform", {})
        if (
            platform_info.get("architecture") == arch
            and platform_info.get("os") == os_name
        ):
            return entry
    return None


def _rewrite_with_digest(target: str, digest: str) -> str:
    """Replace the tag/digest in an image reference with the given digest, yielding
    "<registry>/<repo>@<digest>". A registry port (host:5000) is preserved because
    the tag/digest separator is only stripped from the final path segment."""
    registry, sep, image = target.rpartition("/")
    if not sep:
        # No path separator: target is a bare "image:tag" with no registry host.
        image = target
        registry = ""
    for marker in ("@", ":"):
        if marker in image:
            image = image.split(marker, 1)[0]
            break
    prefix = f"{registry}/" if registry else ""
    return f"{prefix}{image}@{digest}"


def _setup_oci_tls() -> None:
    """Honor a custom CA bundle for oras-py's underlying requests calls. The Go webhook
    (mountCaBundleForFetch) mounts the bundle and sets CA_BUNDLE_VOLUME_MOUNT_POINT; we
    point requests at <mount>/cabundle.crt via REQUESTS_CA_BUNDLE. This mirrors the S3
    handler's CA bundle consumption. No-op when no CA bundle is configured."""
    ca_mount = os.environ.get("CA_BUNDLE_VOLUME_MOUNT_POINT")
    if not ca_mount:
        return
    ca_cert = os.path.join(ca_mount, "cabundle.crt")
    if os.path.exists(ca_cert):
        os.environ["REQUESTS_CA_BUNDLE"] = ca_cert


# Hostnames that all refer to Docker Hub. docker CLI / kubectl create secret
# docker-registry typically store Hub credentials under https://index.docker.io/v1/
# rather than "docker.io", so URI hosts and config.json keys often disagree.
_DOCKER_HUB_HOSTS = frozenset({"docker.io", "index.docker.io", "registry-1.docker.io"})
_DOCKER_HUB_AUTH_KEYS = (
    "https://index.docker.io/v1/",
    "https://index.docker.io/v2/",
    "index.docker.io",
    "https://index.docker.io",
    "registry-1.docker.io",
    "https://registry-1.docker.io",
    "docker.io",
    "https://docker.io",
)


def _docker_config_auth_keys(registry: str) -> list[str]:
    """Candidate auths[] keys for a registry hostname (with optional :port).

    Always tries the literal registry, https://<registry>, and the hostname
    without port. For Docker Hub, also tries the index.docker.io forms that
    `docker login` writes into config.json.
    """
    host = registry.split(":", 1)[0]
    keys = [registry, f"https://{registry}", host]
    if host in _DOCKER_HUB_HOSTS:
        keys.extend(_DOCKER_HUB_AUTH_KEYS)
    seen: set[str] = set()
    out: list[str] = []
    for key in keys:
        if key not in seen:
            seen.add(key)
            out.append(key)
    return out


def _login_from_docker_config(
    client: "oras.client.OrasClient",
    target: str,
    config_path: str,
) -> None:
    """Read docker config.json and login to the target's registry if creds exist.
    oras-py's get_manifest doesn't accept auth params, so login must happen
    on the client BEFORE manifest/blob fetches. Silent no-op on malformed config
    shapes (non-dict config/auths/entry, non-string auth), no matching registry
    entry, or auth via a credential helper we can't invoke; preserves the
    'anonymous fallback' contract in every case."""
    try:
        with open(config_path) as f:
            cfg = json.load(f)
    except PermissionError as err:
        logger.warning(
            "Cannot read OCI docker config %s: %s; falling back to anonymous pull",
            config_path,
            err,
        )
        return
    except (OSError, ValueError):
        return
    if not isinstance(cfg, dict):
        return
    auths = cfg.get("auths", {})
    if not isinstance(auths, dict) or not auths:
        return
    # Resolve the target's registry hostname (first path segment)
    registry = target.split("/", 1)[0]
    entry = None
    for key in _docker_config_auth_keys(registry):
        entry = auths.get(key)
        if entry:
            break
    if not isinstance(entry, dict):
        return
    encoded = entry.get("auth")
    if not isinstance(encoded, str):
        # Missing, credential helper, or unsupported auth scheme — anonymous fallback
        return
    try:
        decoded = base64.b64decode(encoded).decode("utf-8")
        username, password = decoded.split(":", 1)
    except (ValueError, UnicodeDecodeError):
        return
    try:
        login_kwargs = {
            "username": username,
            "password": password,
            "hostname": registry,
        }
        if _oci_insecure_registry_enabled():
            login_kwargs["tls_verify"] = False
        client.login(**login_kwargs)
    except Exception:  # noqa: BLE001
        # Login failed (network, bad creds) — fall to anonymous; the
        # subsequent get_manifest/pull will surface a clear error
        return


class Storage(object):
    @staticmethod
    def download_files(
        source_uris: list[str],
        out_dirs: list[str],
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> list[str]:
        for d in out_dirs:
            if d:
                os.makedirs(d, exist_ok=True)
        download_fn = partial(
            Storage.download,
            allow_patterns=allow_patterns,
            ignore_patterns=ignore_patterns,
        )
        # Sequential: parallel snapshot_download of the same Hugging Face repo into
        # different local_dir paths races on the process-wide HF cache (locks, temp files).
        return [
            download_fn(uri, out)
            for uri, out in zip(source_uris, out_dirs, strict=True)
        ]

    @staticmethod
    def download(
        uri: str,
        out_dir: Optional[str] = None,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:
        start = time.monotonic()
        Storage._update_with_storage_spec()

        if allow_patterns is None:
            allow_patterns = _parse_patterns_from_env("STORAGE_ALLOW_PATTERNS")
        if ignore_patterns is None:
            ignore_patterns = _parse_patterns_from_env("STORAGE_IGNORE_PATTERNS")

        logger.info("Copying contents of %s to local", uri)

        _assert_http_storage_uri_allowed(uri)

        if allow_patterns:
            logger.info("Allow patterns: %s", allow_patterns)
        if ignore_patterns:
            logger.info("Ignore patterns: %s", ignore_patterns)

        if uri.startswith(_PVC_PREFIX) and not os.path.exists(uri):
            raise Exception(f"Cannot locate source uri {uri} for PVC")

        is_local = uri.startswith(_LOCAL_PREFIX) or os.path.exists(uri)
        if is_local:
            if out_dir is None:
                # noop if out_dir is not set and the path is local
                model_dir = Storage._download_local(uri)
            else:
                if not os.path.exists(out_dir):
                    os.makedirs(out_dir, exist_ok=True)
                model_dir = Storage._download_local(
                    uri, out_dir, allow_patterns, ignore_patterns
                )
        else:
            # Skipped for hdfs, which configures TLS explicitly (TLS_CA /
            # TLS_SKIP_VERIFY) on its own session and requests lets
            # REQUESTS_CA_BUNDLE override session-level settings, and for
            # multi-model mounts, which download nothing.
            if not uri.startswith((MODEL_MOUNT_DIRS, _HDFS_PREFIX, _WEBHDFS_PREFIX)):
                Storage._configure_global_ca_bundle()

            if out_dir is None:
                out_dir = tempfile.mkdtemp()
            elif not os.path.exists(out_dir):
                os.makedirs(out_dir, exist_ok=True)

            if uri.startswith(MODEL_MOUNT_DIRS):
                # Don't need to download models if this InferenceService is running in the multi-model
                # serving mode. The model agent will download models.
                model_dir = out_dir
            elif uri.startswith(_GCS_PREFIX):
                model_dir = Storage._download_gcs(
                    uri, out_dir, allow_patterns, ignore_patterns
                )
            elif uri.startswith(_S3_PREFIX):
                model_dir = Storage._download_s3(
                    uri, out_dir, allow_patterns, ignore_patterns
                )
            elif uri.startswith(_HDFS_PREFIX) or uri.startswith(_WEBHDFS_PREFIX):
                model_dir = Storage._download_hdfs(
                    uri, out_dir, allow_patterns, ignore_patterns
                )
            elif any(re.search(pattern, uri) for pattern in _AZURE_BLOB_RE):
                model_dir = Storage._download_azure_blob(
                    uri, out_dir, allow_patterns, ignore_patterns
                )
            elif any(re.search(pattern, uri) for pattern in _AZURE_FILE_RE):
                model_dir = Storage._download_azure_file_share(
                    uri, out_dir, allow_patterns, ignore_patterns
                )
            elif uri.startswith(_HF_PREFIX):
                model_dir = Storage._download_hf(
                    uri, out_dir, allow_patterns, ignore_patterns
                )
            elif uri.startswith(_MS_PREFIX):
                model_dir = Storage._download_ms(
                    uri, out_dir, allow_patterns, ignore_patterns
                )
            elif uri.startswith(_OCI_PREFIX):
                model_dir = Storage._download_oci(uri, out_dir)
            elif re.search(_GIT_RE, uri):
                model_dir = Storage._download_git_repo(uri, out_dir)
            # "catch-all" pattern, should always be last
            elif re.search(_URI_RE, uri):
                model_dir = Storage._download_from_uri(uri, out_dir)
            else:
                raise Exception(
                    "Cannot recognize storage type for "
                    + uri
                    + "\n'%s', '%s', '%s', '%s', '%s', '%s' and '%s' are the current available storage types."
                    % (
                        _GCS_PREFIX,
                        _S3_PREFIX,
                        _LOCAL_PREFIX,
                        _HTTP_PREFIX,
                        _HF_PREFIX,
                        _MS_PREFIX,
                        _OCI_PREFIX,
                    )
                )

        logger.info("Successfully copied %s to %s", uri, out_dir)
        logger.info(f"Model downloaded in {time.monotonic() - start} seconds.")
        return model_dir

    @staticmethod
    def _update_with_storage_spec():
        storage_secret_json = json.loads(os.environ.get("STORAGE_CONFIG", "{}"))
        storage_secret_override_params = json.loads(
            os.environ.get("STORAGE_OVERRIDE_CONFIG", "{}")
        )
        if storage_secret_override_params:
            for key, value in storage_secret_override_params.items():
                storage_secret_json[key] = value

        if storage_secret_json.get("type", "") == "s3":
            for env_var, key in (
                ("AWS_ENDPOINT_URL", "endpoint_url"),
                ("AWS_ACCESS_KEY_ID", "access_key_id"),
                ("AWS_SECRET_ACCESS_KEY", "secret_access_key"),
                ("AWS_DEFAULT_REGION", "region"),
                ("AWS_CA_BUNDLE", "ca_bundle"),
                ("S3_VERIFY_SSL", "verify_ssl"),
                ("awsAnonymousCredential", "anonymous"),
            ):
                if key in storage_secret_json:
                    os.environ[env_var] = storage_secret_json.get(key)

        if (
            storage_secret_json.get("type", "") == "hdfs"
            or storage_secret_json.get("type", "") == "webhdfs"
        ):
            temp_dir = tempfile.mkdtemp()
            os.environ["HDFS_SECRET_DIR"] = temp_dir
            for key, value in storage_secret_json.items():
                mode = "w"

                # If the secret is supposed to be a file, then it was base64 encoded in the json
                if key in _HDFS_FILE_SECRETS:
                    value = base64.b64decode(value)
                    mode = "wb"

                with open(f"{temp_dir}/{key}", mode) as f:
                    f.write(value)
                    f.flush()

    @staticmethod
    def get_S3_config():
        from botocore import UNSIGNED
        from botocore.client import Config

        # Configurable timeouts and retries
        connect_timeout = int(os.getenv("S3_CONNECT_TIMEOUT", "15"))
        read_timeout = int(os.getenv("S3_READ_TIMEOUT", "30"))
        max_attempts = int(os.getenv("S3_MAX_ATTEMPTS", "3"))

        # default s3 config with timeouts
        c = Config(
            connect_timeout=connect_timeout,
            read_timeout=read_timeout,
            retries={"max_attempts": max_attempts, "mode": "standard"},
        )

        # anon environment variable defined in s3_secret.go
        anon = "true" == os.getenv("awsAnonymousCredential", "false").lower()
        # S3UseVirtualBucket environment variable defined in s3_secret.go
        # use virtual hosted-style URLs if enabled
        virtual = "true" == os.getenv("S3_USER_VIRTUAL_BUCKET", "false").lower()
        # S3UseAccelerate environment variable defined in s3_secret.go
        # use transfer acceleration if enabled
        accelerate = "true" == os.getenv("S3_USE_ACCELERATE", "false").lower()

        if anon:
            c = c.merge(Config(signature_version=UNSIGNED))
        if virtual:
            c = c.merge(Config(s3={"addressing_style": "virtual"}))
        if accelerate:
            c = c.merge(Config(s3={"use_accelerate_endpoint": accelerate}))

        # NOTE: If endpoint_url provided is legacy ("https://s3.amazonaws.com") and region is not global (us-east-1), set to virtual addressing style
        # So that request would not return PermanentRedirect due to region not in the endpoint url
        # AWS SDK retries under the hood to set the correct region when the valid virtual addressing style endpoint url is provided
        endpoint_url = os.getenv("AWS_ENDPOINT_URL")
        region = os.getenv("AWS_DEFAULT_REGION")
        if endpoint_url == "https://s3.amazonaws.com" and region not in (
            None,
            "us-east-1",
        ):
            c = c.merge(Config(s3={"addressing_style": "virtual"}))

        return c

    @staticmethod
    def _get_s3_client_kwargs():
        """
        Get the standardized boto3 client kwargs for S3 operations.

        Returns:
            dict: kwargs for creating boto3 S3 resource/client
        """
        kwargs = {"config": Storage.get_S3_config()}
        endpoint_url = os.getenv("AWS_ENDPOINT_URL")
        if endpoint_url:
            kwargs.update({"endpoint_url": endpoint_url})
        verify_ssl = os.getenv("S3_VERIFY_SSL")
        if verify_ssl:
            verify_ssl = verify_ssl.lower() not in ["0", "false"]
            kwargs.update({"verify": verify_ssl})
        else:
            verify_ssl = True

        # If verify_ssl is true, then check there is custom ca bundle cert
        # The CA bundle can be any local file in the container under the path
        # set in the AWS_CA_BUNDLE environment variable.
        # It can also be coming from a ConfigMap, in which case the filename
        # is cabundle.crt.
        if verify_ssl:
            global_ca_bundle_configmap = os.getenv("CA_BUNDLE_CONFIGMAP_NAME")
            isvc_aws_ca_bundle_path = os.getenv("AWS_CA_BUNDLE")
            ca_bundle_set = False
            if isvc_aws_ca_bundle_path and isvc_aws_ca_bundle_path != "":
                ca_bundle_set = True
                ca_bundle_full_path = isvc_aws_ca_bundle_path
            elif global_ca_bundle_configmap:
                ca_bundle_set = True
                global_ca_bundle_volume_mount_path = os.getenv(
                    "CA_BUNDLE_VOLUME_MOUNT_POINT"
                )
                ca_bundle_full_path = os.path.join(
                    global_ca_bundle_volume_mount_path, "cabundle.crt"
                )
            if ca_bundle_set:
                if os.path.exists(ca_bundle_full_path):
                    logger.info("ca bundle file(%s) exists." % (ca_bundle_full_path))
                    kwargs.update({"verify": ca_bundle_full_path})
                else:
                    raise RuntimeError(
                        "Failed to find ca bundle file(%s)." % ca_bundle_full_path
                    )
        return kwargs

    @staticmethod
    def _configure_global_ca_bundle() -> None:
        """
        Export the CA bundle mounted from the global CA bundle configmap
        (caBundleConfigMapName) through REQUESTS_CA_BUNDLE and SSL_CERT_FILE.

        The exported file combines the system trust store, certifi's store,
        and the mounted bundle, so endpoints that verify today keep
        verifying. It is honored by requests-based clients (generic
        http(s), huggingface_hub, google-auth, azure-core) and OpenSSL-based
        clients such as hf_transfer; the s3, hdfs, and git paths keep their
        own TLS configuration. Environment variables that are already set
        are left untouched. Best effort: when the bundle cannot be used, a
        warning is logged and the default trust store stays in effect.
        """
        if not os.getenv("CA_BUNDLE_CONFIGMAP_NAME"):
            return
        requests_ca_bundle = os.getenv("REQUESTS_CA_BUNDLE")
        ssl_cert_file = os.getenv("SSL_CERT_FILE")
        if requests_ca_bundle and ssl_cert_file:
            return
        # Default matches the webhook's DefaultCaBundleVolumeMountPath
        global_ca_bundle_volume_mount_path = os.getenv(
            "CA_BUNDLE_VOLUME_MOUNT_POINT", "/etc/ssl/custom-certs"
        )
        ca_bundle_full_path = os.path.join(
            global_ca_bundle_volume_mount_path, "cabundle.crt"
        )
        if not os.path.exists(ca_bundle_full_path):
            logger.warning(
                "Global ca bundle file(%s) not found, using the default trust store.",
                ca_bundle_full_path,
            )
            return
        combined_ca_bundle = None
        try:
            # SSL_CERT_FILE replaces the system trust store rather than
            # extending it, so the combined bundle must carry the system
            # store and certifi along with the mounted bundle.
            bundle_paths = [certifi.where(), ca_bundle_full_path]
            system_ca_file = ssl.get_default_verify_paths().cafile
            if system_ca_file and os.path.exists(system_ca_file):
                bundle_paths.insert(0, system_ca_file)
            with tempfile.NamedTemporaryFile(
                mode="wb", suffix=".crt", delete=False
            ) as combined_ca_bundle:
                for bundle_path in bundle_paths:
                    with open(bundle_path, "rb") as bundle:
                        shutil.copyfileobj(bundle, combined_ca_bundle)
                    combined_ca_bundle.write(b"\n")
            # One unparseable entry makes OpenSSL reject a whole CA file,
            # so verify the combined bundle loads before exporting it.
            ssl.create_default_context(cafile=combined_ca_bundle.name)
        except (OSError, ssl.SSLError) as e:
            logger.warning(
                "Failed to combine global ca bundle file(%s) with the default "
                "trust store, using the default trust store: %s",
                ca_bundle_full_path,
                e,
            )
            if combined_ca_bundle is not None:
                try:
                    os.unlink(combined_ca_bundle.name)
                except OSError:
                    pass
            return
        logger.info(
            "Global ca bundle file(%s) combined with the default trust store at %s",
            ca_bundle_full_path,
            combined_ca_bundle.name,
        )
        if not requests_ca_bundle:
            os.environ["REQUESTS_CA_BUNDLE"] = combined_ca_bundle.name
        if not ssl_cert_file:
            os.environ["SSL_CERT_FILE"] = combined_ca_bundle.name

    @staticmethod
    def _init_s3_worker():
        """
        Initialize S3 resources for worker processes.
        This runs once per worker process to avoid repeated initialization overhead.
        """
        global _worker_s3_resource
        try:
            import boto3

            kwargs = Storage._get_s3_client_kwargs()
            session = boto3.Session()
            _worker_s3_resource = session.resource("s3", **kwargs)
        except Exception as e:
            logger.error(f"Failed to initialize S3 worker: {e}")
            _worker_s3_resource = None

    @staticmethod
    def _download_s3_object(args: Tuple) -> Tuple[bool, str, str]:
        """
        Worker function to download a single S3 object in a separate process.
        Uses pre-initialized S3 resource from _init_s3_worker().

        Args:
            args: Tuple containing (bucket_name:str, obj_key:str, target_path:str)

        Returns:
            Tuple of (success: bool, obj_key: str, error_message: str)
        """
        try:
            if _worker_s3_resource is None:
                return False, args[1], "S3 resource not initialized in worker process"

            bucket_name, obj_key, target_path = args
            bucket = _worker_s3_resource.Bucket(bucket_name)

            # Download the file
            bucket.download_file(obj_key, target_path)

            return True, obj_key, ""

        except Exception as e:
            return False, obj_key, str(e)

    @staticmethod
    def _download_s3(
        uri,
        temp_dir: str,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:
        import boto3
        from botocore.exceptions import ClientError, NoCredentialsError

        # Get S3 configuration using the shared helper method
        kwargs = Storage._get_s3_client_kwargs()
        parsed = urlparse(uri, scheme="s3")
        bucket_name = parsed.netloc
        bucket_path = parsed.path.lstrip("/")
        strict_prefix = parse_qs(parsed.query).get("strictPrefix") == ["true"]
        if not strict_prefix:
            logger.warning(
                "Legacy S3 prefix matching is deprecated. Strict prefix matching "
                "will become the default in a future release. Set strictPrefix=true "
                "on the S3 URI and use an exact object key or directory prefix."
            )

        try:
            s3 = boto3.resource("s3", **kwargs)
        except ValueError as e:
            endpoint_url = os.getenv("AWS_ENDPOINT_URL", "")
            raise_storage_error("S3", uri, e, endpoint_url)

        # Collect all objects to download
        download_tasks = []
        exact_obj_found = False

        try:
            s3.meta.client.head_bucket(Bucket=bucket_name)
            bucket = s3.Bucket(bucket_name)

            for obj in bucket.objects.filter(Prefix=bucket_path):
                if obj.key.endswith("/") or obj.size == 0:
                    logger.debug("Skipping: %s", obj.key)
                    continue

                if strict_prefix and not _is_under_prefix(obj.key, bucket_path):
                    logger.debug("Skipping %s outside of %s", obj.key, bucket_path)
                    continue

                logger.info("Found S3 object: %s (%d bytes)", obj.key, obj.size)

                if bucket_path == obj.key:
                    target_key = obj.key.rsplit("/", 1)[-1]
                    exact_obj_found = True
                else:
                    target_key = obj.key.removeprefix(bucket_path).lstrip("/")

                # Apply file filtering (skip for exact object match)
                if not exact_obj_found and not _should_download(
                    target_key, allow_patterns, ignore_patterns
                ):
                    logger.info("Skipping %s due to file pattern filter", obj.key)
                    continue

                target_path = f"{temp_dir}/{target_key}"

                # Create target directory if it doesn't exist
                if not os.path.exists(dir_path := os.path.dirname(target_path)):
                    os.makedirs(dir_path, exist_ok=True)

                download_tasks.append((bucket_name, obj.key, target_path))

                # If the exact object is found, then it is sufficient to download that and break the loop
                if exact_obj_found:
                    break
        except (ClientError, NoCredentialsError) as e:
            raise_storage_error("S3", uri, e, bucket_name)

        if len(download_tasks) == 0:
            raise RuntimeError(
                "Failed to fetch model. No model found in %s." % bucket_path
            )

        num_processes = min(_S3_MAX_FILE_CONCURRENCY, len(download_tasks))

        with multiprocessing.Pool(
            processes=num_processes, initializer=Storage._init_s3_worker
        ) as pool:
            results = list(
                pool.imap_unordered(
                    Storage._download_s3_object, download_tasks, chunksize=1
                )
            )

        # Process results and handle errors
        successful_downloads = []
        failed_downloads = []

        for success, obj_key, error_msg in results:
            if success:
                successful_downloads.append(obj_key)
                logger.info("Downloaded object %s" % obj_key)
            else:
                failed_downloads.append((obj_key, error_msg))
                logger.error("Failed to download object %s: %s" % (obj_key, error_msg))

        if len(failed_downloads) > 0:
            error_details = "; ".join(
                [f"{obj}: {err}" for obj, err in failed_downloads]
            )
            raise RuntimeError(
                f"Failed to download {len(failed_downloads)} files: {error_details}"
            )

        # Unpack compressed file, supports .tgz, tar.gz and zip file formats.
        if len(successful_downloads) == 1:
            target_path = download_tasks[0][
                2
            ]  # target_path is the 3rd element in task_args
            mimetype, _ = mimetypes.guess_type(target_path)
            if mimetype in ["application/x-tar", "application/zip"]:
                temp_dir = Storage._unpack_archive_file(target_path, mimetype, temp_dir)
        return temp_dir

    @staticmethod
    def _download_hf(
        uri,
        temp_dir: str,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:
        from huggingface_hub import snapshot_download

        from huggingface_hub.utils import (
            RepositoryNotFoundError,
            RevisionNotFoundError,
            GatedRepoError,
            HfHubHTTPError,
        )

        components = uri[len(_HF_PREFIX) :].split("/")

        # Validate that the URI has two parts: repo and model (optional hash)
        if len(components) != 2:
            raise RuntimeError(
                "Invalid Hugging Face URI format. Expected 'hf://owner/model[:revision]', got '%s'"
                % uri
            )

        repo = components[0]
        model_part = components[1]

        if not repo:
            raise RuntimeError(
                "Hugging Face repository owner cannot be empty in URI: %s" % uri
            )
        if not model_part:
            raise RuntimeError(
                "Hugging Face model name cannot be empty in URI: %s" % uri
            )

        model, _, hash_value = model_part.partition(":")
        # Ensure model is non-empty
        if not model:
            raise RuntimeError(
                "Hugging Face model name cannot be empty in URI: %s" % uri
            )

        revision = hash_value if hash_value else None
        repo_id = f"{repo}/{model}"

        try:
            kwargs = dict(repo_id=repo_id, revision=revision, local_dir=temp_dir)
            if allow_patterns:
                kwargs["allow_patterns"] = allow_patterns
            if ignore_patterns:
                kwargs["ignore_patterns"] = ignore_patterns
            snapshot_download(**kwargs)
        except (
            RepositoryNotFoundError,
            RevisionNotFoundError,
            GatedRepoError,
            HfHubHTTPError,
        ) as e:
            raise_storage_error("HuggingFace", uri, e, repo_id)

        return temp_dir

    @staticmethod
    def _download_ms(
        uri,
        temp_dir: str,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:
        if ms_snapshot_download is None:
            raise RuntimeError(
                "ModelScope is not installed. Please install it with: pip install modelscope-hub"
            )

        components = uri[len(_MS_PREFIX) :].split("/")

        # Validate that the URI has two parts: repo and model (optional revision)
        if len(components) != 2:
            raise RuntimeError(
                "Invalid ModelScope URI format. Expected 'modelscope://owner/model[:revision]', got '%s'"
                % uri
            )

        repo = components[0]
        model_part = components[1]

        if not repo:
            raise RuntimeError(
                "ModelScope repository owner cannot be empty in URI: %s" % uri
            )
        if not model_part:
            raise RuntimeError("ModelScope model name cannot be empty in URI: %s" % uri)

        model, _, revision_value = model_part.partition(":")
        # Ensure model is non-empty
        if not model:
            raise RuntimeError("ModelScope model name cannot be empty in URI: %s" % uri)

        revision = revision_value if revision_value else None
        repo_id = f"{repo}/{model}"

        try:
            kwargs = dict(repo_id=repo_id, revision=revision, local_dir=temp_dir)
            if allow_patterns:
                kwargs["allow_patterns"] = allow_patterns
            if ignore_patterns:
                kwargs["ignore_patterns"] = ignore_patterns
            token = os.environ.get("MODELSCOPE_API_TOKEN")
            if token:
                kwargs["token"] = token
            ms_snapshot_download(**kwargs)
        except MsHubError as e:
            raise_storage_error("ModelScope", uri, e, repo_id)

        return temp_dir

    @staticmethod
    def _download_gcs(
        uri,
        temp_dir: str,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:
        from google.auth import exceptions as auth_exceptions
        from google.cloud import storage
        from google.api_core import exceptions as api_exceptions

        try:
            storage_client = storage.Client()
        except auth_exceptions.DefaultCredentialsError:
            storage_client = storage.Client.create_anonymous_client()

        bucket_args = uri.replace(_GCS_PREFIX, "", 1).split("/", 1)
        bucket_name = bucket_args[0]
        bucket_path = bucket_args[1] if len(bucket_args) > 1 else ""

        try:
            bucket = storage_client.bucket(bucket_name)
            prefix = bucket_path
            if not prefix.endswith("/"):
                prefix = prefix + "/"
            blobs = iter(bucket.list_blobs(prefix=prefix))
            first_blob = next(blobs, None)
            file_count = 0

            if first_blob is None:
                blob = bucket.blob(bucket_path)
                dest_path = os.path.join(temp_dir, os.path.basename(bucket_path))
                logger.info("Downloading single file to: %s", dest_path)
                blob.download_to_filename(dest_path)
                file_count = 1

            else:
                for blob in chain((first_blob,), blobs):
                    # Replace any prefix from the object key with temp_dir
                    subdir_object_key = blob.name.replace(bucket_path, "", 1).lstrip(
                        "/"
                    )
                    # Create necessary subdirectory to store the object locally
                    if "/" in subdir_object_key:
                        local_object_dir = os.path.join(
                            temp_dir, subdir_object_key.rsplit("/", 1)[0]
                        )
                        if not os.path.isdir(local_object_dir):
                            os.makedirs(local_object_dir, exist_ok=True)
                    if (
                        subdir_object_key.strip() != ""
                        and not subdir_object_key.endswith("/")
                    ):
                        if not _should_download(
                            subdir_object_key, allow_patterns, ignore_patterns
                        ):
                            logger.info(
                                "Skipping %s due to file pattern filter", blob.name
                            )
                            continue
                        dest_path = os.path.join(temp_dir, subdir_object_key)
                        logger.info("Downloading: %s", dest_path)
                        blob.download_to_filename(dest_path)
                        file_count += 1
        except (
            api_exceptions.Forbidden,
            api_exceptions.NotFound,
            auth_exceptions.GoogleAuthError,
        ) as e:
            raise_storage_error("GCS", uri, e, bucket_name)

        if file_count == 0:
            raise RuntimeError("Failed to fetch model. No model found in %s." % uri)

        # Unpack compressed file, supports .tgz, tar.gz and zip file formats.
        if file_count == 1:
            mimetype, _ = mimetypes.guess_type(blob.name)
            if mimetype in ["application/x-tar", "application/zip"]:
                temp_dir = Storage._unpack_archive_file(dest_path, mimetype, temp_dir)
        return temp_dir

    @staticmethod
    def _load_hdfs_configuration() -> dict:
        config = {
            "HDFS_NAMENODE": None,
            "USER_PROXY": None,
            "HDFS_ROOTPATH": None,
            "TLS_CERT": None,
            "TLS_KEY": None,
            "TLS_CA": None,
            "TLS_SKIP_VERIFY": "false",
            "HEADERS": None,
            "N_THREADS": "2",
            "KERBEROS_KEYTAB": None,
            "KERBEROS_PRINCIPAL": None,
        }

        secret_dir = _HDFS_SECRET_DIRECTORY
        if os.environ.get("HDFS_SECRET_DIR"):
            secret_dir = os.environ["HDFS_SECRET_DIR"]

        for filename in os.listdir(secret_dir):
            if filename not in config:
                continue

            # We don't read files which are supposed to be files, just save their path
            if filename in _HDFS_FILE_SECRETS:
                config[filename] = f"{secret_dir}/{filename}"
                continue

            # Read file and save value in config dict
            with open(f"{secret_dir}/{filename}") as f:
                config[filename] = f.read()

        return config

    @staticmethod
    def _download_hdfs(
        uri,
        out_dir: str,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:
        from krbcontext.context import krbContext
        from hdfs.ext.kerberos import Client, KerberosClient
        from hdfs.util import HdfsError

        config = Storage._load_hdfs_configuration()

        logger.info("Using the following hdfs config: %s", config)

        # Remove hdfs:// or webhdfs:// from the uri to get just the path
        # e.g. hdfs://user/me/model -> user/me/model
        if uri.startswith(_HDFS_PREFIX):
            path = uri[len(_HDFS_PREFIX) :]
        else:
            path = uri[len(_WEBHDFS_PREFIX) :]

        if not config["HDFS_ROOTPATH"]:
            path = "/" + path

        s = requests.Session()

        if config["TLS_CERT"]:
            s.cert = (config["TLS_CERT"], config["TLS_KEY"])
        # s.verify = , True, False, or CA PATH
        if config["TLS_CA"]:
            s.verify = config["TLS_CA"]
        if config["TLS_SKIP_VERIFY"].lower() == "true":
            s.verify = False

        if config["HEADERS"]:
            headers = json.loads(config["HEADERS"])
            s.headers.update(headers)

        try:
            if config["KERBEROS_PRINCIPAL"]:
                context = krbContext(
                    using_keytab=True,
                    principal=config["KERBEROS_PRINCIPAL"],
                    keytab_file=config["KERBEROS_KEYTAB"],
                )
                context.init_with_keytab()
                client = KerberosClient(
                    config["HDFS_NAMENODE"],
                    proxy=config["USER_PROXY"],
                    root=config["HDFS_ROOTPATH"],
                    session=s,
                )
            else:
                client = Client(
                    config["HDFS_NAMENODE"],
                    proxy=config["USER_PROXY"],
                    root=config["HDFS_ROOTPATH"],
                    session=s,
                )
            file_count = 0
            dest_file_path = ""

            # Check path exists and get path status
            # Raises HdfsError when path does not exist
            status = client.status(path)

            if status["type"] == "FILE":
                client.download(path, out_dir, n_threads=1)
                file_count += 1
                file_name = path.rsplit("/", 1)[-1]
                dest_file_path = f"{out_dir}/{file_name}"
            else:
                files = client.list(path)
                for f in files:
                    if not _should_download(f, allow_patterns, ignore_patterns):
                        logger.info("Skipping %s due to file pattern filter", f)
                        continue
                    client.download(
                        f"{path}/{f}", out_dir, n_threads=int(config["N_THREADS"])
                    )
                    file_count += 1
                    dest_file_path = f"{out_dir}/{f}"
        except (HdfsError, requests.exceptions.ConnectionError) as e:
            raise_storage_error("HDFS", uri, e, config["HDFS_NAMENODE"])

        if file_count == 1:
            mimetype, _ = mimetypes.guess_type(dest_file_path)
            if mimetype in ["application/x-tar", "application/zip"]:
                out_dir = Storage._unpack_archive_file(
                    dest_file_path, mimetype, out_dir
                )
        return out_dir

    @staticmethod
    async def _download_azure_blob_async(
        uri,
        out_dir: str,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:
        """Async Azure blob download with chunked streaming and multi-level semaphores"""
        from azure.storage.blob.aio import BlobServiceClient
        from azure.core.exceptions import (
            ClientAuthenticationError,
            ResourceNotFoundError,
            HttpResponseError,
        )

        strict_prefix = parse_qs(urlparse(uri).query).get("strictPrefix") == ["true"]
        if not strict_prefix:
            logger.warning(
                "Legacy Azure Blob prefix matching is deprecated. Strict prefix matching "
                "will become the default in a future release. Set strictPrefix=true "
                "on the Blob URI and use an exact blob key or directory prefix."
            )

        account_name, account_url, container_name, prefix = Storage._parse_azure_uri(
            uri
        )
        logger.info(
            "Connecting to BLOB account: [%s], container: [%s], prefix: [%s]",
            account_name,
            container_name,
            prefix,
        )

        token = (
            Storage._get_azure_storage_token()
            or Storage._get_azure_storage_access_key()
        )
        if token is None:
            logger.warning(
                "Azure credentials or shared access signature token not found, retrying anonymous access"
            )

        # File-level semaphore to control concurrent file downloads
        file_semaphore = asyncio.Semaphore(_AZURE_MAX_FILE_CONCURRENCY)

        try:
            async with BlobServiceClient(
                account_url, credential=token
            ) as blob_service_client:
                container_client = blob_service_client.get_container_client(
                    container_name
                )

                # Get all blobs using flat listing (no delimiter) to get all files regardless of hierarchy
                blobs = []
                logger.info("Listing blobs with prefix: %s", prefix)
                async for blob in container_client.list_blobs(name_starts_with=prefix):
                    if strict_prefix and not _is_under_prefix(blob.name, prefix):
                        logger.debug("Skipping %s outside of %s", blob.name, prefix)
                        continue
                    logger.info("Found blob: %s (%d bytes)", blob.name, blob.size)
                    if blob.size > 0:
                        relative_path = blob.name.replace(prefix, "", 1).lstrip("/")
                        if not relative_path:
                            relative_path = os.path.basename(prefix)
                        if not _should_download(
                            relative_path, allow_patterns, ignore_patterns
                        ):
                            logger.info(
                                "Skipping %s due to file pattern filter", blob.name
                            )
                            continue
                        blobs.append(blob)

                if not blobs:
                    raise RuntimeError(
                        "Failed to fetch model. No model found in %s." % uri
                    )

                # Create download tasks with semaphore control
                download_tasks = [
                    Storage._download_single_blob_async(
                        container_client, blob, out_dir, prefix, file_semaphore
                    )
                    for blob in blobs
                ]

                # Execute all downloads concurrently
                results = await asyncio.gather(*download_tasks, return_exceptions=True)

                # Check for exceptions
                file_count = 0
                dest_path = None
                for i, result in enumerate(results):
                    if isinstance(result, Exception):
                        logger.error("Blob %s failed: %s", blobs[i].name, result)
                        raise result
                    else:
                        dest_path = result
                        file_count += 1
        except (
            ClientAuthenticationError,
            ResourceNotFoundError,
            HttpResponseError,
        ) as e:
            raise_storage_error("Azure", uri, e, container_name)

        # Handle single file unpacking
        if file_count == 1:
            mimetype, _ = mimetypes.guess_type(dest_path)
            if mimetype in ["application/x-tar", "application/zip"]:
                out_dir = Storage._unpack_archive_file(dest_path, mimetype, out_dir)

        return out_dir

    @staticmethod
    async def _download_single_blob_async(
        container_client,
        blob,
        out_dir: str,
        prefix: str,
        file_semaphore: asyncio.Semaphore,
    ) -> str:
        """Download a single blob with chunked streaming"""
        async with file_semaphore:  # Limit concurrent file downloads
            file_name = blob.name.replace(prefix, "", 1).lstrip("/")
            if not file_name:
                file_name = os.path.basename(prefix)
            dest_path = os.path.join(out_dir, file_name)
            Path(os.path.dirname(dest_path)).mkdir(parents=True, exist_ok=True)

            logger.info("Downloading: %s to %s", blob.name, dest_path)

            # Get blob client and download with chunked streaming
            blob_client = container_client.get_blob_client(blob.name)

            # Download with streaming chunks to avoid memory overload
            stream = await blob_client.download_blob(
                max_concurrency=_AZURE_MAX_CHUNK_CONCURRENCY
            )

            with open(dest_path, "wb") as f:
                # Stream chunks instead of loading entire file into memory
                async for chunk in stream.chunks():
                    f.write(chunk)

            return dest_path

    @staticmethod
    def _download_azure_file_share(
        uri,
        out_dir: str,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:  # pylint: disable=too-many-locals
        from azure.storage.fileshare import ShareServiceClient
        from azure.core.exceptions import (
            ClientAuthenticationError,
            ResourceNotFoundError,
            HttpResponseError,
        )

        account_name, account_url, share_name, prefix = Storage._parse_azure_uri(uri)
        logger.info(
            "Connecting to file share account: [%s], container: [%s], prefix: [%s]",
            account_name,
            share_name,
            prefix,
        )
        access_key = Storage._get_azure_storage_access_key()
        if access_key is None:
            logger.warning(
                "Azure storage access key not found, retrying anonymous access"
            )

        try:
            share_service_client = ShareServiceClient(
                account_url, credential=access_key
            )
            share_client = share_service_client.get_share_client(share_name)
            file_count = 0
            share_files = []
            max_depth = 5
            stack = [(prefix, max_depth)]
            while stack:
                curr_prefix, depth = stack.pop()
                if depth < 0:
                    continue
                for item in share_client.list_directories_and_files(
                    directory_name=curr_prefix
                ):
                    if item.is_directory:
                        stack.append(
                            ("/".join([curr_prefix, item.name]).strip("/"), depth - 1)
                        )
                    else:
                        share_files.append((curr_prefix, item))
            for prefix, file_item in share_files:
                parts = [prefix] if prefix else []
                parts.append(file_item.name)
                file_path = "/".join(parts).lstrip("/")
                if not _should_download(file_path, allow_patterns, ignore_patterns):
                    logger.info("Skipping %s due to file pattern filter", file_path)
                    continue
                dest_path = os.path.join(out_dir, file_path)
                Path(os.path.dirname(dest_path)).mkdir(parents=True, exist_ok=True)
                logger.info("Downloading: %s to %s", file_item.name, dest_path)
                file_client = share_client.get_file_client(file_path)
                with open(dest_path, "wb+") as f:
                    data = file_client.download_file()
                    data.readinto(f)
                file_count += 1
        except (
            ClientAuthenticationError,
            ResourceNotFoundError,
            HttpResponseError,
        ) as e:
            raise_storage_error("Azure", uri, e, share_name)

        if file_count == 0:
            raise RuntimeError("Failed to fetch model. No model found in %s." % (uri))

        # Unpack compressed file, supports .tgz, tar.gz and zip file formats.
        if file_count == 1:
            mimetype, _ = mimetypes.guess_type(dest_path)
            if mimetype in ["application/x-tar", "application/zip"]:
                out_dir = Storage._unpack_archive_file(dest_path, mimetype, out_dir)
        return out_dir

    @staticmethod
    def _download_azure_blob(
        uri,
        out_dir: str,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:
        """Wrapper to run async blob download"""
        return asyncio.run(
            Storage._download_azure_blob_async(
                uri, out_dir, allow_patterns, ignore_patterns
            )
        )

    @staticmethod
    def _parse_azure_uri(uri):  # pylint: disable=too-many-locals
        parsed = urlparse(uri)
        account_name = parsed.netloc.split(".")[0]
        account_url = "https://{}{}".format(
            parsed.netloc, "?" + parsed.query if parsed.query else ""
        )
        object_name, prefix = parsed.path.lstrip("/").split("/", 1)
        prefix = prefix.strip("/")
        return account_name, account_url, object_name, prefix

    @staticmethod
    def _get_azure_storage_token():
        tenant_id = os.getenv("AZ_TENANT_ID", "")
        client_id = os.getenv("AZ_CLIENT_ID", "")
        client_secret = os.getenv("AZ_CLIENT_SECRET", "")

        # convert old environment variable to conform Azure defaults
        # see azure/identity/_constants.py
        if tenant_id:
            os.environ["AZURE_TENANT_ID"] = tenant_id
        if client_id:
            os.environ["AZURE_CLIENT_ID"] = client_id
        if client_secret:
            os.environ["AZURE_CLIENT_SECRET"] = client_secret

        client_id = os.getenv("AZURE_CLIENT_ID", "")
        if not client_id:
            return None

        # note the SP must have "Storage Blob Data Owner" perms for this to work
        from azure.identity import DefaultAzureCredential

        token_credential = DefaultAzureCredential()

        logger.info("Retrieved SP token credential for client_id: %s", client_id)
        return token_credential

    @staticmethod
    def _get_azure_storage_access_key():
        return os.getenv("AZURE_STORAGE_ACCESS_KEY")

    @staticmethod
    def _download_oci(uri: str, out_dir: str) -> str:
        """
        Pull an OCI container image (e.g. a modelcar) and stage its /models/
        contents at out_dir. Designed for oci+fetch://; the Go webhook normalizes
        the scheme to oci:// before passing it as the storage URI to this handler.

        - Multi-arch image index -> resolve to the platform manifest matching the
          init container's architecture (linux/<GOARCH>). Without this, modelcars
          built via "docker buildx" (which produce indexes) would pull zero files.
        - Each layer blob is streamed straight from the HTTP response into tarfile's
          streaming reader (with the mode selected from the layer mediaType via
          _LAYER_MEDIA_TYPE_MODES) and extracted directly into out_dir, member by
          member, keeping only entries under models/. This avoids two extra
          full-image-size passes a download-to-tempfile-then-extract-then-move
          approach takes: no compressed blob is ever fully materialized on disk
          before decompression starts, and there is no separate outdir+move step
          (extraction target IS out_dir). Benchmarked on a 140GB modelcar: peak
          transient disk usage drops from ~2x image size to ~1x, and wall-clock
          drops ~74% (removes the "download fully, then extract, then copy again"
          serialization -- download and decompression now overlap).
        - Non-models layer content (base image rootfs, /etc/passwd tweaks, etc.) is
          still downloaded+decompressed (tarfile must stream through the whole
          member list to find matches) but never written to disk.
        - Extraction uses tarfile's filter="data" (requires Python >= 3.11.4,
          satisfied by the storage-initializer image), which also hardens against
          tar-slip/path-traversal -- at least as strict as the manual
          is_within_directory/sanitize_path check the previous implementation used.
        - Auth: oras-py's get_manifest()/get_blob() take no auth param, so
          credentials from the mounted docker config.json are applied via
          client.login() before any manifest/blob fetch (see
          _login_from_docker_config). pull()'s config_path argument is no longer
          used, since this handler no longer calls client.pull(); login() alone
          is sufficient to authenticate subsequent get_manifest()/get_blob() calls.
          The config path is read from the KSERVE_OCI_DOCKER_CONFIG env var set by
          the Go webhook and works regardless of $HOME or $DOCKER_CONFIG (oras-py
          ignores DOCKER_CONFIG); a missing config file falls back to an anonymous
          pull (suitable for public registries).
        - TLS: a mounted custom CA bundle (CA_BUNDLE_VOLUME_MOUNT_POINT) is honored
          for private-registry HTTPS via REQUESTS_CA_BUNDLE. KSERVE_OCI_INSECURE_REGISTRY
          (set by the Go webhook from storageInitializer.ociInsecureRegistry, default
          false/secure) opts out of TLS verification entirely for registries that are
          plain HTTP or use self-signed certs without a distributable CA bundle.
        """
        import oras.client

        if not uri.startswith(_OCI_PREFIX):
            raise RuntimeError(
                "Invalid OCI URI; expected 'oci://<registry>/<repo>[:tag|@digest]', got '%s'"
                % uri
            )
        target = uri[len(_OCI_PREFIX) :]
        if not target:
            raise RuntimeError("OCI image reference cannot be empty in URI: %s" % uri)

        _setup_oci_tls()

        config_path = os.environ.get(
            _OCI_DOCKER_CONFIG_PATH_ENV, _OCI_DOCKER_CONFIG_PATH
        )
        if not os.path.exists(config_path):
            config_path = None

        insecure = _oci_insecure_registry_enabled()
        # oras-py's default token backend 401s against htpasswd HTTP registries.
        # Always-basic breaks Docker Hub / quay.io (bearer-only). Probe /v2/ and
        # match the Www-Authenticate scheme; anonymous pulls stay on token.
        registry = target.split("/", 1)[0]
        auth_backend = (
            _oci_auth_backend_for_registry(registry, insecure)
            if config_path
            else "token"
        )
        client = oras.client.OrasClient(insecure=insecure, auth_backend=auth_backend)
        if config_path:
            _login_from_docker_config(client, target, config_path)

        # Resolve a multi-arch image index to the per-platform image manifest before
        # pulling; oras-py does not select a platform from an index on its own.
        # oras-py get_manifest() has no auth param — pre-establish auth via
        # client.login() for private images.
        manifest = client.get_manifest(target)
        if manifest.get("mediaType") in _OCI_INDEX_MEDIA_TYPES:
            arch = _detect_goarch()
            entry = _pick_platform(
                manifest.get("manifests", []), arch=arch, os_name="linux"
            )
            if entry is None:
                raise RuntimeError(
                    "OCI image index for %s has no manifest for linux/%s" % (uri, arch)
                )
            target = _rewrite_with_digest(target, entry["digest"])
            manifest = client.get_manifest(target)

        os.makedirs(out_dir, exist_ok=True)
        extracted_any = False
        seen_top_level: set = set()
        for layer in manifest.get("layers", []):
            media_type = layer.get("mediaType", "")
            mode = _LAYER_MEDIA_TYPE_MODES.get(media_type)
            if mode is None:
                # Non-tar layers (attestations, image config, and other unknown
                # non-tar blobs) carry nothing for a modelcar's /models/ subtree, so
                # skip them rather than trying to read them as tar archives.
                continue
            digest = layer["digest"]
            with client.get_blob(target, digest, stream=True) as resp:
                resp.raise_for_status()
                stream = resp.raw
                if media_type in _LAYER_ZSTD_MEDIA_TYPES:
                    # stdlib tarfile can't decompress zstd before Python 3.14, so wrap
                    # the raw blob in a zstandard stream decompressor and hand tarfile
                    # the decompressed stream (mode "r|"). Kept streaming -- no temp
                    # file, no full-blob buffering.
                    import zstandard

                    # read_across_frames=True: multi-frame blobs (multithreaded
                    # zstd -T0/-TN, chunked/seekable layouts) must decompress as
                    # one continuous stream. zstandard documents this parameter as
                    # defaulting to False ("decompression is stopped at frame
                    # boundaries"), so pass it explicitly rather than relying on
                    # the current implementation's behavior.
                    stream = zstandard.ZstdDecompressor().stream_reader(
                        resp.raw, read_across_frames=True
                    )
                with tarfile.open(fileobj=stream, mode=mode) as tar:
                    for member in tar:
                        name = member.name.rstrip("/")
                        if not name:
                            continue
                        seen_top_level.add(name.split("/", 1)[0])
                        if name == "models" or not name.startswith(_OCI_MODELS_PREFIX):
                            continue
                        rel = name[len(_OCI_MODELS_PREFIX) :]
                        if not rel:
                            continue
                        member.name = rel
                        tar.extract(member, path=out_dir, filter="data")
                        extracted_any = True

        if not extracted_any:
            raise RuntimeError(
                "OCI image at %s has no /models/ directory; this handler expects a "
                "modelcar layout. Found top-level entries across all layers: %s"
                % (uri, sorted(seen_top_level)[:10])
            )
        return out_dir

    @staticmethod
    def _download_git_repo(uri: str, out_dir: str, commit: Optional[str] = None) -> str:
        """
        Supports authentication via:
        - Username in URL: https://username@host/repo.git
        - Username from GIT_USERNAME environment variable
        - Password from GIT_PASSWORD environment variable (from Kubernetes secret)

        Without ``commit``, the latest commit of the default branch is cloned.
        With ``commit`` (a full 40-character lowercase SHA-1), exactly that
        commit is fetched and checked out. If it can't be fetched, the download
        fails; it never falls back to the latest commit.
        """
        if commit is not None and not (
            isinstance(commit, str) and _GIT_COMMIT_SHA_RE.fullmatch(commit)
        ):
            raise ValueError(
                "Git commit must be a full 40-character lowercase hex SHA, got %r"
                % (commit,)
            )

        from dulwich import porcelain
        from dulwich.client import default_urllib3_manager
        from dulwich.config import StackedConfig, env_config
        from dulwich.errors import GitProtocolError
        from urllib.parse import urlparse, urlunparse

        logger.info("Downloading Git repository %s into %s", uri, out_dir)

        parsed = urlparse(uri)
        username = None
        clean_uri = uri

        # Extract username from URL if present (format: https://username@host/repo.git)
        # Note: If password is in URL (https://user:pass@host/repo.git), it will be ignored
        # as passwords should come from Kubernetes secrets via GIT_PASSWORD env var
        if parsed.username:
            username = parsed.username

            # Reconstruct URI without username/password
            netloc = parsed.hostname
            if parsed.port:
                netloc += f":{parsed.port}"
            clean_parsed = parsed._replace(netloc=netloc)
            clean_uri = urlunparse(clean_parsed)

        if not username:
            username = os.getenv("GIT_USERNAME")

        password = os.getenv("GIT_PASSWORD")

        config = StackedConfig.default()
        environment_config = env_config(os.environ)
        if environment_config is not None:
            config.backends.insert(0, environment_config)
        pool_manager = default_urllib3_manager(
            config,
            pool_manager_cls=_GuardedHTTPPoolManager,
            proxy_manager_cls=_GuardedHTTPProxyManager,
            base_url=clean_uri,
        )

        if commit is not None:
            Storage._fetch_git_commit(
                uri,
                clean_uri,
                out_dir,
                commit,
                config,
                pool_manager,
                username,
                password,
            )
            return out_dir

        try:
            clone_kwargs = {
                "config": config,
                "depth": 1,
                "pool_manager": pool_manager,
            }
            if username:
                clone_kwargs["username"] = username
            if password:
                clone_kwargs["password"] = password

            porcelain.clone(clean_uri, out_dir, **clone_kwargs)
            logger.info("git clone successful")

        except GitProtocolError as e:
            raise_storage_error("Git", uri, e, clean_uri)
        except Exception as e:
            raise_storage_error("Git", uri, e, clean_uri)

        return out_dir

    @staticmethod
    def _fetch_git_commit(
        uri: str,
        clean_uri: str,
        out_dir: str,
        commit: str,
        config,
        pool_manager,
        username: Optional[str],
        password: Optional[str],
    ) -> None:
        """Fetch one commit (depth 1) into out_dir and check it out on a detached HEAD.

        out_dir must be missing or empty, so a failed download never touches
        existing content. All work happens in a staging directory inside out_dir,
        and files are moved into place only after the checkout succeeds. On any
        failure, everything this function created is removed.
        """
        from dulwich.client import (
            HTTPProxyUnauthorized,
            HTTPUnauthorized,
            get_transport_and_path,
        )
        from dulwich.errors import GitProtocolError
        from dulwich.objects import Commit
        from dulwich.refs import HEADREF
        from dulwich.repo import Repo

        if os.path.exists(out_dir) and (
            not os.path.isdir(out_dir) or os.listdir(out_dir)
        ):
            raise ValueError(
                "Output directory %s must be empty to download a pinned Git commit"
                % out_dir
            )

        logger.info("Fetching Git commit %s from %s", commit, clean_uri)
        sha = commit.encode("ascii")
        created_out_dir = not os.path.exists(out_dir)
        staging_dir = None
        moved = []
        repo = None
        try:
            transport_kwargs = {"config": config, "pool_manager": pool_manager}
            if username:
                transport_kwargs["username"] = username
            if password:
                transport_kwargs["password"] = password
            client, path = get_transport_and_path(clean_uri, **transport_kwargs)

            os.makedirs(out_dir, exist_ok=True)
            # Inside out_dir so the final moves are renames on one filesystem.
            staging_dir = tempfile.mkdtemp(prefix=".kserve-git-", dir=out_dir)
            repo = Repo.init(staging_dir)
            try:
                client.fetch(
                    path,
                    repo,
                    determine_wants=lambda refs, depth=None: [sha],
                    depth=1,
                )
            except (HTTPUnauthorized, HTTPProxyUnauthorized):
                raise
            except GitProtocolError as e:
                # Servers report a missing or refused SHA differently: "not our
                # ref", an HTTP error, or just closing the connection.
                raise _GitCommitError(
                    "Git commit %s could not be fetched from %s. The commit may "
                    "not exist, or the server may not allow fetching a commit by "
                    "SHA: %s" % (commit, clean_uri, e)
                ) from e

            if sha not in repo.object_store:
                raise _GitCommitError(
                    "Git commit %s was not returned by %s" % (commit, clean_uri)
                )
            obj = repo[sha]
            if not isinstance(obj, Commit):
                raise _GitCommitError(
                    "Git object %s is a %s, not a commit"
                    % (commit, obj.type_name.decode())
                )

            # Detach HEAD at the commit rather than moving a branch to it.
            del repo.refs[HEADREF]
            repo.refs[HEADREF] = sha
            repo.get_worktree().reset_index(obj.tree)

            if repo.head() != sha:
                raise _GitCommitError(
                    "Git checkout ended at %s instead of commit %s"
                    % (repo.head().decode(), commit)
                )
            repo.close()
            repo = None

            for name in os.listdir(staging_dir):
                os.replace(os.path.join(staging_dir, name), os.path.join(out_dir, name))
                moved.append(name)
            os.rmdir(staging_dir)
            logger.info("Git commit %s checked out", commit)
        except BaseException as e:
            if repo is not None:
                repo.close()
            if created_out_dir:
                shutil.rmtree(out_dir, ignore_errors=True)
            else:
                # out_dir was empty, so only what this call created is in it.
                if staging_dir is not None:
                    shutil.rmtree(staging_dir, ignore_errors=True)
                for name in moved:
                    target = os.path.join(out_dir, name)
                    if os.path.isdir(target) and not os.path.islink(target):
                        shutil.rmtree(target, ignore_errors=True)
                    elif os.path.lexists(target):
                        try:
                            os.remove(target)
                        except OSError:
                            pass
            if isinstance(e, _GitCommitError) or not isinstance(e, Exception):
                raise
            raise_storage_error("Git", uri, e, clean_uri)

    @staticmethod
    def _download_local(
        uri,
        out_dir=None,
        allow_patterns: Optional[List[str]] = None,
        ignore_patterns: Optional[List[str]] = None,
    ) -> str:
        local_path = uri.replace(_LOCAL_PREFIX, "", 1)
        if not os.path.exists(local_path):
            raise RuntimeError("Local path %s does not exist." % (uri))

        if out_dir is None:
            return local_path
        elif not os.path.isdir(out_dir):
            os.makedirs(out_dir, exist_ok=True)

        if os.path.isdir(local_path):
            local_path = os.path.join(local_path, "*")

        file_count = 0
        for src in glob.glob(local_path):
            _, tail = os.path.split(src)
            if not _should_download(tail, allow_patterns, ignore_patterns):
                logger.info("Skipping %s due to file pattern filter", src)
                continue
            dest_path = os.path.join(out_dir, tail)
            logger.info("Linking: %s to %s", src, dest_path)
            if not os.path.exists(dest_path):
                os.symlink(src, dest_path)
            else:
                logger.info("File %s already exist", dest_path)
            file_count += 1
        if file_count == 0:
            raise RuntimeError("Failed to fetch model. No model found in %s." % (uri))
        # Unpack compressed file, supports .tgz, tar.gz and zip file formats.
        if file_count == 1:
            mimetype, _ = mimetypes.guess_type(dest_path)
            if mimetype in ["application/x-tar", "application/zip"]:
                out_dir = Storage._unpack_archive_file(dest_path, mimetype, out_dir)
        return out_dir

    @staticmethod
    def _download_from_uri(uri, out_dir=None) -> str:
        url = urlparse(uri)
        filename = os.path.basename(url.path)
        # Determine if the symbol '?' exists in the path
        if mimetypes.guess_type(url.path)[0] is None and url.query != "":
            mimetype, encoding = mimetypes.guess_type(url.query)
        else:
            mimetype, encoding = mimetypes.guess_type(url.path)
        local_path = os.path.join(out_dir, filename)

        if filename == "":
            raise RuntimeError("No filename contained in URI: %s" % (uri))

        # Get header information from host url
        headers = {}
        host_uri = url.hostname

        headers_json = os.getenv(host_uri + _HEADERS_SUFFIX, "{}")
        headers = json.loads(headers_json)

        try:
            response = _pinned_http_get(
                uri,
                stream=True,
                headers=headers,
                timeout=30,
                allow_redirects=False,
            )

            redirects = 0
            while response.status_code in (301, 302, 303, 307, 308):
                redirects += 1
                if redirects > 10:
                    response.close()
                    raise RuntimeError("Too many redirects while downloading model")
                redirected_uri = urljoin(uri, response.headers["Location"])
                response.close()
                current = urlparse(uri)
                redirected = urlparse(redirected_uri)
                if (current.scheme, current.hostname, current.port) != (
                    redirected.scheme,
                    redirected.hostname,
                    redirected.port,
                ):
                    headers = {
                        name: value
                        for name, value in headers.items()
                        if name.lower() not in _SENSITIVE_REDIRECT_HEADERS
                    }
                uri = redirected_uri
                response = _pinned_http_get(
                    uri,
                    stream=True,
                    headers=headers,
                    timeout=30,
                    allow_redirects=False,
                )
        except (requests.exceptions.ConnectionError, requests.exceptions.Timeout) as e:
            raise_storage_error("HTTP", uri, e, host_uri)

        with response:
            check_http_response(uri, response)
            content_type = response.headers.get("Content-Type", "")
            zip_content_types = (
                "application/x-zip-compressed",
                "application/zip",
                "application/zip-compressed",
            )
            if mimetype == "application/zip" and not content_type.startswith(
                zip_content_types
            ):
                raise RuntimeError(
                    "URI: %s did not respond with any of following 'Content-Type': "
                    % uri
                    + ", ".join(zip_content_types)
                )
            gzip_content_types = ("application/x-gzip", "application/gzip")
            tar_content_types = (
                "application/x-tar",
                "application/x-gtar",
                *gzip_content_types,
            )
            if mimetype == "application/x-tar" and not content_type.startswith(
                tar_content_types
            ):
                raise RuntimeError(
                    "URI: %s did not respond with any of following 'Content-Type': "
                    % uri
                    + ", ".join(tar_content_types)
                )
            if mimetype not in (
                "application/zip",
                "application/x-tar",
            ) and not content_type.startswith("application/octet-stream"):
                media_type = content_type.partition(";")[0].strip().lower()
                if encoding != "gzip" or media_type not in gzip_content_types:
                    expected_types = ("application/octet-stream",)
                    if encoding == "gzip":
                        expected_types += gzip_content_types
                    raise RuntimeError(
                        "URI: %s did not respond with any of following 'Content-Type': "
                        % uri
                        + ", ".join(expected_types)
                    )

            if encoding == "gzip":
                stream = gzip.GzipFile(fileobj=response.raw)
                if mimetype == "application/x-tar":
                    local_path = os.path.join(out_dir, f"{filename}.tar")
                elif Path(filename).suffix == ".gz":
                    # A gzipped single file such as model.joblib.gz is stored
                    # decompressed under its own name, model.joblib.
                    local_path = os.path.join(out_dir, Path(filename).stem)
            else:
                stream = response.raw
            with open(local_path, "wb") as out:
                shutil.copyfileobj(stream, out)

        if mimetype in ["application/x-tar", "application/zip"]:
            out_dir = Storage._unpack_archive_file(local_path, mimetype, out_dir)
        return out_dir

    @staticmethod
    def _unpack_archive_file(file_path, mimetype, target_dir=None) -> str:
        if not target_dir:
            target_dir = os.path.dirname(file_path)

        try:
            logger.info("Unpacking: %s", file_path)
            if mimetype == "application/x-tar":
                with tarfile.open(file_path, "r", encoding="utf-8") as archive:
                    archive.extractall(target_dir, filter="data")
            else:
                with zipfile.ZipFile(file_path, "r") as archive:
                    archive.extractall(target_dir)
        except (tarfile.TarError, zipfile.BadZipfile) as e:
            raise RuntimeError(
                "Failed to unpack archive file. The file format is not valid."
            ) from e
        os.remove(file_path)
        return target_dir
