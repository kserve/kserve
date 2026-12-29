# LocalModelNamespaceCache Shared-PVC Import

## Overview

A namespace-scoped `LocalModelNamespaceCache` can import a model **once** onto a
pre-created, shared, read-write-many (RWX) PersistentVolumeClaim instead of fanning
the model out to a per-node hostPath copy on every node in a node group.

When `spec.pvcRef` is set, KServe:

- Runs a single import Job that downloads the model onto the referenced PVC.
- Skips node fan-out entirely: no `LocalModelNode`, per-node PV, or per-node PVC is created.
- Lets every serving replica mount that one imported copy read-only.

This is well suited to environments that already have RWX storage (NFS, CephFS,
Filestore, Azure Files, etc.) and want a single model copy shared across replicas
rather than one copy per node.

The cluster-scoped `LocalModelCache` and the existing `nodeGroups` fan-out path are
unchanged.

## Spec: `nodeGroups` XOR `pvcRef`

`spec.nodeGroups` and `spec.pvcRef` are mutually exclusive, and exactly one must be set:

- Set `nodeGroups` for the per-node hostPath fan-out (existing behavior).
- Set `pvcRef` for the shared-PVC import (this document).

Setting neither or both is rejected by the validating webhook. `pvcRef` is
**immutable** once set; to point at a different claim, create a new cache.

## Requirements for the referenced PVC

The PVC named by `pvcRef` must already exist **in the same namespace as the cache**
and must:

- Use `Filesystem` volume mode (the default).
- Include the `ReadWriteMany` access mode so the import Job can write while serving
  replicas read the same data.
- Request (and, once bound, provide) at least `spec.modelSize` of storage.

The referenced PVC and the imported model data are **user-owned**. KServe never
mutates or deletes the PVC or its contents. Deleting the cache removes only the owned
import Job (via garbage collection); the PVC and the model data are retained.

## Credentials

`serviceAccountName`, `storage`, and `imagePullSecrets` are resolved in the cache
CR's namespace, because that is where the import Job runs. They are not looked up
in `localModel.jobNamespace`. For `oci://` imports, put the dockerconfigjson secret
in the same namespace as the `LocalModelNamespaceCache`.

## Example

`shared-pvc.yaml` in this directory contains a complete example:

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: shared-models
  namespace: my-models
spec:
  accessModes:
    - ReadWriteMany
  volumeMode: Filesystem
  resources:
    requests:
      storage: 20Gi
  storageClassName: nfs-csi
---
apiVersion: serving.kserve.io/v1alpha1
kind: LocalModelNamespaceCache
metadata:
  name: llama3-8b
  namespace: my-models
spec:
  sourceModelUri: "hf://meta-llama/Meta-Llama-3-8B"
  modelSize: 16Gi
  pvcRef: shared-models
```

Apply it:

```bash
kubectl apply -f shared-pvc.yaml
```

### Azure Files on AKS

The [Azure Files sample](shared-pvc-azure-files.yaml) uses SSD Provisioned v2
(NFS 4.1) through AKS's `file.csi.azure.com` CSI driver. It creates the PVC and
`LocalModelNamespaceCache` in `default`; keep them and their consumers in the same
namespace if you adapt the example.

The sample provisions 10 TiB, 20,000 IOPS, and 5,120 MiB/s. This capacity supports
the requested performance, not just the model size. Throughput and IOPS are
configured independently, but each is capped at five times its recommended value
for the provisioned capacity, subject to per-share limits. See
[Azure Files provisioning and billing](https://learn.microsoft.com/azure/storage/files/understanding-billing).
Provisioned capacity and performance remain billable even when no replicas run.

Apply the sample and wait for import readiness before deploying a consumer:

```bash
kubectl apply -f shared-pvc-azure-files.yaml &&
kubectl -n default wait --for=condition=Ready \
  localmodelnamespacecache.serving.kserve.io/qwen25-32b --timeout=30m
```

If the wait fails, stop and inspect the cache status and import Job; use the
[condition contract](#condition-contract) and [retry lifecycle](#import-and-retry-lifecycle)
below. Before the cache is Ready, consumers fall back to their original source.
After readiness, deploy an InferenceService or LLMInferenceService with the matching
model source, following [readiness ordering](#readiness-ordering-and-resulting-uri).
Each replica still loads weights into its own GPU memory and initializes its runtime.

Check the claims mounted by the resulting pods:

```bash
kubectl -n default get pods \
  -o custom-columns='POD:.metadata.name,CLAIMS:.spec.volumes[*].persistentVolumeClaim.claimName'
```

Confirm that the serving pods, not just the import Job, reference
`shared-models-azurefiles`. Inspect a serving pod with `kubectl -n default describe pod <pod-name>`
and confirm the model mount is read-only. A faster startup alone does not prove cache reuse.

For cleanup, first remove consumers and wait for their pods to terminate, then remove
the cache and wait for its import Job and pods to terminate. The PVC is user-owned,
as described in [PVC requirements](#requirements-for-the-referenced-pvc).
Record the PVC's bound PV and backing Azure file share before deleting the PVC.
This sample uses `reclaimPolicy: Retain`: deleting the PVC does not delete the PV or
share. Only after confirming no workloads need the data, remove the released PV and
delete the Azure share to stop storage charges. Remove the sample StorageClass only
if no other claims need it.

## Import and retry lifecycle

- The import Job is deterministic: `<cacheName>-import` (hashed when the name would
  exceed 63 characters). Exactly one Job exists at a time; reconciliation is a no-op
  once it is present.
- The Job runs one completion with one parallel worker and a bounded backoff. It has
  no `ttlSecondsAfterFinished`: succeeded and failed Jobs are **retained** as durable
  evidence and to gate re-import.
- A **failed** Job is not recreated automatically. To retry, delete the failed Job;
  the controller then creates exactly one replacement. Concurrent import Jobs never
  occur.
- The Job records the referenced PVC UID and storage key. Recreating the PVC under
  the same name invalidates the old import and creates a replacement Job.
- The Job's Pod `fsGroup` comes from `localModel.sharedPVCImportFSGroup` in the
  `inferenceservice-config` ConfigMap (default `1000`). It is independent of
  `localModel.fsGroup`, which applies only to per-node download Jobs in the admin-owned
  job namespace; the two can differ because the import Job runs in the cache's own
  namespace. RWX drivers with CSIDriver `fsGroupPolicy: File` (for example
  `csi-driver-nfs`) need the group so the UID 1000 storage-initializer can write a
  root-owned volume. Where namespace admission assigns the group (for example an
  OpenShift SCC that rejects a fixed value), remove the key (Helm:
  `--set kserve.localmodel.sharedPVCImportFSGroup=null`) and the Job requests none.
- `inferenceservice-config` settings, including `sharedPVCImportFSGroup`, are read only
  when the import Job is created; changing them does not replace an existing Job. To
  apply a changed setting, delete a pending or failed import Job. A wrong `fsGroup` can
  leave the Job pending (admission rejects its Pod) or failed (the import cannot write
  the volume). A completed Job is kept, since its data is already on the claim.
- A **successful** import is recorded in `status.sharedPVCImport` (PVC UID and
  completion time). If the completed Job is later deleted while InferenceServices or
  LLMInferenceServices still reference the cache, no replacement Job is created: the
  Job writes straight into the destination those workloads read. The cache reports
  `ReimportBlocked` and stays that way until the consumers are removed; then exactly
  one replacement Job is created. Consumer removal is normally observed through the
  InferenceService and LLMInferenceService watches; the blocked cache also re-checks
  its consumers once a minute, which covers `disableVolumeManagement`, where those
  watches are not registered. A recreated PVC (new UID) is imported again regardless
  of consumers, since it holds no data.
- Once the last consumer object is gone, the replacement Job is still held back while
  any Pod in the namespace mounts the claim (terminating Pods of a deleted consumer, or
  a Pod that mounts the claim outside any InferenceService). The rule is the one
  `pvc-protection` uses: a Pod referencing the claim that has not reached `Succeeded`
  or `Failed` is still reading it. The cache keeps reporting `ReimportBlocked` with the
  Pod count and re-checks once a minute, since no watch fires when a Pod exits.
- A Job with the deterministic name that is not owned by the cache is never adopted
  or deleted; the cache reports `ImportJobConflict` until the collision is removed.

## Condition contract

The cache reports a single positive-polarity `Ready` condition (with
`observedGeneration`). `status.modelCopies` reports `total: 1` with `available` or
`failed` set accordingly; `status.nodeStatus` is empty in shared-PVC mode.

| `Ready` status | Reason | Meaning |
|----------------|--------|---------|
| `False` | `PVCNotFound` | The referenced PVC does not exist in the namespace. If it was deleted after an import, the import record is cleared and bound workloads are released on their next update. |
| `False` | `PVCTerminating` | The referenced PVC is being deleted and is held only while Pods still mount it. No new workload is bound and no import Job is created; the import record is kept for the workloads draining from it. |
| `False` | `UnsupportedVolumeMode` | The PVC uses `Block` volume mode. |
| `False` | `UnsupportedAccessMode` | The PVC does not include `ReadWriteMany`. |
| `False` | `InsufficientCapacity` | The PVC requested/bound storage is smaller than `modelSize`. |
| `False` | `DestinationConflict` | Another cache already imports this model onto the same PVC. |
| `False` | `ImportPending` | The import Job exists but has not started. |
| `False` | `ImportRunning` | The import Job is running. |
| `False` | `ImportFailed` | The import Job failed; delete the Job to retry. |
| `False` | `ImportCredentialError` | The `serviceAccountName`/`storage` credentials could not be resolved; no Job is created and the import is retried with backoff once they exist. |
| `False` | `ImportJobConflict` | The deterministic import Job name is occupied by a Job the cache does not own. |
| `False` | `ReimportBlocked` | The completed import Job is gone but consumers still reference the cache, or Pods still mount the claim; once both are gone one replacement import is created. |
| `True`  | `ImportSucceeded` | The model is imported and available for serving. |

`lastTransitionTime` changes only when the `Ready` status (True/False/Unknown)
changes, not when only the reason or message changes.

## Destination ownership

Within a namespace, the tuple `(pvcRef, storageKey)` may be owned by only one cache,
where `storageKey` is derived from `sourceModelUri`. Two caches importing the **same**
model onto the **same** PVC conflict (`DestinationConflict`); two caches importing
**different** models onto the same PVC are allowed (they use different subpaths).

## Readiness ordering and resulting URI

An InferenceService, LLMInferenceService base model, or LoRA adapter is routed to the
shared copy **only after** the cache reaches `Ready: True`. Until then the workload
falls back to its original `storageUri` as if the cache were absent.

A workload that is already bound to the cache stays bound if the cache later reports
`Ready: False` (for example `ReimportBlocked`, `PVCTerminating`, or a spec-generation
bump) while `status.sharedPVCImport` still records the import: the data is still on the
claim, so an unrelated update to the InferenceService or LLMInferenceService does not
strip the binding or roll its pods back to downloading from source. The record is
cleared when the referenced claim is gone (`PVCNotFound`) and when a fresh import starts
onto a recreated claim; in both cases the claim holds no data the workload can use. By
default a bound workload updated then falls back to its original `storageUri` (the
storage initializer, or a modelcar for `oci://`) and binds again on a later update once
the cache is `Ready: True`. The binding is also released when the workload no longer
matches the cache's `sourceModelUri`.

Once ready, the served model resolves to:

```
pvc://<pvcRef>/models/<storageKey><subPath>
```

Serving pods mount this `pvc://` URI read-only, so they carry no storage-initializer
transfer container: the model is already present on the shared volume.

## Deferred: authenticated private OCI

Authenticated private OCI import for shared-PVC caches is **not yet supported** and is
deferred to a follow-up. Use `hf://`, `s3://`, `gs://`, or other supported sources
in the meantime.
