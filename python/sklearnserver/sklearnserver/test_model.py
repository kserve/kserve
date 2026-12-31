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

from kserve.protocol.infer_type import InferInput, InferRequest
from sklearn import svm
from sklearn import datasets
from sklearnserver import SKLearnModel
import joblib
import pickle
import os
from kserve.errors import ModelMissingError

import pytest
import numpy as np
from sklearn.ensemble import RandomForestClassifier
from sklearn.multioutput import MultiOutputClassifier

_MODEL_DIR = os.path.join(os.path.dirname(__file__), "example_models")
JOBLIB_FILE = [os.path.join(_MODEL_DIR, "joblib", "model"), "model.joblib"]
PICKLE_FILES = [
    [os.path.join(_MODEL_DIR, "pkl", "model"), "model.pkl"],
    [os.path.join(_MODEL_DIR, "pickle", "model"), "model.pickle"],
]
MULTI_DIR = os.path.join(_MODEL_DIR, "multi", "model")
MIXEDTYPE_DIR = os.path.join(_MODEL_DIR, "mixedtype", "model")


@pytest.mark.parametrize("kind", ["single", "equal", "unequal"])
@pytest.mark.parametrize("batch_size", [1, 7])
@pytest.mark.parametrize("binary", [False, True])
def test_probability_output_shapes(tmp_path, monkeypatch, kind, batch_size, binary):
    x, y = datasets.load_iris(return_X_y=True)
    base = RandomForestClassifier(n_estimators=4, random_state=7, n_jobs=1)
    estimator = base if kind == "single" else MultiOutputClassifier(base, n_jobs=1)
    targets = (
        y
        if kind == "single"
        else np.column_stack([y, (y + 1) % 3 if kind == "equal" else y > 0])
    )
    estimator.fit(x, targets)
    joblib.dump(estimator, tmp_path / "model.joblib")
    monkeypatch.setenv("PREDICT_PROBA", "true")
    model = SKLearnModel("multi", str(tmp_path))
    model.load()
    data = x[:batch_size]
    expected = estimator.predict_proba(data)
    request = InferRequest(
        model_name="multi",
        request_id="probability-test",
        infer_inputs=[
            InferInput(name="input", shape=list(data.shape), datatype="FP64", data=data)
        ],
        parameters={"binary_data_output": binary},
    )
    response = model.predict(request)
    assert response.id == "probability-test"
    serialized, header_length = response.to_rest()
    assert isinstance(serialized, bytes if binary else dict)
    assert (header_length is not None) == binary
    arrays = expected if kind == "unequal" else [np.array(expected)]
    assert len(response.outputs) == len(arrays)
    for i, (output, reference) in enumerate(zip(response.outputs, arrays, strict=True)):
        assert output.name == f"output-{i}"
        np.testing.assert_allclose(output.as_numpy(), reference)
    v1 = model.predict({"instances": data.tolist()})["predictions"]
    for actual, reference in zip(v1, expected, strict=True):
        np.testing.assert_allclose(actual, reference)


def create_v2_request(request, model_name=None):
    infer_inputs = []
    parameters = {}
    if len(request) > 0 and isinstance(request[0], dict):
        parameters["content_type"] = "pd"
        dataframe = request[0]
        for key, val in dataframe.items():
            infer_input = InferInput(
                name=key,
                shape=[len(val)],
                datatype=(
                    "INT32" if len(val) > 0 and isinstance(val[0], int) else "BYTES"
                ),
                data=val,
            )

            infer_inputs.append(infer_input)

    infer_request = InferRequest(
        model_name=model_name, infer_inputs=infer_inputs, parameters=parameters
    )
    return infer_request


def _train_sample_model():
    iris = datasets.load_iris()
    X, y = iris.data, iris.target
    sklearn_model = svm.SVC(gamma="scale", probability=True)
    sklearn_model.fit(X, y)
    return sklearn_model, X


def _run_pickle_model(model_dir, model_name):
    sklearn_model, data = _train_sample_model()
    model_file = os.path.join(model_dir, model_name)
    pickle.dump(sklearn_model, open(model_file, "wb"))
    model = SKLearnModel("model", model_dir)
    model.load()
    request = data[0:1].tolist()
    response = model.predict({"instances": request})
    assert response["predictions"] == [0]


def test_model_joblib():
    sklearn_model, data = _train_sample_model()
    model_file = os.path.join(JOBLIB_FILE[0], JOBLIB_FILE[1])
    joblib.dump(value=sklearn_model, filename=model_file)
    model = SKLearnModel("model", JOBLIB_FILE[0])
    model.load()
    request = data[0:1].tolist()
    response = model.predict({"instances": request})
    assert response["predictions"] == [0]

    # test v2 infer call
    infer_input = InferInput(
        name="input-0", shape=[1, 4], datatype="FP32", data=request
    )
    infer_request = InferRequest(model_name="model", infer_inputs=[infer_input])
    infer_response = model.predict(infer_request)
    infer_dict, _ = infer_response.to_rest()
    assert infer_dict["outputs"][0]["data"] == [0]


def test_mixedtype_model_joblib():
    model = SKLearnModel("model", MIXEDTYPE_DIR)
    model.load()
    request = [
        {
            "MSZoning": ["RL"],
            "LotArea": [8450],
            "LotShape": ["Reg"],
            "Utilities": ["AllPub"],
            "YrSold": [2008],
            "Neighborhood": ["CollgCr"],
            "OverallQual": [7],
            "YearBuilt": [2003],
            "SaleType": ["WD"],
            "GarageArea": [548],
        }
    ]
    response = model.predict({"instances": request})
    assert response["predictions"] == [12.202832815138274]

    # test v2 infer call for mixed type input
    infer_request = create_v2_request(request=request, model_name="model")
    infer_response = model.predict(infer_request)
    infer_dict, _ = infer_response.to_rest()
    assert infer_dict["outputs"][0]["data"] == [12.202832815138274]


def test_model_pickle():
    for pickle_file in PICKLE_FILES:
        _run_pickle_model(pickle_file[0], pickle_file[1])


def test_dir_with_no_model():
    model = SKLearnModel("model", _MODEL_DIR)
    with pytest.raises(ModelMissingError):
        model.load()


def test_dir_with_incompatible_model():
    model = SKLearnModel("model", _MODEL_DIR + "/pkl")
    with pytest.raises(ModuleNotFoundError) as e:
        model.load()
    assert "No module named" in str(e.value)


def test_dir_with_two_models():
    model = SKLearnModel("model", MULTI_DIR)
    with pytest.raises(RuntimeError) as e:
        model.load()
    assert "More than one model file is detected" in str(e.value)
