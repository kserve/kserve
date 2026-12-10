/*
Copyright 2026 The KServe Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package llmisvc

import (
	"context"
	"path"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/tracing"
)

func (r *LLMISVCReconciler) warnTracingCertificateLeaderWorkerMounts(ctx context.Context, svc *v1alpha2.LLMInferenceService, component string, template *lwsapi.LeaderWorkerTemplate) {
	if template.LeaderTemplate != nil {
		r.warnTracingCertificateMount(ctx, svc, component+" leader", &template.LeaderTemplate.Spec)
	}
	r.warnTracingCertificateMount(ctx, svc, component+" worker", &template.WorkerTemplate.Spec)
}

// warnTracingCertificateMount checks rendered mounts and available ConfigMap or Secret keys.
// Image files, runtime readability and mounts added by admission cannot be checked here.
func (r *LLMISVCReconciler) warnTracingCertificateMount(ctx context.Context, svc *v1alpha2.LLMInferenceService, component string, pod *corev1.PodSpec) {
	if r.EventRecorder == nil || svc.Spec.Tracing == nil || svc.Spec.Tracing.ExporterCertificate == nil || *svc.Spec.Tracing.ExporterCertificate == "" || pod == nil {
		return
	}
	for _, container := range slices.Concat(pod.Containers, pod.InitContainers) {
		seen := make(map[string]bool)
		for _, env := range container.Env {
			if env.Name != tracing.EnvOtelTracesCertificate && env.Name != tracing.EnvOtelExporterCertificate {
				continue
			}
			if env.ValueFrom != nil || !strings.HasPrefix(env.Value, "/") || strings.Contains(env.Value, "$(") {
				continue
			}
			certificate := path.Clean(env.Value)
			if seen[certificate] {
				continue
			}
			seen[certificate] = true
			var matched *corev1.VolumeMount
			for i := range container.VolumeMounts {
				mount := &container.VolumeMounts[i]
				mountPath := path.Clean(mount.MountPath)
				if certificate == mountPath || mountPath == "/" || strings.HasPrefix(certificate, mountPath+"/") {
					if matched == nil || len(mountPath) > len(path.Clean(matched.MountPath)) {
						matched = mount
					}
				}
			}
			if matched == nil {
				r.Eventf(svc, corev1.EventTypeWarning, "TracingCertificateMountNotFound",
					"No volume mount for tracing certificate %q in %s container %q in the rendered pod template; the file may be provided by the image or an admission webhook; verify it exists and is readable at runtime",
					certificate, component, container.Name)
				continue
			}
			if r.tracingCertificateProjectedFileMissing(ctx, svc.Namespace, pod, matched, certificate) {
				r.Eventf(svc, corev1.EventTypeWarning, "TracingCertificateFileNotFound",
					"Tracing certificate %q in %s container %q is not provided by the configured ConfigMap or Secret volume at reconciliation time; verify the projected key and file at runtime",
					certificate, component, container.Name)
			}
		}
	}
}

// tracingCertificateProjectedFileMissing reports only known missing files in ConfigMap and Secret volumes.
func (r *LLMISVCReconciler) tracingCertificateProjectedFileMissing(ctx context.Context, namespace string, pod *corev1.PodSpec, mount *corev1.VolumeMount, certificate string) bool {
	if mount.SubPathExpr != "" {
		return false
	}
	var volume *corev1.Volume
	for i := range pod.Volumes {
		if pod.Volumes[i].Name == mount.Name {
			volume = &pod.Volumes[i]
			break
		}
	}
	if volume == nil {
		return false
	}
	relative := strings.TrimPrefix(certificate, path.Clean(mount.MountPath))
	relative = strings.TrimPrefix(relative, "/")
	projectedPath := path.Join(mount.SubPath, relative)
	var name string
	var items []corev1.KeyToPath
	switch {
	case volume.ConfigMap != nil:
		name = volume.ConfigMap.Name
		items = volume.ConfigMap.Items
	case volume.Secret != nil:
		name = volume.Secret.SecretName
		items = volume.Secret.Items
	default:
		return false
	}
	key := projectedPath
	if len(items) > 0 {
		key = ""
		for _, item := range items {
			if path.Clean(item.Path) == projectedPath {
				key = item.Key
				break
			}
		}
		if key == "" {
			return true
		}
	}
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	if reader == nil {
		return false
	}
	objectKey := types.NamespacedName{Namespace: namespace, Name: name}
	if volume.ConfigMap != nil {
		cm := &corev1.ConfigMap{}
		if err := reader.Get(ctx, objectKey, cm); err != nil {
			return false
		}
		_, inData := cm.Data[key]
		_, inBinaryData := cm.BinaryData[key]
		return !inData && !inBinaryData
	}
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, objectKey, secret); err != nil {
		return false
	}
	_, exists := secret.Data[key]
	return !exists
}
