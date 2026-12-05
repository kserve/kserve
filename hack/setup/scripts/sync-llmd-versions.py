#!/usr/bin/env python3

"""Stamp LLMD_VERSION onto llm-d component image tags.

Since llm-d v1.0.0 the components that ship on the unified release share one
version. kserve-deps.env LLMD_VERSION is that pin. This rewrites the tags in
configuration templates and samples so a bump cannot leave them behind.

Charts and quick-install scripts are generated from those templates, so they
pick the new tags up on the next `make generate-chart-manifests` and
`make generate-quick-install-scripts`. `make sync-deps` runs this after it
refreshes kserve-deps.env.

Not rewritten, on purpose:

- llm-d-cuda and llm-d-rocm. llm-d deprecated those images and there is no
  v1.0.0 tag (https://github.com/kserve/kserve/issues/6731).
- llm-d-latency-predictor-training-server and
  llm-d-latency-predictor-prediction-server. KServe removed that feature
  (https://github.com/kserve/kserve/pull/6201). No current template or sample
  references them.
- llm-d-inference-sim-dev and any tag that is not vX.Y.Z, including digests.
  Those pins are a specific build, not the release line.
- install/ snapshots of already-cut releases.
- Go tests that embed an older router to exercise a migration. A tag change
  there would erase the case the test exists for.
"""

import importlib.util
import re
import sys
from pathlib import Path

# Container repositories that publish on the unified llm-d release.
ALIGNED_REPOS = frozenset(
    {
        "ghcr.io/llm-d/llm-d-router-endpoint-picker",
        "ghcr.io/llm-d/llm-d-router-disagg-sidecar",
        "ghcr.io/llm-d/llm-d-router-coordinator",
        "ghcr.io/llm-d/llm-d-inference-sim",
        "ghcr.io/llm-d/llm-d-cpu",
        "ghcr.io/llm-d/llm-d-xpu",
    }
)

# Source trees whose image tags are the current release, not a frozen snapshot
# and not a test of an older router.
SCAN_DIRS = (
    "config/llmisvcconfig",
    "docs/samples",
)

# The controller gates router migrations on this annotation, not on the image
# tag. It has to move with the endpoint-picker image in the same file.
SCHEDULER_CONFIG = Path("config/llmisvcconfig/config-llm-scheduler.yaml")

TEXT_SUFFIXES = {".yaml", ".yml"}
# The tail must not continue the tag. A bare `(?!@)` still matches v1.0.0-rc.1,
# and it matches the first digits of v0.10.12@sha256, rewriting a pinned build.
RELEASE_TAG = re.compile(
    r"(?P<repo>ghcr\.io/llm-d/llm-d-[A-Za-z0-9-]+)"
    r":v(?P<ver>\d+\.\d+\.\d+)(?![0-9A-Za-z@._+-])"
)
VERSION_ANNOTATION = re.compile(r'("app\.kubernetes\.io/version":\s*")([^"]+)(")')
LLMD_VERSION = re.compile(r"^v\d+\.\d+\.\d+$")


def _versions_module():
    path = Path(__file__).with_name("generate-versions-from-gomod.py")
    spec = importlib.util.spec_from_file_location("generate_versions", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def validate_llmd_version(version):
    if not LLMD_VERSION.fullmatch(version):
        raise ValueError(
            f"LLMD_VERSION must look like v1.2.3, got {version!r}. "
            "Pre-release tags are not stamped onto the unified component images."
        )
    return version


def rewrite_image_tags(text, version):
    """Replace aligned llm-d release tags. Other images are returned unchanged."""

    def replace(match):
        if match.group("repo") not in ALIGNED_REPOS:
            return match.group(0)
        return f"{match.group('repo')}:{version}"

    return RELEASE_TAG.sub(replace, text)


def rewrite_scheduler_annotation(text, version):
    """Keep the scheduler version annotation equal to the image tag, without v."""
    bare = version[1:]
    found = list(VERSION_ANNOTATION.finditer(text))
    if len(found) != 1:
        raise ValueError(
            f"{SCHEDULER_CONFIG} must contain exactly one "
            "app.kubernetes.io/version annotation, "
            f"found {len(found)}"
        )
    return VERSION_ANNOTATION.sub(rf"\g<1>{bare}\3", text, count=1)


def _iter_sources(root):
    for rel in SCAN_DIRS:
        base = root / rel
        if not base.is_dir():
            continue
        for path in base.rglob("*"):
            if path.is_file() and path.suffix in TEXT_SUFFIXES:
                yield path


def sync(root, version):
    """Rewrite tags under root. Returns the paths whose contents changed."""
    version = validate_llmd_version(version)
    changed = []
    for path in sorted(_iter_sources(root)):
        original = path.read_text()
        updated = rewrite_image_tags(original, version)
        if path == root / SCHEDULER_CONFIG:
            updated = rewrite_scheduler_annotation(updated, version)
        if updated != original:
            path.write_text(updated)
            changed.append(path)
    return changed


def main():
    repo_root = Path(__file__).resolve().parent.parent.parent.parent
    env_file = repo_root / "kserve-deps.env"
    versions = _versions_module()
    try:
        version = validate_llmd_version(
            versions.resolve_llmd_version(versions.parse_existing_versions(env_file))
        )
    except ValueError as exc:
        print(f"sync-llmd: {exc}", file=sys.stderr)
        return 1

    try:
        changed = sync(repo_root, version)
    except ValueError as exc:
        print(f"sync-llmd: {exc}", file=sys.stderr)
        return 1

    if changed:
        for path in changed:
            print(f"sync-llmd: updated {path.relative_to(repo_root)}")
    else:
        print(f"sync-llmd: llm-d images already at {version}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
