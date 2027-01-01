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

import os
import time
from collections import Counter
from concurrent.futures import ThreadPoolExecutor

import pytest
import requests
from kserve import KServeClient
from kubernetes import client

from .diagnostic import collect_diagnostics
from .fixtures import (
    create_inference_objectives,
    delete_inference_objectives,
    epp_metric_by_priority,
    epp_metrics,
    inject_k8s_proxy,
    metric_samples,
)
from .logging import log_execution, logger
from .test_llm_inference_service import (
    TestCase,
    assert_flow_control,
    completions_payload,
    create_response_assertion,
    create_llmisvc,
    get_llm_service_url,
    maybe_delete_llmisvc,
    wait_for,
    wait_for_llm_isvc_ready,
    wait_for_model_response,
)

FC_OBJECTIVES = [
    {"name": "fc-high-priority", "priority": 100},
    {"name": "fc-low-priority", "priority": -1},
]
FC_OBJECTIVE_NAMES = [o["name"] for o in FC_OBJECTIVES]

ORDER_OBJECTIVES = {"fc-order-low": 10, "fc-order-high": 100}
# Low, high, then low again: first-come-first-served, newest-first and priority
# order each complete these in a different order.
ARRIVALS = [("fc-order-low", 1), ("fc-order-high", 3), ("fc-order-low", 2)]
# About 6 s at the simulator's 100 ms per token, long enough to queue the
# others behind it.
BLOCKER_TOKENS = 60


@pytest.mark.asyncio(loop_scope="session")
@pytest.mark.parametrize(
    "test_case",
    [
        pytest.param(
            TestCase(
                base_refs=[
                    "router-managed",
                    "scheduler-prometheus-scrape",
                    "scheduler-flow-control-round-robin",
                    "workload-llmd-simulator",
                ],
                prompt="KServe is a",
                service_name="fc-smoke-test",
                payload_formatter=completions_payload,
                response_assertion=create_response_assertion(with_field="choices"),
            ),
            marks=[
                pytest.mark.cluster_cpu,
                pytest.mark.cluster_single_node,
                pytest.mark.llmd_simulator,
                pytest.mark.flow_control,
            ],
            id="flow-control-round-robin",
        ),
        pytest.param(
            TestCase(
                base_refs=[
                    "router-managed",
                    "scheduler-prometheus-scrape",
                    "scheduler-flow-control-legacy-saturation-detector",
                    "workload-llmd-simulator",
                ],
                prompt="KServe is a",
                service_name="fc-legacy-test",
                payload_formatter=completions_payload,
                response_assertion=create_response_assertion(with_field="choices"),
            ),
            marks=[
                pytest.mark.cluster_cpu,
                pytest.mark.cluster_single_node,
                pytest.mark.llmd_simulator,
                pytest.mark.flow_control,
            ],
            id="flow-control-legacy-saturation-detector",
        ),
    ],
    indirect=True,
)
def test_flow_control_smoke(test_case: TestCase, flow_control_auth):
    """Verify that the EPP boots and serves traffic with flow control enabled,
    and counts requests under the fairness ID and objective priority their
    headers name. When a downstream auth provider is available (via the
    flow_control_auth fixture), also verifies the auth -> flow control pipeline.
    """
    inject_k8s_proxy()
    kserve_client = KServeClient(
        config_file=os.environ.get("KUBECONFIG", "~/.kube/config"),
        client_configuration=client.Configuration(),
    )

    service_name = test_case.llm_service.metadata.name
    prefix = test_case.log_prefix
    test_failed = False

    if flow_control_auth:
        if not test_case.llm_service.metadata.annotations:
            test_case.llm_service.metadata.annotations = {}
        test_case.llm_service.metadata.annotations.update(
            flow_control_auth.get("annotations", {})
        )

    try:
        print(f"{prefix} Creating LLMInferenceService {service_name}")
        create_llmisvc(kserve_client, test_case.llm_service)
        print(f"{prefix} Waiting for ready")
        wait_for_llm_isvc_ready(
            kserve_client, test_case.llm_service, test_case.wait_timeout
        )
        assert_flow_control(kserve_client, service_name, test_case.namespace, "Enabled")
        print(f"{prefix} Waiting for model response")
        wait_for_model_response(kserve_client, test_case, test_case.wait_timeout)

        url = get_llm_service_url(kserve_client, test_case.llm_service)
        payload = test_case.payload_formatter(test_case)

        core_api = client.CoreV1Api()

        def assert_counted(headers, label, value):
            resp = requests.post(
                f"{url}/v1/completions",
                json=payload,
                headers=headers,
                timeout=test_case.response_timeout,
            )
            # Not an AssertionError, so wait_for does not retry a failed request.
            if resp.status_code != 200:
                raise RuntimeError(f"{headers} failed: {resp.status_code} {resp.text}")
            metrics = epp_metrics(core_api, test_case.namespace, service_name)
            counted = {
                labels.get(label, "")
                for labels, _ in metric_samples(metrics, "llm_d_epp_request_total")
            }
            assert value in counted, (
                f"{headers}: EPP counted {label} {sorted(counted)}, want {value}"
            )

        for tenant in ["tenant-a", "tenant-b"]:
            print(f"{prefix} Sending request with fairness_id={tenant}")
            assert_counted(
                {"x-llm-d-inference-fairness-id": tenant}, "fairness_id", tenant
            )

        pool_name = f"{service_name}-inference-pool"
        create_inference_objectives(
            pool_name, FC_OBJECTIVES, namespace=test_case.namespace
        )

        for obj in FC_OBJECTIVES:
            print(
                f"{prefix} Sending request with objective={obj['name']} "
                f"(priority={obj['priority']})"
            )
            # The EPP counts a request at priority 0 until it has the objective.
            wait_for(
                lambda o=obj: assert_counted(
                    {"x-llm-d-inference-objective": o["name"]},
                    "priority",
                    str(o["priority"]),
                ),
                timeout=60,
                interval=2,
            )

        if flow_control_auth:
            _verify_auth_pipeline(
                flow_control_auth, kserve_client, test_case, url, payload, prefix
            )

    except Exception as e:
        test_failed = True
        logger.error(f"{prefix} Failed: {e}")
        raise
    finally:
        if flow_control_auth and "cleanup" in flow_control_auth:
            flow_control_auth["cleanup"](kserve_client, service_name)
        delete_inference_objectives(FC_OBJECTIVE_NAMES, namespace=test_case.namespace)
        maybe_delete_llmisvc(kserve_client, test_case.llm_service, test_failed)


@pytest.mark.parametrize(
    "test_case",
    [
        pytest.param(
            TestCase(
                base_refs=[
                    "router-managed",
                    "scheduler-prometheus-scrape",
                    "scheduler-flow-control-one-slot",
                    "workload-llmd-simulator-latency",
                ],
                prompt="KServe is a",
                max_tokens=1,
                service_name="fc-order",
                payload_formatter=completions_payload,
            ),
            marks=[
                pytest.mark.cluster_cpu,
                pytest.mark.cluster_single_node,
                pytest.mark.llmd_simulator,
                pytest.mark.flow_control,
            ],
            id="concurrency-detector-one-slot",
        ),
    ],
    indirect=True,
)
@log_execution
def test_flow_control_serves_higher_priority_first(test_case: TestCase):
    """While one request holds the only slot, requests queue as low, high, low,
    and the EPP still serves every high-priority request first."""
    inject_k8s_proxy()
    kserve_client = KServeClient(
        config_file=os.environ.get("KUBECONFIG", "~/.kube/config"),
        client_configuration=client.Configuration(),
    )
    core_api = client.CoreV1Api()
    name = test_case.llm_service.metadata.name
    namespace = test_case.namespace

    def by_priority(metric):
        return epp_metric_by_priority(core_api, namespace, name, metric)

    def assert_bands():
        bands = by_priority("llm_d_epp_flow_control_capacity_utilization_requests")
        want = {str(p) for p in ORDER_OBJECTIVES.values()}
        assert want <= bands.keys(), (
            f"priority bands {sorted(bands)}, want {sorted(want)}"
        )

    def assert_inflight(n):
        assert_waiting()
        inflight = sum(by_priority("llm_d_epp_inflight_requests").values())
        assert inflight == n, f"{inflight:g} requests in flight, want {n}"

    completed = []
    futures = []

    def send(url, objective, max_tokens=1):
        try:
            resp = requests.post(
                url,
                json={
                    **completions_payload(test_case),
                    "max_tokens": max_tokens,
                    "ignore_eos": True,
                },
                headers={"x-llm-d-inference-objective": objective} if objective else {},
                timeout=test_case.response_timeout,
            )
            status = resp.status_code
            queue_ms = resp.headers.get("x-llm-d-flow-queue-duration-ms")
        except requests.RequestException as e:
            status, queue_ms = repr(e), None
        completed.append((time.monotonic(), objective or "blocker", status, queue_ms))

    def assert_waiting():
        """Fails unless every request sent so far is still waiting. Only the
        blocker returning 200 first is inconclusive: nothing held the queue."""
        for f in futures:
            if f.done():
                f.result()
        if not completed:
            return
        queued = dict(by_priority("llm_d_epp_flow_control_queue_size"))
        returned = [c[1:] for c in completed]
        if all(tag == "blocker" and status == 200 for tag, status, _ in returned):
            pytest.fail(
                f"inconclusive: the blocker returned before the queue filled "
                f"(a slow runner can do this), queued {queued}"
            )
        pytest.fail(
            f"returned before the queue was verified: {returned}, queued {queued}"
        )

    def assert_queued(expected):
        assert_waiting()
        queued = by_priority("llm_d_epp_flow_control_queue_size")
        assert queued == expected, f"queued {dict(queued)}, want {dict(expected)}"

    test_failed = False
    try:
        create_llmisvc(kserve_client, test_case.llm_service)
        wait_for_llm_isvc_ready(
            kserve_client, test_case.llm_service, test_case.wait_timeout
        )
        assert_flow_control(kserve_client, name, namespace, "Enabled")
        wait_for_model_response(kserve_client, test_case, test_case.wait_timeout)
        url = (
            get_llm_service_url(kserve_client, test_case.llm_service)
            + "/v1/completions"
        )

        create_inference_objectives(
            f"{name}-inference-pool",
            [{"name": n, "priority": p} for n, p in ORDER_OBJECTIVES.items()],
            namespace=namespace,
        )
        # A request sent before its priority band exists is queued in band 0.
        wait_for(assert_bands, timeout=60)
        wait_for(lambda: assert_inflight(0), timeout=30)

        expected = Counter()
        with ThreadPoolExecutor(max_workers=1 + sum(n for _, n in ARRIVALS)) as pool:
            futures.append(pool.submit(send, url, None, BLOCKER_TOKENS))
            wait_for(lambda: assert_inflight(1), timeout=30)
            # Each batch is queued before the next is sent, which fixes the arrival order.
            for objective, count in ARRIVALS:
                futures.extend(pool.submit(send, url, objective) for _ in range(count))
                expected[str(ORDER_OBJECTIVES[objective])] += count
                wait_for(lambda: assert_queued(expected), timeout=30)
            for future in futures:
                future.result()

        completed.sort(key=lambda c: c[0])
        logger.info("completed (tag, status, queue ms): %s", [c[1:] for c in completed])
        assert all(status == 200 for _, _, status, _ in completed), [
            c[1:] for c in completed
        ]
        order = [tag for _, tag, _, _ in completed]
        assert order == ["blocker"] + ["fc-order-high"] * 3 + ["fc-order-low"] * 3, (
            f"completion order {order}"
        )
    except (Exception, pytest.fail.Exception):
        test_failed = True
        collect_diagnostics(
            name, namespace, kserve_client=kserve_client, log=logger.info
        )
        raise
    finally:
        maybe_delete_llmisvc(kserve_client, test_case.llm_service, test_failed)


def _verify_auth_pipeline(auth, kserve_client, test_case, url, payload, prefix):
    service_name = test_case.llm_service.metadata.name
    token = auth["setup"](kserve_client, service_name)
    endpoint = f"{url}/v1/completions"

    print(f"{prefix} Verifying unauthenticated request is rejected")
    resp = requests.post(
        endpoint,
        json=payload,
        headers={"Content-Type": "application/json"},
        timeout=test_case.response_timeout,
    )
    assert resp.status_code in [401, 403], (
        f"Expected 401/403 without token, got {resp.status_code}"
    )
    print(f"{prefix} Unauthenticated rejected: {resp.status_code}")

    print(f"{prefix} Verifying authenticated request succeeds")
    resp = None
    for attempt in range(24):
        resp = requests.post(
            endpoint,
            json=payload,
            headers={
                "Content-Type": "application/json",
                "Authorization": f"Bearer {token}",
            },
            timeout=test_case.response_timeout,
        )
        if resp.status_code == 200:
            break
        if resp.status_code in [401, 403, 502, 503, 504]:
            logger.info(
                f"Attempt {attempt + 1}: got {resp.status_code}, "
                "waiting for auth/routing propagation..."
            )
            time.sleep(5)
        else:
            break
    assert resp.status_code == 200, (
        f"Expected 200 with token, got {resp.status_code}: {resp.text}"
    )
    print(f"{prefix} Authenticated request succeeded through flow control")
