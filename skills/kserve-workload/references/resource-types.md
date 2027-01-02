# Choose the API

Use InferenceService for a single predictor. For dedicated LLM scheduling or routing, start with [LLMInferenceService](../assets/llm-inference-service.yaml). Verify the separate LLM controller and v1alpha2 CRD are installed. Its main container is named `main`.

Use [ServingRuntime](../assets/serving-runtime.yaml) for a namespace-specific server. Set the sklearn predictor's `model.runtime` to `iris-runtime` to opt in. Match the server image to the installed release.

Use [InferenceGraph](../assets/inference-graph.yaml) to compose services. Deploy sklearn-iris in the same namespace first. In a Sequence, check that each output matches the next input before adding another step.
