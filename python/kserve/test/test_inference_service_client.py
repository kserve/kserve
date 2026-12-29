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

from unittest.mock import patch

import pytest
from kubernetes import client

from kserve import V1beta1PredictorSpec
from kserve import V1beta1TFServingSpec
from kserve import V1beta1InferenceServiceSpec
from kserve import V1beta1InferenceService
from kserve import KServeClient
from kserve.api.watch import isvc_watch

kserve_client = KServeClient(config_file="./kserve/test/kubeconfig")

mocked_unit_result = """
{
    "api_version": "serving.kserve.io/v1beta1",
    "kind": "InferenceService",
    "metadata": {
        "name": "flower-sample",
        "namespace": "kubeflow"
    },
    "spec": {
        "predictor": {
            "tensorflow": {
                "storage_uri": "gs://kfserving-samples/models/tensorflow/flowers"
            }
        }
    }
}
 """


def generate_inferenceservice():
    tf_spec = V1beta1TFServingSpec(
        storage_uri="gs://kfserving-samples/models/tensorflow/flowers"
    )
    predictor_spec = V1beta1PredictorSpec(tensorflow=tf_spec)

    isvc = V1beta1InferenceService(
        api_version="serving.kserve.io/v1beta1",
        kind="InferenceService",
        metadata=client.V1ObjectMeta(name="flower-sample"),
        spec=V1beta1InferenceServiceSpec(predictor=predictor_spec),
    )
    return isvc


def test_inferenceservice_client_create():
    """Unit test for kserve create api"""
    with patch(
        "kserve.api.kserve_client.KServeClient.create", return_value=mocked_unit_result
    ):
        isvc = generate_inferenceservice()
        assert mocked_unit_result == kserve_client.create(isvc, namespace="kubeflow")


def test_inferenceservice_client_get():
    """Unit test for kserve get api"""
    with patch(
        "kserve.api.kserve_client.KServeClient.get", return_value=mocked_unit_result
    ):
        assert mocked_unit_result == kserve_client.get(
            "flower-sample", namespace="kubeflow"
        )


def test_inferenceservice_client_watch():
    """Unit test for kserve get api"""
    with patch(
        "kserve.api.kserve_client.KServeClient.get", return_value=mocked_unit_result
    ):
        assert mocked_unit_result == kserve_client.get(
            "flower-sample", namespace="kubeflow", watch=True, timeout_seconds=120
        )


def test_inferenceservice_client_patch():
    """Unit test for kserve patch api"""
    with patch(
        "kserve.api.kserve_client.KServeClient.patch", return_value=mocked_unit_result
    ):
        isvc = generate_inferenceservice()
        assert mocked_unit_result == kserve_client.patch(
            "flower-sample", isvc, namespace="kubeflow"
        )


def test_inferenceservice_client_replace():
    """Unit test for kserve replace api"""
    with patch(
        "kserve.api.kserve_client.KServeClient.replace", return_value=mocked_unit_result
    ):
        isvc = generate_inferenceservice()
        assert mocked_unit_result == kserve_client.replace(
            "flower-sample", isvc, namespace="kubeflow"
        )


def test_inferenceservice_client_delete():
    """Unit test for kserve delete api"""
    with patch(
        "kserve.api.kserve_client.KServeClient.delete", return_value=mocked_unit_result
    ):
        assert mocked_unit_result == kserve_client.delete(
            "flower-sample", namespace="kubeflow"
        )


def test_wait_isvc_ready_watch_timeout():
    """wait_isvc_ready(watch=True) raises RuntimeError when watch expires NotReady"""
    mocked_isvc = {"metadata": {"name": "flower-sample"}, "status": {}}
    with (
        patch("kserve.api.kserve_client.isvc_watch", return_value=False) as mock_watch,
        patch(
            "kserve.api.kserve_client.KServeClient.get", return_value=mocked_isvc
        ) as mock_get,
    ):
        with pytest.raises(RuntimeError) as exc_info:
            kserve_client.wait_isvc_ready(
                "flower-sample", namespace="kubeflow", watch=True, timeout_seconds=5
            )

    assert "Timeout to start the InferenceService flower-sample." in str(exc_info.value)
    assert "for expected generation" not in str(exc_info.value)
    assert str(mocked_isvc) in str(exc_info.value)
    mock_watch.assert_called_once_with(
        name="flower-sample", namespace="kubeflow", timeout_seconds=5, generation=0
    )
    mock_get.assert_called_once_with(
        "flower-sample", namespace="kubeflow", version="v1beta1"
    )


def test_wait_isvc_ready_watch_timeout_expected_generation():
    """wait_isvc_ready(watch=True) includes expected_generation in timeout RuntimeError"""
    mocked_isvc = {
        "metadata": {"name": "flower-sample"},
        "status": {"observedGeneration": 1},
    }
    with (
        patch("kserve.api.kserve_client.isvc_watch", return_value=False) as mock_watch,
        patch(
            "kserve.api.kserve_client.KServeClient.get", return_value=mocked_isvc
        ) as mock_get,
    ):
        with pytest.raises(RuntimeError) as exc_info:
            kserve_client.wait_isvc_ready(
                "flower-sample",
                namespace="kubeflow",
                watch=True,
                timeout_seconds=5,
                expected_generation=2,
            )

    assert (
        "Timeout to start the InferenceService flower-sample for expected generation 2."
        in str(exc_info.value)
    )
    assert str(mocked_isvc) in str(exc_info.value)
    mock_watch.assert_called_once_with(
        name="flower-sample", namespace="kubeflow", timeout_seconds=5, generation=2
    )
    mock_get.assert_called_once_with(
        "flower-sample", namespace="kubeflow", version="v1beta1"
    )


def test_wait_isvc_ready_watch_success():
    """wait_isvc_ready(watch=True) returns None when watch observes Ready"""
    with (
        patch("kserve.api.kserve_client.isvc_watch", return_value=True) as mock_watch,
        patch("kserve.api.kserve_client.KServeClient.get") as mock_get,
    ):
        result = kserve_client.wait_isvc_ready(
            "flower-sample", namespace="kubeflow", watch=True, timeout_seconds=5
        )

    assert result is None
    mock_watch.assert_called_once_with(
        name="flower-sample", namespace="kubeflow", timeout_seconds=5, generation=0
    )
    mock_get.assert_not_called()


def test_isvc_watch_not_ready_returns_false():
    """isvc_watch returns False when watch stream ends without Ready=True"""
    events = [
        {
            "object": {
                "metadata": {"name": "flower-sample"},
                "status": {
                    "observedGeneration": 1,
                    "conditions": [{"type": "Ready", "status": "False"}],
                },
            }
        },
        {
            "object": {
                "metadata": {"name": "flower-sample"},
                "status": {
                    "observedGeneration": 1,
                    "conditions": [{"type": "Ready", "status": "Unknown"}],
                },
            }
        },
    ]
    with (
        patch("kserve.api.watch.k8s_watch.Watch") as mock_watch,
        patch("kserve.api.watch.client.CustomObjectsApi"),
    ):
        mock_watch.return_value.stream.return_value = iter(events)
        assert (
            isvc_watch(name="flower-sample", namespace="kubeflow", timeout_seconds=5)
            is False
        )


@pytest.mark.parametrize("observed_generation", [1, None])
def test_isvc_watch_stale_generation_returns_false(observed_generation):
    """isvc_watch returns False when Ready=True but observedGeneration < generation"""
    status = {"conditions": [{"type": "Ready", "status": "True"}]}
    if observed_generation is not None:
        status["observedGeneration"] = observed_generation
    events = [
        {
            "object": {
                "metadata": {"name": "flower-sample"},
                "status": status,
            }
        }
    ]
    with (
        patch("kserve.api.watch.k8s_watch.Watch") as mock_watch,
        patch("kserve.api.watch.client.CustomObjectsApi"),
    ):
        mock_watch.return_value.stream.return_value = iter(events)
        assert (
            isvc_watch(
                name="flower-sample",
                namespace="kubeflow",
                timeout_seconds=5,
                generation=2,
            )
            is False
        )


@pytest.mark.parametrize(
    "observed_generation,generation",
    [
        (1, 0),
        (None, 0),
        (2, 2),
        (3, 2),
    ],
)
def test_isvc_watch_ready_returns_true(observed_generation, generation):
    """isvc_watch returns True when Ready=True and observedGeneration >= generation"""
    status = {"conditions": [{"type": "Ready", "status": "True"}]}
    if observed_generation is not None:
        status["observedGeneration"] = observed_generation
    events = [
        {
            "object": {
                "metadata": {"name": "flower-sample"},
                "status": status,
            }
        }
    ]
    with (
        patch("kserve.api.watch.k8s_watch.Watch") as mock_watch,
        patch("kserve.api.watch.client.CustomObjectsApi"),
    ):
        mock_watch.return_value.stream.return_value = iter(events)
        assert (
            isvc_watch(
                name="flower-sample",
                namespace="kubeflow",
                timeout_seconds=5,
                generation=generation,
            )
            is True
        )
