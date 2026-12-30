# Copyright 2025 The KServe Authors.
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

import copy
import hashlib
import json
import os
import re
import time
from collections import Counter

import pytest
from ..common.utils import project_root
from ..common.gw_api import (
    create_or_update_gateway,
    create_or_update_route,
)
from kserve import KServeClient, constants, V1alpha1LLMInferenceService
from kubernetes import client, config
from typing import Dict, List, Optional, Tuple

from .logging import logger

KSERVE_PLURAL_LLMINFERENCESERVICECONFIG = "llminferenceserviceconfigs"
# Scheduler config constants
SCHEDULER_CONFIGMAP_NAME = "scheduler-config-e2e"
SCHEDULER_CONFIGMAP_KEY = "epp"

OPT_125M_MODEL_URI = os.environ.get("OPT_125M_MODEL_URI", "hf://facebook/opt-125m")
OPT_125M_OCI_MODEL_URI = os.environ.get(
    "OPT_125M_OCI_MODEL_URI",
    f"oci://kserve/opt-125m-modelcar:{os.environ.get('TAG', 'latest')}",
)
VLLM_CPU_IMAGE = os.environ.get("VLLM_CPU_IMAGE", "vllm/vllm-openai-cpu:v0.31.0")
VLLM_NIXL_CPU_IMAGE = os.environ.get("VLLM_NIXL_CPU_IMAGE", "vllm/vllm-openai-cpu-nixl:0.10.1")

# Prometheus server address used by direct-KEDA `prometheus` triggers.
PROMETHEUS_SERVER_ADDRESS = os.environ.get(
    "PROMETHEUS_SERVER_ADDRESS",
    "https://prometheus-kube-prometheus-prometheus.monitoring:9090",
)

# Whole-service request-rate signal from the EPP scheduler's /metrics (port
# 9090), namespace-filtered. Sums successes and errors because requests to a
# scaled-to-zero deployment (no ready endpoints) only increment the error
# counter, and `or vector(0)` keeps each side from going empty when idle.
EPP_REQUEST_RATE_QUERY = (
    "(sum(rate(llm_d_epp_request_total"
    '{namespace="{{ .ObjectMeta.Namespace }}"}[1m])) or vector(0))'
    " + "
    "(sum(rate(llm_d_epp_request_error_total"
    '{namespace="{{ .ObjectMeta.Namespace }}"}[1m])) or vector(0))'
)


def _epp_prometheus_trigger(threshold):
    """Build a KEDA `prometheus` trigger against the EPP request-rate counter."""
    return {
        "type": "prometheus",
        "name": "epp-request-rate",
        "metadata": {
            "serverAddress": PROMETHEUS_SERVER_ADDRESS,
            "query": EPP_REQUEST_RATE_QUERY,
            "threshold": threshold,
            "unsafeSsl": "true",
        },
    }


def _vllm_running_requests_trigger(pod_prefix_template, threshold):
    """Build a KEDA `prometheus` trigger against per-pod vllm:num_requests_running.

    pod_prefix_template is a Go text/template expression resolving to the
    prefill or main/decode Deployment name, e.g.
    "{{ ChildName .ObjectMeta.Name `-kserve-prefill` }}". The regex anchors on
    exactly two dash-separated suffix segments (replicaset hash + pod suffix)
    so main/decode pods don't match prefill's extra "-prefill-" segment.
    """
    query = (
        "avg(vllm:num_requests_running{"
        'namespace="{{ .ObjectMeta.Namespace }}",'
        'pod=~"^' + pod_prefix_template + '-[a-z0-9]+-[a-z0-9]+$"'
        "})"
    )
    return {
        "type": "prometheus",
        "name": "vllm-running-requests",
        "metadata": {
            "serverAddress": PROMETHEUS_SERVER_ADDRESS,
            "query": query,
            "threshold": threshold,
            "unsafeSsl": "true",
        },
    }


def _ds_vllm_running_requests_trigger(role, threshold="1"):
    """Build a KEDA `prometheus` trigger for one DisaggregatedSet role.

    The regex matches the role's pods, named
    <svc>-kserve-pd-<slice>-<revision>-<role>-<group index>.
    """
    query = (
        "avg(vllm:num_requests_running{"
        'namespace="{{ .ObjectMeta.Namespace }}",'
        'pod=~"^{{ .ObjectMeta.Name }}-kserve-pd-[0-9]+-[a-z0-9]+-' + role + '-[0-9]+$"'
        "})"
    )
    return {
        "type": "prometheus",
        "name": "vllm-running-requests",
        "metadata": {
            "serverAddress": PROMETHEUS_SERVER_ADDRESS,
            "query": query,
            "threshold": threshold,
            "unsafeSsl": "true",
        },
    }


# PVC storage test constants
PVC_STORAGE_NAME = "e2e-pvc-model-storage"
STORAGE_INITIALIZER_IMAGE = os.environ.get(
    "STORAGE_INITIALIZER_IMAGE",
    f"kserve/storage-initializer:{os.environ.get('TAG', 'latest')}",
)
MODEL_DOWNLOAD_JOB_NAME = "e2e-pvc-model-download"
S3_CREDENTIALS_SECRET = os.environ.get("S3_CREDENTIALS_SECRET", "seaweedfs-s3-creds")

# LoRA adapters in a PVC. Separate claim from PVC_STORAGE_NAME, whose root is the model
# directory; here the base model and the adapter sit at sub-paths of one claim, which is
# what exercises per-claim volume naming.
LORA_ADAPTER_MODEL_URI = os.environ.get(
    "LORA_ADAPTER_MODEL_URI", "hf://edbeeching/opt-125m-lora"
)
LORA_PVC_STORAGE_NAME = "e2e-pvc-lora-storage"
LORA_PVC_DOWNLOAD_JOB_NAME = "e2e-pvc-lora-download"
LORA_PVC_BASE_SUBPATH = "base"
LORA_PVC_ADAPTER_SUBPATH = "adapter"

# Vanilla Kubernetes rejects runAsNonRoot-only containers when the image does not declare a USER, as upstream
# vLLM images do. The vLLM presets set runAsUser: 2000 for that; CPU test workloads override it with this context.
UPSTREAM_K8S_NON_ROOT_SECURITY_CONTEXT = {
    "runAsNonRoot": True,
    "runAsUser": 1000,
}

UPSTREAM_K8S_VLLM_ENV_OVERRIDES = [
    {"name": "USER", "value": "nonroot"},
    {"name": "TORCHINDUCTOR_CACHE_DIR", "value": "/tmp/torchinductor-cache"},
]

LLMD_SIMULATOR_SECURITY_CONTEXT = {
    "runAsNonRoot": True,
    "runAsUser": 65532,
    "runAsGroup": 65532,
}

# Default annotations applied to every LLMInferenceService created by the
# test harness. Set LLMISVC_DEFAULT_ANNOTATIONS as a JSON object in CI to
# inject platform-specific annotations without modifying test code.
try:
    DEFAULT_LLMISVC_ANNOTATIONS = json.loads(
        os.environ.get("LLMISVC_DEFAULT_ANNOTATIONS", "{}")
    )
except (json.JSONDecodeError, TypeError):
    DEFAULT_LLMISVC_ANNOTATIONS = {}

STORAGE_INITIALIZER_INIT_CONTAINER = {
    "name": "storage-initializer",
    "env": [
        {"name": "TOKIO_WORKER_THREADS", "value": "1"},
    ],
}


def _custom_route_timeout_rule(path_prefix, rewrite_to, backend_ref):
    return {
        "timeouts": {"request": "30s", "backendRequest": "30s"},
        "matches": [
            {"path": {"type": "PathPrefix", "value": path_prefix}},
        ],
        "filters": [
            {
                "type": "URLRewrite",
                "urlRewrite": {
                    "path": {
                        "replacePrefixMatch": rewrite_to,
                        "type": "ReplacePrefixMatch",
                    },
                },
            },
        ],
        "backendRefs": [backend_ref],
    }


def _pool_backend(service_name, namespace):
    return {
        "group": "inference.networking.k8s.io",
        "kind": "InferencePool",
        "name": f"{service_name}-inference-pool",
        "namespace": namespace,
        "port": 8000,
    }


def _svc_backend(service_name, namespace):
    return {
        "group": "",
        "kind": "Service",
        "name": f"{service_name}-kserve-workload-svc",
        "namespace": namespace,
        "port": 8000,
    }


def _custom_route_timeout_config(service_name, namespace):
    prefix = f"/{namespace}/{service_name}"
    pool = _pool_backend(service_name, namespace)
    svc = _svc_backend(service_name, namespace)
    return {
        "router": {
            "route": {
                "http": {
                    "spec": {
                        "rules": [
                            _custom_route_timeout_rule(
                                f"{prefix}/v1/completions",
                                "/v1/completions",
                                pool,
                            ),
                            _custom_route_timeout_rule(
                                f"{prefix}/v1/chat/completions",
                                "/v1/chat/completions",
                                pool,
                            ),
                            _custom_route_timeout_rule(
                                prefix,
                                "/",
                                svc,
                            ),
                        ],
                    },
                },
            },
            "gateway": {},
        },
    }


def _router_custom_route_timeout(namespace):
    return _custom_route_timeout_config(
        "custom-route-timeout-test",
        namespace,
    )


def _router_custom_route_timeout_pd(namespace):
    return _custom_route_timeout_config(
        "custom-route-timeout-pd-test",
        namespace,
    )


def _router_with_refs(namespace):
    return {
        "router": {
            "route": {
                "http": {
                    "refs": [
                        {"name": "router-route-1"},
                        {"name": "router-route-2"},
                    ],
                },
            },
            "gateway": {
                "refs": [
                    {
                        "name": "router-gateway-1",
                        "namespace": namespace,
                    },
                ],
            },
        },
    }


def _router_with_refs_pd(namespace):
    return {
        "router": {
            "route": {
                "http": {
                    "refs": [
                        {"name": "router-route-3"},
                        {"name": "router-route-4"},
                    ],
                },
            },
            "gateway": {
                "refs": [
                    {
                        "name": "router-gateway-2",
                        "namespace": namespace,
                    },
                ],
            },
        },
    }


def _router_with_gateway_section_name(namespace):
    return {
        "router": {
            "gateway": {
                "refs": [
                    {
                        "name": "router-gateway-1",
                        "namespace": namespace,
                        "sectionName": "http",
                    },
                ],
            },
        },
    }


def _router_with_gateway_ref(namespace):
    return {
        "router": {
            "gateway": {
                "refs": [
                    {
                        "name": "router-gateway-1",
                        "namespace": namespace,
                    },
                ],
            },
        },
    }


# Adapter names come from the realistic-v1 fixture the controller's golden test
# pins, so the two stay name-for-name identical.
LORA_REALISTIC_FIXTURE_SIZE = 100
# The exact strategy routes at most 7 adapters: rule 4 of the shipped router
# route carries 8 model-routing header matches (4 endpoints, each with and
# without a trailing slash), expandLoRAAdapterMatches duplicates every one of
# them per adapter, and Gateway API caps HTTPRouteRule.matches at 64 -
# 8 * (1 + 7) == 64, and an eighth adapter is rejected at admission.
LORA_EXACT_STRATEGY_MAX_ADAPTERS = 7
_LORA_REALISTIC_FIXTURE = (
    project_root()
    / "pkg/controller/v1alpha2/llmisvc/testdata/lora-adapter-names-realistic-v1.txt"
)
_LORA_REALISTIC_FIXTURE_NAMES = _LORA_REALISTIC_FIXTURE.read_text().split()
assert len(_LORA_REALISTIC_FIXTURE_NAMES) == LORA_REALISTIC_FIXTURE_SIZE, (
    f"{_LORA_REALISTIC_FIXTURE} no longer holds {LORA_REALISTIC_FIXTURE_SIZE} names"
)

# How many of those names the regex-strategy tests deploy, as a prefix of the
# fixture. This sizes one adapter set and nothing else: the exact strategy keeps
# its own two-adapter set whatever this is, so no value here can cost a run its
# exact coverage. The default is past LORA_EXACT_STRATEGY_MAX_ADAPTERS with room
# for the route preset to grow a fifth endpoint pair, so a stock run still shows
# regex carrying a set Exact cannot, and small enough to warm up on a two-core
# CI runner. Values at or below the ceiling are allowed on purpose - probing
# where the budget actually binds is the point of the knob. Empty reads as
# unset, so `export E2E_LORA_ADAPTER_COUNT=` gets the default, not a traceback.
LORA_ADAPTER_COUNT = int(os.environ.get("E2E_LORA_ADAPTER_COUNT") or "12")
if not 1 <= LORA_ADAPTER_COUNT <= LORA_REALISTIC_FIXTURE_SIZE:
    raise ValueError(
        f"E2E_LORA_ADAPTER_COUNT={LORA_ADAPTER_COUNT} outside "
        f"[1, {LORA_REALISTIC_FIXTURE_SIZE}]: {_LORA_REALISTIC_FIXTURE.name} "
        f"holds {LORA_REALISTIC_FIXTURE_SIZE} pinned names"
    )
LORA_REALISTIC_ADAPTER_NAMES = _LORA_REALISTIC_FIXTURE_NAMES[:LORA_ADAPTER_COUNT]

# ModelExpress: the server installed by test/scripts/gh-actions/setup-modelexpress.sh,
# and a vLLM image with the modelexpress client for GPU tests.
MODELEXPRESS_ADDRESS = os.environ.get(
    "MODELEXPRESS_ADDRESS", "modelexpress.modelexpress.svc:8001"
)
MODELEXPRESS_VLLM_CUDA_IMAGE = os.environ.get("MODELEXPRESS_VLLM_CUDA_IMAGE", "")
# A safetensors model seeded by test/scripts/gh-actions/seed-s3-model.sh.
MODELEXPRESS_MODEL_URI = os.environ.get(
    "MODELEXPRESS_MODEL_URI", "s3://example-models/Qwen/Qwen2.5-0.5B-Instruct"
)
MODELEXPRESS_MODEL_NAME = os.environ.get(
    "MODELEXPRESS_MODEL_NAME", "Qwen/Qwen2.5-0.5B-Instruct"
)
# Extended resource that attaches an RDMA NIC to the pod, e.g. "rdma/ib".
MODELEXPRESS_RDMA_RESOURCE = os.environ.get("MODELEXPRESS_RDMA_RESOURCE", "")


def _modelexpress_gpu_workload():
    limits = {"nvidia.com/gpu": "1"}
    if MODELEXPRESS_RDMA_RESOURCE:
        limits[MODELEXPRESS_RDMA_RESOURCE] = "1"
    return {
        "template": {
            "containers": [
                {
                    "name": "main",
                    "image": MODELEXPRESS_VLLM_CUDA_IMAGE,
                    "resources": {
                        "limits": dict(limits),
                        "requests": {**limits, "cpu": "4", "memory": "32Gi"},
                    },
                    "securityContext": {
                        "allowPrivilegeEscalation": False,
                        "runAsNonRoot": True,
                        "capabilities": {"add": ["IPC_LOCK"], "drop": ["ALL"]},
                        "seccompProfile": {"type": "RuntimeDefault"},
                    },
                }
            ],
        },
    }


LLMINFERENCESERVICE_CONFIGS = {
    "workload-single-cpu": {
        "template": {
            "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
            "containers": [
                {
                    "name": "main",
                    "image": VLLM_CPU_IMAGE,
                    "env": [
                        {"name": "VLLM_LOGGING_LEVEL", "value": "DEBUG"},
                        {"name": "VLLM_CPU_KVCACHE_SPACE", "value": "1"},
                        {"name": "VLLM_ENABLE_V1_MULTIPROCESSING", "value": "0"},
                        *UPSTREAM_K8S_VLLM_ENV_OVERRIDES,
                    ],
                    "resources": {
                        "limits": {"cpu": "2", "memory": "7Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": UPSTREAM_K8S_NON_ROOT_SECURITY_CONTEXT.copy(),
                }
            ],
        },
    },
    "workload-pd-cpu": {
        "template": {
            "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
            "containers": [
                {
                    "name": "main",
                    "image": VLLM_CPU_IMAGE,
                    "env": [
                        {"name": "VLLM_LOGGING_LEVEL", "value": "DEBUG"},
                        {"name": "VLLM_CPU_KVCACHE_SPACE", "value": "1"},
                        {"name": "VLLM_ENABLE_V1_MULTIPROCESSING", "value": "0"},
                        *UPSTREAM_K8S_VLLM_ENV_OVERRIDES,
                    ],
                    "resources": {
                        "limits": {"cpu": "2", "memory": "7Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": UPSTREAM_K8S_NON_ROOT_SECURITY_CONTEXT.copy(),
                    "livenessProbe": {
                        "httpGet": {"path": "/health", "port": 8000},
                        "initialDelaySeconds": 180,
                        "periodSeconds": 30,
                        "timeoutSeconds": 30,
                        "failureThreshold": 8,
                    },
                    "readinessProbe": {
                        "httpGet": {"path": "/health", "port": 8000},
                        "initialDelaySeconds": 30,
                        "periodSeconds": 10,
                        "timeoutSeconds": 5,
                        "failureThreshold": 3,
                    },
                }
            ],
        },
        "prefill": {
            "template": {
                "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
                "containers": [
                    {
                        "name": "main",
                        "image": VLLM_CPU_IMAGE,
                        "env": [
                            {"name": "VLLM_LOGGING_LEVEL", "value": "DEBUG"},
                            {"name": "VLLM_CPU_KVCACHE_SPACE", "value": "1"},
                            {"name": "VLLM_ENABLE_V1_MULTIPROCESSING", "value": "0"},
                            *UPSTREAM_K8S_VLLM_ENV_OVERRIDES,
                        ],
                        "resources": {
                            "limits": {"cpu": "2", "memory": "7Gi"},
                            "requests": {"cpu": "200m", "memory": "2Gi"},
                        },
                        "livenessProbe": {
                            "httpGet": {"path": "/health", "port": 8000},
                            "initialDelaySeconds": 180,
                            "periodSeconds": 30,
                            "timeoutSeconds": 30,
                            "failureThreshold": 8,
                        },
                        "readinessProbe": {
                            "httpGet": {"path": "/health", "port": 8000},
                            "initialDelaySeconds": 30,
                            "periodSeconds": 10,
                            "timeoutSeconds": 5,
                            "failureThreshold": 3,
                        },
                        "securityContext": UPSTREAM_K8S_NON_ROOT_SECURITY_CONTEXT.copy(),
                    }
                ],
            }
        },
    },
    "workload-pd-cpu-nixl": {
        "template": {
            "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
            "containers": [
                {
                    "name": "main",
                    "image": VLLM_NIXL_CPU_IMAGE,
                    "env": [
                        {"name": "VLLM_LOGGING_LEVEL", "value": "DEBUG"},
                        {"name": "VLLM_CPU_KVCACHE_SPACE", "value": "1"},
                        {"name": "VLLM_ENABLE_V1_MULTIPROCESSING", "value": "0"},
                        *UPSTREAM_K8S_VLLM_ENV_OVERRIDES,
                    ],
                    "resources": {
                        "limits": {"cpu": "2", "memory": "7Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": UPSTREAM_K8S_NON_ROOT_SECURITY_CONTEXT.copy(),
                }
            ],
        },
        "prefill": {
            "template": {
                "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
                "containers": [
                    {
                        "name": "main",
                        "image": VLLM_NIXL_CPU_IMAGE,
                        "env": [
                            {"name": "VLLM_LOGGING_LEVEL", "value": "DEBUG"},
                            {"name": "VLLM_CPU_KVCACHE_SPACE", "value": "1"},
                            {"name": "VLLM_ENABLE_V1_MULTIPROCESSING", "value": "0"},
                            *UPSTREAM_K8S_VLLM_ENV_OVERRIDES,
                        ],
                        "resources": {
                            "limits": {"cpu": "2", "memory": "7Gi"},
                            "requests": {"cpu": "200m", "memory": "2Gi"},
                        },
                        "securityContext": UPSTREAM_K8S_NON_ROOT_SECURITY_CONTEXT.copy(),
                    }
                ],
            }
        },
    },
    "model-fb-opt-125m": {
        "model": {"uri": OPT_125M_MODEL_URI, "name": "facebook/opt-125m"},
    },
    "model-fb-opt-125m-modelscope": {
        # Keep this independent of OPT_125M_MODEL_URI: CI overrides that URI
        # with S3, but this test must download from ModelScope.
        "model": {
            "uri": "modelscope://facebook/opt-125m:master",
            "name": "facebook/opt-125m",
        },
    },
    "workload-single-gpu-modelexpress": _modelexpress_gpu_workload(),
    "model-modelexpress": {
        "model": {"uri": MODELEXPRESS_MODEL_URI, "name": MODELEXPRESS_MODEL_NAME},
    },
    "model-fb-opt-125m-oci": {
        "model": {"uri": OPT_125M_OCI_MODEL_URI, "name": "facebook/opt-125m"},
    },
    "model-pvc": {
        "model": {"uri": f"pvc://{PVC_STORAGE_NAME}", "name": "facebook/opt-125m"},
    },
    "model-qwen2.5-0.5b": {
        "model": {
            "uri": "hf://Qwen/Qwen2.5-0.5B-Instruct",
            "name": "Qwen/Qwen2.5-0.5B-Instruct",
        },
    },
    "model-deepseek-v2-lite": {
        "model": {
            "uri": "hf://deepseek-ai/DeepSeek-V2-Lite-Chat",
            "name": "deepseek-ai/DeepSeek-V2-Lite-Chat",
        },
    },
    "model-fb-opt-125m-with-lora-hf": {
        "model": {
            "uri": OPT_125M_MODEL_URI,
            "name": "facebook/opt-125m",
            "lora": {
                "adapters": [
                    {
                        "name": "lora-adapter-1",
                        "uri": "hf://edbeeching/opt-125m-lora",
                    }
                ]
            },
        },
    },
    "model-fb-opt-125m-with-multiple-lora": {
        "model": {
            "uri": OPT_125M_MODEL_URI,
            "name": "facebook/opt-125m",
            "lora": {
                "adapters": [
                    {
                        "name": "lora-adapter-1",
                        "uri": "hf://edbeeching/opt-125m-lora",
                    },
                    {
                        "name": "lora-adapter-2",
                        "uri": "hf://edbeeching/opt-125m-lora",
                    },
                ],
                "maxRank": 16,
                "maxAdapters": 2,
                "maxCpuAdapters": 4,
            },
        },
    },
    # One adapter alone on its claim, base model downloaded as usual. This claim backs a
    # single adapter, so it keeps the per-adapter volume name running pods already use -
    # the case that must not move.
    "model-fb-opt-125m-with-single-lora-pvc": {
        "model": {
            "uri": OPT_125M_MODEL_URI,
            "name": "facebook/opt-125m",
            "lora": {
                "adapters": [
                    {
                        "name": "lora-adapter-1",
                        "uri": f"pvc://{LORA_PVC_STORAGE_NAME}/{LORA_PVC_ADAPTER_SUBPATH}",
                    },
                ],
                "maxRank": 16,
            },
        },
    },
    # Base model and both adapters on one claim: the shape that used to render one pod
    # Volume per adapter, which kubelet on Kubernetes 1.34 never reports as mounted.
    "model-fb-opt-125m-with-lora-pvc": {
        "model": {
            "uri": f"pvc://{LORA_PVC_STORAGE_NAME}/{LORA_PVC_BASE_SUBPATH}",
            "name": "facebook/opt-125m",
            "lora": {
                "adapters": [
                    {
                        "name": "lora-adapter-1",
                        "uri": f"pvc://{LORA_PVC_STORAGE_NAME}/{LORA_PVC_ADAPTER_SUBPATH}",
                    },
                    {
                        "name": "lora-adapter-2",
                        "uri": f"pvc://{LORA_PVC_STORAGE_NAME}/{LORA_PVC_ADAPTER_SUBPATH}",
                    },
                ],
                "maxRank": 16,
                "maxAdapters": 2,
            },
        },
    },
    # Adapters with OpenAI-model-identifier-style served names (org prefix,
    # dots). These exercise regex escaping in the generated HTTPRoute match and
    # the served-name sanitization in workload naming. maxAdapters covers both
    # registered forms per adapter (short name + publishers/<ns>/models/ alias).
    "model-fb-opt-125m-with-lora-adversarial-names": {
        "model": {
            "uri": OPT_125M_MODEL_URI,
            "name": "facebook/opt-125m",
            "lora": {
                "adapters": [
                    {
                        "name": "acme/billing-summarize-en-v1.r16",
                        "uri": "hf://edbeeching/opt-125m-lora",
                    },
                    {
                        "name": "support-triage-de-v2",
                        "uri": "hf://edbeeching/opt-125m-lora",
                    },
                ],
                "maxRank": 16,
                "maxAdapters": 4,
                "maxCpuAdapters": 8,
            },
        },
    },
    # Past the exact strategy's per-rule match budget, so only the regex strategy
    # can route this set - see LORA_EXACT_STRATEGY_MAX_ADAPTERS for the ceiling
    # and LORA_ADAPTER_COUNT for how many are used. maxAdapters is 2N because the
    # controller registers each adapter under its short name and its publisher
    # identity.
    #
    # Every adapter is a sub-path of one claim, seeded by
    # ensure_pvc_with_base_model_and_lora, and the base model is not on that claim -
    # so the set resolves to one shared lora-claim- volume with a mount per adapter.
    # Before per-claim volume naming the controller declared a Volume per adapter
    # here, and on Kubernetes 1.34 the workload never left Init.
    "model-fb-opt-125m-with-lora-realistic": {
        "model": {
            "uri": OPT_125M_MODEL_URI,
            "name": "facebook/opt-125m",
            "lora": {
                "adapters": [
                    {
                        "name": name,
                        "uri": f"pvc://{LORA_PVC_STORAGE_NAME}/{LORA_PVC_ADAPTER_SUBPATH}",
                    }
                    for name in LORA_REALISTIC_ADAPTER_NAMES
                ],
                "maxRank": 16,
                "maxAdapters": 2 * len(LORA_REALISTIC_ADAPTER_NAMES),
                "maxCpuAdapters": 2 * len(LORA_REALISTIC_ADAPTER_NAMES),
            },
        },
    },
    "workload-dp-ep-gpu": {
        "replicas": 2,
        "parallelism": {
            "data": 1,
            "dataLocal": 8,
            "expert": True,
            "tensor": 1,
        },
        "template": {
            "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
            "containers": [
                {
                    "name": "main",
                    "env": [
                        {"name": "VLLM_LOGGING_LEVEL", "value": "DEBUG"},
                        {"name": "TRITON_LIBCUDA_PATH", "value": "/usr/lib64"},
                        {"name": "HF_HUB_DISABLE_XET", "value": "1"},
                        {"name": "VLLM_SKIP_P2P_CHECK", "value": "1"},
                        {"name": "VLLM_RANDOMIZE_DP_DUMMY_INPUTS", "value": "1"},
                        {"name": "VLLM_USE_DEEP_GEMM", "value": "0"},
                        {
                            "name": "VLLM_ALL2ALL_BACKEND",
                            "value": "deepep_high_throughput",
                        },
                        {"name": "NVIDIA_GDRCOPY", "value": "enabled"},
                        {"name": "HF_HUB_CACHE", "value": "/huggingface-cache"},
                    ],
                    "resources": {
                        "limits": {
                            "cpu": "16",
                            "memory": "512Gi",
                            "nvidia.com/gpu": "8",
                        },
                        "requests": {
                            "cpu": "8",
                            "memory": "256Gi",
                            "nvidia.com/gpu": "8",
                        },
                    },
                    "livenessProbe": {
                        "httpGet": {"path": "/health", "port": 8001, "scheme": "HTTPS"},
                        "initialDelaySeconds": 400,
                        "periodSeconds": 10,
                        "timeoutSeconds": 10,
                        "failureThreshold": 3,
                    },
                }
            ],
        },
        "worker": {
            "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
            "containers": [
                {
                    "name": "main",
                    "env": [
                        {"name": "VLLM_LOGGING_LEVEL", "value": "DEBUG"},
                        {"name": "TRITON_LIBCUDA_PATH", "value": "/usr/lib64"},
                        {"name": "HF_HUB_DISABLE_XET", "value": "1"},
                        {"name": "VLLM_SKIP_P2P_CHECK", "value": "1"},
                        {"name": "VLLM_RANDOMIZE_DP_DUMMY_INPUTS", "value": "1"},
                        {"name": "VLLM_USE_DEEP_GEMM", "value": "0"},
                        {
                            "name": "VLLM_ALL2ALL_BACKEND",
                            "value": "deepep_high_throughput",
                        },
                        {"name": "NVIDIA_GDRCOPY", "value": "enabled"},
                        {"name": "HF_HUB_CACHE", "value": "/huggingface-cache"},
                    ],
                    "resources": {
                        "limits": {
                            "cpu": "16",
                            "memory": "512Gi",
                            "nvidia.com/gpu": "8",
                        },
                        "requests": {
                            "cpu": "8",
                            "memory": "256Gi",
                            "nvidia.com/gpu": "8",
                        },
                    },
                }
            ],
        },
    },
    "workload-dp-ep-prefill-gpu": {
        "prefill": {
            "parallelism": {
                "data": 1,
                "dataLocal": 8,
                "expert": True,
                "tensor": 1,
            },
            "template": {
                "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
                "containers": [
                    {
                        "name": "main",
                        "env": [
                            {"name": "VLLM_LOGGING_LEVEL", "value": "DEBUG"},
                            {"name": "TRITON_LIBCUDA_PATH", "value": "/usr/lib64"},
                            {"name": "HF_HUB_DISABLE_XET", "value": "1"},
                            {"name": "VLLM_SKIP_P2P_CHECK", "value": "1"},
                            {"name": "VLLM_RANDOMIZE_DP_DUMMY_INPUTS", "value": "1"},
                            {"name": "VLLM_USE_DEEP_GEMM", "value": "0"},
                            {
                                "name": "VLLM_ALL2ALL_BACKEND",
                                "value": "deepep_high_throughput",
                            },
                            {"name": "NVIDIA_GDRCOPY", "value": "enabled"},
                            {"name": "HF_HUB_CACHE", "value": "/huggingface-cache"},
                        ],
                        "resources": {
                            "limits": {
                                "cpu": "16",
                                "memory": "512Gi",
                                "nvidia.com/gpu": "8",
                            },
                            "requests": {
                                "cpu": "8",
                                "memory": "256Gi",
                                "nvidia.com/gpu": "8",
                            },
                        },
                        "livenessProbe": {
                            "httpGet": {
                                "path": "/health",
                                "port": 8000,
                                "scheme": "HTTPS",
                            },
                            "initialDelaySeconds": 400,
                            "periodSeconds": 10,
                            "timeoutSeconds": 10,
                            "failureThreshold": 3,
                        },
                    }
                ],
            },
            "worker": {
                "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
                "containers": [
                    {
                        "name": "main",
                        "env": [
                            {"name": "VLLM_LOGGING_LEVEL", "value": "DEBUG"},
                            {"name": "TRITON_LIBCUDA_PATH", "value": "/usr/lib64"},
                            {"name": "HF_HUB_DISABLE_XET", "value": "1"},
                            {"name": "VLLM_SKIP_P2P_CHECK", "value": "1"},
                            {"name": "VLLM_RANDOMIZE_DP_DUMMY_INPUTS", "value": "1"},
                            {"name": "VLLM_USE_DEEP_GEMM", "value": "0"},
                            {
                                "name": "VLLM_ALL2ALL_BACKEND",
                                "value": "deepep_high_throughput",
                            },
                            {"name": "NVIDIA_GDRCOPY", "value": "enabled"},
                            {"name": "HF_HUB_CACHE", "value": "/huggingface-cache"},
                        ],
                        "resources": {
                            "limits": {
                                "cpu": "16",
                                "memory": "512Gi",
                                "nvidia.com/gpu": "8",
                            },
                            "requests": {
                                "cpu": "8",
                                "memory": "256Gi",
                                "nvidia.com/gpu": "8",
                            },
                        },
                    }
                ],
            },
        },
    },
    "router-managed": {
        "router": {
            "scheduler": {
                "template": {
                    "containers": [
                        {
                            "name": "main",
                            "resources": {
                                "requests": {
                                    "cpu": "256m",
                                    "memory": "500Mi",
                                },
                            },
                        }
                    ],
                },
            },
            "route": {},
            "gateway": {},
        },
    },
    "router-no-scheduler": {
        "router": {"route": {}},
    },
    # This preset simulates DP+EP that can run on CPU, the idea is to test the LWS-based deployment
    # but without the resources requirements for DP+EP (GPUs and ROCe/IB)
    "workload-simulated-dp-ep-cpu": {
        "replicas": 1,
        "parallelism": {
            "data": 2,
            "dataLocal": 1,
            "expert": True,
            "tensor": 1,
        },
        "template": {
            "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
            "containers": [
                {
                    "name": "main",
                    "image": VLLM_CPU_IMAGE,
                    "command": ["vllm", "serve", "/mnt/models"],
                    "args": [
                        "--served-model-name",
                        "{{ .Spec.Model.Name }}",
                        "--port",
                        "8000",
                    ],
                    "env": [
                        {"name": "VLLM_CPU_KVCACHE_SPACE", "value": "1"},
                        {"name": "VLLM_ENABLE_V1_MULTIPROCESSING", "value": "0"},
                        *UPSTREAM_K8S_VLLM_ENV_OVERRIDES,
                    ],
                    "resources": {
                        "limits": {"cpu": "2", "memory": "7Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": UPSTREAM_K8S_NON_ROOT_SECURITY_CONTEXT.copy(),
                }
            ],
        },
        "worker": {
            "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
            "containers": [
                {
                    "name": "main",
                    "image": VLLM_CPU_IMAGE,
                    "command": ["vllm", "serve", "/mnt/models"],
                    "args": [
                        "--served-model-name",
                        "{{ .Spec.Model.Name }}",
                        "--port",
                        "8000",
                    ],
                    "env": [
                        {"name": "VLLM_CPU_KVCACHE_SPACE", "value": "1"},
                        {"name": "VLLM_ENABLE_V1_MULTIPROCESSING", "value": "0"},
                        *UPSTREAM_K8S_VLLM_ENV_OVERRIDES,
                    ],
                    "resources": {
                        "limits": {"cpu": "2", "memory": "7Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": UPSTREAM_K8S_NON_ROOT_SECURITY_CONTEXT.copy(),
                }
            ],
        },
    },
    "router-custom-route-timeout": _router_custom_route_timeout,
    "router-custom-route-timeout-pd": _router_custom_route_timeout_pd,
    "router-with-refs": _router_with_refs,
    "router-with-refs-pd": _router_with_refs_pd,
    "scheduler-managed": {
        "router": {
            "scheduler": {
                "template": {
                    "containers": [
                        {
                            "name": "main",
                            "resources": {
                                "requests": {
                                    "cpu": "256m",
                                    "memory": "500Mi",
                                },
                            },
                        }
                    ],
                },
            },
        },
    },
    "scheduler-with-inline-config": {
        "router": {
            "scheduler": {
                "config": {
                    "inline": {
                        "apiVersion": "llm-d.ai/v1",
                        "kind": "EndpointPickerConfig",
                        "plugins": [
                            {"type": "single-profile-handler"},
                            {"type": "queue-scorer"},
                            {"type": "prefix-cache-scorer"},
                            {"type": "max-score-picker"},
                        ],
                        "schedulingProfiles": [
                            {
                                "name": "default",
                                "plugins": [
                                    {"pluginRef": "queue-scorer", "weight": 2},
                                    {"pluginRef": "prefix-cache-scorer", "weight": 3},
                                    {"pluginRef": "max-score-picker"},
                                ],
                            },
                        ],
                    },
                },
            },
        },
    },
    "scheduler-with-precise-prefix-cache-inline-config": {
        "router": {
            "scheduler": {
                "config": {
                    "inline": {
                        "apiVersion": "llm-d.ai/v1",
                        "kind": "EndpointPickerConfig",
                        "plugins": [
                            {"type": "single-profile-handler"},
                            {
                                "type": "precise-prefix-cache-scorer",
                                "parameters": {
                                    "tokenProcessorConfig": {
                                        "blockSize": 16,
                                        "hashSeed": "42",
                                    },
                                    "kvEventsConfig": {
                                        "discoverPods": True,
                                        "podDiscoveryConfig": {"socketPort": 5557},
                                    },
                                    "indexerConfig": {
                                        "tokenizersPoolConfig": {
                                            "modelName": "facebook/opt-125m",
                                        },
                                        "kvBlockIndexConfig": {
                                            "enableMetrics": True,
                                            "metricsLoggingInterval": 60000000000,
                                        },
                                    },
                                },
                            },
                            {"type": "queue-scorer"},
                            {"type": "kv-cache-utilization-scorer"},
                            {"type": "max-score-picker"},
                        ],
                        "schedulingProfiles": [
                            {
                                "name": "default",
                                "plugins": [
                                    {"pluginRef": "queue-scorer", "weight": 2},
                                    {
                                        "pluginRef": "kv-cache-utilization-scorer",
                                        "weight": 2,
                                    },
                                    {
                                        "pluginRef": "precise-prefix-cache-scorer",
                                        "weight": 3,
                                    },
                                    {"pluginRef": "max-score-picker"},
                                ],
                            },
                        ],
                    },
                },
            },
        },
    },
    # Same plugin config as "scheduler-with-precise-prefix-cache-inline-config"
    # above, but supplied as literal YAML via
    # spec.router.scheduler.template.containers[].args (a "--config-text
    # <yaml>" pair) instead of spec.router.scheduler.config.inline.
    "scheduler-with-precise-prefix-cache-template-args-config": {
        "router": {
            "scheduler": {
                "template": {
                    "containers": [
                        {
                            "name": "main",
                            "args": [
                                "--config-text",
                                (
                                    "apiVersion: llm-d.ai/v1\n"
                                    "kind: EndpointPickerConfig\n"
                                    "plugins:\n"
                                    "- type: single-profile-handler\n"
                                    "- type: precise-prefix-cache-scorer\n"
                                    "  parameters:\n"
                                    "    tokenProcessorConfig:\n"
                                    "      blockSize: 16\n"
                                    '      hashSeed: "42"\n'
                                    "    kvEventsConfig:\n"
                                    "      discoverPods: true\n"
                                    "      podDiscoveryConfig:\n"
                                    "        socketPort: 5557\n"
                                    "    indexerConfig:\n"
                                    "      tokenizersPoolConfig:\n"
                                    "        modelName: facebook/opt-125m\n"
                                    "      kvBlockIndexConfig:\n"
                                    "        enableMetrics: true\n"
                                    "        metricsLoggingInterval: 60000000000\n"
                                    "- type: queue-scorer\n"
                                    "- type: kv-cache-utilization-scorer\n"
                                    "- type: max-score-picker\n"
                                    "schedulingProfiles:\n"
                                    "- name: default\n"
                                    "  plugins:\n"
                                    "  - pluginRef: queue-scorer\n"
                                    "    weight: 2\n"
                                    "  - pluginRef: kv-cache-utilization-scorer\n"
                                    "    weight: 2\n"
                                    "  - pluginRef: precise-prefix-cache-scorer\n"
                                    "    weight: 3\n"
                                    "  - pluginRef: max-score-picker\n"
                                ),
                                # These replace the args scheduler-prometheus-scrape
                                # sets, so metrics auth goes off here for epp_metrics.
                                # With LLMInferenceService TLS on, the EPP accepts
                                # that only once the preset's --metrics-cert-dir is
                                # emptied.
                                "--metrics-endpoint-auth=false",
                                "--metrics-cert-dir=",
                            ],
                        }
                    ],
                },
            },
        },
    },
    # Clean-path: token-producer in inline config triggers standalone tokenizer
    # deployment automatically. The controller injects modelName and vllm.url
    # into the token-producer plugin parameters.
    "scheduler-with-tokenizer-kvcache": {
        "router": {
            "scheduler": {
                "config": {
                    "inline": {
                        "apiVersion": "llm-d.ai/v1",
                        "kind": "EndpointPickerConfig",
                        "plugins": [
                            {"type": "single-profile-handler"},
                            {"type": "token-producer"},
                            {
                                "type": "precise-prefix-cache-producer",
                                "parameters": {
                                    "tokenProcessorConfig": {
                                        "blockSize": 64,
                                    },
                                    "kvEventsConfig": {
                                        "topicFilter": "kv@",
                                        "discoverPods": True,
                                        "podDiscoveryConfig": {
                                            "socketPort": 5557,
                                        },
                                    },
                                    "indexerConfig": {
                                        "kvBlockIndexConfig": {
                                            "enableMetrics": True,
                                        },
                                    },
                                },
                            },
                            {
                                "type": "prefix-cache-scorer",
                                "parameters": {
                                    "prefixMatchInfoProducerName": "precise-prefix-cache-producer",
                                },
                            },
                            {"type": "kv-cache-utilization-scorer"},
                            {"type": "queue-scorer"},
                            {"type": "max-score-picker"},
                        ],
                        "schedulingProfiles": [
                            {
                                "name": "default",
                                "plugins": [
                                    {"pluginRef": "prefix-cache-scorer", "weight": 3},
                                    {
                                        "pluginRef": "kv-cache-utilization-scorer",
                                        "weight": 2,
                                    },
                                    {"pluginRef": "queue-scorer", "weight": 2},
                                    {"pluginRef": "max-score-picker"},
                                ],
                            },
                        ],
                    },
                },
            },
        },
    },
    # Realistic v0.6-style PD config: old plugin names, deciderPluginName param,
    # hashBlockSize, prefill/decode filters and profiles.
    # Exercises the full #5433 migration: plugin renames, param restructure,
    # hashBlockSize removal, decider ordering.
    "scheduler-v06-pd-config-migration": {
        "router": {
            "scheduler": {
                "config": {
                    "inline": {
                        "apiVersion": "llm-d.ai/v1alpha1",
                        "kind": "EndpointPickerConfig",
                        "plugins": [
                            {"type": "prefill-header-handler"},
                            {"type": "prefill-filter"},
                            {"type": "decode-filter"},
                            {"type": "always-disagg-pd-decider"},
                            {
                                "type": "pd-profile-handler",
                                "parameters": {
                                    "deciderPluginName": "always-disagg-pd-decider",
                                },
                            },
                            {
                                "type": "prefix-cache-scorer",
                                "parameters": {
                                    "hashBlockSize": 64,
                                    "blockSizeTokens": 16,
                                },
                            },
                            {"type": "queue-scorer"},
                            {"type": "max-score-picker"},
                        ],
                        "schedulingProfiles": [
                            {
                                "name": "prefill",
                                "plugins": [
                                    {"pluginRef": "prefill-filter"},
                                    {"pluginRef": "queue-scorer", "weight": 2},
                                    {"pluginRef": "prefix-cache-scorer", "weight": 3},
                                    {"pluginRef": "max-score-picker"},
                                ],
                            },
                            {
                                "name": "decode",
                                "plugins": [
                                    {"pluginRef": "decode-filter"},
                                    {"pluginRef": "queue-scorer", "weight": 2},
                                    {"pluginRef": "prefix-cache-scorer", "weight": 3},
                                    {"pluginRef": "max-score-picker"},
                                ],
                            },
                        ],
                    },
                },
            },
        },
    },
    # Realistic v0.6-style PD config with non-zero threshold (no deciderPluginName).
    # Exercises #5560 migration: threshold -> prefix-based-pd-decider with
    # nonCachedTokens = ceil(threshold / 4), plus all #5433 renames.
    "scheduler-v06-nonzero-threshold-migration": {
        "router": {
            "scheduler": {
                "config": {
                    "inline": {
                        "apiVersion": "llm-d.ai/v1alpha1",
                        "kind": "EndpointPickerConfig",
                        "plugins": [
                            {"type": "prefill-header-handler"},
                            {"type": "prefill-filter"},
                            {"type": "decode-filter"},
                            {
                                "type": "pd-profile-handler",
                                "parameters": {
                                    "threshold": 100,
                                },
                            },
                            {
                                "type": "prefix-cache-scorer",
                                "parameters": {
                                    "hashBlockSize": 64,
                                    "blockSizeTokens": 16,
                                },
                            },
                            {"type": "queue-scorer"},
                            {"type": "max-score-picker"},
                        ],
                        "schedulingProfiles": [
                            {
                                "name": "prefill",
                                "plugins": [
                                    {"pluginRef": "prefill-filter"},
                                    {"pluginRef": "queue-scorer", "weight": 2},
                                    {"pluginRef": "prefix-cache-scorer", "weight": 3},
                                    {"pluginRef": "max-score-picker"},
                                ],
                            },
                            {
                                "name": "decode",
                                "plugins": [
                                    {"pluginRef": "decode-filter"},
                                    {"pluginRef": "queue-scorer", "weight": 2},
                                    {"pluginRef": "prefix-cache-scorer", "weight": 3},
                                    {"pluginRef": "max-score-picker"},
                                ],
                            },
                        ],
                    },
                },
            },
        },
    },
    "scheduler-with-configmap-ref": {
        "router": {
            "scheduler": {
                "config": {
                    "ref": {
                        "name": SCHEDULER_CONFIGMAP_NAME,
                        "key": SCHEDULER_CONFIGMAP_KEY,
                    },
                },
            },
        },
    },
    "scheduler-with-replicas": {
        "router": {
            "scheduler": {
                "replicas": 2,
                "template": {
                    "containers": [
                        {
                            "name": "main",
                            "resources": {
                                "requests": {
                                    "cpu": "256m",
                                    "memory": "500Mi",
                                },
                            },
                        }
                    ],
                },
            },
        },
    },
    "scheduler-with-custom-template": {
        "router": {
            "scheduler": {
                "template": {
                    "containers": [
                        {
                            "name": "main",
                            "env": [
                                {
                                    "name": "TOKENIZER_CACHE_DIR",
                                    "value": "/tmp/tokenizer-cache",
                                },
                                {
                                    "name": "HF_HOME",
                                    "value": "/tmp/tokenizer-cache",
                                },
                                {
                                    "name": "TRANSFORMERS_CACHE",
                                    "value": "/tmp/tokenizer-cache",
                                },
                                {"name": "XDG_CACHE_HOME", "value": "/tmp"},
                            ],
                            "args": [
                                "--cert-path",
                                "/var/run/kserve/tls",
                                "--pool-group",
                                "inference.networking.k8s.io",
                                "--pool-name",
                                "{{ ChildName .ObjectMeta.Name `-inference-pool` }}",
                                "--pool-namespace",
                                "{{ .ObjectMeta.Namespace }}",
                                "--zap-encoder",
                                "json",
                                "--grpc-port",
                                "9002",
                                "--grpc-health-port",
                                "9003",
                                "--secure-serving",
                                "--kv-cache-usage-percentage-metric",
                                "vllm:kv_cache_usage_perc",
                                "--config-text",
                                (
                                    "apiVersion: llm-d.ai/v1\n"
                                    "kind: EndpointPickerConfig\n"
                                    "plugins:\n"
                                    "- type: single-profile-handler\n"
                                    "- type: queue-scorer\n"
                                    "- type: active-request-scorer\n"
                                    "- type: prefix-cache-scorer\n"
                                    "schedulingProfiles:\n"
                                    "- name: default\n"
                                    "  plugins:\n"
                                    "  - pluginRef: queue-scorer\n"
                                    "    weight: 2\n"
                                    "  - pluginRef: active-request-scorer\n"
                                    "    weight: 2\n"
                                    "  - pluginRef: prefix-cache-scorer\n"
                                    "    weight: 3\n"
                                ),
                            ],
                            "volumeMounts": [
                                {
                                    "name": "tokenizer-cache",
                                    "mountPath": "/tmp/tokenizer-cache",
                                },
                                {
                                    "name": "cachi2-cache",
                                    "mountPath": "/cachi2",
                                },
                            ],
                        }
                    ],
                    "volumes": [
                        {"name": "tokenizer-cache", "emptyDir": {}},
                        {"name": "cachi2-cache", "emptyDir": {}},
                    ],
                },
            },
        },
    },
    "router-with-gateway-section-name": _router_with_gateway_section_name,
    "router-with-gateway-ref": _router_with_gateway_ref,
    "router-with-managed-route": {
        "router": {"route": {}},
    },
    "workload-llmd-simulator": {
        "replicas": 1,
        "model": {"uri": OPT_125M_MODEL_URI, "name": "facebook/opt-125m"},
        "storageInitializer": {"enabled": False},
        "template": {
            "containers": [
                {
                    "name": "main",
                    "image": "ghcr.io/llm-d/llm-d-inference-sim-dev:1d5ad96",
                    "command": ["/app/llm-d-inference-sim"],
                    "args": [
                        "--port",
                        "8000",
                        "--model",
                        "{{ .Spec.Model.Name }}",
                        "--mode",
                        "random",
                        "--force-dummy-tokenizer",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-certfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.crt{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-keyfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.key{{- end }}",
                    ],
                    "resources": {
                        "limits": {"cpu": "1", "memory": "2Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": LLMD_SIMULATOR_SECURITY_CONTEXT.copy(),
                }
            ]
        },
    },
    "workload-llmd-simulator-no-replicas": {
        "model": {"uri": OPT_125M_MODEL_URI, "name": "facebook/opt-125m"},
        "storageInitializer": {"enabled": False},
        "template": {
            "containers": [
                {
                    "name": "main",
                    "image": "ghcr.io/llm-d/llm-d-inference-sim-dev:1d5ad96",
                    "command": ["/app/llm-d-inference-sim"],
                    "args": [
                        "--port",
                        "8000",
                        "--model",
                        "{{ .Spec.Model.Name }}",
                        "--mode",
                        "random",
                        "--force-dummy-tokenizer",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-certfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.crt{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-keyfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.key{{- end }}",
                    ],
                    "resources": {
                        "limits": {"cpu": "1", "memory": "2Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": LLMD_SIMULATOR_SECURITY_CONTEXT.copy(),
                }
            ]
        },
    },
    "workload-llmd-simulator-lws": {
        "model": {"uri": OPT_125M_MODEL_URI, "name": "facebook/opt-125m"},
        "parallelism": {
            "data": 2,
            "dataLocal": 1,
            "expert": True,
            "tensor": 1,
        },
        "storageInitializer": {"enabled": False},
        "template": {
            "containers": [
                {
                    "name": "main",
                    "image": "ghcr.io/llm-d/llm-d-inference-sim-dev:1d5ad96",
                    "command": ["/app/llm-d-inference-sim"],
                    "args": [
                        "--port",
                        "8000",
                        "--model",
                        "{{ .Spec.Model.Name }}",
                        "--mode",
                        "random",
                        "--force-dummy-tokenizer",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-certfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.crt{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-keyfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.key{{- end }}",
                    ],
                    "resources": {
                        "limits": {"cpu": "1", "memory": "2Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": LLMD_SIMULATOR_SECURITY_CONTEXT.copy(),
                }
            ]
        },
        "worker": {
            "containers": [
                {
                    "name": "main",
                    "image": "ghcr.io/llm-d/llm-d-inference-sim-dev:1d5ad96",
                    "command": ["/app/llm-d-inference-sim"],
                    "args": [
                        "--port",
                        "8000",
                        "--model",
                        "{{ .Spec.Model.Name }}",
                        "--mode",
                        "random",
                        "--force-dummy-tokenizer",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-certfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.crt{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-keyfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.key{{- end }}",
                    ],
                    "resources": {
                        "limits": {"cpu": "1", "memory": "2Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": LLMD_SIMULATOR_SECURITY_CONTEXT.copy(),
                }
            ]
        },
    },
    "workload-llmd-simulator-pd": {
        "model": {"uri": OPT_125M_MODEL_URI, "name": "facebook/opt-125m"},
        "storageInitializer": {"enabled": False},
        "template": {
            "containers": [
                {
                    "name": "main",
                    "image": "ghcr.io/llm-d/llm-d-inference-sim-dev:1d5ad96",
                    "command": ["/app/llm-d-inference-sim"],
                    "args": [
                        "--port",
                        "8001",
                        "--model",
                        "{{ .Spec.Model.Name }}",
                        "--mode",
                        "random",
                        "--force-dummy-tokenizer",
                        # Keeps requests in flight long enough for
                        # vllm:num_requests_running (an instantaneous gauge)
                        # to be observable within Prometheus's scrape interval.
                        "--time-to-first-token",
                        "200ms",
                        "--inter-token-latency",
                        "100ms",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-certfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.crt{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-keyfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.key{{- end }}",
                    ],
                    "resources": {
                        "limits": {"cpu": "1", "memory": "2Gi"},
                        "requests": {"cpu": "200m", "memory": "2Gi"},
                    },
                    "securityContext": LLMD_SIMULATOR_SECURITY_CONTEXT.copy(),
                }
            ]
        },
        "prefill": {
            "template": {
                "containers": [
                    {
                        "name": "main",
                        "image": "ghcr.io/llm-d/llm-d-inference-sim-dev:1d5ad96",
                        "command": ["/app/llm-d-inference-sim"],
                        "args": [
                            "--port",
                            "8000",
                            "--model",
                            "{{ .Spec.Model.Name }}",
                            "--mode",
                            "random",
                            "--force-dummy-tokenizer",
                            # Prefill has no token stream to apply
                            # inter-token-latency to, so it needs a larger
                            # time-to-first-token to stay observable instead.
                            "--time-to-first-token",
                            "5s",
                            "{{ if .GlobalConfig.EnableTLS }}--ssl-certfile{{- end }}",
                            "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.crt{{- end }}",
                            "{{ if .GlobalConfig.EnableTLS }}--ssl-keyfile{{- end }}",
                            "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.key{{- end }}",
                        ],
                        "resources": {
                            "limits": {"cpu": "1", "memory": "2Gi"},
                            "requests": {"cpu": "200m", "memory": "2Gi"},
                        },
                        "securityContext": LLMD_SIMULATOR_SECURITY_CONTEXT.copy(),
                    }
                ]
            }
        },
    },
    "prometheus-scrape": {
        "annotations": {
            "prometheus.io/scrape": "true",
            "prometheus.io/port": "8000",
            "prometheus.io/path": "/metrics",
        },
    },
    # Suffixes the managed HTTPRoute rule names with the service's identity, so
    # services on a shared gateway no longer share rule names.
    "route-rule-naming-unique": {
        "annotations": {
            "serving.kserve.io/route-rule-naming": "unique",
        },
    },
    # Like "prometheus-scrape" but for the P/D simulator, which listens on
    # different ports per role: main/decode on 8001, prefill on 8000. The
    # prefill pod template is a separate WorkloadSpec, so it needs its own
    # "annotations" under the "prefill" key.
    "prometheus-scrape-pd": {
        "annotations": {
            "prometheus.io/scrape": "true",
            "prometheus.io/port": "8001",
            "prometheus.io/path": "/metrics",
        },
        "prefill": {
            "annotations": {
                "prometheus.io/scrape": "true",
                "prometheus.io/port": "8000",
                "prometheus.io/path": "/metrics",
            },
        },
    },
    # Annotates the EPP/scheduler pod so Prometheus scrapes its request-rate
    # counters (port 9090). Neither the annotation-based scrape job nor the API
    # server pod proxy sends a bearer token, so metrics auth is off. The EPP
    # refuses metrics TLS without auth: args follow the preset's command and
    # the last --metrics-cert-dir wins, so the empty one turns off the metrics
    # TLS the preset enables with enableLLMInferenceServiceTLS.
    "scheduler-prometheus-scrape": {
        "router": {
            "scheduler": {
                "annotations": {
                    "prometheus.io/scrape": "true",
                    "prometheus.io/port": "9090",
                    "prometheus.io/path": "/metrics",
                },
                "template": {
                    "containers": [
                        {
                            "name": "main",
                            "args": [
                                "--metrics-endpoint-auth=false",
                                "--metrics-cert-dir=",
                            ],
                        }
                    ],
                },
            },
        },
    },
    "scaling-direct-keda": {
        "scaling": {
            "minReplicas": 1,
            "maxReplicas": 3,
            "keda": {
                "pollingInterval": 5,
                "cooldownPeriod": 10,
                "initialCooldownPeriod": 0,
                "triggers": [_epp_prometheus_trigger(threshold="2")],
            },
        }
    },
    # Direct KEDA with idleReplicaCount=0: scales to zero when the EPP
    # request-rate trigger reports no traffic, and back up once load resumes.
    "scaling-direct-keda-idle": {
        "scaling": {
            "minReplicas": 1,
            "maxReplicas": 3,
            "keda": {
                "pollingInterval": 5,
                "cooldownPeriod": 15,
                "initialCooldownPeriod": 0,
                "idleReplicaCount": 0,
                "triggers": [_epp_prometheus_trigger(threshold="2")],
            },
        }
    },
    # Direct KEDA with a fallback replica count: when the
    # Prometheus scaler repeatedly fails to reach the server (outage), KEDA
    # holds the deployment at `fallback.replicas` instead of scaling to zero.
    "scaling-direct-keda-fallback": {
        "scaling": {
            "minReplicas": 1,
            "maxReplicas": 3,
            "keda": {
                "pollingInterval": 5,
                "cooldownPeriod": 10,
                "initialCooldownPeriod": 0,
                "fallback": {
                    "failureThreshold": 3,
                    "replicas": 1,
                },
                "triggers": [_epp_prometheus_trigger(threshold="2")],
            },
        }
    },
    # Direct KEDA triggers scoped to prefill vs. decode/main pods individually
    # via vllm:num_requests_running, so each role scales based on its own
    # per-pod metric rather than a shared signal.
    "scaling-prefill-direct-keda": {
        "prefill": {
            "scaling": {
                "minReplicas": 1,
                "maxReplicas": 3,
                "keda": {
                    "pollingInterval": 5,
                    "cooldownPeriod": 10,
                    "initialCooldownPeriod": 0,
                    "triggers": [
                        _vllm_running_requests_trigger(
                            "{{ ChildName .ObjectMeta.Name `-kserve-prefill` }}",
                            threshold="1",
                        )
                    ],
                },
            }
        }
    },
    "scaling-decode-direct-keda": {
        "scaling": {
            "minReplicas": 1,
            "maxReplicas": 3,
            "keda": {
                "pollingInterval": 5,
                "cooldownPeriod": 10,
                "initialCooldownPeriod": 0,
                "triggers": [
                    _vllm_running_requests_trigger(
                        "{{ ChildName .ObjectMeta.Name `-kserve` }}",
                        threshold="1",
                    )
                ],
            },
        }
    },
    # Direct KEDA triggers for roles on the DisaggregatedSet backend. Role pods
    # are named <svc>-kserve-pd-<slice>-<revision>-<role>-<group index>.
    "scaling-prefill-ds-keda": {
        "prefill": {
            "scaling": {
                "minReplicas": 1,
                "maxReplicas": 3,
                "keda": {
                    "pollingInterval": 5,
                    "cooldownPeriod": 10,
                    "initialCooldownPeriod": 0,
                    "triggers": [_ds_vllm_running_requests_trigger("prefill")],
                },
            }
        }
    },
    "scaling-decode-ds-keda": {
        "scaling": {
            "minReplicas": 1,
            "maxReplicas": 3,
            "keda": {
                "pollingInterval": 5,
                "cooldownPeriod": 10,
                "initialCooldownPeriod": 0,
                "triggers": [_ds_vllm_running_requests_trigger("decode")],
            },
        }
    },
    "workload-llmd-simulator-kvcache": {
        "replicas": 2,
        "model": {"uri": OPT_125M_MODEL_URI, "name": "facebook/opt-125m"},
        # Important: storage initializer is required for precise-prefix-scorer
        "template": {
            "initContainers": [STORAGE_INITIALIZER_INIT_CONTAINER],
            "containers": [
                {
                    "name": "main",
                    "image": "ghcr.io/llm-d/llm-d-inference-sim:v1.1.0",
                    "command": ["/app/llm-d-inference-sim"],
                    "args": [
                        "--port",
                        "8000",
                        "--model",
                        "{{ .Spec.Model.Name }}",
                        "--mode",
                        "random",
                        "--enable-kvcache",
                        "--block-size",
                        "16",
                        "--zmq-endpoint",
                        "tcp://*:5557",
                        "--hash-seed",
                        "42",
                        "--event-batch-size",
                        "1",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-certfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.crt{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-keyfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.key{{- end }}",
                    ],
                    "env": [
                        {
                            "name": "POD_IP",
                            "valueFrom": {
                                "fieldRef": {
                                    "apiVersion": "v1",
                                    "fieldPath": "status.podIP",
                                },
                            },
                        },
                    ],
                    "resources": {
                        "limits": {"cpu": "1", "memory": "2Gi"},
                        "requests": {"cpu": "20m", "memory": "20Mi"},
                    },
                    "securityContext": LLMD_SIMULATOR_SECURITY_CONTEXT.copy(),
                }
            ],
        },
    },
    # --- Flow Control configurations ---
    "scheduler-flow-control-round-robin": {
        "router": {
            "scheduler": {
                "config": {
                    "inline": {
                        "apiVersion": "llm-d.ai/v1",
                        "kind": "EndpointPickerConfig",
                        "featureGates": ["flowControl"],
                        "plugins": [
                            {"type": "queue-scorer"},
                            {"type": "kv-cache-utilization-scorer"},
                            {
                                "type": "round-robin-fairness-policy",
                                "name": "round-robin",
                            },
                            {
                                "type": "edf-ordering-policy",
                                "name": "edf",
                            },
                            {
                                "type": "slo-deadline-ordering-policy",
                                "name": "slo-deadline",
                            },
                        ],
                        "flowControl": {
                            "priorityBands": [
                                {
                                    "priority": 100,
                                    "fairnessPolicyRef": "round-robin",
                                    "orderingPolicyRef": "edf",
                                },
                                {
                                    "priority": 0,
                                    "fairnessPolicyRef": "round-robin",
                                },
                                {
                                    "priority": -1,
                                    "fairnessPolicyRef": "round-robin",
                                    "orderingPolicyRef": "slo-deadline",
                                },
                            ],
                        },
                        "schedulingProfiles": [
                            {
                                "name": "default",
                                "plugins": [
                                    {"pluginRef": "queue-scorer", "weight": 2},
                                    {
                                        "pluginRef": "kv-cache-utilization-scorer",
                                        "weight": 2,
                                    },
                                ],
                            },
                        ],
                    },
                },
            },
        },
    },
    # Top-level saturationDetector, removed in llm-d-router v0.11.0: the EPP boots
    # only if the controller takes it off the top level.
    "scheduler-flow-control-legacy-saturation-detector": {
        "router": {
            "scheduler": {
                "config": {
                    "inline": {
                        "apiVersion": "llm-d.ai/v1alpha1",
                        "kind": "EndpointPickerConfig",
                        "featureGates": ["flowControl"],
                        "plugins": [
                            {"type": "queue-scorer"},
                            {"type": "kv-cache-utilization-scorer"},
                            {"type": "concurrency-detector"},
                        ],
                        "saturationDetector": {
                            "pluginRef": "concurrency-detector",
                        },
                        "schedulingProfiles": [
                            {
                                "name": "default",
                                "plugins": [
                                    {"pluginRef": "queue-scorer", "weight": 2},
                                    {
                                        "pluginRef": "kv-cache-utilization-scorer",
                                        "weight": 2,
                                    },
                                ],
                            },
                        ],
                    },
                },
            },
        },
    },
    # Saturated by one in-flight request per endpoint, so with one simulator
    # replica every further request waits in the flow control queue.
    "scheduler-flow-control-one-slot": {
        "router": {
            "scheduler": {
                "config": {
                    "inline": {
                        "apiVersion": "llm-d.ai/v1",
                        "kind": "EndpointPickerConfig",
                        "featureGates": ["flowControl"],
                        "plugins": [
                            {"type": "queue-scorer"},
                            {
                                "type": "concurrency-detector",
                                "parameters": {"maxConcurrency": 1},
                            },
                        ],
                        "flowControl": {
                            # Set the queue limits explicitly. When unset, newer
                            # routers use the pool's capacity as the limit. Here
                            # that is 1 request, so the requests a test queues
                            # would be rejected with 429.
                            "maxRequests": "100",
                            "defaultPriorityBand": {"maxRequests": "100"},
                            "saturationDetector": {
                                "pluginRef": "concurrency-detector",
                            },
                        },
                        "schedulingProfiles": [
                            {
                                "name": "default",
                                "plugins": [{"pluginRef": "queue-scorer"}],
                            },
                        ],
                    },
                },
            },
        },
    },
    "tracing-enabled": {
        "tracing": {
            "exporterEndpoint": "http://jaeger.observability.svc.cluster.local:4317",
            "sampler": "parentbased_traceidratio",
            "samplerArg": "1.0",
            "exporter": "otlp",
        }
    },
}

# Fixed latency: 400 ms to the first token, then 100 ms per token, so a request's
# duration follows from its max_tokens (with ignore_eos).
LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator-latency"] = copy.deepcopy(
    LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator"]
)
LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator-latency"]["template"][
    "containers"
][0]["args"] += ["--time-to-first-token", "400ms", "--inter-token-latency", "100ms"]

# What a simulator reports once it is given fixed metrics. The queue stays below
# the saturation thresholds, so requests are still served.
SIMULATOR_FAKE_QUEUE_SIZE = 3
SIMULATOR_FAKE_METRICS = json.dumps(
    {
        "running-requests": 1,
        "waiting-requests": SIMULATOR_FAKE_QUEUE_SIZE,
        "kv-cache-usage": 0.25,
    }
)

# Reports the fixed metrics on the port that serves requests.
LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator-fake-metrics"] = copy.deepcopy(
    LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator"]
)
LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator-fake-metrics"]["template"][
    "containers"
][0]["args"] += ["--fake-metrics", SIMULATOR_FAKE_METRICS]

# Serves requests on 8000 with its real metrics, an empty queue, and reports the
# fixed metrics from a second simulator on another port. What the scheduler
# reports then tells which port it scrapes.
SIMULATOR_METRICS_PORT = 8002
LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator-metrics-port"] = copy.deepcopy(
    LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator"]
)
_metrics_simulator = copy.deepcopy(
    LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator"]["template"]["containers"][0]
)
_metrics_simulator["name"] = "metrics"
_metrics_simulator["args"] = [
    str(SIMULATOR_METRICS_PORT) if arg == "8000" else arg
    for arg in _metrics_simulator["args"]
] + ["--fake-metrics", SIMULATOR_FAKE_METRICS]
_metrics_simulator["resources"] = {
    "limits": {"cpu": "500m", "memory": "512Mi"},
    "requests": {"cpu": "50m", "memory": "256Mi"},
}
# The presets mount the serving certificate into the main container only.
_metrics_simulator["volumeMounts"] = [
    {"name": "tls-certs", "mountPath": "/var/run/kserve/tls", "readOnly": True}
]
LLMINFERENCESERVICE_CONFIGS["workload-llmd-simulator-metrics-port"]["template"][
    "containers"
].append(_metrics_simulator)

LLMINFERENCESERVICE_CONFIGS["scheduler-model-server-metrics-port"] = {
    "router": {
        "scheduler": {
            "template": {
                "containers": [
                    {
                        "name": "main",
                        "args": [
                            # These replace the args scheduler-prometheus-scrape
                            # sets, so they are repeated for epp_metrics.
                            "--metrics-endpoint-auth=false",
                            "--metrics-cert-dir=",
                            f"--model-server-metrics-port={SIMULATOR_METRICS_PORT}",
                        ],
                    }
                ],
            },
        },
    },
}


def _setup_test_case_service(
    kserve_client, tc, test_node_name, namespace, peer_index=None
):
    """Create LLMInferenceServiceConfigs and build the LLMInferenceService for a TestCase.

    Returns a list of created config names for cleanup tracking.
    """
    missing_refs = [
        ref for ref in tc.base_refs if ref not in LLMINFERENCESERVICE_CONFIGS
    ]
    if missing_refs:
        raise ValueError(
            f"Missing base_refs in LLMINFERENCESERVICE_CONFIGS: {missing_refs}"
        )
    if not tc.service_name:
        suffix = f"-peer-{peer_index}" if peer_index is not None else ""
        tc.service_name = generate_service_name(test_node_name + suffix, tc.base_refs)
    if tc.model_name == "default/model":
        tc.model_name = _get_model_name_from_configs(tc.base_refs)
    elif "{namespace}" in tc.model_name:
        tc.model_name = tc.model_name.format(namespace=namespace)

    created_configs = []
    unique_base_refs = []
    for base_ref in tc.base_refs:
        unique_config_name = generate_k8s_safe_suffix(base_ref, [tc.service_name])
        unique_base_refs.append(unique_config_name)

        config = LLMINFERENCESERVICE_CONFIGS[base_ref]
        spec = config(namespace) if callable(config) else copy.deepcopy(config)

        unique_config_body = {
            "apiVersion": "serving.kserve.io/v1alpha1",
            "kind": "LLMInferenceServiceConfig",
            "metadata": {
                "name": unique_config_name,
                "namespace": namespace,
            },
            "spec": spec,
        }

        _create_or_update_llmisvc_config(kserve_client, unique_config_body, namespace)
        created_configs.append(unique_config_name)

    tc.llm_service = V1alpha1LLMInferenceService(
        api_version="serving.kserve.io/v1alpha1",
        kind="LLMInferenceService",
        metadata=client.V1ObjectMeta(
            name=tc.service_name,
            namespace=namespace,
            annotations=dict(DEFAULT_LLMISVC_ANNOTATIONS) or None,
        ),
        spec={
            "baseRefs": [{"name": base_ref} for base_ref in unique_base_refs],
        },
    )

    return created_configs


@pytest.fixture(scope="function")
def test_case(request, test_namespace):
    tc = request.param
    ns = test_namespace

    inject_k8s_proxy()

    kserve_client = KServeClient(
        config_file=os.environ.get("KUBECONFIG", "~/.kube/config"),
        client_configuration=client.Configuration(),
    )

    tc.namespace = ns
    for peer in tc.peers:
        peer.namespace = ns

    for func in tc.before_test:
        func(tc)

    _setup_test_case_service(kserve_client, tc, request.node.name, namespace=ns)
    for i, peer in enumerate(tc.peers):
        _setup_test_case_service(
            kserve_client, peer, request.node.name, namespace=ns, peer_index=i
        )

    yield tc

    for func in tc.after_test:
        try:
            func(tc)
        except Exception as after_test_error:
            logger.warning(f"Failed to execute after test hook: {after_test_error}")


def _get_model_name_from_configs(config_names):
    """Extract the model name from model configs (last wins, matching config layering)."""
    model_name = "default/model"
    for config_name in config_names:
        config = LLMINFERENCESERVICE_CONFIGS[config_name]
        if callable(config):
            continue
        if "model" in config and "name" in config["model"]:
            model_name = config["model"]["name"]
    return model_name


_NON_DNS_CHARS = re.compile(r"[^a-z0-9]+")


def _sanitize_for_dns(s: str) -> str:
    """Replace non-DNS characters with hyphens, mirrors sanitizeForDNS in test_namespace.go."""
    return _NON_DNS_CHARS.sub("-", s.lower()).strip("-")


def generate_k8s_safe_suffix(
    base_name: str, extra_parts: Optional[List[str]] = None
) -> str:
    """Generate a Kubernetes-safe name suffix with hash."""
    raw = f"{base_name}-{'-'.join(sorted(extra_parts))}" if extra_parts else base_name
    full_name = _sanitize_for_dns(raw)

    name_hash = hashlib.sha256(full_name.encode()).hexdigest()[:8]

    # TODO: we can't use the real maximum (63), LWS and STS add additional suffixes (ie `-0`) and don't handle that case.
    max_total = 40
    sep = "-"
    max_base = max_total - len(sep) - len(name_hash)
    safe_base = full_name[:max_base].rstrip(sep)

    return f"{safe_base}{sep}{name_hash}"


def generate_service_name(test_name: str, base_refs: List[str]) -> str:
    base_name = test_name.split("[", 1)[0]
    base_name = base_name.replace("test_llm_inference_service", "llmisvc")
    # Include the full pytest node name (with parametrize index) in the hash
    # so that tests sharing the same base_refs get unique service names.
    return generate_k8s_safe_suffix(base_name, [test_name] + base_refs)


def generate_test_id(test_case) -> str:
    """Generate a test ID from base refs."""
    return "-".join(test_case.base_refs)


def create_router_resources(gateways, routes=None, kserve_client=None):
    """Create router resources (gateways and routes). These resources are shared and not deleted.

    The create_or_update functions are idempotent, so multiple tests creating the same
    resource will not cause errors.
    """
    if not kserve_client:
        kserve_client = KServeClient(
            config_file=os.environ.get("KUBECONFIG", "~/.kube/config")
        )

    for gateway in gateways:
        gateway_name = gateway.get("metadata", {}).get("name", "unknown")
        try:
            create_or_update_gateway(kserve_client, gateway)
            logger.info(f"✓ Created/updated Gateway {gateway_name}")
        except Exception as e:
            logger.error(f"❌ Failed to create Gateway {gateway_name}: {e}")
            raise

    for route in routes or []:
        route_name = route.get("metadata", {}).get("name", "unknown")
        try:
            create_or_update_route(kserve_client, route)
            logger.info(f"✓ Created/updated HTTPRoute {route_name}")
        except Exception as e:
            logger.error(f"❌ Failed to create HTTPRoute {route_name}: {e}")
            raise


def _create_or_update_llmisvc_config(kserve_client, llm_config, namespace=None):
    """Create or update an LLMInferenceServiceConfig resource."""
    version = llm_config["apiVersion"].split("/")[1]

    if namespace is None:
        namespace = llm_config.get("metadata", {}).get("namespace", "default")

    name = llm_config.get("metadata", {}).get("name")
    if not name:
        raise ValueError("LLMInferenceServiceConfig must have a name in metadata")

    logger.info(f"Checking LLMInferenceServiceConfig {name} in namespace {namespace}")

    try:
        existing_config = kserve_client.api_instance.get_namespaced_custom_object(
            constants.KSERVE_GROUP,
            version,
            namespace,
            KSERVE_PLURAL_LLMINFERENCESERVICECONFIG,
            name,
        )

        llm_config["metadata"] = existing_config["metadata"]

        outputs = kserve_client.api_instance.replace_namespaced_custom_object(
            constants.KSERVE_GROUP,
            version,
            namespace,
            KSERVE_PLURAL_LLMINFERENCESERVICECONFIG,
            name,
            llm_config,
        )
        logger.info(f"✓ Successfully updated LLMInferenceServiceConfig {name}")
        return outputs

    except client.rest.ApiException as e:
        if e.status == 404:  # Not found - create it
            logger.info(
                f"Resource not found, creating LLMInferenceServiceConfig {name}"
            )
            outputs = kserve_client.api_instance.create_namespaced_custom_object(
                constants.KSERVE_GROUP,
                version,
                namespace,
                KSERVE_PLURAL_LLMINFERENCESERVICECONFIG,
                llm_config,
            )
            logger.info(f"✓ Successfully created LLMInferenceServiceConfig {name}")
            return outputs
        else:
            raise RuntimeError(
                f"Failed to get/create LLMInferenceServiceConfig {name}: {e}"
            ) from e


def inject_k8s_proxy():
    config.load_kube_config()
    proxy_url = os.getenv("HTTPS_PROXY", os.getenv("HTTP_PROXY", None))
    if proxy_url:
        logger.info(f"✅ Using Proxy URL: {proxy_url} for k8s client")
        client.Configuration._default.proxy = proxy_url
    else:
        logger.info("No HTTP proxy configured for k8s client")


def has_istio():
    try:
        client.ApiextensionsV1Api().read_custom_resource_definition(
            "destinationrules.networking.istio.io"
        )
        return True
    except client.ApiException:
        return False


def apply_epp_tls_workaround(ns):
    """Apply Istio DestinationRules for EPP TLS. Idempotent.

    Istio's sidecar proxy enforces mTLS between services by default, but
    the EPP scheduler generates its own self-signed TLS cert rather than
    using Istio mesh certs. Without a DestinationRule, Istio initiates
    mTLS to EPP, EPP presents its self-signed cert, and Istio rejects
    the connection - leaving InferencePool stuck in WaitingForGateway.

    The DestinationRule switches to SIMPLE TLS (accept any server cert)
    for EPP services, bypassing the mTLS mismatch. Only needed on Istio;
    Envoy Gateway handles EPP TLS natively.
    """
    core = client.CoreV1Api()
    api = client.CustomObjectsApi()
    svcs = core.list_namespaced_service(ns)
    for svc in svcs.items:
        if "epp" not in svc.metadata.name:
            continue
        name = f"{svc.metadata.name}-tls"
        body = {
            "apiVersion": "networking.istio.io/v1",
            "kind": "DestinationRule",
            "metadata": {"name": name, "namespace": ns},
            "spec": {
                "host": f"{svc.metadata.name}.{ns}.svc.cluster.local",
                "trafficPolicy": {
                    "tls": {"mode": "SIMPLE", "insecureSkipVerify": True}
                },
            },
        }
        try:
            api.create_namespaced_custom_object(
                "networking.istio.io", "v1", ns, "destinationrules", body
            )
        except client.ApiException as e:
            if e.status == 409:
                api.patch_namespaced_custom_object(
                    "networking.istio.io", "v1", ns, "destinationrules", name, body
                )
            else:
                raise


# Scheduler config YAML used for ConfigMap ref tests
SCHEDULER_CONFIG_YAML = """apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- type: queue-scorer
- type: prefix-cache-scorer
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: queue-scorer
    weight: 2
  - pluginRef: prefix-cache-scorer
    weight: 3
  - pluginRef: max-score-picker
"""


def create_scheduler_configmap(namespace):
    """Create ConfigMap with scheduler configuration."""
    inject_k8s_proxy()
    core_v1 = client.CoreV1Api()

    configmap = client.V1ConfigMap(
        api_version="v1",
        kind="ConfigMap",
        metadata=client.V1ObjectMeta(
            name=SCHEDULER_CONFIGMAP_NAME,
            namespace=namespace,
        ),
        data={
            SCHEDULER_CONFIGMAP_KEY: SCHEDULER_CONFIG_YAML,
        },
    )

    try:
        core_v1.create_namespaced_config_map(
            namespace=namespace,
            body=configmap,
        )
        logger.info(
            f"Created ConfigMap {SCHEDULER_CONFIGMAP_NAME} in namespace {namespace}"
        )
    except client.rest.ApiException as e:
        if e.status == 409:  # Already exists
            core_v1.replace_namespaced_config_map(
                name=SCHEDULER_CONFIGMAP_NAME,
                namespace=namespace,
                body=configmap,
            )
            logger.info(
                f"Updated ConfigMap {SCHEDULER_CONFIGMAP_NAME} in namespace {namespace}"
            )
        else:
            raise


def delete_scheduler_configmap(namespace):
    """Delete ConfigMap with scheduler configuration."""
    inject_k8s_proxy()
    core_v1 = client.CoreV1Api()

    try:
        core_v1.delete_namespaced_config_map(
            name=SCHEDULER_CONFIGMAP_NAME,
            namespace=namespace,
        )
        logger.info(
            f"Deleted ConfigMap {SCHEDULER_CONFIGMAP_NAME} from namespace {namespace}"
        )
    except client.rest.ApiException as e:
        if e.status != 404:  # Ignore not found
            raise


EPP_METRICS_PORT = 9090
_METRIC_SAMPLE = re.compile(r"^(\w+)(?:\{(.*)\})?\s+(\S+)$")
_METRIC_LABEL = re.compile(r'(\w+)="((?:[^"\\]|\\.)*)"')


def epp_metrics(core_api: client.CoreV1Api, namespace: str, name: str) -> str:
    """Prometheus text of every running scheduler pod of the service, read
    through the API server pod proxy. The proxy speaks plain HTTP and sends no
    token, so the service needs the scheduler-prometheus-scrape base ref.
    A missing pod raises rather than reading as no metrics."""
    pods = core_api.list_namespaced_pod(
        namespace,
        label_selector=(
            "app.kubernetes.io/component=llminferenceservice-router-scheduler,"
            f"app.kubernetes.io/name={name}"
        ),
    ).items
    running = [p.metadata.name for p in pods if p.status.phase == "Running"]
    if not running:
        raise AssertionError(
            f"no running scheduler pod for {namespace}/{name} "
            f"(pods: {[p.metadata.name for p in pods]})"
        )
    return "\n".join(
        core_api.connect_get_namespaced_pod_proxy_with_path(
            f"{pod}:{EPP_METRICS_PORT}", namespace, "metrics", _preload_content=False
        ).data.decode()
        for pod in running
    )


def epp_metric_by_priority(
    core_api: client.CoreV1Api, namespace: str, name: str, metric: str
) -> Counter:
    """Sum of an EPP metric per priority label, over all other labels and
    scheduler pods. A series at zero stays in, as a zero count."""
    totals = Counter()
    for labels, value in metric_samples(epp_metrics(core_api, namespace, name), metric):
        totals[labels.get("priority", "")] += value
    return totals


def metric_samples(text: str, metric: str) -> List[Tuple[Dict[str, str], float]]:
    """(labels, value) of each sample of metric in Prometheus text."""
    samples = []
    for line in text.splitlines():
        m = _METRIC_SAMPLE.match(line)
        if m and m.group(1) == metric:
            labels = dict(_METRIC_LABEL.findall(m.group(2) or ""))
            samples.append((labels, float(m.group(3))))
    return samples


INFERENCE_OBJECTIVE_GROUP = "llm-d.ai"
INFERENCE_OBJECTIVE_VERSION = "v1"
INFERENCE_OBJECTIVE_PLURAL = "inferenceobjectives"


def create_inference_objectives(pool_name, objectives, namespace):
    """Create InferenceObjective resources for flow control priority testing.

    Args:
        pool_name: Name of the InferencePool to reference.
        objectives: List of dicts with 'name' and 'priority' keys.
        namespace: Kubernetes namespace to create resources in.
    """
    inject_k8s_proxy()
    api = client.CustomObjectsApi()

    for obj in objectives:
        body = {
            "apiVersion": f"{INFERENCE_OBJECTIVE_GROUP}/{INFERENCE_OBJECTIVE_VERSION}",
            "kind": "InferenceObjective",
            "metadata": {
                "name": obj["name"],
                "namespace": namespace,
            },
            "spec": {
                "poolRefs": [{"name": pool_name}],
                "priority": obj["priority"],
            },
        }
        try:
            api.create_namespaced_custom_object(
                INFERENCE_OBJECTIVE_GROUP,
                INFERENCE_OBJECTIVE_VERSION,
                namespace,
                INFERENCE_OBJECTIVE_PLURAL,
                body,
            )
            logger.info(
                f"Created InferenceObjective {obj['name']} (priority={obj['priority']})"
            )
        except client.rest.ApiException as e:
            if e.status == 409:
                api.replace_namespaced_custom_object(
                    INFERENCE_OBJECTIVE_GROUP,
                    INFERENCE_OBJECTIVE_VERSION,
                    namespace,
                    INFERENCE_OBJECTIVE_PLURAL,
                    obj["name"],
                    body,
                )
                logger.info(
                    f"Updated InferenceObjective {obj['name']} (priority={obj['priority']})"
                )
            else:
                raise


def delete_inference_objectives(names, namespace):
    """Delete InferenceObjective resources."""
    inject_k8s_proxy()
    api = client.CustomObjectsApi()

    for name in names:
        try:
            api.delete_namespaced_custom_object(
                INFERENCE_OBJECTIVE_GROUP,
                INFERENCE_OBJECTIVE_VERSION,
                namespace,
                INFERENCE_OBJECTIVE_PLURAL,
                name,
            )
            logger.info(f"Deleted InferenceObjective {name}")
        except client.rest.ApiException as e:
            if e.status != 404:
                raise


def create_pvc(
    pvc_name=PVC_STORAGE_NAME,
    *,
    namespace,
    storage="2Gi",
):
    """Create a PersistentVolumeClaim for PVC storage tests.

    Uses ReadWriteOnce (universally supported) and no explicit StorageClass
    so it works on KinD, Minikube, and OpenShift with the cluster default.
    """
    inject_k8s_proxy()
    core_v1 = client.CoreV1Api()

    pvc = client.V1PersistentVolumeClaim(
        api_version="v1",
        kind="PersistentVolumeClaim",
        metadata=client.V1ObjectMeta(
            name=pvc_name,
            namespace=namespace,
        ),
        spec=client.V1PersistentVolumeClaimSpec(
            access_modes=["ReadWriteOnce"],
            resources=client.V1VolumeResourceRequirements(
                requests={"storage": storage},
            ),
        ),
    )

    try:
        core_v1.create_namespaced_persistent_volume_claim(
            namespace=namespace,
            body=pvc,
        )
        logger.info(f"Created PVC {pvc_name} in namespace {namespace}")
    except client.rest.ApiException as e:
        if e.status == 409:
            logger.info(f"PVC {pvc_name} already exists in namespace {namespace}")
        else:
            raise


def delete_pvc(
    pvc_name=PVC_STORAGE_NAME,
    *,
    namespace,
):
    """Delete a PersistentVolumeClaim."""
    inject_k8s_proxy()
    core_v1 = client.CoreV1Api()

    try:
        core_v1.delete_namespaced_persistent_volume_claim(
            name=pvc_name,
            namespace=namespace,
        )
        logger.info(f"Deleted PVC {pvc_name} from namespace {namespace}")
    except client.rest.ApiException as e:
        if e.status != 404:
            raise


def _s3_env_from_secret(namespace):
    """Read the S3 credentials secret and return (env_from, env) for a container."""
    core_v1 = client.CoreV1Api()
    try:
        secret = core_v1.read_namespaced_secret(
            name=S3_CREDENTIALS_SECRET,
            namespace=namespace,
        )
    except client.rest.ApiException as e:
        if e.status == 404:
            logger.info(
                f"S3 credentials secret {S3_CREDENTIALS_SECRET} not found, skipping"
            )
            return [], []
        raise

    annotations = secret.metadata.annotations or {}
    env = []
    endpoint = annotations.get("serving.kserve.io/s3-endpoint", "")
    if endpoint:
        scheme = (
            "https"
            if annotations.get("serving.kserve.io/s3-usehttps", "1") != "0"
            else "http"
        )
        env.append(
            client.V1EnvVar(name="AWS_ENDPOINT_URL", value=f"{scheme}://{endpoint}")
        )
    use_https = annotations.get("serving.kserve.io/s3-usehttps")
    if use_https is not None:
        env.append(client.V1EnvVar(name="S3_USE_HTTPS", value=use_https))
    verify_ssl = annotations.get("serving.kserve.io/s3-verifyssl")
    if verify_ssl is not None:
        env.append(client.V1EnvVar(name="S3_VERIFY_SSL", value=verify_ssl))

    env_from = [
        client.V1EnvFromSource(
            secret_ref=client.V1SecretEnvSource(name=S3_CREDENTIALS_SECRET),
        ),
    ]
    return env_from, env


def create_model_download_job(
    job_name=MODEL_DOWNLOAD_JOB_NAME,
    pvc_name=PVC_STORAGE_NAME,
    *,
    namespace,
    model_uri=None,
    downloads=None,
):
    """Create a Kubernetes Job to download model files into a PVC.

    Uses the KServe storage-initializer image with the same args format
    used internally by LocalModelNode. No explicit security context is set
    so the Job works under OpenShift restricted SCCs, KinD, and Minikube.

    downloads takes (uri, sub-path) pairs to place several artifacts in one claim; it
    replaces model_uri, which downloads a single artifact to the claim root.
    """
    if downloads is None:
        downloads = [(model_uri or OPT_125M_MODEL_URI, "")]

    args = []
    for uri, sub_path in downloads:
        args.extend([uri, f"/mnt/models/{sub_path}" if sub_path else "/mnt/models"])

    inject_k8s_proxy()
    batch_v1 = client.BatchV1Api()

    env_from, env = [], []
    if any(uri.startswith("s3://") for uri, _ in downloads):
        env_from, env = _s3_env_from_secret(namespace)

    job = client.V1Job(
        api_version="batch/v1",
        kind="Job",
        metadata=client.V1ObjectMeta(
            name=job_name,
            namespace=namespace,
        ),
        spec=client.V1JobSpec(
            ttl_seconds_after_finished=3600,
            backoff_limit=3,
            template=client.V1PodTemplateSpec(
                spec=client.V1PodSpec(
                    restart_policy="Never",
                    containers=[
                        client.V1Container(
                            name="storage-initializer",
                            image=STORAGE_INITIALIZER_IMAGE,
                            args=args,
                            env=env or None,
                            env_from=env_from or None,
                            volume_mounts=[
                                client.V1VolumeMount(
                                    name="model-storage",
                                    mount_path="/mnt/models",
                                ),
                            ],
                        ),
                    ],
                    volumes=[
                        client.V1Volume(
                            name="model-storage",
                            persistent_volume_claim=client.V1PersistentVolumeClaimVolumeSource(
                                claim_name=pvc_name,
                            ),
                        ),
                    ],
                ),
            ),
        ),
    )

    try:
        batch_v1.create_namespaced_job(
            namespace=namespace,
            body=job,
        )
        logger.info(f"Created model download Job {job_name} in namespace {namespace}")
    except client.rest.ApiException as e:
        if e.status == 409:
            logger.info(
                f"Model download Job {job_name} already exists in namespace {namespace}"
            )
        else:
            raise


def wait_for_job_completion(
    job_name=MODEL_DOWNLOAD_JOB_NAME,
    *,
    namespace,
    timeout=600,
):
    """Wait for a Kubernetes Job to complete successfully."""
    inject_k8s_proxy()
    batch_v1 = client.BatchV1Api()

    deadline = time.time() + timeout
    while time.time() < deadline:
        job = batch_v1.read_namespaced_job(name=job_name, namespace=namespace)

        if job.status.succeeded and job.status.succeeded >= 1:
            logger.info(f"Model download Job {job_name} completed successfully")
            return

        if job.status.failed and job.status.failed >= job.spec.backoff_limit:
            raise RuntimeError(
                f"Model download Job {job_name} failed after {job.status.failed} attempts"
            )

        time.sleep(10)

    raise TimeoutError(
        f"Model download Job {job_name} did not complete within {timeout}s"
    )


def delete_model_download_job(
    job_name=MODEL_DOWNLOAD_JOB_NAME,
    *,
    namespace,
):
    """Delete the model download Job and its pods."""
    inject_k8s_proxy()
    batch_v1 = client.BatchV1Api()

    try:
        batch_v1.delete_namespaced_job(
            name=job_name,
            namespace=namespace,
            body=client.V1DeleteOptions(propagation_policy="Background"),
        )
        logger.info(f"Deleted model download Job {job_name} from namespace {namespace}")
    except client.rest.ApiException as e:
        if e.status != 404:
            raise


def ensure_pvc_with_base_model_and_lora(namespace):
    """Idempotent setup: one PVC holding the base model and a LoRA adapter at sub-paths.

    Both the base model and the adapters reference this single claim, which is the shape
    that used to render one pod Volume per adapter. kubelet keys a non-attachable PVC
    volume by PV name, so the duplicates never appeared as mounted and the pod never left
    Init on Kubernetes 1.34 - no FailedMount event, no timeout, no recovery.
    """
    inject_k8s_proxy()
    batch_v1 = client.BatchV1Api()

    create_pvc(LORA_PVC_STORAGE_NAME, namespace=namespace)

    try:
        job = batch_v1.read_namespaced_job(
            name=LORA_PVC_DOWNLOAD_JOB_NAME,
            namespace=namespace,
        )
        if job.status.succeeded and job.status.succeeded >= 1:
            logger.info("LoRA PVC download Job already completed, skipping")
            return
    except client.rest.ApiException as e:
        if e.status != 404:
            raise

    create_model_download_job(
        LORA_PVC_DOWNLOAD_JOB_NAME,
        LORA_PVC_STORAGE_NAME,
        namespace=namespace,
        downloads=[
            (OPT_125M_MODEL_URI, LORA_PVC_BASE_SUBPATH),
            (LORA_ADAPTER_MODEL_URI, LORA_PVC_ADAPTER_SUBPATH),
        ],
    )
    wait_for_job_completion(LORA_PVC_DOWNLOAD_JOB_NAME, namespace=namespace)


def ensure_pvc_with_model(namespace):
    """Idempotent setup: create PVC and download model if not already done.

    Safe to call from multiple test cases -- skips work that is already complete.
    """
    inject_k8s_proxy()
    batch_v1 = client.BatchV1Api()

    create_pvc(namespace=namespace)

    try:
        job = batch_v1.read_namespaced_job(
            name=MODEL_DOWNLOAD_JOB_NAME,
            namespace=namespace,
        )
        if job.status.succeeded and job.status.succeeded >= 1:
            logger.info("Model download Job already completed, skipping")
            return
    except client.rest.ApiException as e:
        if e.status != 404:
            raise

    create_model_download_job(namespace=namespace)
    wait_for_job_completion(namespace=namespace)
