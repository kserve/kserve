# kserve-localmodel-resources

![Version: v0.22.0-rc1](https://img.shields.io/badge/Version-v0.22.0--rc1-informational?style=flat-square) ![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square) ![AppVersion: v0.22.0-rc1](https://img.shields.io/badge/AppVersion-v0.22.0--rc1-informational?style=flat-square)

KServe LocalModel - Local Model Storage and Caching for Edge and On-Premise Deployments

**Homepage:** <https://kserve.github.io/website/>

## Installing the Chart

To install the chart, run the following:

```console
$ helm install kserve-localmodel-resources oci://ghcr.io/kserve/charts/kserve-localmodel-resources --version v0.22.0-rc1
```

## Maintainers

| Name | Email | Url |
| ---- | ------ | --- |
| KServe Team |  | <https://github.com/kserve/kserve> |

## Source Code

* <https://github.com/kserve/kserve>

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| kserve.agent.image | string | `"kserve/agent"` |  |
| kserve.agent.tag | string | `""` |  |
| kserve.autoscaler.scaleDownStabilizationWindowSeconds | string | `"300"` |  |
| kserve.autoscaler.scaleUpStabilizationWindowSeconds | string | `"0"` |  |
| kserve.certManager.enabled | string | `""` |  |
| kserve.createSharedResources | bool | `true` |  |
| kserve.inferenceServiceConfig.enabled | string | `""` |  |
| kserve.inferenceservice.resources.limits.cpu | string | `"1"` |  |
| kserve.inferenceservice.resources.limits.memory | string | `"2Gi"` |  |
| kserve.inferenceservice.resources.requests.cpu | string | `"1"` |  |
| kserve.inferenceservice.resources.requests.memory | string | `"2Gi"` |  |
| kserve.kernelcache.abandonedCapturePolicy | string | `"retain"` |  |
| kserve.kernelcache.artifactSecurity.cert.signingProfileRef | string | `"kernelcache-signer"` |  |
| kserve.kernelcache.artifactSecurity.cert.subjectRegexp | string | `"spiffe://kserve/kernelcache-signer"` |  |
| kserve.kernelcache.artifactSecurity.cert.trustBundle | string | `"kserve/kernelcache-root-ca"` |  |
| kserve.kernelcache.artifactSecurity.cert.trustBundleKey | string | `""` |  |
| kserve.kernelcache.artifactSecurity.failurePolicy | string | `"reject"` |  |
| kserve.kernelcache.artifactSecurity.mode | string | `"cert"` |  |
| kserve.kernelcache.defaultMountType | string | `"oci"` |  |
| kserve.kernelcache.defaultNodeGroup | string | `""` |  |
| kserve.kernelcache.defaultSidecarInjection | bool | `true` |  |
| kserve.kernelcache.enabled | bool | `false` |  |
| kserve.kernelcache.jobNamespace | string | `"kserve-kernelcache-jobs"` |  |
| kserve.kernelcache.jobTTLSecondsAfterFinished | int | `600` |  |
| kserve.kernelcache.mcvCaptureReadinessTimeoutSeconds | int | `600` |  |
| kserve.kernelcache.mcvImage | string | `"kserve/kserve-mcv"` |  |
| kserve.kernelcache.mcvTag | string | `""` |  |
| kserve.kernelcache.prefetchImage | string | `"registry.access.redhat.com/ubi9/ubi-minimal:9.9"` |  |
| kserve.kernelcache.prefetchTag | string | `""` |  |
| kserve.kernelcache.reconcileIntervalSeconds | int | `300` |  |
| kserve.kernelcache.registry.auth.pullRoleRef.kind | string | `""` |  |
| kserve.kernelcache.registry.auth.pullRoleRef.name | string | `""` |  |
| kserve.kernelcache.registry.auth.pushRoleRef.kind | string | `""` |  |
| kserve.kernelcache.registry.auth.pushRoleRef.name | string | `""` |  |
| kserve.kernelcache.registry.auth.tokenTTLSeconds | int | `600` |  |
| kserve.kernelcache.registry.auth.type | string | `"none"` |  |
| kserve.kernelcache.registry.caConfigMapRef.key | string | `""` |  |
| kserve.kernelcache.registry.caConfigMapRef.name | string | `""` |  |
| kserve.kernelcache.registry.endpoint | string | `""` |  |
| kserve.kernelcache.runtimeImagePrefetch.enabled | bool | `false` |  |
| kserve.kernelcache.runtimeImagePrefetch.jobTTLSecondsAfterFinished | int | `86400` |  |
| kserve.kernelcachenode.controller.affinity | object | `{}` |  |
| kserve.kernelcachenode.controller.extraArgs | list | `[]` | Additional container arguments. |
| kserve.kernelcachenode.controller.image | string | `"kserve/kserve-kernelcachenode-agent"` |  |
| kserve.kernelcachenode.controller.imagePullPolicy | string | `"IfNotPresent"` |  |
| kserve.kernelcachenode.controller.resources.limits.cpu | string | `"100m"` |  |
| kserve.kernelcachenode.controller.resources.limits.memory | string | `"300Mi"` |  |
| kserve.kernelcachenode.controller.resources.requests.cpu | string | `"10m"` |  |
| kserve.kernelcachenode.controller.resources.requests.memory | string | `"128Mi"` |  |
| kserve.kernelcachenode.controller.tag | string | `""` |  |
| kserve.kernelcachenode.controller.tolerations | list | `[]` |  |
| kserve.localmodel.agent.affinity | object | `{}` |  |
| kserve.localmodel.agent.hostPath | string | `"/mnt/models"` |  |
| kserve.localmodel.agent.image | string | `"kserve/kserve-localmodelnode-agent"` |  |
| kserve.localmodel.agent.nodeSelector | object | `{}` |  |
| kserve.localmodel.agent.reconcilationFrequencyInSecs | int | `60` |  |
| kserve.localmodel.agent.securityContext.runAsNonRoot | bool | `true` |  |
| kserve.localmodel.agent.securityContext.runAsUser | int | `1000` |  |
| kserve.localmodel.agent.tag | string | `""` |  |
| kserve.localmodel.agent.tolerations | list | `[]` |  |
| kserve.localmodel.controller.extraArgs | list | `[]` | Additional container arguments. Example: ["--log-format=otel-json"]. |
| kserve.localmodel.controller.image | string | `"kserve/kserve-localmodel-controller"` |  |
| kserve.localmodel.controller.imagePullPolicy | string | `"IfNotPresent"` |  |
| kserve.localmodel.controller.resources.limits.cpu | string | `"100m"` |  |
| kserve.localmodel.controller.resources.limits.memory | string | `"300Mi"` |  |
| kserve.localmodel.controller.resources.requests.cpu | string | `"100m"` |  |
| kserve.localmodel.controller.resources.requests.memory | string | `"200Mi"` |  |
| kserve.localmodel.controller.tag | string | `""` |  |
| kserve.localmodel.defaultJobImage | string | `"kserve/storage-initializer"` |  |
| kserve.localmodel.defaultJobTag | string | `""` |  |
| kserve.localmodel.disableVolumeManagement | bool | `false` |  |
| kserve.localmodel.enabled | bool | `false` |  |
| kserve.localmodel.jobNamespace | string | `"kserve-localmodel-jobs"` |  |
| kserve.localmodel.jobTTLSecondsAfterFinished | int | `3600` |  |
| kserve.localmodel.securityContext.fsGroup | int | `1000` |  |
| kserve.localmodel.sharedPVCImportFSGroup | int | `1000` | fsGroup for shared-PVC import Jobs, which run in the cache's namespace. Independent of securityContext.fsGroup (per-node download Jobs). Set to null to omit it and let namespace admission (e.g. an OpenShift SCC) assign the group. |
| kserve.localmodelnode.controller.affinity | object | `{}` |  |
| kserve.localmodelnode.controller.extraArgs | list | `[]` | Additional container arguments. Example: ["--log-format=otel-json"]. |
| kserve.localmodelnode.controller.image | string | `"kserve/kserve-localmodelnode-agent"` |  |
| kserve.localmodelnode.controller.imagePullPolicy | string | `"IfNotPresent"` |  |
| kserve.localmodelnode.controller.nodeSelector.kserve/localmodel | string | `"worker"` |  |
| kserve.localmodelnode.controller.resources.limits.cpu | string | `"100m"` |  |
| kserve.localmodelnode.controller.resources.limits.memory | string | `"300Mi"` |  |
| kserve.localmodelnode.controller.resources.requests.cpu | string | `"100m"` |  |
| kserve.localmodelnode.controller.resources.requests.memory | string | `"200Mi"` |  |
| kserve.localmodelnode.controller.tag | string | `""` |  |
| kserve.localmodelnode.controller.tolerations | list | `[]` |  |
| kserve.metricsaggregator.enableMetricAggregation | string | `"false"` |  |
| kserve.metricsaggregator.enablePrometheusScraping | string | `"false"` |  |
| kserve.opentelemetryCollector.metricReceiverEndpoint | string | `"keda-otel-scaler.keda.svc:4317"` |  |
| kserve.opentelemetryCollector.metricScalerEndpoint | string | `"keda-otel-scaler.keda.svc:4318"` |  |
| kserve.opentelemetryCollector.resource.cpuLimit | string | `"1"` |  |
| kserve.opentelemetryCollector.resource.cpuRequest | string | `"200m"` |  |
| kserve.opentelemetryCollector.resource.memoryLimit | string | `"2Gi"` |  |
| kserve.opentelemetryCollector.resource.memoryRequest | string | `"512Mi"` |  |
| kserve.opentelemetryCollector.scrapeInterval | string | `"5s"` |  |
| kserve.router.image | string | `"kserve/router"` |  |
| kserve.router.imagePullPolicy | string | `"IfNotPresent"` |  |
| kserve.router.imagePullSecrets | list | `[]` |  |
| kserve.router.tag | string | `""` |  |
| kserve.security.autoMountServiceAccountToken | bool | `true` |  |
| kserve.service.serviceClusterIPNone | bool | `false` |  |
| kserve.servingruntime.art.defaultVersion | string | `""` |  |
| kserve.servingruntime.art.image | string | `"kserve/art-explainer"` |  |
| kserve.storage.caBundleConfigMapName | string | `""` |  |
| kserve.storage.caBundleVolumeMountPath | string | `"/etc/ssl/custom-certs"` |  |
| kserve.storage.containerSecurityContext.allowPrivilegeEscalation | bool | `false` |  |
| kserve.storage.containerSecurityContext.capabilities.drop[0] | string | `"ALL"` |  |
| kserve.storage.containerSecurityContext.privileged | bool | `false` |  |
| kserve.storage.containerSecurityContext.runAsNonRoot | bool | `true` |  |
| kserve.storage.cpuModelcar | string | `"10m"` |  |
| kserve.storage.enableModelcar | bool | `true` |  |
| kserve.storage.enableOciModelSupport | bool | `false` |  |
| kserve.storage.image | string | `"kserve/storage-initializer"` |  |
| kserve.storage.memoryModelcar | string | `"15Mi"` |  |
| kserve.storage.ociCsiDriverName | string | `""` |  |
| kserve.storage.ociModelMode | string | `""` |  |
| kserve.storage.resources.limits.cpu | string | `"1"` |  |
| kserve.storage.resources.limits.memory | string | `"1Gi"` |  |
| kserve.storage.resources.requests.cpu | string | `"100m"` |  |
| kserve.storage.resources.requests.memory | string | `"100Mi"` |  |
| kserve.storage.s3.CABundle | string | `""` |  |
| kserve.storage.s3.CABundleConfigMap | string | `""` |  |
| kserve.storage.s3.accessKeyIdName | string | `"AWS_ACCESS_KEY_ID"` |  |
| kserve.storage.s3.endpoint | string | `""` |  |
| kserve.storage.s3.region | string | `""` |  |
| kserve.storage.s3.secretAccessKeyName | string | `"AWS_SECRET_ACCESS_KEY"` |  |
| kserve.storage.s3.sessionTokenName | string | `"AWS_SESSION_TOKEN"` | Secret key for the optional session token that accompanies temporary AWS credentials. |
| kserve.storage.s3.useAnonymousCredential | string | `""` |  |
| kserve.storage.s3.useHttps | string | `""` |  |
| kserve.storage.s3.useVirtualBucket | string | `""` |  |
| kserve.storage.s3.verifySSL | string | `""` |  |
| kserve.storage.storageSecretNameAnnotation | string | `"serving.kserve.io/secretName"` |  |
| kserve.storage.storageSpecSecretName | string | `"storage-config"` |  |
| kserve.storage.tag | string | `""` |  |
| kserve.storage.uidModelcar | int | `1010` |  |
| kserve.storagecontainer.enabled | string | `""` |  |
| kserve.version | string | `"v0.22.0-rc1"` |  |
