ARG CUDA_VERSION=13.3.0
ARG VENV_PATH=prod_venv
ARG WORKSPACE_DIR=/kserve-workspace

#################### BUILD IMAGE ####################
# Installs the Python environment into a venv that is copied into prod.
# Nothing is compiled here: torch, vllm, flashinfer and lmcache all ship binary wheels,
# so a plain Ubuntu image is enough and no CUDA toolchain is needed.
FROM ubuntu:26.04 AS build

ARG WORKSPACE_DIR
ARG VENV_PATH
ARG LMCACHE_VERSION=0.5.9

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update -y && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    && rm -rf /var/lib/apt/lists/*

# Install uv and ensure it's in PATH
RUN curl -LsSf https://astral.sh/uv/install.sh | sh && \
    ln -s /root/.local/bin/uv /usr/local/bin/uv

WORKDIR ${WORKSPACE_DIR}

# The venv uses a uv-managed interpreter instead of the Ubuntu one: Ubuntu 26.04 ships Python 3.14,
# which is outside the supported range of the projects (requires-python <3.14), and the prod
# image has no system Python at all. The interpreter is copied to prod as /opt/uv_python.
ENV UV_PYTHON_INSTALL_DIR=/opt/uv_python
RUN uv venv --python 3.13 ${VENV_PATH}
# Activate virtual env by setting VIRTUAL_ENV
ENV VIRTUAL_ENV=${WORKSPACE_DIR}/${VENV_PATH}
ENV PATH="${WORKSPACE_DIR}/${VENV_PATH}/bin:$PATH"

# From this point, all Python packages will be installed in the virtual environment and copied to the final image

# Each project is synced twice: first from its pyproject.toml/uv.lock only, then again after copying
# the sources, so source changes do not invalidate the (large) dependency layer.
# --no-dev: the dev dependency groups only hold tooling (e.g. black) that must not ship in the image.

# Copy storage metadata for editable dependency resolution
COPY storage/pyproject.toml storage/uv.lock storage/

COPY kserve/pyproject.toml kserve/uv.lock kserve/
RUN --mount=type=cache,target=/root/.cache/uv cd kserve && uv sync --active --no-dev --no-cache
COPY kserve kserve
RUN --mount=type=cache,target=/root/.cache/uv cd kserve && uv sync --active --no-dev --no-cache

# Install kserve-storage
COPY storage storage
RUN --mount=type=cache,target=/root/.cache/uv cd storage && uv pip install . --no-cache

# kserve[llm] installs vllm, torch and flashinfer from the lock file. vllm pins matching versions of
# torch, flashinfer and a compatible transformers range, so the lock file keeps them consistent.
COPY huggingfaceserver/pyproject.toml huggingfaceserver/uv.lock huggingfaceserver/health_check.py huggingfaceserver/
RUN --mount=type=cache,target=/root/.cache/uv cd huggingfaceserver && uv sync --active --no-dev --no-cache
COPY huggingfaceserver huggingfaceserver
RUN --mount=type=cache,target=/root/.cache/uv cd huggingfaceserver && uv sync --active --no-dev --no-cache

# Add the vllm extras. The version is deliberately not given: the vllm version is pinned only in the
# `llm` extra of python/kserve/pyproject.toml, and the already installed version satisfies this requirement.
# https://docs.vllm.ai/en/latest/models/extensions/runai_model_streamer.html, https://docs.vllm.ai/en/latest/models/extensions/tensorizer.html
# https://docs.vllm.ai/en/latest/models/extensions/fastsafetensor.html
RUN --mount=type=cache,target=/root/.cache/uv cd huggingfaceserver && uv pip install "vllm[runai,tensorizer,fastsafetensors]"

# flashinfer-cubin holds prebuilt kernel binaries (~1.8 GB; `flashinfer download-kernels` would add ~11 GB more
# and is left out). Some kernels (e.g. TRT-LLM-gen) exist only as binaries and cannot be JIT-compiled, so
# without this wheel they are fetched from NVIDIA's artifact server on first use, which fails offline.
# The wheel is not on PyPI (hence not in the lock file) and must match flashinfer-python exactly.
RUN flashinfer install-cubin-wheel \
    && python3 -c "import flashinfer, flashinfer_cubin; assert flashinfer.__version__ == flashinfer_cubin.__version__, f'Mismatch: {flashinfer.__version__} vs {flashinfer_cubin.__version__}'"

# Catches version conflicts between the vllm extras and the lock file.
RUN uv pip check

# Install lmcache
# Pinned because it is not in any lockfile: a newer release could break against the vllm/torch above.
# --no-deps keeps the dependency versions locked for vllm: lmcache caps opentelemetry, grpcio and numpy
# below what vllm requires (`uv pip check` fails otherwise), and its unpinned torch requirement could
# pull in a torch that is ABI-incompatible with the torchvision installed for vllm.
RUN --mount=type=cache,target=/root/.cache/uv cd huggingfaceserver && uv pip install --no-deps lmcache==${LMCACHE_VERSION}

# Generate third-party licenses
COPY pyproject.toml pyproject.toml
COPY third_party/pip-licenses.py pip-licenses.py
RUN mkdir -p third_party/library && python3 pip-licenses.py

#################### BUILD IMAGE ####################

#################### PROD IMAGE ####################
# Production image for the Hugging Face/vLLM inference server.
# The base is a clone of nvidia/cuda:13.3.0-base-ubuntu26.04
# (https://gitlab.com/nvidia/container-images/cuda/-/tree/master/dist/13.3.0/ubuntu2604/base).
# Maintained in-tree because NVIDIA does not publish image updates between Ubuntu LTS releases.
# The CUDA runtime libraries and NCCL come from the torch wheels in the venv, so only
# the toolchain for the runtime JIT compilation of the vLLM/flashinfer kernels is installed here.
FROM ubuntu:26.04 AS prod

ARG WORKSPACE_DIR
ARG VENV_PATH
ARG CUDA_VERSION

ENV DEBIAN_FRONTEND=noninteractive
# Host driver requirements checked by the NVIDIA container runtime, copied from NVIDIA's image.
# Keep in sync with CUDA_VERSION (the cuda>= part) when updating the base.
ENV NVIDIA_REQUIRE_CUDA="cuda>=13.3 brand=unknown,driver>=535,driver<536 brand=grid,driver>=535,driver<536 brand=tesla,driver>=535,driver<536 brand=nvidia,driver>=535,driver<536 brand=quadro,driver>=535,driver<536 brand=quadrortx,driver>=535,driver<536 brand=nvidiartx,driver>=535,driver<536 brand=vapps,driver>=535,driver<536 brand=vpc,driver>=535,driver<536 brand=vcs,driver>=535,driver<536 brand=vws,driver>=535,driver<536 brand=cloudgaming,driver>=535,driver<536 brand=unknown,driver>=550,driver<551 brand=grid,driver>=550,driver<551 brand=tesla,driver>=550,driver<551 brand=nvidia,driver>=550,driver<551 brand=quadro,driver>=550,driver<551 brand=quadrortx,driver>=550,driver<551 brand=nvidiartx,driver>=550,driver<551 brand=vapps,driver>=550,driver<551 brand=vpc,driver>=550,driver<551 brand=vcs,driver>=550,driver<551 brand=vws,driver>=550,driver<551 brand=cloudgaming,driver>=550,driver<551 brand=unknown,driver>=560,driver<561 brand=grid,driver>=560,driver<561 brand=tesla,driver>=560,driver<561 brand=nvidia,driver>=560,driver<561 brand=quadro,driver>=560,driver<561 brand=quadrortx,driver>=560,driver<561 brand=nvidiartx,driver>=560,driver<561 brand=vapps,driver>=560,driver<561 brand=vpc,driver>=560,driver<561 brand=vcs,driver>=560,driver<561 brand=vws,driver>=560,driver<561 brand=cloudgaming,driver>=560,driver<561 brand=unknown,driver>=565,driver<566 brand=grid,driver>=565,driver<566 brand=tesla,driver>=565,driver<566 brand=nvidia,driver>=565,driver<566 brand=quadro,driver>=565,driver<566 brand=quadrortx,driver>=565,driver<566 brand=nvidiartx,driver>=565,driver<566 brand=vapps,driver>=565,driver<566 brand=vpc,driver>=565,driver<566 brand=vcs,driver>=565,driver<566 brand=vws,driver>=565,driver<566 brand=cloudgaming,driver>=565,driver<566 brand=unknown,driver>=570,driver<571 brand=grid,driver>=570,driver<571 brand=tesla,driver>=570,driver<571 brand=nvidia,driver>=570,driver<571 brand=quadro,driver>=570,driver<571 brand=quadrortx,driver>=570,driver<571 brand=nvidiartx,driver>=570,driver<571 brand=vapps,driver>=570,driver<571 brand=vpc,driver>=570,driver<571 brand=vcs,driver>=570,driver<571 brand=vws,driver>=570,driver<571 brand=cloudgaming,driver>=570,driver<571 brand=unknown,driver>=580,driver<581 brand=grid,driver>=580,driver<581 brand=tesla,driver>=580,driver<581 brand=nvidia,driver>=580,driver<581 brand=quadro,driver>=580,driver<581 brand=quadrortx,driver>=580,driver<581 brand=nvidiartx,driver>=580,driver<581 brand=vapps,driver>=580,driver<581 brand=vpc,driver>=580,driver<581 brand=vcs,driver>=580,driver<581 brand=vws,driver>=580,driver<581 brand=cloudgaming,driver>=580,driver<581"
ENV CUDA_VERSION=${CUDA_VERSION}
# nvcc and the flashinfer JIT locate the toolkit through CUDA_HOME.
ENV CUDA_HOME=/usr/local/cuda
# /usr/local/nvidia is where the NVIDIA container runtime mounts the driver libraries and tools.
ENV PATH=/usr/local/nvidia/bin:/usr/local/cuda/bin:${PATH}
ENV LD_LIBRARY_PATH=/usr/local/nvidia/lib:/usr/local/nvidia/lib64:/usr/local/cuda/lib64
# Link-time stubs (libcuda.so) for the JIT compilation, there is no driver at build time.
ENV LIBRARY_PATH=/usr/local/cuda/lib64/stubs
ENV NVIDIA_VISIBLE_DEVICES=all
ENV NVIDIA_DRIVER_CAPABILITIES=compute,utility

WORKDIR ${WORKSPACE_DIR}

# apt-get upgrade picks up the Ubuntu security fixes published after the base image was built.
# The NVIDIA keyring package registers the CUDA apt repository used below.
RUN apt-get update && apt-get upgrade -y && apt-get install -y --no-install-recommends \
    gnupg2 curl ca-certificates && \
    NVARCH=$(uname -m | sed 's/aarch64/sbsa/') && \
    curl -fsSLO https://developer.download.nvidia.com/compute/cuda/repos/ubuntu2604/${NVARCH}/cuda-keyring_1.1-1_all.deb && \
    dpkg -i cuda-keyring_1.1-1_all.deb && \
    rm cuda-keyring_1.1-1_all.deb && \
    rm -rf /var/lib/apt/lists/*

# Only the toolchain, no CUDA runtime libraries: torch's wheels bundle the matching CUDA 13.0 libraries
# (cublas, cusparse, nvtx, ...) and NCCL, so system copies would only add a second, possibly different version.
# The packages are intentionally unversioned to follow the NVIDIA repository's latest build of this CUDA release.
# vLLM/flashinfer JIT-compile CUDA kernels at runtime: cuda-minimal-build provides nvcc, the -dev packages
# supply the headers it omits (nvrtc.h, curand.h, cublas headers). cuda-libraries-dev is avoided (>2 GB).
# libnuma-dev is required by fastsafetensors, numactl by vLLM's NUMA binding.
# cuda-compat-* is only published for some CUDA releases, hence the check.
RUN CUDA_PKG_VERSION=$(echo ${CUDA_VERSION} | cut -d. -f1,2 | tr . -) && \
    apt-get update && apt-get install -y --no-install-recommends \
    cuda-minimal-build-${CUDA_PKG_VERSION} \
    cuda-nvrtc-dev-${CUDA_PKG_VERSION} \
    cuda-cuobjdump-${CUDA_PKG_VERSION} \
    libcurand-dev-${CUDA_PKG_VERSION} \
    libcublas-dev-${CUDA_PKG_VERSION} \
    libnuma-dev \
    numactl && \
    if apt-cache policy cuda-compat-${CUDA_PKG_VERSION} 2>/dev/null | grep -q "Candidate:"; then \
        apt-get install -y --no-install-recommends cuda-compat-${CUDA_PKG_VERSION}; \
    fi && \
    rm -rf /var/lib/apt/lists/*

# Same as NVIDIA's base image: lets the dynamic linker find the CUDA libraries without LD_LIBRARY_PATH.
RUN echo "/usr/local/cuda/lib64" >> /etc/ld.so.conf.d/nvidia.conf

# Runtime dependencies: ffmpeg, libsm6, libxext6 and libgl1 for the image/video processing of multimodal models,
# gcc and libc6-dev for the JIT compilation of the Triton kernels, libibverbs-dev for RDMA in multi-node inference.
# Recommended packages are skipped as they add e.g. a system Python; gcc only recommends libc6-dev
# (needed for the C headers), hence it is listed explicitly.
RUN apt-get update -y && apt-get install -y --no-install-recommends \
    ffmpeg \
    libsm6 \
    libxext6 \
    libgl1 \
    gcc \
    libc6-dev \
    libibverbs-dev \
    && rm -rf /var/lib/apt/lists/*

# Activate virtual env by setting VIRTUAL_ENV
ENV VIRTUAL_ENV=${WORKSPACE_DIR}/${VENV_PATH}
ENV PATH="${WORKSPACE_DIR}/${VENV_PATH}/bin:$PATH"

# Create non-root user. The ubuntu base image ships a default "ubuntu" user with UID 1000, remove it first.
RUN userdel -r ubuntu && useradd kserve -m -u 1000 -d /home/kserve

# The interpreter the venv's python links to, see the build stage.
COPY --from=build /opt/uv_python /opt/uv_python
COPY --from=build --chown=kserve:kserve ${WORKSPACE_DIR}/third_party third_party
COPY --from=build --chown=kserve:kserve ${WORKSPACE_DIR}/$VENV_PATH $VENV_PATH
COPY --from=build ${WORKSPACE_DIR}/kserve kserve
COPY --from=build ${WORKSPACE_DIR}/storage storage
COPY --from=build ${WORKSPACE_DIR}/huggingfaceserver huggingfaceserver

# Set a writable Hugging Face home folder to avoid permission issue. See https://github.com/kserve/kserve/issues/3562
ENV HF_HOME="/tmp/huggingface"
# https://huggingface.co/docs/safetensors/en/speed#gpu-benchmark
ENV SAFETENSORS_FAST_GPU="1"
# https://huggingface.co/docs/huggingface_hub/en/package_reference/environment_variables#hfhubdisabletelemetry
ENV HF_HUB_DISABLE_TELEMETRY="1"
# https://github.com/vllm-project/vllm/issues/6152
# Set the multiprocess method to spawn to avoid issues with cuda initialization for `mp` executor backend.
ENV VLLM_WORKER_MULTIPROC_METHOD="spawn"

USER 1000
ENV PYTHONPATH=${WORKSPACE_DIR}/huggingfaceserver
ENTRYPOINT ["python3", "-m", "huggingfaceserver"]
#################### PROD IMAGE ####################
