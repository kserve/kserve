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

"""How a V1 ``null`` reaches a scikit-learn pipeline that imputes missing values.

See https://github.com/kserve/kserve/issues/6874.
"""

import joblib
import numpy as np
import pandas as pd
import pytest
from kserve.errors import InferenceError
from kserve.protocol.infer_type import InferInput, InferRequest
from sklearn.compose import ColumnTransformer
from sklearn.impute import SimpleImputer
from sklearn.linear_model import LogisticRegression
from sklearn.pipeline import make_pipeline
from sklearn.preprocessing import FunctionTransformer, OneHotEncoder

from sklearnserver import SKLearnModel

ENV_NULL_AS_NAN = "NULL_AS_NAN"

NUMERIC_ROWS = [[0.1, 1.0], [0.2, 1.0], [0.9, 2.0], [0.4, 1.0], [0.8, 2.0], [0.3, 1.0]]
STRING_ROWS = [[n, "blue" if c == 1.0 else "red"] for n, c in NUMERIC_ROWS]
LABELS = [1, 1, 0, 1, 0, 1]


@pytest.fixture(autouse=True)
def predict_proba(monkeypatch):
    monkeypatch.setenv("PREDICT_PROBA", "true")
    monkeypatch.delenv(ENV_NULL_AS_NAN, raising=False)


@pytest.fixture
def opt_in(monkeypatch):
    monkeypatch.setenv(ENV_NULL_AS_NAN, "true")


def _serve(tmp_path, rows, marker, as_frame=False):
    """Fit a pipeline that imputes `marker` in its categorical column, and load it."""
    if as_frame:
        X, num, cat = pd.DataFrame(rows, columns=["num", "cat"]), ["num"], ["cat"]
    else:
        dtype = object if isinstance(rows[0][1], str) else float
        X, num, cat = np.array(rows, dtype=dtype), [0], [1]
    categorical = make_pipeline(
        SimpleImputer(missing_values=marker, strategy="most_frequent"),
        OneHotEncoder(handle_unknown="ignore"),
    )
    pipeline = make_pipeline(
        ColumnTransformer([("num", "passthrough", num), ("cat", categorical, cat)]),
        LogisticRegression(),
    ).fit(X, LABELS)
    joblib.dump(pipeline, tmp_path / "model.joblib")
    model = SKLearnModel("model", str(tmp_path))
    model.load()
    return model


def _score(model, instances):
    """Class-1 probability of each V1 instance."""
    predictions = model.predict({"instances": instances})["predictions"]
    return [row[1] for row in predictions]


def _in_process(model, category):
    """Class-1 probability of [0.3, category] from the pipeline itself.

    A V1 request can't give this reference for strings: without a null, np.array
    turns [0.3, "blue"] into an array of strings, which the numeric column rejects.
    """
    row = np.array([[0.3, category]], dtype=object)
    return model._model.predict_proba(row)[0, 1]


def _dict_instance(num, cat):
    return {"num": [num], "cat": [cat]}


# Default behavior: these scores must not change for models that are already deployed.


@pytest.mark.parametrize(
    "rows, category",
    [(NUMERIC_ROWS, 1.0), (STRING_ROWS, "blue")],
    ids=["numbers", "strings"],
)
def test_default_null_is_an_unknown_category_for_nan_marker(tmp_path, rows, category):
    model = _serve(tmp_path, rows, np.nan)
    unknown = 99.0 if category == 1.0 else "green"
    null = _score(model, [[0.3, None]])[0]
    assert null == pytest.approx(_in_process(model, unknown))
    assert null != pytest.approx(_in_process(model, category))


def test_default_null_is_imputed_for_none_marker(tmp_path):
    model = _serve(tmp_path, STRING_ROWS, None)
    null, imputed = _score(model, [[0.3, None], [0.3, "blue"]])
    assert null == pytest.approx(imputed)


@pytest.mark.parametrize("marker", [np.nan, None], ids=["nan", "none"])
def test_default_score_does_not_depend_on_the_batch(tmp_path, marker):
    model = _serve(tmp_path, STRING_ROWS, marker)
    alone = _score(model, [[0.3, None]])[0]
    assert _score(model, [[0.3, None], [0.3, "blue"]])[0] == pytest.approx(alone)
    assert _score(model, [[0.3, "blue"], [0.3, None]])[1] == pytest.approx(alone)


# Opt-in behavior: null is scored as a missing value.


def test_opt_in_null_scores_like_v2_nan(tmp_path, opt_in):
    model = _serve(tmp_path, NUMERIC_ROWS, np.nan)
    request = InferRequest(
        model_name="model",
        infer_inputs=[
            InferInput(name="x", shape=[1, 2], datatype="FP64", data=[0.3, np.nan])
        ],
    )
    response, _ = model.predict(request).to_rest()
    v2_score = response["outputs"][0]["data"][1]
    assert _score(model, [[0.3, None]])[0] == pytest.approx(v2_score)


@pytest.mark.parametrize(
    "instances, index",
    [
        ([[0.3, None]], 0),
        ([[0.3, None], [0.3, "blue"]], 0),
        ([[0.3, "red"], [0.3, None]], 1),
    ],
    ids=["alone", "first", "last"],
)
def test_opt_in_null_is_imputed_in_any_batch(tmp_path, opt_in, instances, index):
    model = _serve(tmp_path, STRING_ROWS, np.nan)
    imputed = _in_process(model, "blue")
    assert _score(model, instances)[index] == pytest.approx(imputed)


def test_opt_in_null_is_imputed_in_dict_instances(tmp_path, opt_in):
    model = _serve(tmp_path, STRING_ROWS, np.nan, as_frame=True)
    null, imputed = _score(
        model, [_dict_instance(0.3, None), _dict_instance(0.3, "blue")]
    )
    assert null == pytest.approx(imputed)


@pytest.mark.parametrize(
    "rows, as_frame, instance",
    [
        (NUMERIC_ROWS, False, [0.3, 2.0]),
        (STRING_ROWS, True, _dict_instance(0.3, "red")),
    ],
    ids=["list", "dict"],
)
def test_opt_in_leaves_requests_without_null_alone(
    tmp_path, monkeypatch, rows, as_frame, instance
):
    model = _serve(tmp_path, rows, np.nan, as_frame=as_frame)
    default = _score(model, [instance])
    monkeypatch.setenv(ENV_NULL_AS_NAN, "true")
    assert _score(model, [instance]) == default


def _serve_encoder_only(tmp_path, as_frame=False):
    """Fit a pipeline with no imputer: OneHotEncoder(handle_unknown="ignore")
    handles NaN itself, trained on a string column."""
    if as_frame:
        X, num, cat = (
            pd.DataFrame(STRING_ROWS, columns=["num", "cat"]),
            ["num"],
            ["cat"],
        )
    else:
        X, num, cat = np.array(STRING_ROWS, dtype=object), [0], [1]
    pipeline = make_pipeline(
        ColumnTransformer(
            [
                ("num", "passthrough", num),
                ("cat", OneHotEncoder(handle_unknown="ignore"), cat),
            ]
        ),
        LogisticRegression(),
    ).fit(X, LABELS)
    joblib.dump(pipeline, tmp_path / "model.joblib")
    model = SKLearnModel("model", str(tmp_path))
    model.load()
    return model


def test_opt_in_numeric_function_transformer_pipeline(tmp_path, monkeypatch):
    # With NULL_AS_NAN=true a null-free payload is a strict no-op, so
    # FunctionTransformer(np.log1p) keeps working (manpreet712's report).
    # A request that contains a null keeps object dtype, so a numeric
    # transformer placed before the imputer fails on it, exactly as it does
    # with the flag off (aykumar21's accepted trade-off).
    pipeline = make_pipeline(
        FunctionTransformer(np.log1p),
        SimpleImputer(missing_values=np.nan, strategy="mean"),
        LogisticRegression(),
    ).fit(np.array(NUMERIC_ROWS, dtype=float), LABELS)
    joblib.dump(pipeline, tmp_path / "model.joblib")
    model = SKLearnModel("model", str(tmp_path))
    model.load()

    default = _score(model, [[0.3, 2.0]])
    with pytest.raises(InferenceError):
        _score(model, [[0.3, None]])
    monkeypatch.setenv(ENV_NULL_AS_NAN, "true")
    assert _score(model, [[0.3, 2.0]]) == default
    with pytest.raises(InferenceError):
        _score(model, [[0.3, None]])


@pytest.mark.parametrize(
    "instances, index",
    [
        ([[0.3, None]], 0),
        ([[0.3, None], [0.3, "blue"]], 0),
        ([[0.3, "red"], [0.3, None]], 1),
    ],
    ids=["alone", "first", "last"],
)
def test_opt_in_encoder_only_pipeline_handles_null(tmp_path, opt_in, instances, index):
    # Regression for aykumar21's report on the PR: with no imputer in the
    # pipeline, a null-containing batch must keep object dtype with NaN in
    # place, so the encoder scores NaN as an unknown category instead of
    # failing with "ufunc 'isnan' not supported".
    model = _serve_encoder_only(tmp_path)
    expected = model._model.predict_proba(np.array([[0.3, np.nan]], dtype=object))[0, 1]
    assert _score(model, instances)[index] == pytest.approx(expected)


def test_opt_in_encoder_only_pipeline_handles_null_in_dict_instances(tmp_path, opt_in):
    model = _serve_encoder_only(tmp_path, as_frame=True)
    reference = pd.DataFrame({"num": [0.3], "cat": pd.Series([np.nan], dtype=object)})
    expected = model._model.predict_proba(reference)[0, 1]
    assert _score(model, [_dict_instance(0.3, None)])[0] == pytest.approx(expected)
