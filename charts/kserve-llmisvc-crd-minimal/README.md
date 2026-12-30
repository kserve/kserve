# kserve-llmisvc-crd-minimal

Helm chart for deploying LLMInferenceService minimal crds

![Version: v0.22.0-rc1](https://img.shields.io/badge/Version-v0.22.0--rc1-informational?style=flat-square) ![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square) ![AppVersion: v0.22.0-rc1](https://img.shields.io/badge/AppVersion-v0.22.0--rc1-informational?style=flat-square)

## Installing the Chart

To install the chart, run the following:

```console
$ helm install kserve-llmisvc-crd-minimal oci://ghcr.io/kserve/charts/kserve-llmisvc-crd-minimal --version v0.22.0-rc1
```

Install it in the namespace of `kserve-llmisvc-resources`, or set `webhookNamespace` to that namespace.

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| clusterStorageContainerCRD.install | bool | `true` | Whether this chart may install the ClusterStorageContainer CRD. The CRD is shared by the kserve-crd and kserve-llmisvc-crd charts (and their -minimal variants), and a Helm release cannot own it if another release already does. When true, the CRD is rendered unless a different Helm release in the cluster already owns it. That check needs cluster access, so tools that render offline (helm template, Argo CD, kustomize --enable-helm) always render it. Set this to false on one of the charts when using those tools, so that the CRD is rendered only once. |
| webhookNamespace | string | `""` | Namespace that runs the `llmisvc-webhook-server-service` Service and the `llmisvc-serving-cert` Certificate, i.e. where `kserve-llmisvc-resources` is installed. The CRD conversion webhook and its cert-manager CA injection point there. Empty means the release namespace. |
