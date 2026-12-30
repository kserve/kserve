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

import numpy as np
import pandas as pd

from kserve.utils.utils import get_predict_input


class TestGetPredictInputNullHandling:
    def test_default_preserves_null_as_none(self):
        # Pins today's behavior: a JSON null becomes Python None and the
        # batch goes object-dtype, so np.nan-based imputation misses it.
        result = get_predict_input({"instances": [["a", 1.0], [None, 2.0]]})
        assert result.dtype == object
        assert result[0, 0] == "a"
        assert result[1, 0] is None
        assert result[0, 1] == 1.0
        assert result[1, 1] == 2.0

    def test_opt_in_converts_null_to_nan(self):
        result = get_predict_input(
            {"instances": [["a", 1.0], [None, 2.0]]}, convert_null_to_nan=True
        )
        # A batch holding strings keeps object dtype, since strings cannot
        # cast to float.
        assert result.dtype == object
        missing = result[1, 0]
        assert isinstance(missing, float)
        assert np.isnan(missing)
        assert result[0, 0] == "a"
        assert result[1, 1] == 2.0
        # The missing entry is now visible to np.nan-based missing detection,
        # which is how SimpleImputer(missing_values=np.nan) finds gaps.
        assert (result != result)[1, 0]
        assert not (result != result)[0, 0]

    def test_opt_in_leaves_null_free_numeric_batch_alone(self):
        # Regression for https://github.com/kserve/kserve/pull/6979: with the
        # flag on, a payload without nulls must be a no-op, so numeric
        # transformers such as FunctionTransformer(np.log1p) keep working.
        payload = {"instances": [[0.3, 2.0]]}
        default = get_predict_input(payload)
        result = get_predict_input(payload, convert_null_to_nan=True)
        assert result.dtype == default.dtype == np.float64
        np.testing.assert_array_equal(result, default)
        np.log1p(result)

    def test_opt_in_leaves_null_free_mixed_batch_alone(self):
        # A null-free batch mixing numbers and strings keeps the natural
        # dtype np.array gives it, exactly like the flag-off path.
        payload = {"instances": [[0.3, "red"]]}
        default = get_predict_input(payload)
        result = get_predict_input(payload, convert_null_to_nan=True)
        assert result.dtype == default.dtype
        np.testing.assert_array_equal(result, default)

    def test_opt_in_numeric_batch_with_null_keeps_object_dtype(self):
        result = get_predict_input(
            {"instances": [[1.0, 2.0], [None, 4.0]]}, convert_null_to_nan=True
        )
        # The batch is built exactly as the default path builds it, then None
        # becomes NaN in place: object dtype is kept, so string-trained
        # encoders keep working and large integers survive.
        assert result.dtype == object
        assert np.isnan(result[1, 0])
        assert result[0, 0] == 1.0
        assert result[1, 1] == 4.0

    def test_opt_in_preserves_large_integer_ids(self):
        # An ID above 2**53 must keep its exact value with the flag on; a
        # float64 cast would round it (Greptile's finding on the PR).
        big = 2**53 + 1
        result = get_predict_input(
            {"instances": [[big, None]]}, convert_null_to_nan=True
        )
        assert result.dtype == object
        assert isinstance(result[0, 0], int)
        assert result[0, 0] == big
        assert np.isnan(result[0, 1])

    def test_default_preserves_null_in_dict_instances(self):
        result = get_predict_input({"instances": [{"a": [1.0], "b": [None]}]})
        assert result["a"].iloc[0] == 1.0
        assert result["b"].iloc[0] is None

    def test_opt_in_converts_null_in_dict_instances(self):
        result = get_predict_input(
            {"instances": [{"a": [1.0], "b": [None]}]}, convert_null_to_nan=True
        )
        assert result["a"].iloc[0] == 1.0
        assert isinstance(result["b"].iloc[0], float)
        assert pd.isna(result["b"].iloc[0])
