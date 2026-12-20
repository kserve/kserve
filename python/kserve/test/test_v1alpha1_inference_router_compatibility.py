# Copyright 2026 The KServe Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

import inspect

from kserve import V1alpha1InferenceRouter, V1alpha1InferenceStep
from kserve.configuration import Configuration


def test_previous_positional_constructor_signature_is_preserved():
    steps = [V1alpha1InferenceStep(service_name="model")]
    configuration = Configuration()

    router = V1alpha1InferenceRouter("Sequence", steps, configuration)

    assert router.router_type == "Sequence"
    assert router.steps == steps
    assert router.deadline_millis is None
    assert router.local_vars_configuration is configuration


def test_deadline_millis_is_keyword_only():
    parameter = inspect.signature(V1alpha1InferenceRouter).parameters[
        "deadline_millis"
    ]

    assert parameter.kind is inspect.Parameter.KEYWORD_ONLY


def test_deadline_millis_keyword_argument():
    steps = [
        V1alpha1InferenceStep(service_name="accurate"),
        V1alpha1InferenceStep(service_name="fast"),
    ]

    router = V1alpha1InferenceRouter("Fallback", steps, deadline_millis=190)

    assert router.router_type == "Fallback"
    assert router.deadline_millis == 190
    assert router.to_dict()["deadline_millis"] == 190
