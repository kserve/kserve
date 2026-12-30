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

"""Run inside the bumped image. Python's argparse canary never reaches vllm-rs."""

import importlib.metadata
import importlib.util
import json
from pathlib import Path
import re
import subprocess
import sys


def candidates(launches):
    # The controller supplies these through $@ or environment variables.
    flags = {
        "--otlp-traces-endpoint": "http://collector:4317",
        "--collect-detailed-traces": "all",
        "--enable-lora": None,
        "--max-lora-rank": "16",
        "--max-loras": "2",
        "--max-cpu-loras": "4",
        "--lora-modules": "adapter=/mnt/adapter",
        "--kv-transfer-config": '{"kv_connector":"NixlConnector","kv_role":"kv_both"}',
        "--load-format": "modelexpress",
        "--revision": "main",
    }
    for launch in launches:
        args = launch.split("\x1f")
        for i, arg in enumerate(args):
            if arg == "--":
                break
            if not arg.startswith("--"):
                continue
            name, sep, value = arg.partition("=")
            if not sep:
                value = None
                if i + 1 < len(args) and not args[i + 1].startswith("--"):
                    value = args[i + 1]
            flags.setdefault(name.replace("_", "-"), value)
    return flags


def release(version):
    # The preset's sort -V gate includes 0.36.0rc1 and CPU/dev builds of 0.36.0.
    match = re.match(r"^\d+\.\d+(?:\.\d+)?", version)
    return tuple(map(int, match[0].split("."))) if match else ()


def probe(binary, flag, value, withheld):
    cmd = [binary, "serve", "/nonexistent", flag]
    if value is not None:
        cmd.append(value)

    # clap checks values in order. Even --headless stops before engine startup.
    # For withheld options, require a model lookup to prove new support.
    stop = "--port" if flag == "--max-log-len" else "--max-log-len"
    if not withheld:
        cmd.extend([stop, "kserve-probe"])
    result = subprocess.run(
        cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=5
    )
    for line in result.stdout.splitlines():
        if result.returncode == 2 and line.startswith("error: invalid value "):
            if (
                f"for '{flag} " in line
                and "not implemented in Rust frontend yet" in line
            ):
                return "refused"
            # Older versions refuse the sentinel itself instead of parsing its value.
            if not withheld and line.startswith(
                f"error: invalid value 'kserve-probe' for '{stop} "
            ):
                return "accepted"
        if withheld and "failed to fetch model '/nonexistent'" in line:
            return "accepted"

    reason = next((line for line in result.stdout.splitlines() if "error:" in line), "")
    raise ValueError(f"exit {result.returncode} {reason[:160]}")


def main():
    spec = importlib.util.find_spec("vllm")
    binary = Path(spec.origin).with_name("vllm-rs") if spec else None
    if not binary or not binary.exists():
        print("SKIPPED no vllm-rs in this image")
        return

    version = importlib.metadata.version("vllm")
    # The static scan sees both sides of the access-log version gate.
    inactive = (
        "--disable-uvicorn-access-log"
        if release(version) >= (0, 16, 0)
        else "--disable-access-log-for-endpoints"
    )
    supported_since = json.loads(sys.argv[1])
    flags = candidates(sys.argv[2:])
    for flag, value in flags.items():
        since = supported_since.get(flag)
        withheld = flag in supported_since and (
            not since or release(version) < release(since)
        )
        try:
            verdict = probe(binary, flag, value, withheld)
        except (OSError, ValueError, subprocess.TimeoutExpired) as exc:
            print(f"UNVERIFIED vllm-rs {flag}: {exc}", flush=True)
            continue
        if flag in ("--root-path", inactive):
            # The router already rewrites the prefix, regardless of Rust support.
            continue
        if withheld and verdict == "accepted":
            print(f"FAIL vllm-rs accepts {flag} but KServe drops it", flush=True)
        elif not withheld and verdict == "refused":
            print(f"FAIL vllm-rs refuses {flag} but KServe passes it", flush=True)
    print(f"DONE vllm-rs (vLLM {version}): probed {len(flags)} flags")


main()
