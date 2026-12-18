ARG VLLM_CPU_IMAGE=vllm/vllm-openai-cpu:v0.31.0
FROM ${VLLM_CPU_IMAGE}

RUN pip install --no-cache-dir nixl==0.10.1 && \
    python3 -c "import nixl; print('NIXL installed')"
