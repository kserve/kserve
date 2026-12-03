# Attribute resources to an LLMInferenceService

## Scrape the controller securely

The [controller ServiceMonitor and RBAC sample](llmisvc-controller-servicemonitor.yaml)
is an opt-in install for Prometheus Operator. It scrapes only
`llmisvc-controller-manager-service` on its `https` port (8443 by default).
This endpoint is separate from vLLM and scheduler metrics. The scraping
identity has `get` on the non-resource URL `/metrics`; it does not need
permission to read inference workloads from the Kubernetes API.

1. Issue a TLS server certificate with the DNS SAN
   `llmisvc-controller-manager-service.kserve.svc` from a CA you trust. Use
   your issuer's serving certificate chain and private key for `metrics-tls.crt`
   and `metrics-tls.key`, and the CA bundle for `metrics-ca.crt`. The controller's
   default ephemeral self-signed certificate is not suitable for this monitor.

   ```bash
   kubectl -n kserve create secret tls llmisvc-metrics-tls \
     --cert=metrics-tls.crt --key=metrics-tls.key
   kubectl -n kserve create configmap llmisvc-metrics-ca \
     --from-file=ca.crt=metrics-ca.crt
   ```

2. Mount `llmisvc-metrics-tls` read-only under `/etc/kserve/metrics-tls` on the
   controller's `manager` container. Append
   `--metrics-cert-path=/etc/kserve/metrics-tls` to its args and keep HTTPS
   enabled. For Helm, add this to your release values:

   ```yaml
   kserve:
     llmisvc:
       controller:
         extraArgs: ["--metrics-cert-path=/etc/kserve/metrics-tls"]
         extraVolumes:
           - name: metrics-tls
             secret:
               secretName: llmisvc-metrics-tls
         extraVolumeMounts:
           - name: metrics-tls
             mountPath: /etc/kserve/metrics-tls
             readOnly: true
   ```

   For a manifest install, apply the equivalent args, volume and volume mount
   in your Deployment overlay. Roll out the controller with the new settings
   before scraping.

3. Ensure your Prometheus instance selects the ServiceMonitor and its
   namespace. If using a Helm release with a `serviceMonitorSelector`, add
   the required labels to the sample's ServiceMonitor. If your KServe
   namespace or controller Service name differs, update the sample's namespaces,
   selector, relabeling and TLS server name to match, and issue the certificate
   for that name.

   From the repository root, apply the sample and provision the bearer token:

   ```bash
   kubectl apply -f docs/samples/metrics-and-monitoring/llmisvc-controller-servicemonitor.yaml
   set -o pipefail
   kubectl -n kserve create token llmisvc-metrics-scraper --duration=1h \
     | tr -d '\n' \
     | kubectl -n kserve create secret generic llmisvc-metrics-scraper-token \
         --from-file=token=/dev/stdin --dry-run=client -o yaml \
     | kubectl apply --server-side -f -
   ```

   For ongoing scraping, automate the token refresh before the TokenRequest
   expires (the API server determines the actual lifetime). Restrict access to
   the token Secret to your monitoring stack and the identity that rotates it.

The sample uses `honorLabels: true` so `namespace` and `pod` identify the
workload, not the controller target. Do not enable Prometheus Operator's
`overrideHonorLabels` for this scraper. Without label preservation, Prometheus
can rename the workload labels to `exported_namespace` and `exported_pod`,
and the joins below will not work. Exclude the controller Service from any
generic annotation-based scrape job so it is only scraped with these settings.

## Inventory metrics

`kserve_llminferenceservice_pod_info` is a gauge of `1` for each observed Pod whose
controller-owner chain resolves to an LLMInferenceService. It covers
Deployments (including the managed scheduler and tokenizer), LeaderWorkerSets
and DisaggregatedSets. It does not cover externally managed or shared Pods
without a single LLMInferenceService owner. Leave the KServe-managed
`app.kubernetes.io/part-of=llminferenceservice` label intact so the controller
can observe the Pod. The `component` and `role` labels come from the Pod's
`app.kubernetes.io/component` and `llm-d.ai/role` labels respectively, and are
empty if the Pod has no corresponding label.

The gauge carries `namespace`, `llmisvc_name`, `llmisvc_uid`, `pod` and `pod_uid`
to distinguish recreated services and Pods. The existing
`kserve_llminferenceservice_info` gauge retains its labels and adds
`llmisvc_uid`, so you can join the two on `namespace` and `llmisvc_uid`.
Both gauges also expose `org_id`, taken only from the service's
`observability.serving.kserve.io/org_id` metadata label:

```yaml
metadata:
  labels:
    observability.serving.kserve.io/org_id: org-123456
```

`org_id` is empty if the label is unset. It is not a trusted billing identity
unless your cluster controls who can set it, for example through admission
policy. Other labels under that prefix are not exported.

`kserve_llminferenceservice_pod_inventory_up` is `0` if a service or Pod list
or an owner lookup fails, and `1` for successful collection, including an
empty inventory. A deleted or no-longer-matching owner is not a read error.
Some verified Pods may still be emitted during a partial failure. Check this
gauge as well as Prometheus `up`, which only reports whether the endpoint was
scraped successfully.

## Example PromQL joins

The examples assume a single cluster. When querying multiple clusters, include
a common cluster label in recording rules, joins and aggregations. Scrape one
controller target per cluster, or remove duplicate replica/target labels with a
recording rule:

```yaml
- record: kserve:llmisvc_pod_owner
  expr: |
    max by (namespace, pod, pod_uid, llmisvc_name, llmisvc_uid, org_id, component, role) (
      kserve_llminferenceservice_pod_info
    )
```

### CPU and memory requests and limits

These examples use the upstream
[kube-state-metrics v2.17 Pod metric schema](https://github.com/kubernetes/kube-state-metrics/blob/v2.17.0/docs/metrics/workload/pod-metrics.md).
The container request and limit metrics expose the Pod UID as `uid` by
default; no label allowlist or `kube_pod_info` join is needed. If your scrape
or recording rules drop `uid`, preserve it from the raw series rather than
recovering it by Pod name alone. Copy KServe's `pod_uid` to `uid` for the join.
For example, total CPU requests (cores) and memory limits (bytes) per service:

```promql
sum by (namespace, llmisvc_name, llmisvc_uid, org_id) (
  kube_pod_container_resource_requests{resource="cpu",unit="core",uid!=""}
  * on (namespace, pod, uid) group_left (llmisvc_name, llmisvc_uid, org_id)
    label_replace(kserve:llmisvc_pod_owner, "uid", "$1", "pod_uid", "(.+)")
)
```

```promql
sum by (namespace, llmisvc_name, llmisvc_uid, org_id) (
  kube_pod_container_resource_limits{resource="memory",unit="byte",uid!=""}
  * on (namespace, pod, uid) group_left (llmisvc_name, llmisvc_uid, org_id)
    label_replace(kserve:llmisvc_pod_owner, "uid", "$1", "pod_uid", "(.+)")
)
```

Use the other resource/unit and metric combinations for memory requests and CPU
limits. These are container totals; they do not include scheduler accounting
for init containers or Pod overhead.

### CPU and memory usage

For cAdvisor, join on `namespace` and `pod` if Pod UID is not available. These
joins cannot distinguish a reused Pod name during scrape or staleness overlap;
prefer UID-based joins if your exporter exposes the UID.

```promql
sum by (namespace, llmisvc_name, llmisvc_uid, org_id) (
  rate(container_cpu_usage_seconds_total{container!="",container!="POD",pod!=""}[5m])
  * on (namespace, pod) group_left (llmisvc_name, llmisvc_uid, org_id)
    kserve:llmisvc_pod_owner
)
```

This returns CPU usage in cores. Substitute
`container_memory_working_set_bytes{container!="",container!="POD",pod!=""}`
for the `rate(...)` expression to get working set memory in bytes.

### GPU count, model and utilization

For device-plugin GPU requests, sum the appropriate kube-state-metrics
extended resource. The exporter
[sanitizes extended resource names](https://github.com/kubernetes/kube-state-metrics/blob/v2.17.0/internal/store/pod.go),
so `nvidia.com/gpu` and `amd.com/gpu` appear as `nvidia_com_gpu` and
`amd_com_gpu` in Prometheus. These are counts of requested resources, not
necessarily of physical devices. For MIG instances or DRA allocations use the
relevant resource name or a device-allocation exporter, respectively.

```promql
sum by (namespace, llmisvc_name, llmisvc_uid, org_id, resource) (
  kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|amd_com_gpu",uid!=""}
  * on (namespace, pod, uid) group_left (llmisvc_name, llmisvc_uid, org_id)
    label_replace(kserve:llmisvc_pod_owner, "uid", "$1", "pod_uid", "(.+)")
)
```

For example, with NVIDIA DCGM Exporter reporting GPU utilization and Kubernetes
Pod mapping, this attaches service identity to each reported utilization series
(percent), preserving the exporter's device and model labels:

```promql
DCGM_FI_DEV_GPU_UTIL{namespace!="",pod!=""}
* on (namespace, pod) group_left (llmisvc_name, llmisvc_uid, org_id, pod_uid)
  kserve:llmisvc_pod_owner
```

When the exporter provides the `modelName` label, use the same join for a
model inventory regardless of the current utilization value:

```promql
group by (namespace, llmisvc_name, llmisvc_uid, org_id, modelName) (
  DCGM_FI_DEV_GPU_UTIL{namespace!="",pod!="",modelName!=""}
  * on (namespace, pod) group_left (llmisvc_name, llmisvc_uid, org_id)
    kserve:llmisvc_pod_owner
)
```

AMD and other device exporters use their own metric and label names. Use their
per-Pod allocation or usage series after normalizing the Pod labels, and include
the Pod UID in the join if available. A node-only GPU series cannot by itself
identify which Pod uses the GPU. KServe supplies ownership metadata; it does not
measure resource usage or define pricing.
