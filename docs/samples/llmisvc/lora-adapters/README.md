# LoRA Adapter Examples

This directory contains example configurations for deploying LLM inference services with LoRA (Low-Rank Adaptation) adapters.

## Overview

LoRA adapters allow you to serve a base model with task-specific or domain-specific adaptations without duplicating the full model weights. The LLMInferenceService controller automatically downloads adapters and configures the vLLM runtime to use them.

## What are LoRA Adapters?

**LoRA (Low-Rank Adaptation)** is a parameter-efficient fine-tuning technique that adapts large language models by training small adapter modules instead of the full model ([vLLM LoRA docs](https://docs.vllm.ai/en/stable/features/lora.html)). Benefits include:

- **Storage Efficiency**: Adapters are typically 1-100 MB vs. multi-GB base models
- **Multi-Tenancy**: Serve multiple adapted versions of a model from a single deployment
- **Request-Level Selection**: Select among adapters already loaded by the service
- **Task Specialization**: Different adapters for translation, summarization, coding, etc.

## Prerequisites

- Kubernetes cluster with GPU nodes
- Base model accessible via HuggingFace, S3, OCI, or PVC
- LoRA adapter weights accessible via supported URI schemes
- vLLM-compatible runtime (default for LLMInferenceService)
- For OCI LoRA adapters: meet the [Kubernetes and container runtime requirements](#oci-lora-runtime-requirements) below and configure a registry `imagePullSecret` when required

### OCI LoRA runtime requirements

OCI LoRA adapters use read-only ImageVolumes with `subPath: models`. Both Kubernetes
and the container runtime on every node that can run the inference Pod must support
ImageVolume subpaths:

| Component | Requirement for OCI LoRA adapters |
|-----------|----------------------------------|
| Kubernetes 1.33–1.34 | Enable `ImageVolume=true` in `--feature-gates` on the kube-apiserver and kubelets. |
| Kubernetes 1.35 | ImageVolume is beta and enabled by default; it must not be explicitly disabled. |
| Kubernetes 1.36+ | ImageVolume is stable and enabled by default. |
| containerd | **2.2.0+**, which adds ImageVolume `subPath` support. containerd 2.1's initial ImageVolume support is insufficient for this mount layout. |
| Other CRI runtimes | Must support ImageVolume with `subPath`, for example CRI-O 1.33+. |

Kubernetes 1.31–1.32 cannot run this configuration even with `ImageVolume=true`,
because ImageVolume subpaths require Kubernetes 1.33+. The image must contain the
adapter files under `/models/`. Private registry credentials must be available to
the kubelet through node credentials or ServiceAccount/Pod `imagePullSecrets`.

These are feature requirements; also use a Kubernetes/runtime combination supported
by your distribution. See the [Kubernetes ImageVolume documentation](https://kubernetes.io/docs/concepts/storage/volumes/#image),
the [Kubernetes 1.33 ImageVolume announcement](https://kubernetes.io/blog/2025/04/29/kubernetes-v1-33-image-volume-beta/),
and the [containerd 2.2.0 release notes](https://github.com/containerd/containerd/releases/tag/v2.2.0).

## Supported URI Schemes

The controller supports the following URI schemes for LoRA adapters:

| Scheme    | Description                          | Example                                      | Use Case                        |
|-----------|--------------------------------------|----------------------------------------------|---------------------------------|
| `hf://`   | HuggingFace Hub                      | `hf://my-org/my-lora-adapter`                | Public or authenticated HF repo |
| `s3://`   | S3-compatible object storage         | `s3://my-bucket/adapters/lora-v1`            | Private storage, large adapters |
| `pvc://`  | Kubernetes PersistentVolumeClaim     | `pvc://my-pvc/path/to/adapter`               | Pre-downloaded or shared PVC    |
| `oci://`  | OCI image mounted as an ImageVolume  | `oci://registry.example.com/lora@sha256:...` | Immutable registry artifact    |
| `oci+native://` | Explicit native OCI ImageVolume | `oci+native://registry.example.com/lora@sha256:...` | Immutable registry artifact |

Both OCI schemes always use ImageVolumes for adapters, regardless of the base
model's OCI mode. Pin each adapter to its registry digest using `@sha256:`
followed by 64 lowercase hexadecimal characters. A tag alone, a query string
or a fragment is invalid. KServe checks the entire reference at admission
and again after merging presets.

For the base model itself, KServe also supports `oci+native://` which mounts the model container image as a Kubernetes-native [ImageVolume](https://kubernetes.io/docs/concepts/storage/volumes/#image) (no sidecar, requires a runtime with ImageVolume support; K8s ≥ 1.33 is required when using the `models` subPath). See [docs/samples/storage/oci-image-volume/](../../storage/oci-image-volume/README.md) for details.

### OCI LoRA Adapter

Before applying this example, verify the [runtime requirements](#oci-lora-runtime-requirements)
on all nodes eligible to run the inference Pod.

The OCI adapter image must use the KServe ModelCar layout:

```text
/models/
├── adapter_config.json
└── adapter_model.safetensors
```

Replace the example image and digest with your published adapter. This example
also downloads a second adapter from Hugging Face. Replace its URI with a
compatible adapter or omit the second entry to use only the registry adapter.

```yaml
spec:
  model:
    uri: hf://Qwen/Qwen2.5-7B-Instruct
    name: Qwen/Qwen2.5-7B-Instruct
    lora:
      adapters:
        - name: finance
          uri: oci+native://harbor.example.com/lora/finance@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
        - name: support
          uri: hf://example-org/qwen-support-lora
```

The storage initializer downloads the base model and the `support` adapter to
one staging volume. The serving container mounts the downloaded directories
read-only at `/mnt/models` and `/mnt/lora/support`. This leaves
`/mnt/lora/finance` available for the image's `models` subdirectory even
when the staging PVC starts empty. Changing the digest rolls out a new Pod
template.

The kubelet pulls OCI adapters directly as ImageVolumes. This bypasses
LocalModelCache and the storage initializer. If your service requires
[`CacheRequired`](../../localmodelcache/shared-pvc.md#per-workload-cache-policy),
use a PVC adapter or an HF or S3 adapter backed by a cache. KServe rejects
OCI adapters with this policy, including adapters inherited from a preset.

A ModelCar or `oci+csi://` base model still uses its own storage mode.
OCI adapters always require ImageVolume support. If the cluster or runtime
lacks ImageVolume subpath support, use an HF, S3 or PVC adapter instead.

If a preset already defines the generated volume name or adapter mount path,
KServe requires an exact match. Check the image reference, `IfNotPresent`
pull policy, volume name, mount path, `subPath: models` and `readOnly: true`.
Remove conflicting volume or mount definitions from the preset.

## Examples

### 1. Single HuggingFace LoRA Adapter ([test-examples/01-lora-hf-cpu.yaml](test-examples/01-lora-hf-cpu.yaml))

Deploy a base model with one LoRA adapter from HuggingFace Hub.

**Configuration:**
- Base Model: facebook/opt-125m (CPU, small enough to run without a GPU)
- Adapter: Single HuggingFace adapter
- Replicas: 1

**Use Case:**
- Public HuggingFace adapters
- Quick testing and development
- No additional storage setup required

**Deployment:**
```bash
kubectl apply -f test-examples/01-lora-hf-cpu.yaml
```

**YAML snippet:**
```yaml
spec:
  model:
    uri: hf://facebook/opt-125m
    name: facebook/opt-125m
    lora:
      adapters:
        - name: lora-adapter-1
          uri: hf://edbeeching/opt-125m-lora
```

### 2. Multiple LoRA Adapters ([test-examples/02-lora-multi-hf-cpu.yaml](test-examples/02-lora-multi-hf-cpu.yaml))

Deploy a base model with multiple LoRA adapters. Adapters are independent, so
each `uri` can use any scheme from the table above, including a mix of
downloaded, PVC and OCI adapters.

**Configuration:**
- Base Model: facebook/opt-125m (CPU, small enough to run without a GPU)
- Adapters: two HuggingFace adapters
- Replicas: 1

**Use Case:**
- Multi-tenant deployments
- Multiple task-specific adapters
- Mixed storage backends

**Deployment:**
```bash
kubectl apply -f test-examples/02-lora-multi-hf-cpu.yaml
```

**YAML snippet:**
```yaml
spec:
  model:
    uri: hf://facebook/opt-125m
    name: facebook/opt-125m
    lora:
      adapters:
        - name: adapter-1
          uri: hf://edbeeching/opt-125m-lora
        - name: adapter-2
          uri: hf://edbeeching/opt-125m-lora
      # Optional: override vLLM LoRA runtime settings. Leave them unset and vLLM's
      # own defaults apply (--max-lora-rank 16, --max-loras 1) - the controller
      # only passes these through when they are set explicitly.
      maxRank: 64
      maxAdapters: 2
      maxCpuAdapters: 4
```

### 3. S3 LoRA Adapter with Custom Endpoint

Deploy with a LoRA adapter from S3-compatible storage (MinIO, Ceph, etc.).
No ready-made manifest ships for this one - it needs an S3 endpoint and
credentials that are specific to your cluster. Take example 1 and swap the
adapter URI for an `s3://` one.

**Configuration:**
- Adapter: S3-compatible storage
- Custom S3 endpoint configured

**Use Case:**
- Private object storage
- On-premises deployments
- Custom S3-compatible backends (MinIO, Ceph)

**Deployment:**
```bash
# Create S3 configuration
kubectl create secret generic s3-config \
  --from-literal=AWS_ACCESS_KEY_ID=<key> \
  --from-literal=AWS_SECRET_ACCESS_KEY=<secret> \
  --from-literal=S3_ENDPOINT=https://minio.example.com \
  --from-literal=S3_USE_HTTPS=1
```

### 4. LocalModelCache LoRA Adapter ([llm-inference-service-lora-localmodelcache.yaml](llm-inference-service-lora-localmodelcache.yaml))

Deploy a base model and LoRA adapter from LocalModelCache when both URIs match cache entries.

**Configuration:**
- Base Model: HuggingFace URI cached via LocalModelCache
- Adapter: HuggingFace URI cached via a separate LocalModelCache
- Node group: targets GPU worker nodes

**Use Case:**
- Fast pod startup without downloading base model or adapters
- Platform-managed local model distribution for multi-adapter LLM services
- Adapter caching independent of base model caching

**Deployment:**
```bash
kubectl apply -f llm-inference-service-lora-localmodelcache.yaml
```

**YAML snippet:**
```yaml
spec:
  model:
    uri: hf://my-org/my-base-model
    lora:
      adapters:
        - name: sql-adapter
          uri: hf://my-org/my-sql-lora-adapter
```

When the URIs match LocalModelCache CRs, the controller:
- Sets local model metadata on the LLMInferenceService (base label + slim `localmodel-lora` annotation with `cache` / optional `namespace`)
- Resolves source URI and PVC name from the referenced cache at reconcile time
- Mounts cached PVCs for the base model and adapters
- Skips storage-initializer downloads for cached URIs
- Blocks LocalModelCache deletion while the service references cached adapters

### 5. PVC-Based LoRA Adapter ([test-examples/04-lora-pvc-cpu.yaml](test-examples/04-lora-pvc-cpu.yaml))

Deploy with a LoRA adapter stored in a PersistentVolumeClaim.

**Configuration:**
- Base Model: facebook/opt-125m (CPU, small enough to run without a GPU)
- Adapter: PVC storage
- Replicas: 1

**Use Case:**
- Pre-downloaded adapters
- Shared storage across services
- Air-gapped environments
- No storage-initializer overhead (adapter already on disk)

**Deployment:**
```bash
# Create the PVC and populate it with adapter weights.
# The sample ships a Job that downloads the adapter for you.
kubectl apply -f test-examples/03-setup-lora-pvc.yaml

# Deploy service
kubectl apply -f test-examples/04-lora-pvc-cpu.yaml
```

**YAML snippet:**
```yaml
spec:
  model:
    uri: hf://facebook/opt-125m
    name: facebook/opt-125m
    lora:
      adapters:
        - name: pvc-adapter
          uri: pvc://lora-adapters-pvc/opt-125m-lora
```

## How It Works

### Automatic LoRA Integration

When you specify `spec.model.lora.adapters`, the controller automatically:

1. **Downloads Adapters** (for `hf://` and `s3://`):
   - Runs storage-initializer as an init container
   - Downloads all adapters in parallel
   - Mounts adapters to `/mnt/lora/<adapter-name>`

2. **Mounts PVC Adapters** (for `pvc://`):
   - Declares one volume per claim, with one mount per adapter - adapters sharing a claim,
     including one they share with a `pvc://` base model, resolve to a single volume
   - Mounts to `/mnt/lora/<adapter-name>`
   - Read-only to prevent accidental modification

3. **Mounts OCI Adapters** (for `oci://` and `oci+native://`):
   - Creates one read-only ImageVolume per adapter
   - Mounts the image's `/models` directory to `/mnt/lora/<adapter-name>`
   - Does not create a LoRA storage-initializer or sidecar

4. **Configures vLLM Runtime**:
   - Appends `--enable-lora` to vLLM CLI arguments
   - Sets `--max-lora-rank`, `--max-loras`, `--max-cpu-loras` only when explicitly set in `spec.model.lora`; vLLM's own defaults apply otherwise
   - Passes JSON `--lora-modules` entries for each adapter, preserving both `adapter-name` and `publishers/<namespace>/models/<adapter-name>` aliases

### Adapter Path Sanitization

Adapter names are sanitized to create valid filesystem paths:
- Invalid characters (`/`, `\`, `:`, etc.) are replaced with `-`
- Only alphanumeric, dash, underscore, and dot are allowed
- Example: `my/adapter:v1` → `my-adapter-v1`

### Storage Initializer

For `hf://` and `s3://` adapters:
- **Enabled by default** (unless `spec.storageInitializer.enabled: false`)
- Downloads HF and S3 adapters in a single init container run
- Uses parallel downloads for efficiency
- Shares the configured staging volume (an `emptyDir` by default) with the main container

For `pvc://` adapters:
- Keep `storageInitializer.enabled` at its default. PVC adapters require no download.
- PVC is mounted directly to the pod, once per claim however many adapters it backs
- Faster startup (no download phase)

## Using LoRA Adapters at Inference Time

### OpenAI-Compatible API

Use the `model` parameter in requests to select which adapter to use:

```bash
# Request using the adapter (example 1 above)
curl -k https://<route-url>/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{
    "model": "lora-adapter-1",
    "messages": [
      {"role": "user", "content": "What is Kubernetes?"}
    ]
  }'

# Request using the base model (no adapter)
curl -k https://<route-url>/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{
    "model": "facebook/opt-125m",
    "messages": [
      {"role": "user", "content": "What is Kubernetes?"}
    ]
  }'
```

### Adapter Selection

- **With adapter**: Set `"model": "<adapter-name>"` (matches `spec.model.lora.adapters[].name`)
- **Without adapter**: Set `"model": "<base-model-name>"` (matches `spec.model.name`)
- vLLM automatically loads the appropriate adapter weights for each request

## Configuration Details

### LoRA Rank Limit

vLLM defaults `--max-lora-rank` to 16. This must be ≥ the rank used during adapter training.

If your adapters use a higher rank, set `spec.model.lora.maxRank`:

```yaml
spec:
  model:
    lora:
      maxRank: 128
      adapters:
        - name: my-adapter
          uri: hf://my-org/my-high-rank-adapter
```

### Multiple Adapters

All adapters are loaded at service startup. vLLM can switch between adapters dynamically per request without reloading.

Use `spec.model.lora.maxAdapters` and `spec.model.lora.maxCpuAdapters` to control how many adapters are kept in GPU and CPU memory respectively:

```yaml
spec:
  model:
    lora:
      maxAdapters: 2      # max adapters in GPU memory simultaneously (default: number of adapters)
      maxCpuAdapters: 4   # max adapters cached in CPU memory (default: number of adapters)
      adapters:
        - name: adapter-1
          uri: hf://my-org/adapter-1
        - name: adapter-2
          uri: hf://my-org/adapter-2
```

**Resource impact:**
- Each adapter consumes GPU memory proportional to its rank
- Higher `maxAdapters` increases GPU memory overhead
- Use `maxCpuAdapters` to cache adapters in CPU memory when not actively serving
- Monitor GPU memory usage when serving many adapters

### Adapter Name Constraints

- Adapter names must be unique within a service
- Adapter names must differ from the base model name
- Names are case-sensitive

## Monitoring and Verification

### Check Pod Status

```bash
# List pods
kubectl get pods -l app.kubernetes.io/component=llminferenceservice-workload

# Check init container logs (for hf:// or s3:// adapters)
kubectl logs <pod-name> -c storage-initializer

# Check main container logs
kubectl logs <pod-name> -c main
```

### Verify LoRA Loading

Look for these messages in the main container logs:

```
INFO: Loaded new LoRA adapter: name 'sql-adapter', path '/mnt/lora/sql-adapter'
INFO: Loaded new LoRA adapter: name 'code-adapter', path '/mnt/lora/code-adapter'
```

### Check vLLM Configuration

```bash
kubectl logs <pod-name> -c main | grep -E "enable.lora|max.lora|lora.modules"
```

Expected output:
```
'enable_lora': True
'max_lora_rank': 64
'max_loras': 2
'max_cpu_loras': 2
'lora_modules': [LoRAModulePath(name='sql-adapter', path='/mnt/lora/sql-adapter'), ...]
```

## Limitations

### Unsupported Features

- **Runtime LoRA loading/unloading**: Adapter changes require a Pod rollout
- **OCI adapters on unsupported clusters**: ImageVolume support is required; use `hf://`, `s3://`, or `pvc://` when the cluster does not provide it

### Storage Initializer Dependency

- Keep `spec.storageInitializer.enabled` enabled (the default) for `hf://`, `s3://`, and `pvc://` adapters. The controller mounts PVCs directly but rejects PVC adapters when this setting is false.
- `oci://` and `oci+native://` adapters still mount as ImageVolumes when `spec.storageInitializer.enabled` is false.

### Runtime Constraints

- All adapters must be compatible with the base model architecture
- Adapters must use LoRA format compatible with vLLM
- Maximum rank is limited by `spec.model.lora.maxRank` (vLLM default: 16); increase it if adapters were trained with a higher rank

## Troubleshooting

### Adapters Not Loading

**Symptom**: vLLM starts but adapters are not listed in logs

**Possible causes:**
1. **Incorrect URI format**: Check the [supported schemes](#supported-uri-schemes) and pin OCI references by digest
2. **Storage-initializer disabled**: For `hf://`, `s3://` or `pvc://`, ensure `storageInitializer.enabled` is not false
3. **PVC not mounted**: For `pvc://`, verify PVC exists and is bound

**Debugging:**
```bash
# Check init container status
kubectl describe pod <pod-name>

# View storage-initializer logs
kubectl logs <pod-name> -c storage-initializer

# Check volume mounts
kubectl get pod <pod-name> -o jsonpath='{.spec.containers[0].volumeMounts}' | jq
```

### Download Failures (HuggingFace)

**Symptom**: Storage-initializer fails with authentication error

**Solution:**
```bash
# Create HuggingFace token secret
kubectl create secret generic hf-token \
  --from-literal=HF_TOKEN=<your-token>

# Reference in LLMInferenceService
spec:
  template:
    containers:
      - name: storage-initializer
        env:
          - name: HF_TOKEN
            valueFrom:
              secretKeyRef:
                name: hf-token
                key: HF_TOKEN
```

### Download Failures (S3)

**Symptom**: Storage-initializer fails to download from S3

**Solution:**
```bash
# Verify S3 credentials
kubectl create secret generic s3-creds \
  --from-literal=AWS_ACCESS_KEY_ID=<key> \
  --from-literal=AWS_SECRET_ACCESS_KEY=<secret>

# For custom S3 endpoints (MinIO, etc.)
kubectl create secret generic s3-config \
  --from-literal=AWS_ACCESS_KEY_ID=<key> \
  --from-literal=AWS_SECRET_ACCESS_KEY=<secret> \
  --from-literal=S3_ENDPOINT=https://minio.example.com \
  --from-literal=S3_USE_HTTPS=1
```

### PVC Mount Failures

**Symptom**: Pod fails to start with volume mount error

**Possible causes:**
1. PVC does not exist
2. PVC is not bound to a PV
3. PVC access mode incompatible (must support ReadOnlyMany or ReadWriteMany for multiple replicas)

**Debugging:**
```bash
# Check PVC status
kubectl get pvc <pvc-name>

# Check PV binding
kubectl describe pvc <pvc-name>
```

### Adapter Name Conflicts

**Symptom**: Validation error: "LoRA adapter name X must differ from base model name Y"

**Solution**: Ensure each adapter has a unique name that differs from `spec.model.name`.

### Out of Memory Errors

**Symptom**: vLLM crashes with CUDA OOM error when loading adapters

**Possible causes:**
- Too many adapters loaded simultaneously
- Adapters with high rank
- Insufficient GPU memory

**Solutions:**
1. Reduce number of adapters
2. Use lower-rank adapters (re-train if necessary)
3. Increase GPU memory allocation
4. Set `spec.model.lora.maxAdapters` to a smaller value if only a subset of adapters need to be in GPU memory at once

## Performance Considerations

### Adapter Switching Overhead

- Switching between adapters has minimal latency impact (~1-5ms)
- vLLM keeps all loaded adapters in GPU memory
- No reloading required when switching between requests

### Memory Usage

Approximate GPU memory per adapter:
```
adapter_memory ≈ rank × num_layers × hidden_dim × 2 × sizeof(fp16)
```

For a 7B model with rank=64:
- Typical adapter: 50-100 MB GPU memory
- 10 adapters: 500MB-1GB additional GPU memory

### Download Performance

For `hf://` and `s3://`:
- Download time depends on adapter size and network bandwidth
- Multiple adapters are downloaded in parallel
- Use `pvc://` to avoid download overhead for frequently used adapters

## Advanced Configuration

### Custom vLLM Arguments

Prefer using the spec fields (`maxRank`, `maxAdapters`, `maxCpuAdapters`) over `VLLM_ADDITIONAL_ARGS` for LoRA configuration. Use `VLLM_ADDITIONAL_ARGS` only when you need to pass other vLLM flags alongside LoRA settings:

```yaml
spec:
  model:
    lora:
      maxRank: 128
      maxAdapters: 2
      maxCpuAdapters: 4
      adapters:
        - name: my-adapter
          uri: hf://my-org/my-adapter
```

**Note**: If you manually specify `--lora-modules` in `VLLM_ADDITIONAL_ARGS` or container args, the controller will skip automatic LoRA injection.

### Pre-download to PVC

For production deployments, consider pre-downloading adapters to PVC:

```bash
# Create job to download adapters
apiVersion: batch/v1
kind: Job
metadata:
  name: download-adapters
spec:
  template:
    spec:
      containers:
      - name: downloader
        image: quay.io/kserve/storage-initializer:latest
        command: ["/storage-initializer"]
        args:
          - "hf://my-org/adapter1"
          - "/mnt/adapters/adapter1"
          - "hf://my-org/adapter2"
          - "/mnt/adapters/adapter2"
        volumeMounts:
        - name: adapter-storage
          mountPath: /mnt/adapters
      volumes:
      - name: adapter-storage
        persistentVolumeClaim:
          claimName: adapter-pvc
      restartPolicy: Never
```

Then reference in LLMInferenceService:
```yaml
spec:
  model:
    lora:
      adapters:
        - name: adapter1
          uri: pvc://adapter-pvc/adapter1
        - name: adapter2
          uri: pvc://adapter-pvc/adapter2
```

Benefits:
- Faster pod startup (no download phase)
- Consistent adapter versions across replicas
- Works in air-gapped environments
