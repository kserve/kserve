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

from kserve.configuration import Configuration
from kserve.models import (
    V1alpha1StorageContainerPodMetadata,
    V1alpha1StorageContainerSpec,
)


def test_pod_metadata_preserves_positional_arguments():
    configuration = Configuration()
    metadata = V1alpha1StorageContainerPodMetadata(labels={"team": "inference"})
    spec = V1alpha1StorageContainerSpec(
        {}, [], False, "localModelDownloadJob", configuration, pod_metadata=metadata
    )

    assert spec.supported_uri_formats == []
    assert spec.supports_multi_model_download is False
    assert spec.workload_type == "localModelDownloadJob"
    assert spec.local_vars_configuration is configuration
    assert spec.pod_metadata.labels == {"team": "inference"}
