# Attribute resources to an LLMInferenceService

Scrape `/metrics` on the `llmisvc-controller-manager-service` metrics port
(HTTPS on port 8443 by default, with Kubernetes authentication and authorization).
This endpoint is separate from the vLLM and scheduler metrics endpoints. Keep
the metric's `namespace` and `pod` labels when configuring your scrape, for
example with `honor_labels: true` (`honorLabels: true` in a ServiceMonitor).
Otherwise, conflicting target labels can put the workload labels under
`exported_namespace` and `exported_pod`.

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

kube-state-metrics uses `uid` for the Pod UID. Copy `pod_uid` to `uid` to
join by UID rather than relying on Pod names alone. For example, total CPU
requests (cores) and memory limits (bytes) per service:

```promql
sum by (namespace, llmisvc_name, llmisvc_uid, org_id) (
  kube_pod_container_resource_requests{resource="cpu",unit="core"}
  * on (namespace, pod, uid) group_left (llmisvc_name, llmisvc_uid, org_id)
    label_replace(kserve:llmisvc_pod_owner, "uid", "$1", "pod_uid", "(.+)")
)
```

```promql
sum by (namespace, llmisvc_name, llmisvc_uid, org_id) (
  kube_pod_container_resource_limits{resource="memory",unit="byte"}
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
extended resource. This is the number of GPU resources requested, not
necessarily a count of physical devices. For MIG instances or DRA allocations
use the relevant resource name or a device-allocation exporter, respectively.

```promql
sum by (namespace, llmisvc_name, llmisvc_uid, org_id, resource) (
  kube_pod_container_resource_requests{resource=~"nvidia_com_gpu|amd_com_gpu"}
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
