# OCI model delivery through a CSI driver

This sample mounts a model stored as an OCI artifact through a CSI driver that implements the
[ModelPack](https://github.com/modelpack) model CSI contract, using the
`oci+csi://` storageUri scheme.

The driver pulls the artifact once per node and mounts the full model directory read-only into
every pod that references it. KServe adds an inline CSI volume (driver `model.csi.modelpack.org`,
attribute `model.csi.modelpack.org/reference`) and a read-only mount at `/mnt/models`. There is no
sidecar, no init container, no `subPath` and no shared process namespace.

## Prerequisites

| Requirement | Notes |
|---|---|
| Kubernetes | 1.25+ (inline CSI ephemeral volumes are GA) |
| CSI driver | `model.csi.modelpack.org` installed on every node that can run the predictor |
| KServe | InferenceService: `enableOciModelSupport: true` in the `storageInitializer` section of `inferenceservice-config` (not needed for LLMInferenceService) |
| Artifact | a ModelPack model artifact; the driver mounts the model directory itself, so no `/models/` layout is needed |

Registry credentials are handled by the driver, not by KServe.

## Compatible drivers

Any CSI driver that implements the ModelPack model CSI contract works (driver name
`model.csi.modelpack.org`, volume attribute `model.csi.modelpack.org/reference`), for example:

- llmman-csi from [llmman](https://github.com/llmmanorg/llmman) (Helm chart `deploy/helm/llmman-csi`;
  set `hostNetwork` only when the registry is plain HTTP on localhost)

If a driver is installed under another name (for example llmman-csi with the chart value
`driverName`), set `ociCsiDriverName` in the `storageInitializer` config to the same name.

## Usage

`oci+csi://` selects the mode for a single service:

```bash
kubectl apply -f inference_service.yaml
kubectl apply -f llm_inference_service.yaml
```

To make every bare `oci://` storageUri use the driver, set the mode cluster-wide instead:

```yaml
data:
  storageInitializer: |-
    {
      "enableOciModelSupport": true,
      "ociModelMode": "csi"
    }
```

If the driver is installed under a different name, set `ociCsiDriverName` in the same
`storageInitializer` section (Helm value `kserve.storage.ociCsiDriverName`); empty means
`model.csi.modelpack.org`. The volume attribute key stays `model.csi.modelpack.org/reference`.

## Verify

```bash
kubectl get pod -n kserve-test -l serving.kserve.io/inferenceservice=sklearn-oci-csi \
  -o jsonpath='{.items[0].spec.volumes}'
```

The pod has a `csi` volume with the driver name above and the reference
`registry.example.com/my-org/my-sklearn-model:v1`.

## Limitations

- `LocalModelCache` and `LocalModelNamespaceCache` reject `oci+csi://` sources; the driver already
  shares the model across the pods of a node.
- `confidential` has no effect: the model is pulled by the driver, not by KServe.
