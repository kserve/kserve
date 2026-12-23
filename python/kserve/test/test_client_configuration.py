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

from unittest.mock import patch

import pytest
from kubernetes import client

from kserve import KServeClient
from kserve.api import kserve_client as kserve_client_module

from .test_kubeconfig_dict import KUBECONFIG_DICT

HOST = "https://my-cluster.example.com:6443"
API_KEY = {"authorization": "Bearer my-token"}
KUBECONFIG_HOST = "http://127.0.0.1:8080"


@pytest.fixture
def default_configuration():
    """Restores the process-wide default configuration after the test."""
    saved = client.Configuration.get_default_copy()
    yield
    client.Configuration.set_default(saved)


def api_configurations(kserve_client):
    return [
        api.api_client.configuration
        for api in (
            kserve_client.core_api,
            kserve_client.app_api,
            kserve_client.api_instance,
            kserve_client.hpa_v2_api,
        )
    ]


def new_configuration():
    configuration = client.Configuration()
    configuration.host = HOST
    configuration.api_key = dict(API_KEY)
    return configuration


@pytest.mark.parametrize("in_cluster", [False, True])
def test_client_configuration_is_used_as_is(in_cluster, default_configuration):
    configuration = new_configuration()

    with (
        patch.object(
            kserve_client_module.utils, "is_running_in_k8s", return_value=in_cluster
        ),
        patch.object(kserve_client_module.config, "load_kube_config") as load_file,
        patch.object(
            kserve_client_module.config, "load_incluster_config"
        ) as load_incluster,
    ):
        kserve_client = KServeClient(client_configuration=configuration)

    load_file.assert_not_called()
    load_incluster.assert_not_called()
    for api_configuration in api_configurations(kserve_client):
        assert api_configuration.host == HOST
        assert api_configuration.api_key == API_KEY


@pytest.mark.parametrize(
    "kwargs",
    [
        {"config_file": "./kserve/test/kubeconfig"},
        {"config_dict": KUBECONFIG_DICT},
    ],
)
def test_kubeconfig_is_loaded_into_client_configuration(kwargs, default_configuration):
    configuration = client.Configuration()
    configuration.proxy = "http://proxy.example.com:3128"

    kserve_client = KServeClient(client_configuration=configuration, **kwargs)

    for api_configuration in api_configurations(kserve_client):
        assert api_configuration.host == KUBECONFIG_HOST
        assert api_configuration.proxy == "http://proxy.example.com:3128"


def test_watch_uses_client_configuration(default_configuration):
    kserve_client = KServeClient(client_configuration=new_configuration())

    with patch("kserve.api.watch.k8s_watch.Watch") as watch:
        watch.return_value.stream.return_value = []
        kserve_client.get("flower-sample", namespace="kubeflow", watch=True)

    list_isvc = watch.return_value.stream.call_args.args[0]
    assert list_isvc.__self__ is kserve_client.api_instance
