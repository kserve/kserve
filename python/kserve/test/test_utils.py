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
import pandas as pd

from kserve.utils.utils import get_predict_response


def test_get_predict_response_preserves_int_column_with_float_column():
    frame = pd.DataFrame({"label": [2**53 + 1, 7], "score": [0.75, 0.25]}, index=[8, 2])
    response = get_predict_response({"instances": [[1], [2]]}, frame, "test_model")
    assert response["predictions"] == [
        {"label": 2**53 + 1, "score": 0.75},
        {"label": 7, "score": 0.25},
    ]
    assert all(isinstance(row["label"], int) for row in response["predictions"])


def test_get_predict_response_keeps_rows_without_columns():
    frame = pd.DataFrame(index=[0, 1])
    response = get_predict_response({"instances": [[1], [2]]}, frame, "test_model")
    assert response["predictions"] == [{}, {}]


def test_get_predict_response_empty_dataframe():
    frame = pd.DataFrame({"label": pd.Series(dtype="int64")})
    response = get_predict_response({"instances": []}, frame, "test_model")
    assert response["predictions"] == []
