# Field checks

InferenceService uses `spec.predictor.model.storageUri` and `modelFormat.name`. LLMInferenceService uses `spec.model.uri`. Check the installed version with kubectl explain before translating fields.

For `pvc://model-store/triton`, verify the model-store claim in the target namespace and the triton directory on it. For `gs://` check the storage initializer's access. For `hf://` verify repository access and token configuration without exposing token values.
