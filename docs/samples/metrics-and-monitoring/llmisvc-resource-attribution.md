# Attribute resources to an LLMInferenceService

## Scrape the controller securely

With Prometheus Operator, you can use the
[controller ServiceMonitor and RBAC sample](llmisvc-controller-servicemonitor.yaml)
to scrape `llmisvc-controller-manager-service` on its `https` port (8443 by
default). vLLM and scheduler metrics use separate endpoints. The scraper
only needs `get` on the non-resource URL `/metrics`.

1. Issue a TLS server certificate with the DNS SAN
   `llmisvc-controller-manager-service.kserve.svc` from a CA you trust. Use
   `metrics-tls.crt` for the serving certificate chain, `metrics-tls.key` for
   the private key, and `metrics-ca.crt` for the CA bundle. This monitor cannot
   verify the controller's default ephemeral self-signed certificate.

   ```bash
   kubectl -n kserve create secret tls kserve-llmisvc-metrics-tls \
     --cert=metrics-tls.crt --key=metrics-tls.key
   kubectl -n kserve create configmap kserve-llmisvc-metrics-ca \
     --from-file=ca.crt=metrics-ca.crt
   ```

2. Mount `kserve-llmisvc-metrics-tls` read-only at `/etc/kserve/metrics-tls` in the
   controller's `manager` container. Keep HTTPS enabled and add
   `--metrics-cert-path=/etc/kserve/metrics-tls` to the container args. For Helm,
   add these release values:

   ```yaml
   kserve:
     llmisvc:
       controller:
         extraArgs: ["--metrics-cert-path=/etc/kserve/metrics-tls"]
         extraVolumes:
           - name: metrics-tls
             secret:
              secretName: kserve-llmisvc-metrics-tls
         extraVolumeMounts:
           - name: metrics-tls
             mountPath: /etc/kserve/metrics-tls
             readOnly: true
   ```

   For a manifest install, put the same settings in your Deployment overlay.
   Roll out the controller before scraping.

3. Check that Prometheus selects the ServiceMonitor and its namespace. If your
   Helm release sets `serviceMonitorSelector`, label the ServiceMonitor to match
   it. If you use a different KServe namespace or controller Service name,
   update the sample's namespaces, selector, relabeling and TLS server name.
   Issue the certificate for the updated TLS server name.

   From the repository root, apply the sample and provision the bearer token:

   ```bash
   kubectl apply -f docs/samples/metrics-and-monitoring/llmisvc-controller-servicemonitor.yaml
   set -o pipefail
   kubectl -n kserve create token kserve-llmisvc-metrics-scraper --duration=1h \
     | tr -d '\n' \
     | kubectl -n kserve create secret generic kserve-llmisvc-metrics-scraper-token \
         --from-file=token=/dev/stdin --dry-run=client -o yaml \
     | kubectl apply --server-side -f -
   ```

   Automate token rotation before the token expires. The API server sets the
   actual token lifetime. Allow only your monitoring stack and the identity
   that rotates the token to access the Secret.

With `honorLabels: true`, Prometheus keeps the workload's `namespace` and `pod`
labels when they conflict with the controller target's labels. Leave Prometheus
Operator's `overrideHonorLabels` off for this scraper. Otherwise, Prometheus
can rename those labels to `exported_namespace` and `exported_pod`, which breaks
the joins below. Exclude the controller Service from generic annotation-based
scrape jobs.

## Inventory metrics

`kserve_llminferenceservice_pod_info` is `1` for each observed Pod whose
controller-owner chain leads to an LLMInferenceService. This includes Pods from
LeaderWorkerSets, DisaggregatedSets and Deployments such as the managed scheduler
and tokenizer. Externally managed or shared Pods without a single
LLMInferenceService owner are outside that inventory. Leave the KServe-managed
`app.kubernetes.io/part-of=llminferenceservice` label intact so the controller
can see the Pod. On the metric, `component` comes from `app.kubernetes.io/component`
and `role` comes from `llm-d.ai/role`. Each is empty if the Pod lacks that label.

The gauge has `namespace`, `llmisvc_name`, `llmisvc_uid`, `pod` and `pod_uid`.
The UIDs distinguish services and Pods recreated with the same names. The
existing `kserve_llminferenceservice_info` gauge keeps its labels and adds
`llmisvc_uid`. Join the two on `namespace` and `llmisvc_uid`.
Both gauges export metadata labels from the owning LLMInferenceService whose
keys start with `observability.serving.kserve.io/`. For example:

```yaml
metadata:
  labels:
    observability.serving.kserve.io/org_id: org-123456
    observability.serving.kserve.io/cost-center: platform
```

These become `org_id` and `cost_center` in Prometheus. KServe strips the prefix,
replaces dots and hyphens with underscores, and adds a leading underscore to
names that start with a digit. It skips names reserved by either metric or by
Prometheus (`__`), and skips all labels that map to the same name. Services
without prefixed labels emit only the built-in labels. Each service exports at
most eight observability labels, selected in sorted label-name order. Set the
controller environment variable `LLMISVC_OBSERVABILITY_LABEL_LIMIT` to change
the limit; invalid and negative values fall back to eight. Before using an
exported label for billing, control who can set it, for example with an
admission policy.

`kserve_llminferenceservice_pod_inventory_up` is `0` if the collector fails to
list services or Pods or hits an error looking up an owner. It is `1` on success,
even if the inventory is empty. A deleted owner or one that no longer matches
does not count as an error. The collector can still report Pods it verified
during a partial failure. Check this gauge alongside Prometheus `up`, which
reports whether Prometheus could scrape the endpoint.

`kserve_llminferenceservice_pod_inventory_owner_available` reports whether the
optional LeaderWorkerSet and DisaggregatedSet APIs were available when the
controller started. A value of `0` means Pods owned through that API cannot be
attributed until the controller is restarted with the API installed.

## Example PromQL joins

These queries use `org_id` as an example. To carry another observability label
through a query, include its Prometheus name in the recording rule and in the
join and grouping where needed.

These queries assume one cluster. For multiple clusters, include a common
cluster label in recording rules, joins and aggregations. If you scrape more
than one controller target per cluster, use a recording rule to deduplicate
the samples from those targets:

```yaml
- record: kserve:llmisvc_pod_owner
  expr: |
    topk by (namespace, pod, pod_uid) (1,
      kserve_llminferenceservice_pod_info
    )
```

### CPU and memory requests and limits

In the upstream
[kube-state-metrics v2.17 Pod metric schema](https://github.com/kubernetes/kube-state-metrics/blob/v2.17.0/docs/metrics/workload/pod-metrics.md),
the container request and limit metrics include the Pod UID as `uid` by
default. You don't need a label allowlist or a `kube_pod_info` join. If your
scrape or recording rules drop `uid`, keep it from the raw series to avoid
matching by Pod name alone. The following queries copy KServe's `pod_uid` to
`uid` to total CPU requests (cores) and memory limits (bytes) per service:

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

Swap the resource and unit filters to get memory requests or CPU limits. These
container totals exclude scheduler accounting for init containers and Pod overhead.

### CPU and memory usage

For cAdvisor, join on the Pod UID when the exporter provides it. Otherwise,
join on `namespace` and `pod`. A name-based join cannot distinguish two Pods
with the same name if old and new samples overlap during scraping or staleness.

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

To count GPUs requested through a device plugin, sum the corresponding
kube-state-metrics extended resource. The exporter
[sanitizes extended resource names](https://github.com/kubernetes/kube-state-metrics/blob/v2.17.0/internal/store/pod.go),
so `nvidia.com/gpu` and `amd.com/gpu` appear as `nvidia_com_gpu` and
`amd_com_gpu` in Prometheus. The request count can differ from the physical
device count. For MIG instances, use the relevant resource name. For DRA
allocations, use a device-allocation exporter.

```promql
sum by (namespace, llmisvc_name, llmisvc_uid, org_id, resource) (
  kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|amd_com_gpu",uid!=""}
  * on (namespace, pod, uid) group_left (llmisvc_name, llmisvc_uid, org_id)
    label_replace(kserve:llmisvc_pod_owner, "uid", "$1", "pod_uid", "(.+)")
)
```

If NVIDIA DCGM Exporter reports GPU utilization and maps devices to Kubernetes
Pods, this query adds service identity to each utilization series (percent).
The exporter's device and model labels stay on the series:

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

For AMD and other device exporters, normalize the Pod labels on their per-Pod
allocation or usage metrics before joining. Include the Pod UID if the exporter
provides it. A node-level GPU series alone cannot tell you which Pod uses the
GPU. KServe reports ownership. It does not measure resource usage or set prices.
