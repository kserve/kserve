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

"""Tests for pinning a Git model source to a commit SHA (kserve/kserve#6755)."""

import os
import threading
import unittest.mock as mock

import pytest
from dulwich.objects import Blob, Commit, Tree
from dulwich.repo import Repo
from dulwich.server import DictBackend
from dulwich.web import (
    WSGIRequestHandlerLogger,
    WSGIServerLogger,
    make_server,
    make_wsgi_chain,
)

from kserve_storage import Storage

STORAGE_MODULE = "kserve_storage.kserve_storage"
URI = "https://github.com/user/repo.git"
SHA = "0123456789abcdef0123456789abcdef01234567"


def _commit(repo, content, parents):
    """Add a commit with a single file to the repo without touching git config."""
    blob = Blob.from_string(content)
    tree = Tree()
    tree.add(b"model.txt", 0o100644, blob.id)
    commit = Commit()
    commit.tree = tree.id
    commit.parents = parents
    commit.author = commit.committer = b"test <test@example.com>"
    commit.author_time = commit.commit_time = 1700000000
    commit.author_timezone = commit.commit_timezone = 0
    commit.message = content
    for obj in (blob, tree, commit):
        repo.object_store.add_object(obj)
    return commit.id


@pytest.fixture
def git_server(tmp_path):
    """Serve a repo over smart HTTP with three commits on master.

    The oldest commit is also the tip of a second branch, so it can be fetched
    while it is not what a default clone would check out. The dulwich server
    only serves advertised commits, so any other SHA acts as a server that
    refuses to fetch by SHA.
    """
    src = Repo.init(str(tmp_path / "src"), mkdir=True)
    shas = []
    for content in (b"v1", b"v2", b"v3"):
        shas.append(_commit(src, content, shas[-1:]))
    src.refs[b"refs/heads/master"] = shas[-1]
    src.refs[b"refs/heads/v1"] = shas[0]

    app = make_wsgi_chain(DictBackend({"/repo.git": src}))
    server = make_server(
        "127.0.0.1",
        0,
        app,
        handler_class=WSGIRequestHandlerLogger,
        server_class=WSGIServerLogger,
    )
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    # The SSRF guard blocks loopback addresses; this test server is trusted.
    with mock.patch(f"{STORAGE_MODULE}._assert_http_storage_uri_allowed"):
        yield (
            f"http://127.0.0.1:{server.server_port}/repo.git",
            [sha.decode() for sha in shas],
        )
    server.shutdown()
    server.server_close()
    src.close()


def _read_model(out_dir):
    with open(os.path.join(out_dir, "model.txt"), "rb") as f:
        return f.read()


# --- End-to-end against a real Git HTTP server ---


def test_pinned_commit_checks_out_requested_commit(git_server, tmp_path):
    url, shas = git_server
    out_dir = str(tmp_path / "model")

    result = Storage._download_git_repo(url, out_dir, commit=shas[0])

    assert result == out_dir
    assert _read_model(out_dir) == b"v1"
    with Repo(out_dir) as repo:
        assert repo.head() == shas[0].encode()
        # Shallow: only the requested commit, not the newer ones.
        assert shas[2].encode() not in repo.object_store


def test_pinned_commit_into_existing_empty_dir(git_server, tmp_path):
    url, shas = git_server
    out_dir = tmp_path / "model"
    out_dir.mkdir()

    Storage._download_git_repo(url, str(out_dir), commit=shas[0])

    assert _read_model(str(out_dir)) == b"v1"


def test_unpinned_download_still_gets_default_branch(git_server, tmp_path):
    url, _ = git_server
    out_dir = str(tmp_path / "model")

    Storage._download_git_repo(url, out_dir)

    assert _read_model(out_dir) == b"v3"


@pytest.mark.parametrize("create_out_dir", [False, True])
def test_unknown_commit_fails_without_falling_back(
    git_server, tmp_path, create_out_dir
):
    url, _ = git_server
    out_dir = tmp_path / "model"
    if create_out_dir:
        out_dir.mkdir()
    missing = "f" * 40

    with pytest.raises(RuntimeError, match=missing):
        Storage._download_git_repo(url, str(out_dir), commit=missing)

    # Nothing is left behind: no partial repo and no latest-commit files.
    if create_out_dir:
        assert os.listdir(out_dir) == []
    else:
        assert not out_dir.exists()


# --- Commit validation (no network) ---


@pytest.mark.parametrize(
    "commit",
    [
        "",
        "abc1234",  # short SHA
        SHA[:-1],  # 39 characters
        SHA + "0",  # 41 characters
        SHA.upper(),
        SHA + "\n",
        " " + SHA,
        "main",
        "refs/heads/main",
        "v1.0.0",
        "g" * 40,
        "a" * 64,  # SHA-256 object IDs are not supported yet
    ],
)
@mock.patch("dulwich.client.get_transport_and_path")
@mock.patch("dulwich.porcelain.clone")
def test_invalid_commit_rejected_before_network(
    mock_clone, mock_transport, commit, tmp_path
):
    out_dir = tmp_path / "model"

    with pytest.raises(ValueError, match="40-character"):
        Storage._download_git_repo(URI, str(out_dir), commit=commit)

    mock_clone.assert_not_called()
    mock_transport.assert_not_called()
    assert not out_dir.exists()


@pytest.mark.parametrize("commit", [123, b"0" * 40])
def test_non_string_commit_rejected(commit, tmp_path):
    with pytest.raises(ValueError, match="40-character"):
        Storage._download_git_repo(URI, str(tmp_path / "model"), commit=commit)


# --- Behaviour with mocked dulwich ---


@mock.patch("dulwich.client.get_transport_and_path")
@mock.patch("dulwich.porcelain.clone")
def test_unpinned_download_does_not_use_pinned_path(
    mock_clone, mock_transport, tmp_path
):
    out_dir = str(tmp_path / "model")

    Storage._download_git_repo(URI, out_dir)

    mock_clone.assert_called_once()
    assert mock_clone.call_args.kwargs["depth"] == 1
    mock_transport.assert_not_called()


@pytest.mark.parametrize(
    "uri,env,expected_username,expected_password",
    [
        (URI, {}, None, None),
        ("https://alice@github.com/user/repo.git", {}, "alice", None),
        (URI, {"GIT_USERNAME": "bob", "GIT_PASSWORD": "secret"}, "bob", "secret"),
        (
            "https://alice@github.com/user/repo.git",
            {"GIT_PASSWORD": "secret"},
            "alice",
            "secret",
        ),
    ],
)
@mock.patch("dulwich.client.get_transport_and_path")
def test_pinned_download_passes_credentials_and_clean_uri(
    mock_transport, uri, env, expected_username, expected_password, tmp_path
):
    client = mock.MagicMock()
    mock_transport.return_value = (client, "/user/repo.git")
    client.fetch.side_effect = RuntimeError("stop after transport setup")

    with mock.patch.dict(os.environ, env):
        with pytest.raises(RuntimeError):
            Storage._download_git_repo(uri, str(tmp_path / "model"), commit=SHA)

    args, kwargs = mock_transport.call_args
    assert args[0] == URI  # username stripped from the URL
    assert kwargs.get("username") == expected_username
    assert kwargs.get("password") == expected_password
    # Redirects and requests still go through the SSRF-guarded pool manager.
    with pytest.raises(RuntimeError, match="blocked host or IP"):
        kwargs["pool_manager"].urlopen("GET", "http://169.254.169.254/latest/meta-data")


@mock.patch("dulwich.client.get_transport_and_path")
def test_pinned_download_requests_only_the_commit(mock_transport, tmp_path):
    client = mock.MagicMock()
    mock_transport.return_value = (client, "/user/repo.git")
    client.fetch.side_effect = RuntimeError("stop after fetch")

    with pytest.raises(RuntimeError):
        Storage._download_git_repo(URI, str(tmp_path / "model"), commit=SHA)

    _, kwargs = client.fetch.call_args
    assert kwargs["depth"] == 1
    wants = kwargs["determine_wants"]({b"HEAD": b"1" * 40}, depth=1)
    assert wants == [SHA.encode()]


@mock.patch("dulwich.client.get_transport_and_path")
def test_pinned_download_auth_error_is_reported_as_auth(mock_transport, tmp_path):
    from dulwich.client import HTTPUnauthorized

    client = mock.MagicMock()
    mock_transport.return_value = (client, "/user/repo.git")
    client.fetch.side_effect = HTTPUnauthorized(None, URI)

    with pytest.raises(RuntimeError, match="(?i)authentication"):
        Storage._download_git_repo(URI, str(tmp_path / "model"), commit=SHA)


@mock.patch("dulwich.client.get_transport_and_path")
def test_pinned_download_rejects_non_commit_object(mock_transport, tmp_path):
    """A SHA that names a tree or blob must not be checked out as a model."""
    blob = Blob.from_string(b"not a commit")
    client = mock.MagicMock()
    mock_transport.return_value = (client, "/user/repo.git")

    def fetch(path, target, **kwargs):
        target.object_store.add_object(blob)

    client.fetch.side_effect = fetch
    out_dir = tmp_path / "model"

    with pytest.raises(RuntimeError, match="not a commit"):
        Storage._download_git_repo(URI, str(out_dir), commit=blob.id.decode())

    assert not out_dir.exists()


# --- Cleanup never touches existing content ---


def test_pinned_download_refuses_existing_repo_and_keeps_it(git_server, tmp_path):
    url, shas = git_server
    out_dir = str(tmp_path / "model")
    Storage._download_git_repo(url, out_dir)  # existing unpinned clone
    before = sorted(os.listdir(out_dir))

    with pytest.raises(ValueError, match="empty"):
        Storage._download_git_repo(url, out_dir, commit="f" * 40)

    assert sorted(os.listdir(out_dir)) == before
    assert _read_model(out_dir) == b"v3"
    with Repo(out_dir) as repo:
        assert repo.head() == shas[2].encode()


@mock.patch("dulwich.client.get_transport_and_path")
def test_pinned_download_refuses_non_empty_dir_before_network(mock_transport, tmp_path):
    out_dir = tmp_path / "model"
    out_dir.mkdir()
    (out_dir / "keep.txt").write_text("keep")

    with pytest.raises(ValueError, match="empty"):
        Storage._download_git_repo(URI, str(out_dir), commit=SHA)

    mock_transport.assert_not_called()
    assert os.listdir(out_dir) == ["keep.txt"]


@pytest.mark.parametrize("create_out_dir", [False, True])
def test_checkout_failure_after_writing_files_leaves_nothing(
    git_server, tmp_path, create_out_dir
):
    from dulwich.worktree import WorkTree

    url, shas = git_server
    out_dir = tmp_path / "model"
    if create_out_dir:
        out_dir.mkdir()
    real_reset_index = WorkTree.reset_index

    def reset_index_then_fail(self, *args, **kwargs):
        real_reset_index(self, *args, **kwargs)  # files are written
        raise OSError(28, "No space left on device")

    with mock.patch.object(WorkTree, "reset_index", reset_index_then_fail):
        with pytest.raises(RuntimeError):
            Storage._download_git_repo(url, str(out_dir), commit=shas[0])

    if create_out_dir:
        assert os.listdir(out_dir) == []
    else:
        assert not out_dir.exists()


def test_pinned_download_leaves_no_staging_dir(git_server, tmp_path):
    url, shas = git_server
    out_dir = str(tmp_path / "model")

    Storage._download_git_repo(url, out_dir, commit=shas[0])

    assert sorted(os.listdir(out_dir)) == [".git", "model.txt"]
