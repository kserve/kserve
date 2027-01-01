# KV Cache Offloading

## What is KV cache offloading?

KV cache offloading moves evicted KV cache blocks from GPU memory into a larger, slower tier.
This increases the effective cache size without adding GPUs.

## Supported tiers

| Path | KServe spec | Backend | Sample |
| --- | --- | --- | --- |
| GPU → CPU RAM | `kvCacheOffloading.cpu` only | vLLM's `SimpleCPUOffloadConnector` | [CPU sample](./llm-inference-service-kv-cache-offloading-cpu.yaml) |
| GPU → CPU RAM → filesystem | `kvCacheOffloading.cpu` plus `secondary[].fileSystem` | vLLM's `OffloadingConnector` | [Filesystem sample](./llm-inference-service-kv-cache-offloading-fs.yaml) |

## GPU to CPU RAM

Use only `kvCacheOffloading.cpu`.

- Omit `evictionPolicy` or set it to `lru`: KServe renders `SimpleCPUOffloadConnector`.
- Set `evictionPolicy` to `arc`: KServe keeps `OffloadingConnector`, because `SimpleCPUOffloadConnector` supports LRU only.
- `kvCacheOffloading.cpu` sizes anonymous host memory; it does not size `/dev/shm` on this path.
- CUDA and ROCm are supported. XPU is not supported; do not use KV cache offloading on XPU.
- Container memory limits and requests still need to cover `kvCacheOffloading.cpu`.

Sample: [llm-inference-service-kv-cache-offloading-cpu.yaml](./llm-inference-service-kv-cache-offloading-cpu.yaml)

## GPU to CPU RAM to filesystem

Add `secondary[].fileSystem`.

- Any `secondary` tier renders `OffloadingConnector` with `TieringOffloadingSpec`, even when `evictionPolicy` is omitted or `lru`.
- The path is GPU → CPU RAM → filesystem. CUDA and ROCm are supported. XPU is not supported; do not use KV cache offloading on XPU.
- `OffloadingConnector` maps the CPU tier into `/dev/shm`, so KServe grows the preset `/dev/shm` volume from `kvCacheOffloading.cpu`.
- `emptyDir` gives each pod a node-local cache; `pvc.spec` creates a pod-lifetime PVC; `pvc.ref` uses an existing PVC.
- Container memory limits and requests still need to cover the resident CPU tier.

### OffloadingConnector sizing and memory

KServe auto-sizes `/dev/shm` only for preset-owned volumes that use
`OffloadingConnector`:

- Shipped presets add `120%` of `kvCacheOffloading.cpu` through the
  `internal.serving.kserve.io/kv-cache-shm-percent-of-cpu` annotation.
- The NCCL baselines are `1Gi` for single-node and prefill/decode Pods, and
  `8Gi` for the leader and workers of a data-parallel deployment.
- Declaring `dshm.sizeLimit` yourself, including by copying a shipped preset
  into your own namespace, disables automatic growth for that workload.
- A Pod running `parallelism.dataLocal` local engines needs `dataLocal` times
  the automatic size.
- `sizeLimit` is a ceiling, not a reservation.
- The container memory limit should cover the model working set, the CPU tier
  multiplied by `parallelism.dataLocal`, and runtime headroom:
- KServe treats `envFrom` conservatively and grows `/dev/shm`. It cannot inspect
  image-level ENV; if your image sets `VLLM_ADDITIONAL_ARGS`, declare
  `dshm.sizeLimit` yourself.

```text
limits.memory > model/process working set
                + kvCacheOffloading.cpu × parallelism.dataLocal
                + runtime headroom
```

On upgrade, a service pinned to an older preset keeps that preset. To resolve
the current preset, remove the matching pinned annotation and let the next
reconcile re-render the workload:

```bash
kubectl patch llminferenceservice <name> --subresource=status --type=json \
  -p='[{"op":"remove","path":"/status/annotations/serving.kserve.io~1config-llm-template"}]'
```

### Filesystem-tier cleanup

PVC-backed tiers use the `kv-cache-evictor` image through the reserved `pvc-evictor` container.
KServe creates that container automatically:
- The PVC must be writable; read-only PVCs are unsupported. The evictor runs as a non-root user and deletes filesystem cache files only.
- `pvc.spec`: the evictor runs as a sidecar in each vLLM Pod and may use `ReadWriteOncePod`;
- `pvc.ref`: KServe creates one evictor Deployment per PVC and path and cannot use `ReadWriteOncePod`;
- RWO PVCs get pod affinity and inherit the workload tolerations. RWX PVCs do not get either.
- Customize its image, resources, pull policy, or security context through the reserved `pvc-evictor` container template.
- `kv-cache-evictor` deletes filesystem cache files only. `evictionPolicy`
  controls the CPU cache tier used by `OffloadingConnector`; it does not
  control GPU eviction or filesystem cleanup.
- `emptyDir` does not use `kv-cache-evictor`; its cache disappears with the Pod.

Sample: [llm-inference-service-kv-cache-offloading-fs.yaml](./llm-inference-service-kv-cache-offloading-fs.yaml)

## Behavior changes

### Release v0.22.0 behavior

- CPU-only `kvCacheOffloading` renders `OffloadingConnector` with `CPUOffloadingSpec`.
- A spec with any `secondary` tier renders `OffloadingConnector` with `TieringOffloadingSpec`.
- XPU is not supported; do not use KV cache offloading on XPU.

### Change after v0.22.0

- CPU-only `kvCacheOffloading` now renders `SimpleCPUOffloadConnector` instead of `OffloadingConnector`.
- `SimpleCPUOffloadConnector` requires vLLM `0.28.0` or newer. Older images run without KServe-generated KV transfer configuration.
- CPU-only offloading no longer grows `/dev/shm` from `kvCacheOffloading.cpu`; `SimpleCPUOffloadConnector` uses anonymous host memory.
- The `LLMInferenceService` CRD and user-facing fields do not change, so there is no user-facing migration step. Only the backend connector changes.
- XPU is not supported; do not use KV cache offloading on XPU.
- Existing CPU-only workloads roll once because the generated `--kv-transfer-config` changes.
- The reason for the change is lower per-step overhead and better throughput and TPOT on CUDA and ROCm.
