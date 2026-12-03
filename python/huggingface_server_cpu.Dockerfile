ARG BASE_IMAGE=ubuntu:24.04
ARG VENV_PATH=/prod_venv

FROM ${BASE_IMAGE} AS base

ARG PYTHON=python3

RUN apt-get update && \
    apt-get upgrade -y && \
    apt-get install --no-install-recommends --fix-missing -y \
        g++-12 \
        gcc-12 \
        google-perftools \
        libgl1 \
        libglib2.0-0t64 \
        libjemalloc2 \
        libnuma1 \
        numactl \
        python3 \
        python3.12-dev \
        python3.12-venv \
        curl && \
    apt-get clean && \
    apt-get autoclean && \
    apt-get autoremove -y && \
    rm -rf /var/lib/apt/lists/*

RUN update-alternatives --install /usr/bin/gcc gcc /usr/bin/gcc-12 10 --slave /usr/bin/g++ g++ /usr/bin/g++-12
ENV CC=/usr/bin/gcc-12 CXX=/usr/bin/g++-12

RUN ln -sf "$(which ${PYTHON})" /usr/bin/python

FROM base AS builder

# Install uv
RUN curl -LsSf https://astral.sh/uv/install.sh | sh && \
    ln -s /root/.local/bin/uv /usr/local/bin/uv

# Install build dependencies
RUN --mount=type=cache,target=/var/cache/apt \
    apt-get update && \
    apt-get install --no-install-recommends --fix-missing -y \
        build-essential \
        git \
        libnuma-dev && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# Activate virtual env
ARG VENV_PATH
ENV VIRTUAL_ENV=${VENV_PATH}
RUN uv venv $VIRTUAL_ENV
ENV PATH="$VIRTUAL_ENV/bin:$PATH"

ARG TORCH_EXTRA_INDEX_URL="https://download.pytorch.org/whl/cpu"
ARG TORCH_VERSION=2.11.0

# Copy storage metadata for editable dependency resolution
COPY storage/pyproject.toml storage/uv.lock storage/

# Install kserve dependencies (metadata-first for cache)
COPY kserve/pyproject.toml kserve/uv.lock kserve/
RUN cd kserve && \
    uv sync --active --no-cache && \
    uv cache clean && \
    rm -rf ~/.cache/uv

COPY kserve kserve
RUN cd kserve && \
    uv sync --active --no-cache && \
    uv cache clean && \
    rm -rf ~/.cache/uv

# Install kserve-storage
COPY storage storage
RUN cd storage && uv pip install . --no-cache

# Install huggingfaceserver dependencies (metadata-first for cache)
COPY huggingfaceserver/pyproject.toml huggingfaceserver/uv.lock huggingfaceserver/health_check.py huggingfaceserver/
RUN cd huggingfaceserver && \
    uv pip install --no-cache-dir --index-strategy unsafe-best-match --extra-index-url ${TORCH_EXTRA_INDEX_URL} \
        torch==${TORCH_VERSION}+cpu \
        torchvision \
        torchaudio && \
    uv sync --active --no-cache && \
    uv cache clean && \
    rm -rf ~/.cache/uv

COPY huggingfaceserver huggingfaceserver
RUN cd huggingfaceserver && \
    uv sync --active --no-cache && \
    uv cache clean && \
    rm -rf ~/.cache/uv

# install vllm
ARG VLLM_VERSION=0.24.0
ARG VLLM_CPU_DISABLE_AVX512=true
ENV VLLM_CPU_DISABLE_AVX512=${VLLM_CPU_DISABLE_AVX512}
ARG VLLM_CPU_AVX512BF16=1
ENV VLLM_CPU_AVX512BF16=${VLLM_CPU_AVX512BF16}
ARG VLLM_TARGET_DEVICE=cpu
ENV VLLM_TARGET_DEVICE=${VLLM_TARGET_DEVICE}
# Clone vLLM repo
RUN git clone --single-branch --branch v${VLLM_VERSION} https://github.com/vllm-project/vllm.git

# Install vLLM build requirements
RUN cd vllm && \
    uv pip install --no-cache -v --torch-backend cpu --index-strategy unsafe-best-match -r requirements/build/cpu.txt && \
    uv cache clean

# Install vLLM cpu requirements
RUN cd vllm && \
    uv pip install --no-cache -v --torch-backend cpu --index-strategy unsafe-best-match -r requirements/cpu.txt && \
    uv cache clean

# Build and install vLLM
RUN cd vllm && \
    VLLM_TARGET_DEVICE=${VLLM_TARGET_DEVICE} uv pip install --no-cache --no-build-isolation --index-strategy unsafe-best-match . && \
    uv cache clean

# Ensure CPU-only torch, torchvision, and torchaudio are installed.
# Previous uv sync / pip install steps may have pulled CUDA wheels from PyPI;
# this final reinstall from the CPU index guarantees CPU-only builds.
RUN uv pip install --no-cache-dir --index-strategy unsafe-best-match --extra-index-url ${TORCH_EXTRA_INDEX_URL} --reinstall \
    torch==${TORCH_VERSION}+cpu \
    torchvision \
    torchaudio

# Purge CUDA-only packages from the CPU image.
# The locked PyPI torch/vllm GPU wheels and xgrammar's x86_64 triton
# dependency pull in ~3.3GB of CUDA-only libraries (nvidia-*, cuda-*,
# flashinfer, triton, ...) that can never load without a GPU, and the CPU
# torch reinstall above does not remove them. Strip the known set as the
# last install step so no later install in this Dockerfile can pull it back
# in. nvidia-ml-py (pynvml) is kept for GPU discovery; new CUDA-only
# packages outside these name patterns must be added here when they appear.
# Note: torch/xgrammar/vllm metadata still references the removed packages,
# so `uv pip check` in this image reports unsatisfied requirements, and
# re-running `uv sync` / `uv pip install` for the huggingface group in a
# derived image pulls the CUDA family back.
RUN set -eu; \
    freeze="$(uv pip list --format freeze)"; \
    pkgs="$(printf '%s\n' "$freeze" | cut -d= -f1 \
        | grep -E '^(nvidia-|cuda-|flashinfer|triton|tokenspeed-triton|humming-kernels|apache-tvm-ffi)' \
        | grep -v '^nvidia-ml-py$' || true)"; \
    if [ -n "$pkgs" ]; then \
        echo 'Purging CUDA-only packages from the CPU image:'; \
        printf '%s\n' "$pkgs"; \
        printf '%s\n' "$pkgs" | xargs uv pip uninstall; \
    else \
        echo 'CUDA purge: no matching packages installed'; \
    fi; \
    freeze_after="$(uv pip list --format freeze)"; \
    left="$(printf '%s\n' "$freeze_after" | cut -d= -f1 \
        | grep -E '^(nvidia-|cuda-|flashinfer|triton|tokenspeed-triton|humming-kernels|apache-tvm-ffi)' \
        | grep -v '^nvidia-ml-py$' || true)"; \
    if [ -n "$left" ]; then \
        echo 'error: CUDA-only packages still installed after purge:' >&2; \
        printf '%s\n' "$left" >&2; \
        exit 1; \
    fi; \
    echo 'CUDA purge verified: no packages matching the purge patterns remain'

# Cleanup vllm source code and caches
RUN rm -rf /vllm /root/.cache/uv /root/.cache/pip /tmp/*

RUN df -hT

# Generate third-party licenses
COPY pyproject.toml pyproject.toml
COPY third_party/pip-licenses.py pip-licenses.py
RUN mkdir -p third_party/library && python3 pip-licenses.py

# Build the final image
FROM base AS prod

RUN echo 'ulimit -c 0' >> ~/.bashrc

# Activate virtual env
ARG VENV_PATH
ENV VIRTUAL_ENV=${VENV_PATH}
ENV PATH="$VIRTUAL_ENV/bin:$PATH"

# ubuntu:24.04 ships a default "ubuntu" user with UID 1000; remove it first
# (same as the CUDA variant of this image).
RUN userdel -r ubuntu || true && useradd kserve -m -u 1000 -d /home/kserve

COPY --from=builder --chown=kserve:kserve third_party third_party
COPY --from=builder --chown=kserve:kserve $VIRTUAL_ENV $VIRTUAL_ENV
COPY --from=builder --chown=kserve:kserve huggingfaceserver huggingfaceserver
COPY --from=builder --chown=kserve:kserve kserve kserve
COPY --from=builder --chown=kserve:kserve storage storage

RUN df -hT

# Set a writable Hugging Face home folder to avoid permission issue. See https://github.com/kserve/kserve/issues/3562
ENV HF_HOME="/tmp/huggingface"
# https://huggingface.co/docs/huggingface_hub/en/package_reference/environment_variables#hfhubdisabletelemetry
ENV HF_HUB_DISABLE_TELEMETRY="1"

# Use TCMalloc and jemalloc for better memory management
ENV LD_PRELOAD=/usr/lib/x86_64-linux-gnu/libtcmalloc.so.4:/usr/lib/x86_64-linux-gnu/libjemalloc.so.2:${LD_PRELOAD}

USER 1000
ENV PYTHONPATH=/huggingfaceserver
ENTRYPOINT ["python", "-m", "huggingfaceserver"]