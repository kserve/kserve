/*
Copyright 2025 The KServe Authors.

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

package llmisvc_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
	"github.com/kserve/kserve/pkg/utils"

	kservetesting "github.com/kserve/kserve/pkg/testing"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

// TODO(webhook): re-use webhook logic to do the spec merge and validation
func TestPresetFiles(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")

	llmSvc := llmisvc.LLMInferenceServiceSample()
	kserveSystemConfig := llmisvc.Config{
		SystemNamespace:         "kserve",
		IngressGatewayName:      "kserve-ingress-gateway",
		IngressGatewayNamespace: "kserve",
	}

	tt := map[string]struct {
		expected *v1alpha2.LLMInferenceServiceConfig
	}{
		"config-llm-decode-worker-data-parallel.yaml": {
			expected: &v1alpha2.LLMInferenceServiceConfig{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "serving.kserve.io/v1alpha2",
					Kind:       "LLMInferenceServiceConfig",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "kserve-config-llm-decode-worker-data-parallel",
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Volumes: []corev1.Volume{
								{
									Name: "home",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name: "tmp-dir",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name: "dshm",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{
											Medium:    corev1.StorageMediumMemory,
											SizeLimit: ptr.To(resource.MustParse("8Gi")),
										},
									},
								},
								{
									Name: "model-cache",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name:         "tls-certs",
									VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "test-llm-preset-kserve-self-signed-certs"}}, //nolint:gosec // G101: fake test credential
								},
							},
							InitContainers: []corev1.Container{
								{
									Name:  "llm-d-routing-sidecar",
									Image: "ghcr.io/llm-d/llm-d-router-disagg-sidecar:v1.1.0",
									Command: []string{
										"/app/pd-sidecar",
										"--port=8000",
										"--model-server-port=8001",
										"--kv-connector=nixlv2",
										"--enable-ssrf-protection=true",
										"--pool-group=inference.networking.k8s.io",
										"--inference-pool=test-llm-preset-test/test-llm-preset-inference-pool",
										"--secure-proxy=false",
										"",
										"",
										"",
									},
									Env: []corev1.EnvVar{
										{Name: "KSERVE_TRACING_CONFIG_VERSION", Value: "1"},
										{
											Name: "INFERENCE_POOL_NAMESPACE",
											ValueFrom: &corev1.EnvVarSource{
												FieldRef: &corev1.ObjectFieldSelector{
													FieldPath: "metadata.namespace",
												},
											},
										},
										{
											Name:  "SSL_CERT_DIR",
											Value: "/var/run/kserve/tls:/var/run/secrets/kubernetes.io/serviceaccount:/etc/pki/tls/certs",
										},
									},
									Ports: []corev1.ContainerPort{
										{
											ContainerPort: 8000,
											Protocol:      corev1.ProtocolTCP,
										},
									},
									SecurityContext: &corev1.SecurityContext{
										AllowPrivilegeEscalation: ptr.To(false),
										RunAsNonRoot:             ptr.To(true),
										Capabilities: &corev1.Capabilities{
											Drop: []corev1.Capability{"ALL"},
										},
										ReadOnlyRootFilesystem: ptr.To(false),
										SeccompProfile: &corev1.SeccompProfile{
											Type: corev1.SeccompProfileTypeRuntimeDefault,
										},
									},
									RestartPolicy:            ptr.To(corev1.ContainerRestartPolicyAlways),
									TerminationMessagePath:   "/dev/termination-log",
									TerminationMessagePolicy: "FallbackToLogsOnError",
									ImagePullPolicy:          "IfNotPresent",
									VolumeMounts: []corev1.VolumeMount{
										{
											Name:      "tls-certs",
											ReadOnly:  true,
											MountPath: "/var/run/kserve/tls",
										},
									},
									ReadinessProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt32(8000),
												Scheme: corev1.URISchemeHTTP,
											},
										},
										InitialDelaySeconds: 10,
										TimeoutSeconds:      5,
										PeriodSeconds:       10,
										FailureThreshold:    10,
									},
									LivenessProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt32(8000),
												Scheme: corev1.URISchemeHTTP,
											},
										},
										InitialDelaySeconds: 10,
										TimeoutSeconds:      10,
										PeriodSeconds:       10,
										FailureThreshold:    3,
									},
								},
							},
							Containers: []corev1.Container{
								{
									Name:  "main",
									Image: "vllm/vllm-openai:v0.34.0",
									Ports: []corev1.ContainerPort{
										{
											ContainerPort: 8001,
											Protocol:      corev1.ProtocolTCP,
										},
									},
									Env: []corev1.EnvVar{
										{Name: "KSERVE_ARGS_CONFIG_VERSION", Value: "1"},
										{Name: "KSERVE_KV_TRANSFER_ARGS"},
										{Name: "KSERVE_MODEL_ARGS"},
										{
											Name:  "HOME",
											Value: "/home",
										},
										{
											Name:  "VLLM_LOGGING_LEVEL",
											Value: "INFO",
										},
										{
											Name:  "HF_HUB_CACHE",
											Value: "/models",
										},
									},
									VolumeMounts: []corev1.VolumeMount{
										{
											Name:      "home",
											MountPath: "/home",
										},
										{
											Name:      "tmp-dir",
											MountPath: "/tmp",
										},
										{
											Name:      "dshm",
											MountPath: "/dev/shm",
										},
										{
											Name:      "model-cache",
											MountPath: "/models",
										},
										{
											Name:      "tls-certs",
											ReadOnly:  true,
											MountPath: "/var/run/kserve/tls",
										},
									},
									LivenessProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt(8001),
												Scheme: corev1.URISchemeHTTP,
											},
										},

										TimeoutSeconds:   1,
										PeriodSeconds:    10,
										FailureThreshold: 10,
									},
									ReadinessProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt(8001),
												Scheme: corev1.URISchemeHTTP,
											},
										},

										TimeoutSeconds:   1,
										PeriodSeconds:    1,
										FailureThreshold: 2,
									},
									StartupProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt(8001),
												Scheme: corev1.URISchemeHTTP,
											},
										},
										FailureThreshold: 60,
										PeriodSeconds:    10,
									},
									Lifecycle: &corev1.Lifecycle{
										PreStop: &corev1.LifecycleHandler{
											Exec: &corev1.ExecAction{
												Command: []string{"/bin/sleep", "15"},
											},
										},
									},
									TerminationMessagePath:   "/dev/termination-log",
									TerminationMessagePolicy: "FallbackToLogsOnError",
									ImagePullPolicy:          "IfNotPresent",
									SecurityContext: &corev1.SecurityContext{
										Capabilities: &corev1.Capabilities{
											Add: []corev1.Capability{
												"IPC_LOCK",
												"SYS_RAWIO",
												"NET_RAW",
											},
											Drop: []corev1.Capability{"ALL"},
										},
										AllowPrivilegeEscalation: ptr.To(false),
										RunAsNonRoot:             ptr.To(true),
										ReadOnlyRootFilesystem:   ptr.To(false),
										SeccompProfile: &corev1.SeccompProfile{
											Type: corev1.SeccompProfileTypeRuntimeDefault,
										},
									},
								},
							},
							TerminationGracePeriodSeconds: ptr.To(int64(60)),
						},
						Worker: &corev1.PodSpec{
							Volumes: []corev1.Volume{
								{
									Name: "home",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name: "tmp-dir",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name: "dshm",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{
											Medium:    corev1.StorageMediumMemory,
											SizeLimit: ptr.To(resource.MustParse("8Gi")),
										},
									},
								},
								{
									Name: "model-cache",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name:         "tls-certs",
									VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "test-llm-preset-kserve-self-signed-certs"}}, //nolint:gosec // G101: fake test credential
								},
							},
							TerminationGracePeriodSeconds: ptr.To(int64(60)),
							Containers: []corev1.Container{
								{
									Name:  "main",
									Image: "vllm/vllm-openai:v0.34.0",
									Ports: []corev1.ContainerPort{
										{
											ContainerPort: 8001,
											Protocol:      corev1.ProtocolTCP,
										},
									},
									VolumeMounts: []corev1.VolumeMount{
										{
											Name:      "home",
											MountPath: "/home",
										},
										{
											Name:      "tmp-dir",
											MountPath: "/tmp",
										},
										{
											Name:      "dshm",
											MountPath: "/dev/shm",
										},
										{
											Name:      "model-cache",
											MountPath: "/models",
										},
										{
											Name:      "tls-certs",
											ReadOnly:  true,
											MountPath: "/var/run/kserve/tls",
										},
									},
									SecurityContext: &corev1.SecurityContext{
										Capabilities: &corev1.Capabilities{
											Add: []corev1.Capability{
												"IPC_LOCK",
												"SYS_RAWIO",
												"NET_RAW",
											},
											Drop: []corev1.Capability{"ALL"},
										},
										AllowPrivilegeEscalation: ptr.To(false),
										RunAsNonRoot:             ptr.To(true),
										ReadOnlyRootFilesystem:   ptr.To(false),
										SeccompProfile: &corev1.SeccompProfile{
											Type: corev1.SeccompProfileTypeRuntimeDefault,
										},
									},
									Env: []corev1.EnvVar{
										{Name: "KSERVE_ARGS_CONFIG_VERSION", Value: "1"},
										{Name: "KSERVE_KV_TRANSFER_ARGS"},
										{Name: "KSERVE_MODEL_ARGS"},
										{
											Name:  "HOME",
											Value: "/home",
										},
										{
											Name:  "VLLM_LOGGING_LEVEL",
											Value: "INFO",
										},
										{
											Name:  "HF_HUB_CACHE",
											Value: "/models",
										},
										{
											Name: "VLLM_NIXL_SIDE_CHANNEL_HOST",
											ValueFrom: &corev1.EnvVarSource{
												FieldRef: &corev1.ObjectFieldSelector{
													FieldPath: "status.podIP",
												},
											},
										},
										{
											Name:  "VLLM_RANDOMIZE_DP_DUMMY_INPUTS",
											Value: "1",
										},
									},
									Lifecycle: &corev1.Lifecycle{
										PreStop: &corev1.LifecycleHandler{
											Exec: &corev1.ExecAction{
												Command: []string{"/bin/sleep", "15"},
											},
										},
									},
									TerminationMessagePath:   "/dev/termination-log",
									TerminationMessagePolicy: "FallbackToLogsOnError",
									ImagePullPolicy:          "IfNotPresent",
								},
							},
						},
					},
				},
			},
		},
		"config-llm-template.yaml": {
			expected: &v1alpha2.LLMInferenceServiceConfig{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "serving.kserve.io/v1alpha2",
					Kind:       "LLMInferenceServiceConfig",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "kserve-config-llm-template",
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Volumes: []corev1.Volume{
								{
									Name: "home",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name: "dshm",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{
											Medium:    corev1.StorageMediumMemory,
											SizeLimit: ptr.To(resource.MustParse("1Gi")),
										},
									},
								},
								{
									Name: "model-cache",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name: "tmp-dir",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name:         "tls-certs",
									VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "test-llm-preset-kserve-self-signed-certs"}}, //nolint:gosec // G101: fake test credential
								},
							},
							Containers: []corev1.Container{
								{
									Name:  "main",
									Image: "vllm/vllm-openai:v0.34.0",
									Ports: []corev1.ContainerPort{
										{
											ContainerPort: 8000,
											Protocol:      corev1.ProtocolTCP,
										},
									},
									Env: []corev1.EnvVar{
										{Name: "KSERVE_ARGS_CONFIG_VERSION", Value: "1"},
										{Name: "KSERVE_KV_TRANSFER_ARGS"},
										{Name: "KSERVE_MODEL_ARGS"},
										{
											Name:  "HOME",
											Value: "/home",
										},
										{
											Name:  "VLLM_LOGGING_LEVEL",
											Value: "INFO",
										},
										{
											Name:  "HF_HUB_CACHE",
											Value: "/models",
										},
									},
									VolumeMounts: []corev1.VolumeMount{
										{
											Name:      "home",
											MountPath: "/home",
										},
										{
											Name:      "tmp-dir",
											MountPath: "/tmp",
										},
										{
											Name:      "dshm",
											MountPath: "/dev/shm",
										},
										{
											Name:      "model-cache",
											MountPath: "/models",
										},
										{
											Name:      "tls-certs",
											ReadOnly:  true,
											MountPath: "/var/run/kserve/tls",
										},
									},
									LivenessProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt32(8000),
												Scheme: corev1.URISchemeHTTP,
											},
										},

										TimeoutSeconds:   1,
										PeriodSeconds:    10,
										FailureThreshold: 10,
									},
									ReadinessProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt32(8000),
												Scheme: corev1.URISchemeHTTP,
											},
										},

										TimeoutSeconds:   1,
										PeriodSeconds:    1,
										FailureThreshold: 2,
									},
									StartupProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt32(8000),
												Scheme: corev1.URISchemeHTTP,
											},
										},
										FailureThreshold: 60,
										PeriodSeconds:    10,
									},
									Lifecycle: &corev1.Lifecycle{
										PreStop: &corev1.LifecycleHandler{
											Exec: &corev1.ExecAction{
												Command: []string{"/bin/sleep", "15"},
											},
										},
									},
									TerminationMessagePath:   "/dev/termination-log",
									TerminationMessagePolicy: "FallbackToLogsOnError",
									ImagePullPolicy:          "IfNotPresent",
									SecurityContext: &corev1.SecurityContext{
										Capabilities: &corev1.Capabilities{
											Drop: []corev1.Capability{"ALL"},
										},
										AllowPrivilegeEscalation: ptr.To(false),
										RunAsNonRoot:             ptr.To(true),
										ReadOnlyRootFilesystem:   ptr.To(false),
										SeccompProfile: &corev1.SeccompProfile{
											Type: corev1.SeccompProfileTypeRuntimeDefault,
										},
									},
								},
							},
							TerminationGracePeriodSeconds: ptr.To(int64(60)),
						},
					},
				},
			},
		},
		"config-sglang-template.yaml": {
			expected: &v1alpha2.LLMInferenceServiceConfig{
				TypeMeta: metav1.TypeMeta{
					APIVersion: "serving.kserve.io/v1alpha2",
					Kind:       "LLMInferenceServiceConfig",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "kserve-config-sglang-template",
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Volumes: []corev1.Volume{
								{
									Name: "home",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name: "dshm",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{
											Medium:    corev1.StorageMediumMemory,
											SizeLimit: ptr.To(resource.MustParse("1Gi")),
										},
									},
								},
								{
									Name: "model-cache",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
								{
									Name: "tmp-dir",
									VolumeSource: corev1.VolumeSource{
										EmptyDir: &corev1.EmptyDirVolumeSource{},
									},
								},
							},
							Containers: []corev1.Container{
								{
									Name:  "main",
									Image: "",
									Command: []string{
										"/bin/bash",
										"-c",
										"args=(\n" +
											"  python3 -m sglang.launch_server\n" +
											"  --model-path /mnt/models\n" +
											"  --served-model-name \"llama\"\n" +
											"  --port 8000\n" +
											"  --host 0.0.0.0\n" +
											" --tp 1\n" +
											")\n" +
											"exec \"${args[@]}\" \"$@\"",
										"--",
									},
									Ports: []corev1.ContainerPort{
										{
											ContainerPort: 8000,
											Protocol:      corev1.ProtocolTCP,
										},
									},
									Env: []corev1.EnvVar{
										{
											Name:  "HOME",
											Value: "/home",
										},
										{
											Name:  "HF_HUB_CACHE",
											Value: "/models",
										},
									},
									VolumeMounts: []corev1.VolumeMount{
										{
											Name:      "home",
											MountPath: "/home",
										},
										{
											Name:      "tmp-dir",
											MountPath: "/tmp",
										},
										{
											Name:      "dshm",
											MountPath: "/dev/shm",
										},
										{
											Name:      "model-cache",
											MountPath: "/models",
										},
									},
									LivenessProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt32(8000),
												Scheme: corev1.URISchemeHTTP,
											},
										},
										TimeoutSeconds:   10,
										PeriodSeconds:    10,
										FailureThreshold: 3,
									},
									ReadinessProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt32(8000),
												Scheme: corev1.URISchemeHTTP,
											},
										},
										TimeoutSeconds:   5,
										PeriodSeconds:    10,
										FailureThreshold: 60,
									},
									StartupProbe: &corev1.Probe{
										ProbeHandler: corev1.ProbeHandler{
											HTTPGet: &corev1.HTTPGetAction{
												Path:   "/health",
												Port:   intstr.FromInt32(8000),
												Scheme: corev1.URISchemeHTTP,
											},
										},
										FailureThreshold: 60,
										PeriodSeconds:    10,
										TimeoutSeconds:   10,
									},
									TerminationMessagePath:   "/dev/termination-log",
									TerminationMessagePolicy: "FallbackToLogsOnError",
									ImagePullPolicy:          "IfNotPresent",
									SecurityContext: &corev1.SecurityContext{
										Capabilities: &corev1.Capabilities{
											Drop: []corev1.Capability{"ALL"},
										},
										AllowPrivilegeEscalation: ptr.To(false),
										ReadOnlyRootFilesystem:   ptr.To(true),
										SeccompProfile: &corev1.SeccompProfile{
											Type: corev1.SeccompProfileTypeRuntimeDefault,
										},
									},
								},
							},
							TerminationGracePeriodSeconds: ptr.To(int64(30)),
						},
					},
				},
			},
		},
	}

	addExpectedPVCEvictorPresetOutput(tt["config-llm-template.yaml"].expected, false)
	addExpectedPVCEvictorPresetOutput(tt["config-llm-decode-worker-data-parallel.yaml"].expected, false)

	remaining := llmisvc.WellKnownDefaultConfigs.Union(llmisvc.WellKnownBaseRefConfigs)

	_ = filepath.Walk(presetsDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			t.Errorf("Failed to walk %s: %v", path, err)
			return err
		}

		filename := info.Name()
		if info.IsDir() || !strings.HasSuffix(filename, ".yaml") || !strings.HasPrefix(filename, "config-") {
			return nil
		}

		t.Run(filename, func(t *testing.T) {
			filePath := filepath.Join(presetsDir, filename)
			data, err := os.ReadFile(filepath.Clean(filePath))
			if err != nil {
				t.Errorf("Failed to read file %s: %v", filePath, err)
				return
			}

			config := loadConfig(t, data, filePath)

			rolePodSpecs := []*corev1.PodSpec{config.Spec.Worker}
			if config.Spec.Prefill != nil {
				rolePodSpecs = append(rolePodSpecs, config.Spec.Prefill.Template, config.Spec.Prefill.Worker)
			}
			for _, podSpec := range rolePodSpecs {
				if podSpec != nil && utils.GetContainerWithName(podSpec, "pvc-evictor") != nil {
					t.Errorf("%s: pvc-evictor must be declared only on spec.template", filename)
				}
			}

			name := config.Name
			if !llmisvc.WellKnownDefaultConfigs.Has(name) && !llmisvc.WellKnownBaseRefConfigs.Has(name) {
				t.Fatalf("Expected %s to exist in WellKnownDefaultConfigs %#v", name, llmisvc.WellKnownDefaultConfigs)
			}
			// Remove from the tracked set
			remaining = remaining.Delete(name)

			out, err := llmisvc.ReplaceVariables(llmSvc, config, &kserveSystemConfig)
			if err != nil {
				t.Errorf("ReplaceVariables() failed for %s: %v", filename, err)
			}

			// Verify the actual Spec rendered if provided for the found file.
			if tc, exist := tt[filename]; exist {
				if !equality.Semantic.DeepDerivative(tc.expected, out) {
					diff := cmp.Diff(tc.expected, out)
					t.Errorf("ReplaceVariables() returned unexpected diff (-want +got):\n%s", diff)
				}
			}
		})

		return nil
	})

	if remaining.Len() > 0 {
		t.Errorf("Found %d remaining well-known-configs that are missing as manifest files: %#v", remaining.Len(), remaining)
	}
}

// TestSingleNodeTensorParallelRendered verifies that spec.parallelism.tensor
// is rendered into --tensor-parallel-size for single-node (no Worker) templates.
// Regression test for https://github.com/kserve/kserve/issues/5773
func TestSingleNodeTensorParallelRendered(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")

	tests := []struct {
		name     string
		file     string
		llmSvc   *v1alpha2.LLMInferenceService
		wantFlag string // substring to find; empty means --tensor-parallel-size must be absent
	}{
		{
			name: "single-node base template",
			file: "config-llm-template.yaml",
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("model")},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{Tensor: ptr.To[int32](2)},
					},
				},
			},
			wantFlag: "--tensor-parallel-size 2",
		},
		{
			name: "single-node decode template (P/D)",
			file: "config-llm-decode-template.yaml",
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("model")},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{Tensor: ptr.To[int32](4)},
					},
				},
			},
			wantFlag: "--tensor-parallel-size 4",
		},
		{
			name: "single-node prefill template (P/D)",
			file: "config-llm-prefill-template.yaml",
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("model")},
					Prefill: &v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{Tensor: ptr.To[int32](2)},
					},
				},
			},
			wantFlag: "--tensor-parallel-size 2",
		},
		{
			name: "single-node base template - no parallelism omits flag",
			file: "config-llm-template.yaml",
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("model")},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filePath := filepath.Join(presetsDir, tt.file)
			data, err := os.ReadFile(filepath.Clean(filePath))
			if err != nil {
				t.Fatalf("read %s: %v", tt.file, err)
			}
			config := loadConfig(t, data, tt.file)

			got, err := llmisvc.ReplaceVariables(tt.llmSvc, config, &llmisvc.Config{})
			if err != nil {
				t.Fatalf("ReplaceVariables: %v", err)
			}

			var containers []corev1.Container
			switch {
			case got.Spec.Prefill != nil && got.Spec.Prefill.Template != nil:
				containers = got.Spec.Prefill.Template.Containers
			case got.Spec.Template != nil:
				containers = got.Spec.Template.Containers
			}
			if len(containers) == 0 {
				t.Fatal("expected at least one container")
			}

			cmd := strings.Join(findMainContainerForPresetTest(t, containers).Command, " ")
			if tt.wantFlag != "" {
				if !strings.Contains(cmd, tt.wantFlag) {
					t.Errorf("rendered command does not contain %q:\n%s", tt.wantFlag, cmd)
				}
			} else {
				if strings.Contains(cmd, "--tensor-parallel-size") {
					t.Errorf("rendered command should not contain --tensor-parallel-size:\n%s", cmd)
				}
			}
		})
	}
}

// TestVLLMPresetsRenderRootPath verifies that every built-in vLLM preset
// supplies a service-specific root path for routes served through the gateway.
func TestVLLMPresetsRenderRootPath(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	llmSvc := llmisvc.LLMInferenceServiceSample()
	wantRootPath := "--root-path /" + llmSvc.Namespace + "/" + llmSvc.Name

	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("read presets directory: %v", err)
	}

	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "kustomization.yaml" || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}

		filename := entry.Name()
		filePath := filepath.Join(presetsDir, filename)
		data, err := os.ReadFile(filepath.Clean(filePath))
		if err != nil {
			t.Fatalf("read %s: %v", filename, err)
		}
		if !strings.Contains(string(data), `eval "exec vllm serve`) {
			continue
		}

		t.Run(filename, func(t *testing.T) {
			config := loadConfig(t, data, filePath)
			rendered, err := llmisvc.ReplaceVariables(llmSvc, config, &llmisvc.Config{})
			if err != nil {
				t.Fatalf("render preset: %v", err)
			}
			renderedYAML, err := yaml.Marshal(rendered)
			if err != nil {
				t.Fatalf("marshal rendered preset: %v", err)
			}

			wantCount := strings.Count(string(data), `eval "exec vllm serve`)
			if gotCount := strings.Count(string(renderedYAML), wantRootPath); gotCount != wantCount {
				t.Errorf("rendered %d root-path flags, want %d:\n%s", gotCount, wantCount, renderedYAML)
			}
		})
	}
}

// vllmLaunch is the start of the command every vLLM preset uses to start the server.
const vllmLaunch = `eval "exec vllm serve`

// vllmLaunchRunner returns a function that executes a preset container's launch
// command with the given container args, substituting only the vllm executable, and
// returns the arguments vllm received.
func vllmLaunchRunner(t *testing.T) func(t *testing.T, container *corev1.Container, args ...string) []string {
	t.Helper()
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	// Stand-in for vllm that prints each argument it receives on its own line.
	stubDir := t.TempDir()
	stub := "#!/bin/sh\nfor arg in \"$@\"; do printf 'arg<%s>\\n' \"$arg\"; done\n"
	if err := os.WriteFile(filepath.Join(stubDir, "vllm"), []byte(stub), 0o755); err != nil { //nolint:gosec // G306: stub must be executable
		t.Fatalf("write vllm stub: %v", err)
	}

	return func(t *testing.T, container *corev1.Container, args ...string) []string {
		t.Helper()
		// Skip the setup that precedes the launch command; it probes the real image.
		start := strings.Index(container.Command[2], vllmLaunch)
		if start < 0 {
			t.Fatalf("launch command %q not found", vllmLaunch)
		}
		// The shape the kubelet runs: the command, then the container args.
		argv := append([]string{"-c", container.Command[2][start:]}, container.Command[3:]...)
		argv = append(argv, args...)
		cmd := exec.CommandContext(t.Context(), bashPath, argv...) // #nosec G204 -- repository preset and fixed test input, not user data
		cmd.Env = []string{"PATH=" + stubDir + ":/usr/bin:/bin", "VLLM_API_SERVER_COUNT=8", "DP_ADDRESS=127.0.0.1", "START_RANK=0"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("launch command failed: %v\n%s", err, out)
		}

		lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		got := make([]string, 0, len(lines))
		for _, line := range lines {
			arg, ok := strings.CutPrefix(line, "arg<")
			if !ok {
				t.Fatalf("unexpected output line %q in:\n%s", line, out)
			}
			got = append(got, strings.TrimSuffix(arg, ">"))
		}
		return got
	}
}

// vllmLaunchContainers returns the main containers of a rendered preset that start vLLM.
func vllmLaunchContainers(config *v1alpha2.LLMInferenceServiceConfig) map[string]*corev1.Container {
	out := map[string]*corev1.Container{}
	for role, pod := range podSpecs(config) {
		for i := range pod.Containers {
			container := &pod.Containers[i]
			if container.Name == "main" && len(container.Command) >= 3 && strings.Contains(container.Command[2], vllmLaunch) {
				out[role] = container
			}
		}
	}
	return out
}

// TestVLLMPresetsForwardContainerArgsVerbatim executes the launch command of every
// built-in vLLM preset and verifies that container args reach vLLM unchanged: one
// argument per entry, with spaces and quotes preserved, and nothing added when no
// args are set.
func TestVLLMPresetsForwardContainerArgsVerbatim(t *testing.T) {
	run := vllmLaunchRunner(t)

	userArgs := []string{
		"--max-model-len=4096",
		"--override-generation-config",
		`{"temperature": 0.5, "top_p": 0.9}`,
		"--chat-template",
		"it's a template",
	}

	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	llmSvc := llmisvc.LLMInferenceServiceSample()

	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("read presets directory: %v", err)
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}

		filename := entry.Name()
		filePath := filepath.Join(presetsDir, filename)
		data, err := os.ReadFile(filepath.Clean(filePath))
		if err != nil {
			t.Fatalf("read %s: %v", filename, err)
		}
		if !strings.Contains(string(data), vllmLaunch) {
			continue
		}

		rendered, err := llmisvc.ReplaceVariables(llmSvc, loadConfig(t, data, filePath), &llmisvc.Config{})
		if err != nil {
			t.Fatalf("render %s: %v", filename, err)
		}

		for role, container := range vllmLaunchContainers(rendered) {
			t.Run(filename+"/"+role, func(t *testing.T) {
				withoutArgs := run(t, container)
				if slices.Contains(withoutArgs, "") {
					t.Errorf("an empty argument is passed when no container args are set: %q", withoutArgs)
				}

				want := append(slices.Clone(withoutArgs), userArgs...)
				if diff := cmp.Diff(want, run(t, container, userArgs...)); diff != "" {
					t.Errorf("container args were not forwarded verbatim (-want +got):\n%s", diff)
				}

				// The controller formats the args it adds by this declaration.
				if version, _ := utils.GetEnvVarValue(container.Env, "KSERVE_ARGS_CONFIG_VERSION"); version != "1" {
					t.Errorf("preset forwards container args verbatim but does not set KSERVE_ARGS_CONFIG_VERSION=1")
				}
			})
		}
	}
}

func loadConfig(t *testing.T, data []byte, filePath string) *v1alpha2.LLMInferenceServiceConfig {
	config := &v1alpha2.LLMInferenceServiceConfig{}
	if err := yaml.Unmarshal(data, config); err != nil {
		t.Errorf("Failed to unmarshal YAML from %s: %v", filePath, err)
		return nil
	}

	expectedGroupVersion := v1alpha2.LLMInferenceServiceConfigGVK.GroupVersion().String()
	if config.APIVersion != expectedGroupVersion {
		t.Errorf("Expected APIVersion to be '%s', got '%s'", expectedGroupVersion, config.APIVersion)
	}

	expectedKind := v1alpha2.LLMInferenceServiceConfigGVK.Kind
	if config.Kind != expectedKind {
		t.Errorf("Expected Kind to be '%s', got %s", expectedKind, config.Kind)
	}

	if config.Name == "" {
		t.Error("Expected ObjectMeta.Name to be set")
	}

	return config
}

func findMainContainerForPresetTest(t *testing.T, containers []corev1.Container) *corev1.Container {
	t.Helper()
	for i := range containers {
		if containers[i].Name == "main" {
			return &containers[i]
		}
	}
	t.Fatalf("main container not found in %v", containers)
	return nil
}

func addExpectedPVCEvictorPresetOutput(config *v1alpha2.LLMInferenceServiceConfig, hasWorker bool) {
	config.Annotations = map[string]string{
		"internal.serving.kserve.io/kv-cache-shm-percent-of-cpu": "120",
	}
	config.Spec.Annotations = map[string]string{
		"serving.kserve.io/model-based-routing-enabled": "true",
	}
	if hasWorker {
		config.Spec.Labels = map[string]string{
			"serving.kserve.io/llmisvc-revision": "placeholder",
		}
		config.Spec.Annotations["serving.kserve.io/enable-disaggregated-set"] = "true"
	}
	addExpectedPVCEvictorContainer(config.Spec.Template)
	if hasWorker {
		addExpectedPVCEvictorContainer(config.Spec.Worker)
	}
}

func addExpectedPVCEvictorContainer(podSpec *corev1.PodSpec) {
	if podSpec == nil {
		return
	}
	evictor := corev1.Container{
		Name:            "pvc-evictor",
		Image:           "ghcr.io/llm-d-incubation/kv-cache-evictor@sha256:3a3d2458d89fc40392b47b6e209c60932311c92933d8682505073dcd29b4e499",
		ImagePullPolicy: corev1.PullIfNotPresent,
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("1"),
				corev1.ResourceMemory: resource.MustParse("1Gi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("4"),
				corev1.ResourceMemory: resource.MustParse("2Gi"),
			},
		},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptr.To(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			RunAsNonRoot:             ptr.To(true),
		},
	}
	podSpec.Containers = append([]corev1.Container{evictor}, podSpec.Containers...)
}

// TestDataParallelPresetsWithoutParallelism guards the data-parallel presets
// against a nil .spec.parallelism. The controller only selects them when
// parallelism is set, but nothing stops a user from listing one in baseRefs
// directly, and a nil dereference in a template aborts the whole merge.
func TestDataParallelPresetsWithoutParallelism(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")

	files := []string{
		"config-llm-worker-data-parallel.yaml",
		"config-llm-decode-worker-data-parallel.yaml",
		"config-llm-prefill-worker-data-parallel.yaml",
	}

	for _, file := range files {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Clean(filepath.Join(presetsDir, file)))
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			config := loadConfig(t, data, file)

			// given: neither .spec.parallelism nor .spec.prefill is set
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("model")},
				},
			}

			// when
			got, err := llmisvc.ReplaceVariables(llmSvc, config, &llmisvc.Config{})
			// then
			if err != nil {
				t.Fatalf("ReplaceVariables: %v", err)
			}

			var containers []corev1.Container
			switch {
			case got.Spec.Prefill != nil && got.Spec.Prefill.Template != nil:
				containers = got.Spec.Prefill.Template.Containers
			case got.Spec.Template != nil:
				containers = got.Spec.Template.Containers
			}
			if len(containers) == 0 {
				t.Fatal("expected at least one container")
			}

			cmd := strings.Join(findMainContainerForPresetTest(t, containers).Command, " ")
			for _, want := range []string{"--data-parallel-size 1", "--data-parallel-size-local 1", "--data-parallel-rpc-port 5555"} {
				if !strings.Contains(cmd, want) {
					t.Errorf("rendered command does not contain %q", want)
				}
			}
			for _, unwanted := range []string{"--enable-expert-parallel", "--tensor-parallel-size"} {
				if strings.Contains(cmd, unwanted) {
					t.Errorf("rendered command should not contain %q", unwanted)
				}
			}
		})
	}
}

// TestPresetRenderingIsIndifferentToEmptyParallelism pins the invariant behind the
// nil-safe parallelism guards: for every shipped preset, an unset parallelism block
// must render exactly what an empty one renders.
func TestPresetRenderingIsIndifferentToEmptyParallelism(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")

	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("read presets dir: %v", err)
	}

	// A prefill block only exists on disaggregated services, so cover both shapes:
	// a preset that reads .Spec.Prefill.Parallelism is only exercised by the second.
	shapes := map[string]func() *v1alpha2.LLMInferenceService{
		"single-node": func() *v1alpha2.LLMInferenceService {
			return &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("model")},
				},
			}
		},
		"disaggregated": func() *v1alpha2.LLMInferenceService {
			return &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model:   v1alpha2.LLMModelSpec{Name: ptr.To("model")},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			}
		},
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "config-llm-") {
			continue
		}
		data, err := os.ReadFile(filepath.Clean(filepath.Join(presetsDir, entry.Name())))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}

		for shapeName, newSvc := range shapes {
			t.Run(entry.Name()+"/"+shapeName, func(t *testing.T) {
				// given: the same service twice, once with parallelism absent and once
				// with it present but empty
				unset := newSvc()
				empty := newSvc()
				empty.Spec.Parallelism = &v1alpha2.ParallelismSpec{}
				if empty.Spec.Prefill != nil {
					empty.Spec.Prefill.Parallelism = &v1alpha2.ParallelismSpec{}
				}

				// when
				fromUnset, err := llmisvc.ReplaceVariables(unset, loadConfig(t, data, entry.Name()), &llmisvc.Config{})
				if err != nil {
					t.Fatalf("ReplaceVariables with parallelism unset: %v", err)
				}
				fromEmpty, err := llmisvc.ReplaceVariables(empty, loadConfig(t, data, entry.Name()), &llmisvc.Config{})
				if err != nil {
					t.Fatalf("ReplaceVariables with empty parallelism: %v", err)
				}

				// then
				if diff := cmp.Diff(fromEmpty, fromUnset); diff != "" {
					t.Errorf("rendering differs between unset and empty parallelism (-empty +unset):\n%s", diff)
				}
			})
		}
	}
}

// TestPresetRenderingMatchesAcrossRenderers pins that every shipped preset renders the
// same under the JSON renderer and under the RecursiveConfigRender gate, so turning the
// gate on changes no workload built from them. A "{{-" that trims back to the line
// break before it only works under the JSON renderer, where that line break is an
// escaped "\n", and is the usual way a preset breaks this.
func TestPresetRenderingMatchesAcrossRenderers(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("read presets dir: %v", err)
	}

	parallelism := func() *v1alpha2.ParallelismSpec {
		return &v1alpha2.ParallelismSpec{
			Tensor:      ptr.To[int32](4),
			Data:        ptr.To[int32](8),
			DataLocal:   ptr.To[int32](2),
			DataRPCPort: ptr.To[int32](5555),
			Expert:      true,
		}
	}
	kvCacheOffloading := func() *v1alpha2.KVCacheOffloadingSpec {
		return &v1alpha2.KVCacheOffloadingSpec{CPU: resource.MustParse("10Gi"), EvictionPolicy: "lru"}
	}

	// Every optional block a preset branches on set, and none set, so both sides of
	// each conditional are rendered.
	cases := map[string]struct {
		llmSvc *v1alpha2.LLMInferenceService
		config *llmisvc.Config
	}{
		"everything unset": {
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("model")},
				},
			},
			config: &llmisvc.Config{},
		},
		"everything set": {
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("model")},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism:       parallelism(),
						KVCacheOffloading: kvCacheOffloading(),
						Template:          &corev1.PodSpec{TerminationGracePeriodSeconds: ptr.To[int64](120)},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Parallelism:       parallelism(),
						KVCacheOffloading: kvCacheOffloading(),
					},
				},
			},
			config: &llmisvc.Config{
				SystemNamespace:             "kserve",
				IngressGatewayName:          "kserve-ingress-gateway",
				IngressGatewayNamespace:     "kserve",
				EnableTLS:                   true,
				ModelBasedRoutingHeaderName: "X-Gateway-Model-Name",
			},
		},
	}

	checked := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "config-") {
			continue
		}
		data, err := os.ReadFile(filepath.Clean(filepath.Join(presetsDir, entry.Name())))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		checked++

		for caseName, tc := range cases {
			t.Run(entry.Name()+"/"+caseName, func(t *testing.T) {
				rendered := map[string]*v1alpha2.LLMInferenceServiceConfig{}
				for _, renderer := range templateRenderers {
					out, err := llmisvc.ReplaceVariables(tc.llmSvc, loadConfig(t, data, entry.Name()), renderer.config(tc.config))
					if err != nil {
						t.Fatalf("%s renderer: %v", renderer.name, err)
					}
					rendered[renderer.name] = out
				}
				if diff := cmp.Diff(rendered["json"], rendered["recursive"]); diff != "" {
					t.Errorf("rendering differs between renderers (-json +recursive):\n%s", diff)
				}
			})
		}
	}

	if checked == 0 {
		t.Fatal("no presets checked")
	}
}

// TestPresetRenderingInvariants asserts the properties that keep rendering against the
// merged spec equivalent to rendering against the service alone. Each one holds across
// the shipped presets today; each would change the command of already-running workloads
// if a future preset broke it, so they are checked here rather than left implicit.
func TestPresetRenderingInvariants(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("read presets dir: %v", err)
	}

	// Matches a template action that reaches into a container command or args. Those
	// fields still hold unrendered template text when the merged spec is handed to the
	// renderer, so substituting one leaks "{{ ... }}" into a real command, or breaks the
	// JSON re-parse on its unescaped quotes.
	readsTemplateText := regexp.MustCompile(`{{[^}]*\.(Command|Args)\b`)

	checked := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "config-llm-") {
			continue
		}
		data, err := os.ReadFile(filepath.Clean(filepath.Join(presetsDir, entry.Name())))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		config := loadConfig(t, data, entry.Name())
		checked++

		t.Run(entry.Name(), func(t *testing.T) {
			if match := readsTemplateText.FindString(string(data)); match != "" {
				t.Errorf("preset reads a field holding unrendered template text: %q", match)
			}

			// A preset supplying either of these would put a value into every service's
			// command that the service never asked for.
			for _, w := range []struct {
				name string
				spec *v1alpha2.WorkloadSpec
			}{{"spec", &config.Spec.WorkloadSpec}, {"spec.prefill", config.Spec.Prefill}} {
				if w.spec == nil {
					continue
				}
				if w.spec.Parallelism != nil {
					t.Errorf("%s.parallelism is set; rendering reads it from the merged spec", w.name)
				}
				if w.spec.KVCacheOffloading != nil {
					t.Errorf("%s.kvCacheOffloading is set; rendering reads it from the merged spec", w.name)
				}
			}

			// shutdownTimeout falls back to 60 when a service sets no grace period. A
			// preset carrying anything else would change --shutdown-timeout for every
			// service that relies on that fallback.
			for path, pod := range podSpecs(config) {
				for _, container := range pod.InitContainers {
					if container.Name == constants.LLMISVCRoutingSidecarContainerName {
						if version, _ := utils.GetEnvVarValue(container.Env, "KSERVE_TRACING_CONFIG_VERSION"); version != "1" {
							t.Errorf("%s routing sidecar must opt in to tracing injection", path)
						}
						// Sidecars below llm-d-router v1.0.0 only accept --secure-proxy; later ones keep it as an alias.
						argv := strings.Join(slices.Concat(container.Command, container.Args), " ")
						if !strings.Contains(argv, "--secure-proxy=") || strings.Contains(argv, "--secure-serving") {
							t.Errorf("%s routing sidecar must set --secure-proxy, not --secure-serving", path)
						}
						// The sidecar image runs as 65532; the 2000 pinned on vLLM containers is not its UID.
						if sc := container.SecurityContext; sc != nil && sc.RunAsUser != nil {
							t.Errorf("%s routing sidecar sets runAsUser %d", path, *sc.RunAsUser)
						}
					}
				}
				if pod.TerminationGracePeriodSeconds == nil {
					continue
				}
				if got := *pod.TerminationGracePeriodSeconds; got != 60 {
					t.Errorf("%s.terminationGracePeriodSeconds is %d, not the 60 shutdownTimeout falls back to", path, got)
				}
			}
		})
	}

	if checked == 0 {
		t.Fatal("no presets checked")
	}
}

func TestSchedulerPresetRendersGOMEMLIMITFromMemoryLimit(t *testing.T) {
	filePath := filepath.Join(
		kservetesting.ProjectRoot(),
		"config", "llmisvcconfig", "config-llm-scheduler.yaml",
	)
	data, err := os.ReadFile(filepath.Clean(filePath))
	if err != nil {
		t.Fatalf("Failed to read config-llm-scheduler.yaml: %v", err)
	}
	config := loadConfig(t, data, filePath)

	var main *corev1.Container
	for i := range config.Spec.Router.Scheduler.Template.Containers {
		if config.Spec.Router.Scheduler.Template.Containers[i].Name == "main" {
			main = &config.Spec.Router.Scheduler.Template.Containers[i]
			break
		}
	}
	if main == nil {
		t.Fatal("Expected a main container in the scheduler preset")
	}

	var env *corev1.EnvVar
	for i := range main.Env {
		if main.Env[i].Name == "GOMEMLIMIT" {
			env = &main.Env[i]
			break
		}
	}
	if env == nil {
		t.Fatal("Expected the scheduler main container to set GOMEMLIMIT")
	}
	if env.ValueFrom != nil {
		t.Fatalf("Expected GOMEMLIMIT to be controller-rendered, got %#v", env)
	}
	if got := env.Value; got != "{{ eppGOMEMLIMIT .Spec.Router }}" {
		t.Errorf("GOMEMLIMIT template = %q, want the scheduler memory-limit helper", got)
	}
}

func TestSchedulerPresetKeepsTLSMetricsScheme(t *testing.T) {
	filePath := filepath.Join(
		kservetesting.ProjectRoot(),
		"config", "llmisvcconfig", "config-llm-scheduler.yaml",
	)
	data, err := os.ReadFile(filepath.Clean(filePath))
	if err != nil {
		t.Fatalf("Failed to read config-llm-scheduler.yaml: %v", err)
	}
	config := loadConfig(t, data, filePath)

	out, err := llmisvc.ReplaceVariables(
		llmisvc.LLMInferenceServiceSample(),
		config,
		&llmisvc.Config{EnableTLS: true},
	)
	if err != nil {
		t.Fatalf("ReplaceVariables() returned unexpected error: %v", err)
	}

	container := findMainContainerForPresetTest(t, out.Spec.Router.Scheduler.Template.Containers)
	if !strings.Contains(strings.Join(container.Command, "\n"), "--model-server-metrics-scheme=https") {
		t.Fatalf("Expected TLS scheduler command to include the HTTPS metrics scheme, got: %q", container.Command)
	}
}

func TestPresetUpstreamVLLMMainContainersSetNonRootUID(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("Failed to read preset directory: %v", err)
	}

	checked := 0
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "kustomization.yaml" || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}

		filePath := filepath.Join(presetsDir, entry.Name())
		data, err := os.ReadFile(filepath.Clean(filePath))
		if err != nil {
			t.Fatalf("Failed to read %s: %v", filePath, err)
		}
		config := loadConfig(t, data, filePath)

		for podName, pod := range podSpecs(config) {
			for _, container := range pod.Containers {
				if container.Name != "main" || !strings.Contains(container.Image, "vllm-openai:v0.34.0") {
					continue
				}
				checked++
				if container.SecurityContext == nil || container.SecurityContext.RunAsUser == nil || *container.SecurityContext.RunAsUser != 2000 {
					t.Errorf("%s %s main container uses upstream vLLM v0.34.0 without runAsUser 2000", entry.Name(), podName)
				}
			}
		}
	}

	if checked == 0 {
		t.Fatal("no upstream vLLM v0.34.0 main containers checked")
	}
}

func podSpecs(config *v1alpha2.LLMInferenceServiceConfig) map[string]*corev1.PodSpec {
	out := map[string]*corev1.PodSpec{}
	add := func(name string, pod *corev1.PodSpec) {
		if pod != nil {
			out[name] = pod
		}
	}
	add("spec.template", config.Spec.Template)
	add("spec.worker", config.Spec.Worker)
	if p := config.Spec.Prefill; p != nil {
		add("spec.prefill.template", p.Template)
		add("spec.prefill.worker", p.Worker)
	}
	if r := config.Spec.Router; r != nil && r.Scheduler != nil {
		add("spec.router.scheduler.template", r.Scheduler.Template)
	}
	return out
}

// TestSGLangTemplateNilParallelism verifies that the SGLang config template renders
// without error when Parallelism is nil (the common single-GPU case).
func TestSGLangTemplateNilParallelism(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	filePath := filepath.Join(presetsDir, "config-sglang-template.yaml")

	data, err := os.ReadFile(filepath.Clean(filePath))
	if err != nil {
		t.Fatalf("Failed to read config-sglang-template.yaml: %v", err)
	}

	config := loadConfig(t, data, filePath)

	llmSvc := llmisvc.LLMInferenceServiceSample()
	// Clear Parallelism to simulate single-GPU deployment (no --tp flag needed)
	llmSvc.Spec.Parallelism = nil

	kserveSystemConfig := llmisvc.Config{
		SystemNamespace:         "kserve",
		IngressGatewayName:      "kserve-ingress-gateway",
		IngressGatewayNamespace: "kserve",
	}

	out, err := llmisvc.ReplaceVariables(llmSvc, config, &kserveSystemConfig)
	if err != nil {
		t.Fatalf("ReplaceVariables() with nil Parallelism returned unexpected error: %v", err)
	}

	// --tp flag must be absent when Parallelism.Tensor is zero/nil
	cmd := findMainContainerForPresetTest(t, out.Spec.Template.Containers).Command[2]
	if strings.Contains(cmd, "--tp") {
		t.Errorf("Expected no --tp flag when Parallelism.Tensor is unset, got command: %q", cmd)
	}
	if strings.Contains(cmd, "--trust-remote-code") {
		t.Errorf("Expected no --trust-remote-code flag by default, got command: %q", cmd)
	}
}

// TestSGLangTemplateForwardsContainerArgs verifies runtime-specific flags can be
// supplied explicitly without a dedicated LLMInferenceService API field.
func TestSGLangTemplateForwardsContainerArgs(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	filePath := filepath.Join(presetsDir, "config-sglang-template.yaml")

	data, err := os.ReadFile(filepath.Clean(filePath))
	if err != nil {
		t.Fatalf("Failed to read config-sglang-template.yaml: %v", err)
	}

	config := loadConfig(t, data, filePath)

	llmSvc := llmisvc.LLMInferenceServiceSample()
	llmSvc.Spec.Template = &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "main",
			Args: []string{"--trust-remote-code"},
		}},
	}

	mergedSpec, err := llmisvc.MergeSpecs(t.Context(), config.Spec, llmSvc.Spec)
	if err != nil {
		t.Fatalf("MergeSpecs() returned unexpected error: %v", err)
	}
	config.Spec = mergedSpec
	effectiveSvc := llmSvc.DeepCopy()
	effectiveSvc.Spec = mergedSpec

	kserveSystemConfig := llmisvc.Config{
		SystemNamespace:         "kserve",
		IngressGatewayName:      "kserve-ingress-gateway",
		IngressGatewayNamespace: "kserve",
	}

	out, err := llmisvc.ReplaceVariables(effectiveSvc, config, &kserveSystemConfig)
	if err != nil {
		t.Fatalf("ReplaceVariables() returned unexpected error: %v", err)
	}

	container := findMainContainerForPresetTest(t, out.Spec.Template.Containers)
	if strings.Contains(container.Command[2], "--trust-remote-code") {
		t.Errorf("Expected no automatically injected --trust-remote-code flag, got command: %q", container.Command[2])
	}
	if diff := cmp.Diff([]string{"--trust-remote-code"}, container.Args); diff != "" {
		t.Errorf("Expected explicit container args to be forwarded (-want, +got):\n%s", diff)
	}
}

func TestTokenizerPresetOptsInToImagePullSecretInheritance(t *testing.T) {
	filePath := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig", "config-llm-tokenizer.yaml")
	data, err := os.ReadFile(filepath.Clean(filePath))
	if err != nil {
		t.Fatal(err)
	}
	config := loadConfig(t, data, filePath)
	container := config.Spec.Router.Scheduler.Tokenizer.Template.Containers[0]
	if version, _ := utils.GetEnvVarValue(container.Env, "KSERVE_PULL_SECRETS_CONFIG_VERSION"); version != "1" {
		t.Fatal("tokenizer preset must opt in to image pull secret inheritance")
	}
}

func TestTokenizerPresetForwardsTracingArgs(t *testing.T) {
	filePath := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig", "config-llm-tokenizer.yaml")
	data, err := os.ReadFile(filepath.Clean(filePath))
	if err != nil {
		t.Fatal(err)
	}
	for _, tls := range []bool{false, true} {
		t.Run(map[bool]string{false: "HTTP", true: "HTTPS"}[tls], func(t *testing.T) {
			config := loadConfig(t, data, filePath)
			out, err := llmisvc.ReplaceVariables(llmisvc.LLMInferenceServiceSample(), config, &llmisvc.Config{EnableTLS: tls})
			if err != nil {
				t.Fatal(err)
			}
			container := out.Spec.Router.Scheduler.Tokenizer.Template.Containers[0]
			if version, _ := utils.GetEnvVarValue(container.Env, "KSERVE_TRACING_CONFIG_VERSION"); version != "1" {
				t.Fatal("tokenizer preset must opt in to tracing injection")
			}
			// Capture the actual shell argv without starting a model server.
			script := strings.Replace(container.Command[2], "exec vllm ", "printf '%s\\n' ", 1)
			args := append([]string{container.Command[1], script}, container.Command[3:]...)
			endpoint := "http://collector:4317/?value=$trace_value"
			args = append(args, "--otlp-traces-endpoint", endpoint)
			output, err := exec.CommandContext(t.Context(), container.Command[0], args...).CombinedOutput() // #nosec G204 -- repository preset and fixed test input, not user data
			if err != nil {
				t.Fatalf("render command failed: %v\n%s", err, output)
			}
			if !strings.Contains(string(output), "--otlp-traces-endpoint\n"+endpoint+"\n") {
				t.Fatalf("tracing args were not forwarded verbatim:\n%s", output)
			}
			if strings.Contains(string(output), "--ssl-keyfile\n") != tls {
				t.Fatalf("TLS flags changed unexpectedly:\n%s", output)
			}
		})
	}
}

// TestDisaggregatedSetPresetDefault checks that DisaggregatedSet is on by default for
// disaggregated (prefill/decode) services only: the decode presets, which the
// controller selects only for P/D services, set the annotation, and no other preset
// does. A service still opts out by setting "false" in its own spec.annotations.
func TestDisaggregatedSetPresetDefault(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	turnedOn := map[string]bool{
		"config-llm-decode-template.yaml":                        true,
		"config-llm-decode-worker-data-parallel.yaml":            true,
		"config-llm-decode-worker-data-parallel-multi-port.yaml": true,
	}

	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("Failed to read presets directory: %v", err)
	}
	presets := map[string]*v1alpha2.LLMInferenceServiceConfig{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "config-") || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		filePath := filepath.Join(presetsDir, entry.Name())
		data, err := os.ReadFile(filepath.Clean(filePath))
		if err != nil {
			t.Fatalf("Failed to read %s: %v", entry.Name(), err)
		}
		presets[entry.Name()] = loadConfig(t, data, filePath)
	}
	for name := range turnedOn {
		if presets[name] == nil {
			t.Fatalf("Preset %s not found", name)
		}
	}

	for name, preset := range presets {
		t.Run(name, func(t *testing.T) {
			value, ok := preset.Spec.Annotations[constants.LLMDisaggregatedSetAnnotationKey]
			if turnedOn[name] {
				if value != "true" {
					t.Errorf("Expected %s to set %s to \"true\", got %q", name, constants.LLMDisaggregatedSetAnnotationKey, value)
				}
				return
			}
			if ok {
				t.Errorf("Expected %s not to set %s, got %q", name, constants.LLMDisaggregatedSetAnnotationKey, value)
			}
			if preset.Spec.Prefill != nil {
				if _, ok := preset.Spec.Prefill.Annotations[constants.LLMDisaggregatedSetAnnotationKey]; ok {
					t.Errorf("Expected %s not to set %s on prefill; it is read from the decode workload only", name, constants.LLMDisaggregatedSetAnnotationKey)
				}
			}
		})
	}

	for name := range turnedOn {
		preset := presets[name]
		t.Run(name+" is overridden by the service", func(t *testing.T) {
			tests := []struct {
				desc        string
				annotations map[string]string
				want        bool
			}{
				{desc: "no value of its own keeps the default", annotations: nil, want: true},
				{desc: "false opts out", annotations: map[string]string{constants.LLMDisaggregatedSetAnnotationKey: "false"}, want: false},
			}
			for _, tt := range tests {
				t.Run(tt.desc, func(t *testing.T) {
					svc := v1alpha2.LLMInferenceServiceSpec{WorkloadSpec: v1alpha2.WorkloadSpec{Annotations: tt.annotations}}
					merged, err := llmisvc.MergeSpecs(t.Context(), preset.Spec, svc)
					if err != nil {
						t.Fatalf("MergeSpecs() returned unexpected error: %v", err)
					}
					got := (&v1alpha2.LLMInferenceService{Spec: merged}).DisaggregatedSetRequested()
					if got != tt.want {
						t.Errorf("DisaggregatedSetRequested() = %v, want %v", got, tt.want)
					}
				})
			}
		})
	}
}

// TestVLLMPresetsDeclareModelArgsSlot verifies every vLLM engine container in the
// shipped presets takes its model argument from the KSERVE_MODEL_ARGS slot.
func TestVLLMPresetsDeclareModelArgsSlot(t *testing.T) {
	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("Failed to read %s: %v", presetsDir, err)
	}

	engines := 0
	for _, entry := range entries {
		filename := entry.Name()
		if !strings.HasPrefix(filename, "config-") || !strings.HasSuffix(filename, ".yaml") {
			continue
		}
		filePath := filepath.Join(presetsDir, filename)
		data, err := os.ReadFile(filepath.Clean(filePath))
		if err != nil {
			t.Fatalf("Failed to read %s: %v", filePath, err)
		}
		config := loadConfig(t, data, filePath)

		templates := map[string]*corev1.PodSpec{"template": config.Spec.Template, "worker": config.Spec.Worker}
		if config.Spec.Prefill != nil {
			templates["prefill template"] = config.Spec.Prefill.Template
			templates["prefill worker"] = config.Spec.Prefill.Worker
		}
		for role, podSpec := range templates {
			if podSpec == nil {
				continue
			}
			for _, c := range podSpec.Containers {
				script := strings.Join(append(append([]string{}, c.Command...), c.Args...), " ")
				if c.Name != "main" || !strings.Contains(script, "vllm serve") {
					continue
				}
				engines++
				if !strings.Contains(script, "${KSERVE_MODEL_ARGS:-/mnt/models}") {
					t.Errorf("%s %s: vllm serve does not expand ${KSERVE_MODEL_ARGS:-/mnt/models}", filename, role)
				}
				declared := 0
				for _, e := range c.Env {
					if e.Name == "KSERVE_MODEL_ARGS" {
						declared++
						if e.Value != "" || e.ValueFrom != nil {
							t.Errorf("%s %s: KSERVE_MODEL_ARGS must be declared empty, got %+v", filename, role, e)
						}
					}
				}
				if declared != 1 {
					t.Errorf("%s %s: KSERVE_MODEL_ARGS declared %d times, want 1", filename, role, declared)
				}
			}
		}
	}
	if engines != 13 {
		t.Errorf("Found %d vLLM engine containers across presets, want 13; update this count when adding a preset", engines)
	}
}

// rustFrontendGateMarker is the first line of the Rust-frontend gating block
// that every vLLM serve preset renders immediately before its TLS probe
// section and launch command.
const rustFrontendGateMarker = "# The vLLM Rust frontend"

// TestVLLMPresetsSkipUnsupportedRustFrontendArgs executes every built-in vLLM
// preset from its Rust-frontend gate onward with a stub vllm and verifies the
// selected frontend decides which arguments reach vLLM: the Python frontend
// keeps all of them, while a pod that force-selects the Rust frontend
// (VLLM_USE_RUST_FRONTEND, parsed as bool(int(value)) like vllm/envs.py)
// receives no --root-path, no tracing flags, and --enable-ssl-refresh only
// since vLLM 0.36.0. The gate must also apply with platform TLS off, so
// scenarios vary both the frontend selection and TLS.
func TestVLLMPresetsSkipUnsupportedRustFrontendArgs(t *testing.T) {
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	// Stand-in for vllm: prints every argument it receives on its own line.
	stubDir := t.TempDir()
	stub := "#!/bin/sh\n" +
		"for arg in \"$@\"; do printf 'arg<%s>\\n' \"$arg\"; done\n"
	if err := os.WriteFile(filepath.Join(stubDir, "vllm"), []byte(stub), 0o755); err != nil { //nolint:gosec // G306: stub must be executable
		t.Fatalf("write vllm stub: %v", err)
	}

	// What the controller and the user put in the container args. vLLM takes the
	// tracing flags with dashes or underscores, and with a space or "=".
	userArgs := []string{
		"--otlp-traces-endpoint", "http://collector:4317", "--chat-template", "a b",
		"--collect-detailed-traces", "model", "worker", "--seed", "7",
		"--otlp_traces_endpoint=http://collector:4317", "--collect_detailed_traces=all", "--max-model-len=1024",
	}
	userArgsNoTracing := []string{"--chat-template", "a b", "--seed", "7", "--max-model-len=1024"}

	scenarios := []struct {
		name           string
		tls            bool
		version        string // empty is 0.35.0, the last release whose Rust frontend refuses --enable-ssl-refresh
		env            map[string]string
		wantRootPath   bool
		wantSslRefresh bool
	}{
		{
			name:           "Python frontend keeps both arguments",
			tls:            true,
			wantRootPath:   true,
			wantSslRefresh: true,
		},
		{
			// How a service turns off a 1 inherited from a baseRef.
			name:           "VLLM_USE_RUST_FRONTEND=0 keeps both arguments",
			tls:            true,
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "0"},
			wantRootPath:   true,
			wantSslRefresh: true,
		},
		{
			name:           "Rust frontend drops both arguments",
			tls:            true,
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "1"},
			wantRootPath:   false,
			wantSslRefresh: false,
		},
		{
			name:           "Rust frontend keeps --enable-ssl-refresh since vLLM 0.36.0",
			tls:            true,
			version:        "0.36.0rc1",
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "1"},
			wantRootPath:   false,
			wantSslRefresh: true,
		},
		{
			name:           "Rust frontend on an unreadable vLLM version drops both arguments",
			tls:            true,
			version:        "dev",
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "1"},
			wantRootPath:   false,
			wantSslRefresh: false,
		},
		{
			// Any non-zero integer selects the Rust frontend, like bool(int(v)).
			name:           "Rust frontend with a non-one integer drops both arguments",
			tls:            true,
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "2"},
			wantRootPath:   false,
			wantSslRefresh: false,
		},
		{
			// The gate must not be wrapped in the TLS template conditional.
			name:         "Rust frontend with TLS off still drops --root-path",
			tls:          false,
			env:          map[string]string{"VLLM_USE_RUST_FRONTEND": "1"},
			wantRootPath: false,
			// --enable-ssl-refresh is template-omitted when TLS is off.
			wantSslRefresh: false,
		},
		{
			// vLLM's own bool(int(...)) parse rejects these; the gate must not
			// pretend to skip arguments on their behalf.
			name:           "values vLLM cannot parse keep both arguments",
			tls:            true,
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "true"},
			wantRootPath:   true,
			wantSslRefresh: true,
		},
		{
			// "auto" leaves the frontend choice to vLLM: not forced on.
			name:           "auto keeps both arguments",
			tls:            true,
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "auto"},
			wantRootPath:   true,
			wantSslRefresh: true,
		},
		{
			// Bash arithmetic would read these as octal and fail the launch,
			// while vLLM's int() parse is decimal and selects the frontend.
			name:           "Rust frontend with a leading zero drops both arguments",
			tls:            true,
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "08"},
			wantRootPath:   false,
			wantSslRefresh: false,
		},
		{
			name:           "Rust frontend with a padded value drops both arguments",
			tls:            true,
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "007"},
			wantRootPath:   false,
			wantSslRefresh: false,
		},
		{
			// int("00") is 0: zero in any padding keeps the Python frontend.
			name:           "padded zero keeps both arguments",
			tls:            true,
			env:            map[string]string{"VLLM_USE_RUST_FRONTEND": "00"},
			wantRootPath:   true,
			wantSslRefresh: true,
		},
	}

	presetsDir := filepath.Join(kservetesting.ProjectRoot(), "config", "llmisvcconfig")
	llmSvc := llmisvc.LLMInferenceServiceSample()

	entries, err := os.ReadDir(presetsDir)
	if err != nil {
		t.Fatalf("read presets directory: %v", err)
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}

		filename := entry.Name()
		filePath := filepath.Join(presetsDir, filename)
		data, err := os.ReadFile(filepath.Clean(filePath))
		if err != nil {
			t.Fatalf("read %s: %v", filename, err)
		}
		if !strings.Contains(string(data), vllmLaunch) {
			continue
		}

		for _, tc := range scenarios {
			t.Run(filename+"/"+tc.name, func(t *testing.T) {
				rendered, err := llmisvc.ReplaceVariables(llmSvc, loadConfig(t, data, filePath), &llmisvc.Config{EnableTLS: tc.tls})
				if err != nil {
					t.Fatalf("render %s: %v", filename, err)
				}

				for role, container := range vllmLaunchContainers(rendered) {
					t.Run(role, func(t *testing.T) {
						start := strings.Index(container.Command[2], rustFrontendGateMarker)
						if start < 0 {
							t.Fatalf("Rust-frontend gate marker missing from launch command:\n%s", container.Command[2])
						}
						// Execute the gate and the launch: everything before the
						// gate probes the image and is covered by other tests.
						argv := append([]string{"-c", container.Command[2][start:]}, container.Command[3:]...)
						argv = append(argv, userArgs...)
						cmd := exec.CommandContext(t.Context(), bashPath, argv...) // #nosec G204 -- repository preset and fixed test input, not user data
						version := tc.version
						if version == "" {
							version = "0.35.0"
						}
						cmd.Env = []string{"PATH=" + stubDir + ":/usr/bin:/bin", "VLLM_API_SERVER_COUNT=8", "DP_ADDRESS=127.0.0.1", "START_RANK=0", "VLLM_VERSION=" + version}
						for k, v := range tc.env {
							cmd.Env = append(cmd.Env, k+"="+v)
						}
						var stdout, stderr bytes.Buffer
						cmd.Stdout = &stdout
						cmd.Stderr = &stderr
						if err := cmd.Run(); err != nil {
							t.Fatalf("launch command failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
						}

						lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
						args := make([]string, 0, len(lines))
						for _, line := range lines {
							arg, ok := strings.CutPrefix(line, "arg<")
							if !ok {
								t.Fatalf("unexpected output line %q in:\n%s", line, stdout.String())
							}
							args = append(args, strings.TrimSuffix(arg, ">"))
						}

						if got := slices.Contains(args, "--root-path"); got != tc.wantRootPath {
							t.Errorf("%s/%s: --root-path presence = %v, want %v (args: %q)\nstderr:\n%s", filename, role, got, tc.wantRootPath, args, stderr.String())
						}
						if got := slices.Contains(args, "--enable-ssl-refresh"); got != tc.wantSslRefresh {
							t.Errorf("%s/%s: --enable-ssl-refresh presence = %v, want %v (args: %q)\nstderr:\n%s", filename, role, got, tc.wantSslRefresh, args, stderr.String())
						}
						// The tracing flags go exactly when --root-path does: the Rust frontend is forced.
						wantTail, wantWarnings := userArgs, 0
						if !tc.wantRootPath {
							wantTail, wantWarnings = userArgsNoTracing, 4
						}
						if got := strings.Count(stderr.String(), "[rust-frontend] warning: skipping --"); got != wantWarnings {
							t.Errorf("%s/%s: %d warnings about skipped tracing flags, want %d\nstderr:\n%s", filename, role, got, wantWarnings, stderr.String())
						}
						if got := args[max(0, len(args)-len(wantTail)):]; !slices.Equal(got, wantTail) || slices.Contains(args, "--otlp-traces-endpoint") != tc.wantRootPath {
							t.Errorf("%s/%s: container args = %q, want the launch to end in %q\nstderr:\n%s", filename, role, args, wantTail, stderr.String())
						}
					})
				}
			})
		}
	}
}
