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

import os
import sys
import types
import unittest.mock as mock

import pytest

from kserve_storage import Storage

STORAGE_MODULE = "kserve_storage.kserve_storage"


class FakeHdfsError(Exception):
    pass


class FakeHdfsClient:
    """A WebHDFS client that behaves like hdfscli for the shapes we rely on.

    ``list`` returns directory names with a trailing slash, as hdfscli does,
    and ``download`` refuses a directory path the way the real client does.
    """

    def __init__(self, tree, *args, **kwargs):
        # tree maps a directory path to the list of entries under it, and a
        # file path to its bytes.
        self.tree = tree
        self.downloads = []

    def _file_bytes(self, path):
        parent, _, name = path.rstrip("/").rpartition("/")
        entries = self.tree.get(parent, {})
        value = entries.get(name)
        if isinstance(value, bytes):
            return value
        return None

    def status(self, path):
        if path in self.tree and isinstance(self.tree[path], dict):
            return {"type": "DIRECTORY"}
        if self._file_bytes(path) is not None:
            return {"type": "FILE"}
        raise FakeHdfsError("path does not exist: %s" % path)

    def list(self, path):
        return list(self.tree.get(path, {}).keys())

    def walk(self, path, depth=1, status=False):
        stack = [path]
        while stack:
            current = stack.pop()
            entries = self.tree.get(current, {})
            dirs = [name for name in entries if name.endswith("/")]
            files = [name for name in entries if not name.endswith("/")]
            yield (current, dirs, files)
            for name in dirs:
                stack.append(current.rstrip("/") + "/" + name.rstrip("/"))

    def download(self, hdfs_path, local_path, n_threads=1, **kwargs):
        payload = self._file_bytes(hdfs_path)
        if payload is None:
            raise FakeHdfsError("cannot download a directory: %s" % hdfs_path)
        self.downloads.append(hdfs_path)
        target = local_path
        if os.path.isdir(local_path):
            target = os.path.join(local_path, hdfs_path.rstrip("/").rsplit("/", 1)[-1])
        os.makedirs(os.path.dirname(target), exist_ok=True) if os.path.dirname(
            target
        ) else None
        with open(target, "wb") as handle:
            handle.write(payload)


@pytest.fixture
def hdfs_modules():
    """Install a fake hdfscli so the storage module can import it."""
    fake_hdfs = types.ModuleType("hdfs")
    fake_ext = types.ModuleType("hdfs.ext")
    fake_kerberos = types.ModuleType("hdfs.ext.kerberos")
    fake_util = types.ModuleType("hdfs.util")
    fake_kerberos.Client = FakeHdfsClient
    fake_kerberos.KerberosClient = FakeHdfsClient
    fake_util.HdfsError = FakeHdfsError
    fake_hdfs.ext = fake_ext
    fake_ext.kerberos = fake_kerberos
    fake_hdfs.util = fake_util

    fake_krbcontext = types.ModuleType("krbcontext")
    fake_krb_context = types.ModuleType("krbcontext.context")
    fake_krb_context.krbContext = lambda **kwargs: None
    fake_krbcontext.context = fake_krb_context

    names = (
        "hdfs",
        "hdfs.ext",
        "hdfs.ext.kerberos",
        "hdfs.util",
        "krbcontext",
        "krbcontext.context",
    )
    saved = {name: sys.modules.get(name) for name in names}
    sys.modules.update(
        {
            "hdfs": fake_hdfs,
            "hdfs.ext": fake_ext,
            "hdfs.ext.kerberos": fake_kerberos,
            "hdfs.util": fake_util,
            "krbcontext": fake_krbcontext,
            "krbcontext.context": fake_krb_context,
        }
    )
    try:
        yield fake_kerberos
    finally:
        for name, module in saved.items():
            if module is None:
                sys.modules.pop(name, None)
            else:
                sys.modules[name] = module


HDFS_CONFIG = {
    "HDFS_NAMENODE": "http://namenode:9870",
    "USER_PROXY": None,
    "HDFS_ROOTPATH": "/",
    "TLS_CERT": None,
    "TLS_KEY": None,
    "TLS_CA": None,
    "TLS_SKIP_VERIFY": "false",
    "HEADERS": None,
    "N_THREADS": "2",
    "KERBEROS_PRINCIPAL": None,
    "KERBEROS_KEYTAB": None,
}


def test_hdfs_directory_downloads_nested_model_files(hdfs_modules, tmp_path):
    """A model directory holds a version subdirectory, and it must come down.

    ``client.list`` returns directory entries with a trailing slash, as
    hdfscli does. Handing one to ``client.download`` raises, which used to fail
    the whole download even though every model file sat beside it. The listing
    is also flat, so the files inside the version directory were never fetched
    at all.
    """
    tree = {
        "models/ensemble": {"1/": {}, "config.pbtxt": b"name: ensemble"},
        "models/ensemble/1": {"model.onnx": b"onnx-bytes"},
    }

    def fake_client(*args, **kwargs):
        return FakeHdfsClient(tree)

    hdfs_modules.Client = fake_client
    hdfs_modules.KerberosClient = fake_client

    with mock.patch.object(
        Storage, "_load_hdfs_configuration", return_value=dict(HDFS_CONFIG)
    ):
        out_dir = Storage._download_hdfs("hdfs://models/ensemble", str(tmp_path))

    assert (tmp_path / "config.pbtxt").read_bytes() == b"name: ensemble"
    assert (tmp_path / "1" / "model.onnx").read_bytes() == b"onnx-bytes"
    assert out_dir == str(tmp_path)


def test_hdfs_allow_patterns_match_the_relative_path(hdfs_modules, tmp_path):
    """Filters apply to the path under the prefix, not to the leaf name.

    A nested file keeps its directory when it is downloaded, so the pattern
    has to be matched against the same relative path that lands on disk;
    matching only the entry name would make ``*.onnx`` miss a nested model
    and make ``*/model.onnx`` unmatchable.
    """
    tree = {
        "models/ensemble": {"1/": {}, "config.pbtxt": b"name: ensemble"},
        "models/ensemble/1": {"model.onnx": b"onnx-bytes"},
    }

    def fake_client(*args, **kwargs):
        return FakeHdfsClient(tree)

    hdfs_modules.Client = fake_client
    hdfs_modules.KerberosClient = fake_client

    with mock.patch.object(
        Storage, "_load_hdfs_configuration", return_value=dict(HDFS_CONFIG)
    ):
        Storage._download_hdfs(
            "hdfs://models/ensemble", str(tmp_path), allow_patterns=["1/*.onnx"]
        )

    assert (tmp_path / "1" / "model.onnx").read_bytes() == b"onnx-bytes"
    assert not (tmp_path / "config.pbtxt").exists()
