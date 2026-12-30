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


@pytest.mark.parametrize("initial_status", [None, {}])
def test_isvc_watch_processes_ready_update_without_sleep(initial_status):
    initial = {"metadata": {"name": "flower-sample"}}
    if initial_status is not None:
        initial["status"] = initial_status
    events = [
        {"object": initial},
        {"object": _ready_isvc()},
    ]
    with (
        patch("kserve.api.watch.k8s_watch.Watch") as mock_watch,
        patch("kserve.api.watch.client.CustomObjectsApi"),
        patch("time.sleep") as mock_sleep,
    ):
        mock_watch.return_value.stream.return_value = iter(events)
        assert isvc_watch(name="flower-sample", namespace="kubeflow") is True
        mock_sleep.assert_not_called()


@pytest.mark.parametrize(
    "traffic",
    [
        {"revisionName": "flower-sample-predictor-00001", "percent": 100},
        {
            "revisionName": "flower-sample-predictor-00001",
            "latestRevision": False,
            "percent": 100,
        },
        {
            "revisionName": "flower-sample-predictor-00001",
            "latestRevision": True,
            "percent": 100,
        },
    ],
)
def test_isvc_watch_accepts_optional_latest_revision(traffic):
    service = _ready_isvc()
    service["status"]["components"] = {"predictor": {"traffic": [traffic]}}
    with (
        patch("kserve.api.watch.k8s_watch.Watch") as mock_watch,
        patch("kserve.api.watch.client.CustomObjectsApi"),
    ):
        mock_watch.return_value.stream.return_value = iter([{"object": service}])
        assert isvc_watch(name="flower-sample", namespace="kubeflow") is True


def test_wait_isvc_ready_zero_budget_does_not_start_watch():
    clock = FakeClock()

    def watch_side_effect(**kwargs):
        clock.now += kwargs["timeout_seconds"]
        return False

    with (
        patch("kserve.api.kserve_client.time", clock),
        patch(
            "kserve.api.kserve_client.isvc_watch", side_effect=watch_side_effect
        ) as mock_watch,
        patch(
            "kserve.api.kserve_client.KServeClient.get",
            return_value=_not_ready_isvc(),
        ),
    ):
        with pytest.raises(RuntimeError, match="Timeout"):
            kserve_client.wait_isvc_ready(
                "flower-sample", namespace="kubeflow", watch=True, timeout_seconds=0
            )
        mock_watch.assert_not_called()
        assert clock.now == 1000.0


class FakeClock:
    """Deterministic stand-in for the ``time`` module used by the client."""

    def __init__(self, start=1000.0):
        self.now = start
        self.sleeps = []

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.sleeps.append(seconds)
        self.now += seconds


def _not_ready_isvc(observed_generation=None):
    status = {}
    if observed_generation is not None:
        status["observedGeneration"] = observed_generation
    return {"metadata": {"name": "flower-sample"}, "status": status}


def _ready_isvc(observed_generation=1):
    return {
        "metadata": {"name": "flower-sample"},
        "status": {
            "observedGeneration": observed_generation,
            "conditions": [{"type": "Ready", "status": "True"}],
        },
    }


def test_wait_isvc_ready_watch_timeout():
    """wait_isvc_ready(watch=True) raises RuntimeError only once the deadline passed"""
    mocked_isvc = _not_ready_isvc()
    clock = FakeClock()

    def short_watch(**kwargs):
        # the stream closes early, after consuming 2s of the requested time
        clock.now += 2
        return False

    with (
        patch("kserve.api.kserve_client.time", clock),
        patch(
            "kserve.api.kserve_client.isvc_watch", side_effect=short_watch
        ) as mock_watch,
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
    # it re-watched with the remaining time and never exceeded the deadline
    watch_timeouts = [c.kwargs["timeout_seconds"] for c in mock_watch.call_args_list]
    assert watch_timeouts[0] == 5
    assert watch_timeouts == sorted(watch_timeouts, reverse=True)
    assert watch_timeouts == [5, 2]
    assert clock.now - 1000.0 >= 5
    # finite number of re-checks (one per watch) plus the final get for the message
    assert mock_get.call_count == len(watch_timeouts) + 1
    mock_get.assert_called_with(
        "flower-sample", namespace="kubeflow", version="v1beta1"
    )


def test_wait_isvc_ready_watch_timeout_expected_generation():
    """wait_isvc_ready(watch=True) includes expected_generation in timeout RuntimeError"""
    mocked_isvc = _not_ready_isvc(observed_generation=1)
    clock = FakeClock()

    def full_watch(**kwargs):
        # a well-behaved watch that runs for the whole requested time
        clock.now += kwargs["timeout_seconds"]
        return False

    with (
        patch("kserve.api.kserve_client.time", clock),
        patch(
            "kserve.api.kserve_client.isvc_watch", side_effect=full_watch
        ) as mock_watch,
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
    # one get for the final readiness re-check, one for the error message
    assert mock_get.call_count == 2
    assert clock.sleeps == []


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


def test_wait_isvc_ready_watch_closed_early_but_ready():
    """watch closes before the deadline; the re-check finds the isvc Ready"""
    clock = FakeClock()

    def short_watch(**kwargs):
        clock.now += 240
        return False

    with (
        patch("kserve.api.kserve_client.time", clock),
        patch(
            "kserve.api.kserve_client.isvc_watch", side_effect=short_watch
        ) as mock_watch,
        patch(
            "kserve.api.kserve_client.KServeClient.get", return_value=_ready_isvc()
        ) as mock_get,
    ):
        result = kserve_client.wait_isvc_ready(
            "flower-sample", namespace="kubeflow", watch=True, timeout_seconds=600
        )

    assert result is None
    mock_watch.assert_called_once_with(
        name="flower-sample", namespace="kubeflow", timeout_seconds=600, generation=0
    )
    mock_get.assert_called_once_with(
        "flower-sample", namespace="kubeflow", version="v1beta1"
    )
    assert clock.sleeps == []


def test_wait_isvc_ready_watch_closed_early_stale_generation_rewatches():
    """a Ready isvc with an older observedGeneration must not end the wait"""
    clock = FakeClock()
    watch_results = iter([False, True])

    def watch_side_effect(**kwargs):
        clock.now += 10
        return next(watch_results)

    with (
        patch("kserve.api.kserve_client.time", clock),
        patch(
            "kserve.api.kserve_client.isvc_watch", side_effect=watch_side_effect
        ) as mock_watch,
        patch(
            "kserve.api.kserve_client.KServeClient.get",
            return_value=_ready_isvc(observed_generation=1),
        ),
    ):
        kserve_client.wait_isvc_ready(
            "flower-sample",
            namespace="kubeflow",
            watch=True,
            timeout_seconds=60,
            expected_generation=2,
        )

    assert mock_watch.call_count == 2
    assert all(c.kwargs["generation"] == 2 for c in mock_watch.call_args_list)


def test_wait_isvc_ready_watch_closed_early_then_rewatch_succeeds():
    """watch closes early while NotReady; a new watch with the remaining time succeeds"""
    clock = FakeClock()
    watch_results = iter([False, True])

    def watch_side_effect(**kwargs):
        clock.now += 240
        return next(watch_results)

    with (
        patch("kserve.api.kserve_client.time", clock),
        patch(
            "kserve.api.kserve_client.isvc_watch", side_effect=watch_side_effect
        ) as mock_watch,
        patch(
            "kserve.api.kserve_client.KServeClient.get",
            return_value=_not_ready_isvc(),
        ) as mock_get,
    ):
        result = kserve_client.wait_isvc_ready(
            "flower-sample", namespace="kubeflow", watch=True, timeout_seconds=600
        )

    assert result is None
    assert mock_watch.call_count == 2
    first, second = mock_watch.call_args_list
    assert first.kwargs["timeout_seconds"] == 600
    # remaining time (minus the short restart backoff) is passed to the new watch
    assert second.kwargs["timeout_seconds"] == 600 - 240 - 1
    assert clock.sleeps == [1]
    # only the re-check after the first (early) close
    mock_get.assert_called_once_with(
        "flower-sample", namespace="kubeflow", version="v1beta1"
    )


@pytest.mark.parametrize("expected_generation", [None, 2])
def test_wait_isvc_ready_watch_ready_during_last_backoff(expected_generation):
    """watch closes with <1s left; the isvc turns Ready during the backoff sleep"""
    clock = FakeClock()
    ready_at = clock.now + 5

    def short_watch(**kwargs):
        clock.now += 4.5
        return False

    def get_side_effect(*args, **kwargs):
        if clock.now >= ready_at:
            return _ready_isvc(observed_generation=2)
        return _not_ready_isvc(observed_generation=2)

    with (
        patch("kserve.api.kserve_client.time", clock),
        patch(
            "kserve.api.kserve_client.isvc_watch", side_effect=short_watch
        ) as mock_watch,
        patch(
            "kserve.api.kserve_client.KServeClient.get",
            side_effect=get_side_effect,
        ) as mock_get,
    ):
        result = kserve_client.wait_isvc_ready(
            "flower-sample",
            namespace="kubeflow",
            watch=True,
            timeout_seconds=5,
            expected_generation=expected_generation,
        )

    assert result is None
    mock_watch.assert_called_once()
    assert clock.sleeps == [0.5]
    # re-check after the watch closed and the final re-check after the backoff
    assert mock_get.call_count == 2


def test_wait_isvc_ready_watch_last_backoff_stale_generation_times_out():
    """the final re-check still honors expected_generation"""
    clock = FakeClock()

    def short_watch(**kwargs):
        clock.now += 4.5
        return False

    with (
        patch("kserve.api.kserve_client.time", clock),
        patch("kserve.api.kserve_client.isvc_watch", side_effect=short_watch),
        patch(
            "kserve.api.kserve_client.KServeClient.get",
            return_value=_ready_isvc(observed_generation=1),
        ),
    ):
        with pytest.raises(RuntimeError, match="for expected generation 2"):
            kserve_client.wait_isvc_ready(
                "flower-sample",
                namespace="kubeflow",
                watch=True,
                timeout_seconds=5,
                expected_generation=2,
            )

    assert clock.sleeps == [0.5]


def test_wait_isvc_ready_watch_immediate_close_does_not_busy_loop():
    """a watch that closes instantly is retried with a pause until the deadline"""
    clock = FakeClock()
    with (
        patch("kserve.api.kserve_client.time", clock),
        patch("kserve.api.kserve_client.isvc_watch", return_value=False) as mock_watch,
        patch(
            "kserve.api.kserve_client.KServeClient.get",
            return_value=_not_ready_isvc(),
        ),
    ):
        with pytest.raises(RuntimeError):
            kserve_client.wait_isvc_ready(
                "flower-sample", namespace="kubeflow", watch=True, timeout_seconds=5
            )

    assert clock.sleeps  # slept between restarts
    assert mock_watch.call_count <= 6
    assert clock.now - 1000.0 == 5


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
