# SimpleCPUOffloadConnector disk-mode design note

## Status

Draft for the local `kv_cache_native_1` branch. This note records the design
and upgrade behavior for review; it is not shipped user documentation.

## Goal

Use the existing `LLMInferenceService.spec.kvCacheOffloading` shape to select
vLLM's `SimpleCPUOffloadConnector` disk mode for a single node-local
`emptyDir` tier. Do not add a new CRD field.

## API matrix

| User spec | Rendered connector | Notes |
| --- | --- | --- |
| `cpu` only | `OffloadingConnector` + `CPUOffloadingSpec` | Existing behavior |
| `cpu` + one `secondary[].fileSystem.pvc` | `OffloadingConnector` + `TieringOffloadingSpec` | Existing behavior |
| `cpu` + exactly one `secondary[].fileSystem.emptyDir` | `SimpleCPUOffloadConnector` disk mode | New behavior |
| `cpu` + mixed or multiple `secondary[]` entries | `OffloadingConnector` + `TieringOffloadingSpec` | Existing behavior |

`evictionPolicy` remains an existing optional field. It applies only to the
`OffloadingConnector` cases; `SimpleCPUOffloadConnector` has no
`eviction_policy` option and ignores it.

## Rendering

For the single `emptyDir` case, KServe renders:

```yaml
kvCacheOffloading:
  cpu: 10Gi
  secondary:
    - fileSystem:
        emptyDir:
          size: 10Gi
```

With `parallelism.tensor: 2`, the rendered argument contains:

```json
{
  "kv_connector": "SimpleCPUOffloadConnector",
  "kv_role": "kv_both",
  "kv_connector_extra_config": {
    "kv_offload_backend": "disk",
    "disk_path": "/mnt/kv-cache-0/cache",
    "disk_capacity_bytes": 5368709120
  }
}
```

`disk_path` is a file-name prefix inside the generated mount. vLLM appends
`.rank_<rank>`, so the per-rank files remain under the `emptyDir` volume and its
`sizeLimit`. `disk_capacity_bytes` is derived from
`secondary[0].fileSystem.emptyDir.size` and the local rank count.

`kvCacheOffloading.cpu` remains required by the shared API shape, but it has no
sizing effect in this mode: vLLM sizes the disk pool from `disk_capacity_bytes`
and its staging buffers from the transfer buffer count and KV block size.

## Sizing

Upstream treats `disk_capacity_bytes` as per-rank capacity:

- `SimpleCPUOffloadConnector` creates one file per rank.
- Each rank can use up to `disk_capacity_bytes`.
- `emptyDir.size` is the pod-local volume capacity.

Therefore KServe divides `emptyDir.size` by the number of local ranks before
rendering `disk_capacity_bytes`:

```text
disk_capacity_bytes =
    emptyDir.size / (parallelism.tensor * parallelism.dataLocal)
```

Unset `parallelism.tensor` and `parallelism.dataLocal` default to `1`.

This keeps the total disk pool inside the `emptyDir` volume. Extra headroom
for non-cache writes is still an open sizing decision; the ticket requires it,
but it does not specify a percentage or fixed reserve.

Admission rejects a single `emptyDir` tier whose `size` is non-positive or
smaller than the local rank count, because either case would render
`disk_capacity_bytes` as zero.

The current draft also keeps the existing ephemeral-storage request and does
not yet add a separate limit or reserve beyond the rank division.

## Data path

`SimpleCPUOffloadConnector` disk mode is a disk-backed pool, not a persistent
GPU → CPU → disk hierarchy:

- Store: GPU → pinned CPU staging buffer → disk.
- Load: disk → pinned CPU staging buffer → GPU.
- CPU memory is only a staging area, not a resident cache tier; `cpu` does not
  size that staging area.
- The backend uses `O_DIRECT` by default and is intended for local NVMe/SSD.
- KServe does not grow `/dev/shm` from `kvCacheOffloading.cpu` in this mode.
  The preset baseline remains for NCCL; the disk backend stages through pinned
  host memory.

## Upgrade behavior

Existing services that already use one `emptyDir` secondary tier remain valid;
the CRD schema is unchanged. Admission validation now rejects a single
`emptyDir` tier whose `size` is non-positive or smaller than the local rank
count, because either value would render `disk_capacity_bytes` as zero.

The rendered `KSERVE_KV_TRANSFER_ARGS` value changes, so the pod template
changes and the workload rolls once. An `emptyDir` cache is already ephemeral,
so the rollout starts with a cold cache; no data migration is required.

For multi-rank workloads, the new rank-aware `disk_capacity_bytes` prevents
each rank from treating the full `emptyDir` as its private capacity. Users who
set `evictionPolicy` will see that field ignored by the new connector.

The current draft does not yet add the ticket's extra non-cache-write
headroom or an ephemeral-storage limit.

The runtime image must include `SimpleCPUOffloadConnector` disk mode. Upstream
added that mode in vLLM v0.28.0; the RHOAI 3.7 GA target is vLLM v0.36.0.

## Test coverage

- Unit test: a single `emptyDir` renders `SimpleCPUOffloadConnector` disk mode.
- Unit test: `emptyDir` capacity is divided across local ranks.
- Unit test: a PVC tier still renders `TieringOffloadingSpec`.
- Unit test: multiple `emptyDir` tiers still render `OffloadingConnector`.
- Validation test: `LLMInferenceService` and `LLMInferenceServiceConfig` reject a
  `emptyDir.size` that would render zero per-rank capacity.
- Config-merge test: the base-ref path fills the transfer slot with the new
  connector.
- Envtest: a stable single-node workload carries the new connector through a
  real reconcile.

## Open follow-ups

- Decide the extra `emptyDir` headroom for non-cache writes.
- Confirm the exact rank count formula for every supported parallel topology.
