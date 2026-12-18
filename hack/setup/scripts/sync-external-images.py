#!/usr/bin/env python3
"""Sync external ServingRuntime image versions from kserve-deps.env.

The canonical tags live in the manual section of kserve-deps.env. This script
writes them into:

- config/runtimes/kustomization.yaml (newName / newTag)
- charts/kserve-runtime-configs/values.yaml (image / tag)

KServe's own runtime images are out of scope and stay :latest in source.
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path

PROJECT_ROOT = Path(__file__).resolve().parents[3]
DEPS_FILE = PROJECT_ROOT / "kserve-deps.env"
KUSTOMIZATION = PROJECT_ROOT / "config" / "runtimes" / "kustomization.yaml"
CHART_VALUES = PROJECT_ROOT / "charts" / "kserve-runtime-configs" / "values.yaml"

# env prefix -> (kustomize images[].name, helm servingruntime key)
RUNTIMES = {
    "VLLM": ("vllmserver", "vllmserver"),
    "MLSERVER": ("mlserver", "mlserver"),
    "TENSORFLOW_SERVING": ("tensorflow-serving", "tensorflow"),
    "TRITONSERVER": ("kserve-tritonserver", "tritonserver"),
    "TORCHSERVE": ("kserve-torchserve", "torchserve"),
}


def parse_deps(path: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    for raw in path.read_text().splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if "=" not in line:
            continue
        key, val = line.split("=", 1)
        values[key.strip()] = val.strip()
    return values


def runtime_images(deps: dict[str, str]) -> dict[str, tuple[str, str]]:
    images = {}
    missing = []
    for prefix, _names in RUNTIMES.items():
        image = deps.get(f"{prefix}_IMAGE")
        tag = deps.get(f"{prefix}_TAG")
        if not image or tag is None or tag == "":
            missing.append(prefix)
            continue
        images[prefix] = (image, tag)
    if missing:
        raise SystemExit(
            "Missing {}_IMAGE / {}_TAG in {}: {}".format(
                "{prefix}",
                "{prefix}",
                DEPS_FILE,
                ", ".join(missing),
            ).replace("{prefix}_IMAGE / {prefix}_TAG", "IMAGE/TAG")
        )
    return images


_KUSTOMIZE_ENTRY = re.compile(
    r"(^- name: {name}\n  newName: )[^\n]+(\n  newTag: )[^\n]+",
    re.MULTILINE,
)


def sync_kustomization(text: str, images: dict[str, tuple[str, str]]) -> str:
    updated = text
    for prefix, (kustomize_name, _helm) in RUNTIMES.items():
        image, tag = images[prefix]
        pattern = re.compile(
            rf"(^- name: {re.escape(kustomize_name)}\n  newName: )[^\n]+(\n  newTag: )[^\n]+",
            re.MULTILINE,
        )
        new_text, n = pattern.subn(rf"\g<1>{image}\g<2>{tag}", updated, count=1)
        if n != 1:
            raise SystemExit(
                f"Expected one kustomize image entry named {kustomize_name} in {KUSTOMIZATION}"
            )
        updated = new_text
    return updated


_HELM_ENTRY = re.compile(
    r"(    {key}:\n(?:      .*\n)*?      image: )[^\n]+(\n      tag: )[^\n]+",
)


def sync_chart_values(text: str, images: dict[str, tuple[str, str]]) -> str:
    updated = text
    for prefix, (_kustomize_name, helm_key) in RUNTIMES.items():
        image, tag = images[prefix]
        pattern = re.compile(
            rf"(    {re.escape(helm_key)}:\n(?:      .*\n)*?      image: )[^\n]+(\n      tag: )[^\n]+",
        )
        new_text, n = pattern.subn(rf"\g<1>{image}\g<2>{tag}", updated, count=1)
        if n != 1:
            raise SystemExit(
                f"Expected one Helm servingruntime.{helm_key} image/tag pair in {CHART_VALUES}"
            )
        updated = new_text
    return updated


def current_external_image_state() -> tuple[str, str, dict[str, tuple[str, str]]]:
    deps = parse_deps(DEPS_FILE)
    images = runtime_images(deps)
    return KUSTOMIZATION.read_text(), CHART_VALUES.read_text(), images


def apply() -> list[Path]:
    kustomize_text, values_text, images = current_external_image_state()
    written: list[Path] = []
    new_kustomize = sync_kustomization(kustomize_text, images)
    if new_kustomize != kustomize_text:
        KUSTOMIZATION.write_text(new_kustomize)
        written.append(KUSTOMIZATION)
    new_values = sync_chart_values(values_text, images)
    if new_values != values_text:
        CHART_VALUES.write_text(new_values)
        written.append(CHART_VALUES)
    return written


def verify() -> int:
    kustomize_text, values_text, images = current_external_image_state()
    wanted_k = sync_kustomization(kustomize_text, images)
    wanted_v = sync_chart_values(values_text, images)
    dirty = []
    if wanted_k != kustomize_text:
        dirty.append(str(KUSTOMIZATION.relative_to(PROJECT_ROOT)))
    if wanted_v != values_text:
        dirty.append(str(CHART_VALUES.relative_to(PROJECT_ROOT)))
    if dirty:
        print(
            "External ServingRuntime image versions are out of sync with kserve-deps.env:\n  - "
            + "\n  - ".join(dirty)
            + "\nRun 'make sync-external-images' (or 'make precommit') and commit the result.",
            file=sys.stderr,
        )
        return 1
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--check",
        action="store_true",
        help="exit 1 when destination files disagree with kserve-deps.env (do not write)",
    )
    args = parser.parse_args()
    if args.check:
        return verify()
    written = apply()
    rel = [str(path.relative_to(PROJECT_ROOT)) for path in written]
    if rel:
        print("Synced external image versions into " + ", ".join(rel))
    else:
        print("External image versions already in sync")
    return 0


if __name__ == "__main__":
    sys.exit(main())
