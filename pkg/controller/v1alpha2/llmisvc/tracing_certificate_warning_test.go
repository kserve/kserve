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
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/tracing"
)

func TestWarnTracingCertificateRoutingSidecar(t *testing.T) {
	const caPath = "/etc/otel/ca/ca.crt"
	for _, tc := range []struct {
		name, volume, want string
		optIn              bool
	}{
		{name: "missing mount", optIn: true, want: "TracingCertificateMountNotFound"},
		{name: "missing file", volume: "missing-ca", optIn: true, want: "TracingCertificateFileNotFound"},
		{name: "certificate available", volume: "ca", optIn: true},
		{name: "tracing not enabled for sidecar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"}, Spec: v1alpha2.LLMInferenceServiceSpec{Tracing: &v1alpha2.TracingSpec{ExporterEndpoint: ptr.To("https://collector:4317"), ExporterCertificate: ptr.To(caPath)}}}
			sidecar := corev1.Container{Name: constants.LLMISVCRoutingSidecarContainerName}
			if tc.optIn {
				sidecar.Env = []corev1.EnvVar{{Name: tracingConfigVersionEnvVar, Value: "1"}}
			}
			if tc.volume != "" {
				sidecar.VolumeMounts = []corev1.VolumeMount{{Name: tc.volume, MountPath: "/etc/otel/ca"}}
			}
			pod := &corev1.PodSpec{
				Volumes: []corev1.Volume{
					{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}}}},
					{Name: "missing-ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "missing-ca"}}}},
				},
				Containers:     []corev1.Container{{Name: "main", VolumeMounts: []corev1.VolumeMount{{Name: "ca", MountPath: "/etc/otel/ca"}}}},
				InitContainers: []corev1.Container{{Name: "storage-initializer"}, sidecar},
			}
			injectServerTracingIntoPodSpec(svc.Spec.Tracing, svc.Namespace, svc.Name, "-decode", pod)
			recorder := record.NewFakeRecorder(10)
			good := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ca", Namespace: "default"}, Data: map[string]string{"ca.crt": "certificate"}}
			bad := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "missing-ca", Namespace: "default"}, Data: map[string]string{"other.crt": "certificate"}}
			r := &LLMISVCReconciler{Client: roleTestClient(t, good, bad), EventRecorder: recorder}
			r.warnTracingCertificateMount(t.Context(), svc, "inference server", pod)
			select {
			case event := <-recorder.Events:
				if tc.want == "" || !strings.Contains(event, tc.want) || !strings.Contains(event, constants.LLMISVCRoutingSidecarContainerName) {
					t.Fatalf("unexpected event: %s", event)
				}
				select {
				case extra := <-recorder.Events:
					t.Fatalf("unexpected extra event: %s", extra)
				default:
				}
			default:
				if tc.want != "" {
					t.Fatalf("expected %s event", tc.want)
				}
			}
		})
	}
}

func TestWarnTracingCertificateProjectedFile(t *testing.T) {
	const certificate = "/etc/otel/ca/ca.crt"
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ca", Namespace: "default"}, Data: map[string]string{"ca.crt": "certificate", "other.crt": "other"}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "ca-secret", Namespace: "default"}, Data: map[string][]byte{"ca.crt": []byte("certificate")}}
	cases := []struct {
		name        string
		mounts      []corev1.VolumeMount
		volume      corev1.Volume
		objects     []client.Object
		wantWarning bool
	}{
		{name: "configmap file present", volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}}}}, objects: []client.Object{cm}},
		{name: "unlisted configmap key missing", volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}}}}, objects: []client.Object{&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ca", Namespace: "default"}, Data: map[string]string{"other.crt": "other"}}}, wantWarning: true},
		{name: "configmap file missing", volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}, Items: []corev1.KeyToPath{{Key: "other.crt", Path: "other.crt"}}}}}, objects: []client.Object{cm}, wantWarning: true},
		{name: "mapped key present", volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}, Items: []corev1.KeyToPath{{Key: "other.crt", Path: "ca.crt"}}}}}, objects: []client.Object{cm}},
		{name: "mapped key missing", volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}, Items: []corev1.KeyToPath{{Key: "missing", Path: "ca.crt"}}}}}, objects: []client.Object{cm}, wantWarning: true},
		{name: "secret file present", volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "ca-secret"}}}, objects: []client.Object{secret}},
		{name: "secret file missing", volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "ca-secret", Items: []corev1.KeyToPath{{Key: "missing", Path: "ca.crt"}}}}}, objects: []client.Object{secret}, wantWarning: true},
		{name: "single file subpath present", mounts: []corev1.VolumeMount{{Name: "ca", MountPath: certificate, SubPath: "ca.crt"}}, volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}}}}, objects: []client.Object{cm}},
		{name: "single file subpath missing", mounts: []corev1.VolumeMount{{Name: "ca", MountPath: certificate, SubPath: "missing"}}, volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}}}}, objects: []client.Object{cm}, wantWarning: true},
		{name: "missing source is unknown", volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "absent"}}}}},
		{name: "other volume type is unknown", volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
		{name: "nested mount takes precedence", mounts: []corev1.VolumeMount{{Name: "ca", MountPath: "/etc/otel"}, {Name: "nested", MountPath: "/etc/otel/ca"}}, volume: corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}, Items: []corev1.KeyToPath{{Key: "other.crt", Path: "other.crt"}}}}}, objects: []client.Object{cm}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mounts := tc.mounts
			if mounts == nil {
				mounts = []corev1.VolumeMount{{Name: "ca", MountPath: "/etc/otel/ca"}}
			}
			pod := &corev1.PodSpec{Volumes: []corev1.Volume{tc.volume}, Containers: []corev1.Container{{Name: "main", Env: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: certificate}}, VolumeMounts: mounts}}}
			svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Namespace: "default"}, Spec: v1alpha2.LLMInferenceServiceSpec{Tracing: &v1alpha2.TracingSpec{ExporterCertificate: ptr.To(certificate)}}}
			recorder := record.NewFakeRecorder(10)
			r := &LLMISVCReconciler{Client: roleTestClient(t, tc.objects...), EventRecorder: recorder}
			r.warnTracingCertificateMount(t.Context(), svc, "server", pod)
			select {
			case event := <-recorder.Events:
				if !tc.wantWarning || !strings.Contains(event, "TracingCertificateFileNotFound") {
					t.Fatalf("unexpected event: %s", event)
				}
			default:
				if tc.wantWarning {
					t.Fatal("expected a missing file warning")
				}
			}
		})
	}
}

func TestReconcileTracingCertificateMountWarning(t *testing.T) {
	for _, component := range []string{"inference server", "scheduler"} {
		for _, scenario := range []struct {
			name, key, warning string
			mounted            bool
		}{
			{name: "no mount", warning: "TracingCertificateMountNotFound"},
			{name: "mounted file present", mounted: true, key: "ca.crt"},
			{name: "mounted file missing", mounted: true, key: "other.crt", warning: "TracingCertificateFileNotFound"},
		} {
			t.Run(fmt.Sprintf("%s/%s", component, scenario.name), func(t *testing.T) {
				svc := roleTestSingleNodeSvc()
				svc.UID = "tracing-warning-test"
				svc.Spec.Tracing = &v1alpha2.TracingSpec{ExporterEndpoint: ptr.To("https://collector:4317"), ExporterCertificate: ptr.To("/etc/otel/ca/ca.crt")}
				container := corev1.Container{Name: "main", Image: "example.test/image"}
				if scenario.mounted {
					container.VolumeMounts = []corev1.VolumeMount{{Name: "ca", MountPath: "/etc/otel/ca"}}
				}
				pod := &corev1.PodSpec{Containers: []corev1.Container{container}}
				if scenario.mounted {
					pod.Volumes = []corev1.Volume{{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}}}}}
				}
				if component == "scheduler" {
					svc.Spec.Router = &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{Template: pod}}
				} else {
					svc.Spec.Template = pod
					svc.Spec.StorageInitializer = &v1alpha2.StorageInitializerSpec{Enabled: ptr.To(false)}
				}
				recorder := record.NewFakeRecorder(20)
				ca := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ca", Namespace: svc.Namespace}, Data: map[string]string{scenario.key: "test"}}
				r := &LLMISVCReconciler{Client: roleTestClient(t, roleTestInferenceServiceConfigMap(), ca), EventRecorder: recorder}
				var err error
				if component == "scheduler" {
					err = r.reconcileSchedulerDeployment(t.Context(), svc)
				} else {
					err = r.reconcileSingleNodeMainWorkload(t.Context(), svc, &Config{}, false)
				}
				if err != nil {
					t.Fatalf("reconcile failed: %v", err)
				}
				found := ""
				for len(recorder.Events) > 0 {
					event := <-recorder.Events
					if strings.Contains(event, "TracingCertificateMountNotFound") {
						found = "TracingCertificateMountNotFound"
					}
					if strings.Contains(event, "TracingCertificateFileNotFound") {
						found = "TracingCertificateFileNotFound"
					}
				}
				if found != scenario.warning {
					t.Fatalf("warning = %q, want %q", found, scenario.warning)
				}
			})
		}
	}
}

func TestWarnTracingCertificateMount(t *testing.T) {
	caPath := "/etc/otel/ca/ca.crt"
	cases := []struct {
		name      string
		envs      []corev1.EnvVar
		mounts    []corev1.VolumeMount
		wantEvent bool
	}{
		{name: "missing mount", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: caPath}}, wantEvent: true},
		{name: "directory mounted", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: caPath}}, mounts: []corev1.VolumeMount{{MountPath: "/etc/otel/ca"}}},
		{name: "root mounted", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: caPath}}, mounts: []corev1.VolumeMount{{MountPath: "/"}}},
		{name: "file mounted", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: caPath}}, mounts: []corev1.VolumeMount{{MountPath: caPath, SubPath: "ca.crt"}}},
		{name: "different prefix", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: caPath}}, mounts: []corev1.VolumeMount{{MountPath: "/etc/otel/c"}}, wantEvent: true},
		{name: "generic variable", envs: []corev1.EnvVar{{Name: tracing.EnvOtelExporterCertificate, Value: caPath}}, wantEvent: true},
		{name: "unknown env source", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{}}}}},
		{name: "expanded variable", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: "$(CA_PATH)"}}},
		{name: "relative path", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: "ca.crt"}}},
		{name: "no certificate", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate}}},
		{name: "duplicate paths", envs: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: caPath}, {Name: tracing.EnvOtelExporterCertificate, Value: caPath}}, wantEvent: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := record.NewFakeRecorder(10)
			r := &LLMISVCReconciler{EventRecorder: recorder}
			svc := &v1alpha2.LLMInferenceService{Spec: v1alpha2.LLMInferenceServiceSpec{Tracing: &v1alpha2.TracingSpec{ExporterCertificate: ptr.To(caPath)}}}
			pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Env: tc.envs, VolumeMounts: tc.mounts}}}
			r.warnTracingCertificateMount(t.Context(), svc, "server", pod)
			select {
			case event := <-recorder.Events:
				if !tc.wantEvent {
					t.Fatalf("unexpected event: %s", event)
				}
				if !strings.Contains(event, "TracingCertificateMountNotFound") || !strings.Contains(event, "may be provided by the image") {
					t.Fatalf("unexpected event: %s", event)
				}
				select {
				case extra := <-recorder.Events:
					t.Fatalf("duplicate event: %s", extra)
				default:
				}
			default:
				if tc.wantEvent {
					t.Fatal("expected warning event")
				}
			}
		})
	}
}

func TestWarnTracingCertificateLeaderWorkerMounts(t *testing.T) {
	ca := "/etc/otel/ca.crt"
	recorder := record.NewFakeRecorder(10)
	r := &LLMISVCReconciler{EventRecorder: recorder}
	svc := &v1alpha2.LLMInferenceService{Spec: v1alpha2.LLMInferenceServiceSpec{Tracing: &v1alpha2.TracingSpec{ExporterCertificate: ptr.To(ca)}}}
	container := corev1.Container{Name: "main", Env: []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: ca}}}
	template := &lwsapi.LeaderWorkerTemplate{
		LeaderTemplate: &corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{container}}},
		WorkerTemplate: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{container}}},
	}
	r.warnTracingCertificateLeaderWorkerMounts(t.Context(), svc, "decode", template)
	for _, component := range []string{"decode leader", "decode worker"} {
		select {
		case event := <-recorder.Events:
			if !strings.Contains(event, component) {
				t.Fatalf("event %q does not mention %s", event, component)
			}
		default:
			t.Fatalf("missing warning for %s", component)
		}
	}
}
