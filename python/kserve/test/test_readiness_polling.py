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


from unittest.mock import Mock, call, patch

import pytest

from kserve import KServeClient


@pytest.mark.parametrize(
    "wait,check",
    [
        (KServeClient.wait_isvc_ready, "is_isvc_ready"),
        (KServeClient.wait_ig_ready, "is_ig_ready"),
    ],
)
@pytest.mark.parametrize("polls", [0, 1, 2])
def test_readiness_is_checked_immediately_and_after_each_interval(wait, check, polls):
    client = Mock(spec=KServeClient)
    ready = getattr(client, check)
    ready.side_effect = [False] * polls + [True]

    with patch("kserve.api.kserve_client.time.sleep") as sleep:
        wait(client, "model", timeout_seconds=10, polling_interval=5)

    assert ready.call_count == polls + 1
    assert sleep.call_args_list == [call(5)] * polls


@pytest.mark.parametrize(
    "wait,check,resource",
    [
        (KServeClient.wait_isvc_ready, "is_isvc_ready", "InferenceService"),
        (KServeClient.wait_ig_ready, "is_ig_ready", "InferenceGraph"),
    ],
)
def test_timeout_still_reports_the_resource(wait, check, resource):
    client = Mock(spec=KServeClient)
    ready = getattr(client, check)
    ready.return_value = False

    with patch("kserve.api.kserve_client.time.sleep") as sleep:
        with pytest.raises(
            RuntimeError, match=f"Timeout to start the {resource} model"
        ):
            wait(client, "model", timeout_seconds=10, polling_interval=5)

    assert ready.call_count == 3
    assert sleep.call_args_list == [call(5), call(5)]
