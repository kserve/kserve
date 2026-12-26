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

import os

import pytest
from kserve import KServeClient
from kubernetes import client

from .fixtures import (
    SIMULATOR_FAKE_QUEUE_SIZE,
    epp_metrics,
    inject_k8s_proxy,
    metric_samples,
)
from .logging import logger
from .test_llm_inference_service import (
    TestCase,
    completions_payload,
    create_llmisvc,
    create_response_assertion,
    maybe_delete_llmisvc,
    wait_for,
    wait_for_llm_isvc_ready,
    wait_for_model_response,
)


@pytest.mark.parametrize(
    "test_case",
    [
        pytest.param(
            TestCase(
                base_refs=[
                    "router-managed",
                    "scheduler-prometheus-scrape",
                    "workload-llmd-simulator-fake-metrics",
                ],
                prompt="KServe is a",
                service_name="sched-metrics",
                payload_formatter=completions_payload,
                response_assertion=create_response_assertion(with_field="choices"),
            ),
            marks=[
                pytest.mark.cluster_cpu,
                pytest.mark.cluster_single_node,
                pytest.mark.llmd_simulator,
            ],
            id="serving-port",
        ),
        pytest.param(
            TestCase(
                base_refs=[
                    "router-managed",
                    "scheduler-prometheus-scrape",
                    "scheduler-model-server-metrics-port",
                    "workload-llmd-simulator-metrics-port",
                ],
                prompt="KServe is a",
                service_name="sched-metrics-port",
                payload_formatter=completions_payload,
                response_assertion=create_response_assertion(with_field="choices"),
            ),
            marks=[
                pytest.mark.cluster_cpu,
                pytest.mark.cluster_single_node,
                pytest.mark.llmd_simulator,
            ],
            id="model-server-metrics-port",
        ),
    ],
    indirect=True,
)
def test_scheduler_scrapes_model_server_metrics(test_case: TestCase):
    """The scheduler picks an endpoint from the load it scrapes off the model
    servers, so a scrape that stops working degrades routing while requests keep
    succeeding. The simulator reports a fixed queue size; the scheduler must
    report the same for the pool, from the serving port and from the port
    --model-server-metrics-port names.
    """
    inject_k8s_proxy()
    kserve_client = KServeClient(
        config_file=os.environ.get("KUBECONFIG", "~/.kube/config"),
        client_configuration=client.Configuration(),
    )

    service_name = test_case.llm_service.metadata.name
    prefix = test_case.log_prefix
    test_failed = False

    try:
        print(f"{prefix} Creating LLMInferenceService {service_name}")
        create_llmisvc(kserve_client, test_case.llm_service)
        print(f"{prefix} Waiting for ready")
        wait_for_llm_isvc_ready(
            kserve_client, test_case.llm_service, test_case.wait_timeout
        )
        print(f"{prefix} Waiting for model response")
        wait_for_model_response(kserve_client, test_case, test_case.wait_timeout)

        core_api = client.CoreV1Api()

        def assert_scraped():
            metrics = epp_metrics(core_api, test_case.namespace, service_name)
            queue_sizes = [
                value
                for _, value in metric_samples(metrics, "llm_d_epp_average_queue_size")
            ]
            assert queue_sizes == [SIMULATOR_FAKE_QUEUE_SIZE], (
                f"scheduler reports pool queue sizes {queue_sizes}, "
                f"want [{SIMULATOR_FAKE_QUEUE_SIZE}] as the model server reports"
            )

        print(f"{prefix} Waiting for the scheduler to report the model server queue")
        wait_for(assert_scraped, timeout=120, interval=5)

    except Exception as e:
        test_failed = True
        logger.error(f"{prefix} Failed: {e}")
        raise
    finally:
        maybe_delete_llmisvc(kserve_client, test_case.llm_service, test_failed)
