ARG VENV_PATH=/prod_venv

#################### BUILD IMAGE ####################
# vLLM has no CPU wheel on PyPI, so it is compiled from source here. Only the venv, the uv-managed
# interpreter and the sources are copied into prod, no build toolchain ships.
FROM ubuntu:26.04 AS builder

ENV DEBIAN_FRONTEND=noninteractive

# build-essential and libnuma-dev: compiler toolchain and NUMA headers of the vLLM CPU extension.
# git: clones the vLLM tag.
RUN apt-get update -y && apt-get install -y --no-install-recommends \
    build-essential \
    ca-certificates \
    curl \
    git \
    libnuma-dev \
    && rm -rf /var/lib/apt/lists/*

# Install uv and ensure it's in PATH
RUN curl -LsSf https://astral.sh/uv/install.sh | sh && \
    ln -s /root/.local/bin/uv /usr/local/bin/uv

# The cache mounts below live on another filesystem than the venv, where uv's default hard links fail.
ENV UV_LINK_MODE=copy
# vLLM's CPU requirements pin torch to the CPU build (+cpu) on the PyTorch index, which only the
# `unsafe-best-match` strategy picks up when PyPI offers the same version.
ENV UV_INDEX_STRATEGY=unsafe-best-match

# The venv uses a uv-managed interpreter instead of the Ubuntu one: Ubuntu 26.04 ships Python 3.14,
# which is outside the supported range of the projects (requires-python <3.14), and the prod
# image has no system Python at all. The interpreter is copied to prod as /opt/uv_python.
ENV UV_PYTHON_INSTALL_DIR=/opt/uv_python
ARG VENV_PATH
ENV VIRTUAL_ENV=${VENV_PATH}
RUN uv venv --python 3.13 $VIRTUAL_ENV
ENV PATH="$VIRTUAL_ENV/bin:$PATH"

# Build vLLM first: it is by far the slowest step and only depends on VLLM_VERSION.
# The version must be a git tag. Keep it in sync with the vllm pin in the `llm` extra of
# python/kserve/pyproject.toml.
# The x86 build contains both AVX2 and AVX512 kernels and selects them at runtime, so the image does
# not depend on the CPU of the build machine.
ARG VLLM_VERSION=0.34.0
RUN git clone --depth 1 --branch v${VLLM_VERSION} https://github.com/vllm-project/vllm.git

# vLLM's own requirement files pin torch (CPU build), torchvision and torchaudio to matching versions,
# so no torch version is declared here.
# --no-build-isolation below makes the build use the packages installed here, hence the build requirements.
RUN --mount=type=cache,target=/root/.cache/uv \
    cd vllm && \
    uv pip install --torch-backend cpu -r requirements/build/cpu.txt -r requirements/cpu.txt

# --no-deps: the dependencies came from requirements/cpu.txt above, the requirement resolution
# must not replace the CPU torch.
RUN --mount=type=cache,target=/root/.cache/uv \
    cd vllm && \
    VLLM_TARGET_DEVICE=cpu uv pip install --no-deps --no-build-isolation .

# Install the locked dependencies of huggingfaceserver, except for the closure of vllm and torch: the
# lock file resolves those for the GPU image (CUDA wheels, flashinfer, ...) and the CPU build above
# already provides its own. The lock file keeps everything else on the same (security-fixed) versions
# as the GPU image. kserve and kserve-storage are installed from source below.
# setuptools is not taken from the lock either: the CPU build of vLLM requires exactly the version
# installed above (a different one fails `uv pip check`), and it is already at the fixed floor.
# `uv pip install` runs outside the project directory on purpose: inside it, uv would apply the
# `override-dependencies` of huggingfaceserver/pyproject.toml, which replace the exact pins of the
# requirements file with minimum versions, so the already installed vLLM versions (e.g. a newer
# cryptography than the lock file's, which `msal` rejects) would stay.
COPY huggingfaceserver/pyproject.toml huggingfaceserver/uv.lock huggingfaceserver/
RUN --mount=type=cache,target=/root/.cache/uv \
    uv export --project huggingfaceserver --frozen --no-dev --no-hashes --no-emit-project \
        --no-emit-package kserve --no-emit-package kserve-storage --no-emit-package setuptools \
        --prune vllm --prune torch -o /tmp/requirements.txt && \
    uv pip install --torch-backend cpu -r /tmp/requirements.txt

COPY storage storage
COPY kserve kserve
# --no-deps: all dependencies are installed above.
RUN --mount=type=cache,target=/root/.cache/uv \
    uv pip install --no-deps ./storage ./kserve

COPY huggingfaceserver huggingfaceserver

# Catches version conflicts between the vLLM requirements and the lock file.
RUN uv pip check

# Generate third-party licenses
COPY pyproject.toml pyproject.toml
COPY third_party/pip-licenses.py pip-licenses.py
RUN mkdir -p third_party/library && python3 pip-licenses.py
#################### BUILD IMAGE ####################

#################### PROD IMAGE ####################
FROM ubuntu:26.04 AS prod

ENV DEBIAN_FRONTEND=noninteractive

# apt-get upgrade picks up the Ubuntu security fixes published after the base image was built.
# Recommended packages are skipped as they add e.g. a system Python.
# ca-certificates: TLS trust store for the model downloads (Hugging Face Hub, S3, ...) at runtime.
# g++ and libc6-dev: torch.compile (inductor) and triton-cpu JIT-compile kernels with a C++ compiler at
# runtime, for the models that use them.
# libnuma1 and numactl: vLLM's NUMA binding.
# libtcmalloc-minimal4t64: allocator preloaded below.
# ffmpeg, libsm6, libxext6 and libgl1: image/video processing of multimodal models.
RUN apt-get update -y && apt-get upgrade -y && apt-get install -y --no-install-recommends \
    ca-certificates \
    g++ \
    libc6-dev \
    libnuma1 \
    numactl \
    libtcmalloc-minimal4t64 \
    ffmpeg \
    libsm6 \
    libxext6 \
    libgl1 \
    && rm -rf /var/lib/apt/lists/*

# Activate virtual env
ARG VENV_PATH
ENV VIRTUAL_ENV=${VENV_PATH}
ENV PATH="$VIRTUAL_ENV/bin:$PATH"

# Create non-root user. The ubuntu base image ships a default "ubuntu" user with UID 1000, remove it first.
RUN userdel -r ubuntu && useradd kserve -m -u 1000 -d /home/kserve

# The interpreter the venv's python links to, see the builder stage.
COPY --from=builder /opt/uv_python /opt/uv_python
COPY --from=builder --chown=kserve:kserve third_party third_party
COPY --from=builder --chown=kserve:kserve $VIRTUAL_ENV $VIRTUAL_ENV
COPY --from=builder --chown=kserve:kserve huggingfaceserver huggingfaceserver

# Set a writable Hugging Face home folder to avoid permission issue. See https://github.com/kserve/kserve/issues/3562
ENV HF_HOME="/tmp/huggingface"
# https://huggingface.co/docs/huggingface_hub/en/package_reference/environment_variables#hfhubdisabletelemetry
ENV HF_HUB_DISABLE_TELEMETRY="1"

# Preload the allocator and OpenMP runtime that vLLM recommends for CPU inference
# (https://docs.vllm.ai/en/latest/getting_started/installation/cpu/):
# - TCMalloc: faster than glibc malloc for the many small allocations of the CPU kernels.
# - Intel OpenMP: shipped by the intel-openmp package that vLLM's CPU requirements install into the venv.
# jemalloc is deliberately not preloaded as well: only one allocator can serve malloc (the first in
# the list), the second would be loaded without being used.
# The paths are x86_64-specific, as is this image.
ENV LD_PRELOAD=/usr/lib/x86_64-linux-gnu/libtcmalloc_minimal.so.4:${VIRTUAL_ENV}/lib/libiomp5.so

USER 1000
ENV PYTHONPATH=/huggingfaceserver
ENTRYPOINT ["python", "-m", "huggingfaceserver"]
#################### PROD IMAGE ####################
