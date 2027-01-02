# Runtime selection

Check installed ServingRuntime and ClusterServingRuntime objects for supportedModelFormats, protocolVersions and autoSelect.

| Input | Example | Check |
| --- | --- | --- |
| Serialized estimator | [sklearn](../assets/inference-service-sklearn.yaml) | Match training and serving library versions |
| Triton repository | [Triton](../assets/inference-service-triton.yaml) | Mount the repository root with versioned model directories |
| Transformer classifier | [Hugging Face](../assets/inference-service-huggingface.yaml) | Check model architecture and task inference |
| Generative LLM | [vLLM](../assets/inference-service-vllm.yaml) | Preserve the case of vLLM and verify GPU capacity |
