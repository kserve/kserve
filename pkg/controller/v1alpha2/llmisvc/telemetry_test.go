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
	"errors"
	"strconv"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/apis"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	disaggregatedsetv1 "sigs.k8s.io/lws/api/disaggregatedset/v1"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

func testModelURI(org, model string) apis.URL {
	return apis.URL{Scheme: "hf", Host: org, Path: "/" + model}
}

func cpuLLMInferenceService(name, namespace string) *v1alpha2.LLMInferenceService {
	return &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{
				URI: testModelURI("facebook", "opt-125m"),
			},
			WorkloadSpec: v1alpha2.WorkloadSpec{
				Template: &corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "main",
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("4"),
								corev1.ResourceMemory: resource.MustParse("16Gi"),
							},
						},
					}},
				},
			},
		},
	}
}

func gpuLLMInferenceService(name, namespace string) *v1alpha2.LLMInferenceService {
	return &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{
				URI: testModelURI("facebook", "opt-125m"),
			},
			WorkloadSpec: v1alpha2.WorkloadSpec{
				Template: &corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "main",
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:                    resource.MustParse("2"),
								corev1.ResourceMemory:                 resource.MustParse("8Gi"),
								corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1"),
							},
						},
					}},
				},
			},
		},
	}
}

func metricLabels(t *testing.T, m *dto.Metric) map[string]string {
	t.Helper()
	labels := make(map[string]string, len(m.GetLabel()))
	for _, lp := range m.GetLabel() {
		labels[lp.GetName()] = lp.GetValue()
	}
	return labels
}

func collectAndParse(t *testing.T, items []v1alpha2.LLMInferenceService) []*dto.Metric {
	t.Helper()
	metrics := collectInfoMetrics(items, defaultObservabilityLabelLimit)
	result := make([]*dto.Metric, 0, len(metrics))
	for _, m := range metrics {
		dm := &dto.Metric{}
		require.NoError(t, m.Write(dm))
		result = append(result, dm)
	}
	return result
}

// withAcceleratorAnnotation simulates what RecordAcceleratorAnnotation does
// during reconciliation, setting the status annotation for the Collector.
func withAcceleratorAnnotation(svc *v1alpha2.LLMInferenceService) *v1alpha2.LLMInferenceService {
	RecordAcceleratorAnnotation(svc)
	return svc
}

func TestResolveAccelerator(t *testing.T) {
	tests := []struct {
		name     string
		isvc     *v1alpha2.LLMInferenceService
		expected string
	}{
		{
			name: "nil pod spec",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{Template: nil},
				},
			},
			expected: acceleratorCPU,
		},
		{
			name:     "cpu only",
			isvc:     cpuLLMInferenceService("test", "ns"),
			expected: acceleratorCPU,
		},
		{
			name: "nvidia gpu in requests",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "nvidia gpu in limits only",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "amd gpu",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("amd.com/gpu"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "intel gpu.intel.com/i915",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("gpu.intel.com/i915"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "intel gpu.intel.com/xe",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("gpu.intel.com/xe"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "habana gaudi",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("habana.ai/gaudi"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "gpu in second container",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU: resource.MustParse("1"),
										},
									},
								},
								{
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1"),
										},
									},
								},
							},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "empty containers",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{},
						},
					},
				},
			},
			expected: acceleratorCPU,
		},
		{
			name: "gpu in worker spec",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("1"),
									},
								},
							}},
						},
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "gpu in prefill template",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("1"),
									},
								},
							}},
						},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "gpu in prefill worker",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("1"),
									},
								},
							}},
						},
					},
					Prefill: &v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "nvidia mig resource",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("nvidia.com/mig-1g.5gb"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorGPU,
		},
		{
			name: "google TPU returns unknown",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("google.com/tpu"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorUnknown,
		},
		{
			name: "aws neuron returns unknown",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceName("aws.amazon.com/neuron"): resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorUnknown,
		},
		{
			name: "custom vendor device returns unknown",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										corev1.ResourceName("vendor.example.com/accelerator"): resource.MustParse("2"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorUnknown,
		},
		{
			name: "managed DRA returns unknown",
			isvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						"serving.kserve.io/exp-dra-device-class": "gpu.nvidia.com",
					},
				},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
			expected: acceleratorUnknown,
		},
		{
			name: "native DRA resource claims returns unknown",
			isvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("1"),
									},
								},
							}},
							ResourceClaims: []corev1.PodResourceClaim{
								{Name: "gpu-claim"},
							},
						},
					},
				},
			},
			expected: acceleratorUnknown,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveAccelerator(tt.isvc)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestRecordAcceleratorAnnotation(t *testing.T) {
	t.Run("sets cpu for cpu-only service", func(t *testing.T) {
		svc := cpuLLMInferenceService("test", "ns")
		RecordAcceleratorAnnotation(svc)
		assert.Equal(t, "cpu", svc.Status.Annotations[constants.LLMAcceleratorAnnotationKey])
	})

	t.Run("sets gpu for gpu service", func(t *testing.T) {
		svc := gpuLLMInferenceService("test", "ns")
		RecordAcceleratorAnnotation(svc)
		assert.Equal(t, "gpu", svc.Status.Annotations[constants.LLMAcceleratorAnnotationKey])
	})

	t.Run("initializes nil annotations map", func(t *testing.T) {
		svc := cpuLLMInferenceService("test", "ns")
		assert.Nil(t, svc.Status.Annotations)
		RecordAcceleratorAnnotation(svc)
		assert.NotNil(t, svc.Status.Annotations)
	})
}

func TestCollectInfoMetrics(t *testing.T) {
	cpuSvc := withAcceleratorAnnotation(cpuLLMInferenceService("opt-125m-cpu", "test-ns"))
	gpuSvc := withAcceleratorAnnotation(gpuLLMInferenceService("opt-125m-gpu", "test-ns"))

	t.Run("emits one metric per service", func(t *testing.T) {
		metrics := collectInfoMetrics([]v1alpha2.LLMInferenceService{*cpuSvc, *gpuSvc}, defaultObservabilityLabelLimit)
		assert.Len(t, metrics, 2)
	})

	t.Run("empty list produces no metrics", func(t *testing.T) {
		metrics := collectInfoMetrics([]v1alpha2.LLMInferenceService{}, defaultObservabilityLabelLimit)
		assert.Empty(t, metrics)
	})

	t.Run("skips stopped services", func(t *testing.T) {
		svc := withAcceleratorAnnotation(cpuLLMInferenceService("stopped-svc", "ns"))
		svc.Annotations = map[string]string{constants.StopAnnotationKey: "true"}
		metrics := collectInfoMetrics([]v1alpha2.LLMInferenceService{*svc}, defaultObservabilityLabelLimit)
		assert.Empty(t, metrics)
	})

	t.Run("skips deleting services", func(t *testing.T) {
		svc := withAcceleratorAnnotation(cpuLLMInferenceService("deleting-svc", "ns"))
		now := metav1.Now()
		svc.DeletionTimestamp = &now
		metrics := collectInfoMetrics([]v1alpha2.LLMInferenceService{*svc}, defaultObservabilityLabelLimit)
		assert.Empty(t, metrics)
	})
}

func TestObservabilityLabelLimit(t *testing.T) {
	svc := cpuLLMInferenceService("limited", "test-ns")
	svc.Labels = map[string]string{}
	for i := range 9 {
		svc.Labels["observability.serving.kserve.io/label_"+strconv.Itoa(i)] = strconv.Itoa(i)
	}

	labels := observabilityLabels(svc, defaultObservabilityLabelLimit)
	require.Len(t, labels, defaultObservabilityLabelLimit)
	assert.NotContains(t, labels, "label_8")

	t.Setenv(observabilityLabelLimitEnvVar, "2")
	labels = observabilityLabels(svc, configuredObservabilityLabelLimit())
	require.Len(t, labels, 2)
	assert.Equal(t, map[string]string{"label_0": "0", "label_1": "1"}, map[string]string(labels))

	t.Setenv(observabilityLabelLimitEnvVar, "not-a-number")
	assert.Equal(t, defaultObservabilityLabelLimit, configuredObservabilityLabelLimit())
	t.Setenv(observabilityLabelLimitEnvVar, "-1")
	assert.Equal(t, defaultObservabilityLabelLimit, configuredObservabilityLabelLimit())
	t.Setenv(observabilityLabelLimitEnvVar, "0")
	assert.Empty(t, observabilityLabels(svc, configuredObservabilityLabelLimit()))
}

func TestCollectInfoMetricsCPULabels(t *testing.T) {
	cpuSvc := withAcceleratorAnnotation(cpuLLMInferenceService("opt-125m-cpu", "test-ns"))
	cpuSvc.UID = "service-uid"
	cpuSvc.Labels = map[string]string{"observability.serving.kserve.io/org_id": "org-123456"}
	parsed := collectAndParse(t, []v1alpha2.LLMInferenceService{*cpuSvc})

	require.Len(t, parsed, 1)
	labels := metricLabels(t, parsed[0])

	uri := testModelURI("facebook", "opt-125m")
	assert.Equal(t, "test-ns", labels["namespace"])
	assert.Equal(t, "opt-125m-cpu", labels["name"])
	assert.Equal(t, "service-uid", labels["llmisvc_uid"])
	assert.Equal(t, "org-123456", labels["org_id"])
	assert.Equal(t, "cpu", labels["accelerator"])
	assert.Equal(t, "opt-125m-cpu", labels["model_name"])
	assert.Equal(t, uri.String(), labels["model_uri"])
	assert.Equal(t, float64(1), parsed[0].GetGauge().GetValue())
}

func TestCollectInfoMetricsGPULabels(t *testing.T) {
	gpuSvc := withAcceleratorAnnotation(gpuLLMInferenceService("opt-125m-gpu", "test-ns"))
	parsed := collectAndParse(t, []v1alpha2.LLMInferenceService{*gpuSvc})

	require.Len(t, parsed, 1)
	labels := metricLabels(t, parsed[0])

	assert.Equal(t, "gpu", labels["accelerator"])
	assert.Equal(t, "opt-125m-gpu", labels["name"])
}

func TestCollectInfoMetricsCustomModelName(t *testing.T) {
	svc := cpuLLMInferenceService("svc-name", "ns")
	modelName := "my-custom-model"
	svc.Spec.Model.Name = &modelName
	withAcceleratorAnnotation(svc)

	parsed := collectAndParse(t, []v1alpha2.LLMInferenceService{*svc})
	require.Len(t, parsed, 1)
	labels := metricLabels(t, parsed[0])

	assert.Equal(t, "my-custom-model", labels["model_name"])
}

func TestCollectInfoMetricsFallbackWithoutAnnotation(t *testing.T) {
	t.Run("cpu service without annotation defaults to cpu", func(t *testing.T) {
		svc := cpuLLMInferenceService("no-annotation", "ns")
		parsed := collectAndParse(t, []v1alpha2.LLMInferenceService{*svc})
		require.Len(t, parsed, 1)
		labels := metricLabels(t, parsed[0])
		assert.Equal(t, "cpu", labels["accelerator"])
	})

	t.Run("gpu service without annotation resolves from spec", func(t *testing.T) {
		svc := gpuLLMInferenceService("no-annotation-gpu", "ns")
		parsed := collectAndParse(t, []v1alpha2.LLMInferenceService{*svc})
		require.Len(t, parsed, 1)
		labels := metricLabels(t, parsed[0])
		assert.Equal(t, "gpu", labels["accelerator"])
	})
}

func TestCollectPodInfoMetrics(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		appsv1.AddToScheme, corev1.AddToScheme, v1alpha2.AddToScheme, disaggregatedsetv1.AddToScheme, lwsapi.AddToScheme,
	} {
		require.NoError(t, add(scheme))
	}

	service := cpuLLMInferenceService("model", "serving")
	service.UID = "model-uid"
	service.Labels = map[string]string{
		"observability.serving.kserve.io/org_id":      "tenant",
		"observability.serving.kserve.io/cost-center": "platform",
		"observability.serving.kserve.io/pod_uid":     "not-a-pod",
		"observability.serving.kserve.io/team-name":   "one",
		"observability.serving.kserve.io/team_name":   "two",
		"observability.serving.kserve.io/job":         "workload-job",
		"observability.serving.kserve.io/instance":    "workload-instance",
		"observability.serving.kserve.io/service":     "workload-service",
		"observability.serving.kserve.io/endpoint":    "workload-endpoint",
		"other.example.com/internal":                  "not-exported",
	}
	other := cpuLLMInferenceService("other", "serving")
	other.UID = "other-uid"
	other.Labels = map[string]string{"observability.serving.kserve.io/2nd.project": "search"}
	otherServiceRef := metav1.NewControllerRef(other, v1alpha2.LLMInferenceServiceGVK)
	staleServiceRef := *otherServiceRef
	staleServiceRef.UID = "previous-other-uid"
	serviceRef := metav1.NewControllerRef(service, v1alpha2.LLMInferenceServiceGVK)

	objectMeta := func(name string, owner *metav1.OwnerReference) metav1.ObjectMeta {
		return metav1.ObjectMeta{
			Name: name, Namespace: service.Namespace, UID: types.UID(name + "-uid"),
			OwnerReferences: []metav1.OwnerReference{*owner},
			Labels: map[string]string{
				constants.KubernetesPartOfLabelKey:  constants.LLMInferenceServicePartOfValue,
				constants.KubernetesAppNameLabelKey: other.Name,
			},
		}
	}
	ownerRef := func(object client.Object, version schema.GroupVersion, kind string) *metav1.OwnerReference {
		return metav1.NewControllerRef(object, version.WithKind(kind))
	}
	pod := func(name, component, role string, owner *metav1.OwnerReference) *corev1.Pod {
		meta := objectMeta(name, owner)
		meta.Labels[constants.KubernetesComponentLabelKey] = component
		meta.Labels[constants.LLMDRoleLabelKey] = role
		meta.Labels["observability.serving.kserve.io/org_id"] = "pod-label-is-ignored"
		return &corev1.Pod{ObjectMeta: meta}
	}
	deployment := &appsv1.Deployment{ObjectMeta: objectMeta("deployment", serviceRef)}
	rs := &appsv1.ReplicaSet{ObjectMeta: objectMeta("replicaset", ownerRef(deployment, appsv1.SchemeGroupVersion, "Deployment"))}
	decodePod := pod("decode", constants.LLMComponentWorkload, constants.LLMDRoleDecode, ownerRef(rs, appsv1.SchemeGroupVersion, "ReplicaSet"))
	schedulerDeployment := &appsv1.Deployment{ObjectMeta: objectMeta("scheduler-deployment", otherServiceRef)}
	schedulerRS := &appsv1.ReplicaSet{ObjectMeta: objectMeta("scheduler-replicaset", ownerRef(schedulerDeployment, appsv1.SchemeGroupVersion, "Deployment"))}
	schedulerPod := pod("scheduler", constants.LLMComponentRouterScheduler, "", ownerRef(schedulerRS, appsv1.SchemeGroupVersion, "ReplicaSet"))

	disaggregated := &disaggregatedsetv1.DisaggregatedSet{ObjectMeta: objectMeta("disaggregated", serviceRef)}
	lws := &lwsapi.LeaderWorkerSet{ObjectMeta: objectMeta("lws", ownerRef(disaggregated, disaggregatedsetv1.GroupVersion, "DisaggregatedSet"))}
	sts := &appsv1.StatefulSet{ObjectMeta: objectMeta("leaders", ownerRef(lws, lwsapi.GroupVersion, "LeaderWorkerSet"))}
	leaderPod := pod("leader", constants.LLMComponentWorkloadLeaderPrefill, constants.LLMDRolePrefill, ownerRef(sts, appsv1.SchemeGroupVersion, "StatefulSet"))
	workers := &appsv1.StatefulSet{ObjectMeta: objectMeta("workers", ownerRef(leaderPod, corev1.SchemeGroupVersion, "Pod"))}
	workerPod := pod("worker", constants.LLMComponentWorkloadWorkerPrefill, "", ownerRef(workers, appsv1.SchemeGroupVersion, "StatefulSet"))

	orphanDeployment := &appsv1.Deployment{ObjectMeta: objectMeta("orphan-deployment", &staleServiceRef)}
	wrongDeployment := ownerRef(deployment, appsv1.SchemeGroupVersion, "Deployment")
	wrongDeployment.UID = "previous-deployment-uid"
	staleRS := &appsv1.ReplicaSet{ObjectMeta: objectMeta("stale-rs", wrongDeployment)}
	stalePod := pod("stale", constants.LLMComponentWorkload, "", ownerRef(staleRS, appsv1.SchemeGroupVersion, "ReplicaSet"))
	orphanRS := &appsv1.ReplicaSet{ObjectMeta: objectMeta("orphan-rs", ownerRef(orphanDeployment, appsv1.SchemeGroupVersion, "Deployment"))}
	orphanPod := pod("orphan", constants.LLMComponentWorkload, "", ownerRef(orphanRS, appsv1.SchemeGroupVersion, "ReplicaSet"))
	unrelatedPod := pod("unrelated", constants.LLMComponentWorkload, "", serviceRef)
	unrelatedPod.OwnerReferences = nil

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		service, other, deployment, rs, decodePod, schedulerDeployment, schedulerRS, schedulerPod,
		disaggregated, lws, sts, leaderPod, workers, workerPod,
		orphanDeployment, orphanRS, orphanPod, staleRS, stalePod, unrelatedPod,
	).Build()
	registry := prometheus.NewPedanticRegistry()
	require.NoError(t, registry.Register(NewInfoMetricsCollector(c)))
	families, err := registry.Gather()
	require.NoError(t, err)
	serviceLabels := make(map[string]map[string]string)
	for _, family := range families {
		if family.GetName() == "kserve_llminferenceservice_info" {
			for _, metric := range family.GetMetric() {
				labels := metricLabels(t, metric)
				serviceLabels[labels["name"]] = labels
			}
		}
	}
	require.Len(t, serviceLabels, 2)
	assert.Equal(t, "tenant", serviceLabels[service.Name]["org_id"])
	assert.Equal(t, "platform", serviceLabels[service.Name]["cost_center"])
	assert.NotContains(t, serviceLabels[service.Name], "team_name")
	assert.NotContains(t, serviceLabels[service.Name], "pod_uid")
	assert.NotContains(t, serviceLabels[service.Name], "internal")
	assert.NotContains(t, serviceLabels[service.Name], "job")
	assert.NotContains(t, serviceLabels[service.Name], "instance")
	assert.NotContains(t, serviceLabels[service.Name], "service")
	assert.NotContains(t, serviceLabels[service.Name], "endpoint")
	assert.Equal(t, "search", serviceLabels[other.Name]["_2nd_project"])
	assert.NotContains(t, serviceLabels[other.Name], "org_id")

	gatherPods := func() map[string]map[string]string {
		t.Helper()
		families, err := registry.Gather()
		require.NoError(t, err)
		for _, family := range families {
			if family.GetName() != "kserve_llminferenceservice_pod_info" {
				continue
			}
			out := make(map[string]map[string]string)
			for _, metric := range family.GetMetric() {
				require.Equal(t, float64(1), metric.GetGauge().GetValue())
				labels := metricLabels(t, metric)
				require.NotContains(t, out, labels["pod"])
				out[labels["pod"]] = labels
			}
			return out
		}
		t.Fatal("pod info metric family not found")
		return nil
	}
	expected := map[string]map[string]string{}
	for _, p := range []*corev1.Pod{decodePod, schedulerPod, leaderPod, workerPod} {
		owner := service
		if p == schedulerPod {
			owner = other
		}
		expected[p.Name] = map[string]string{
			"namespace":    p.Namespace,
			"llmisvc_name": owner.Name, "llmisvc_uid": string(owner.UID),
			"component": p.Labels[constants.KubernetesComponentLabelKey], "role": p.Labels[constants.LLMDRoleLabelKey],
			"pod": p.Name, "pod_uid": string(p.UID),
		}
		if owner == service {
			expected[p.Name]["org_id"] = "tenant"
			expected[p.Name]["cost_center"] = "platform"
		} else {
			expected[p.Name]["_2nd_project"] = "search"
		}
	}
	assert.Equal(t, expected, gatherPods())

	require.NoError(t, c.Delete(t.Context(), decodePod))
	delete(expected, decodePod.Name)
	assert.Equal(t, expected, gatherPods())

	replacement := pod(decodePod.Name, constants.LLMComponentWorkload, constants.LLMDRoleDecode, ownerRef(rs, appsv1.SchemeGroupVersion, "ReplicaSet"))
	replacement.UID = "replacement-uid"
	require.NoError(t, c.Create(t.Context(), replacement))
	assert.Equal(t, "replacement-uid", gatherPods()[replacement.Name]["pod_uid"])

	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(service), service))
	delete(service.Labels, "observability.serving.kserve.io/org_id")
	service.Labels["observability.serving.kserve.io/project"] = "inference"
	require.NoError(t, c.Update(t.Context(), service))
	updatedLabels := gatherPods()[replacement.Name]
	assert.NotContains(t, updatedLabels, "org_id")
	assert.Equal(t, "inference", updatedLabels["project"])
}

func TestPodInventoryHealth(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, appsv1.AddToScheme(scheme))
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	svc := cpuLLMInferenceService("model", "serving")
	svc.UID = "service-uid"
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Name: "rs", Namespace: svc.Namespace, UID: "rs-uid",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(svc, v1alpha2.LLMInferenceServiceGVK)},
	}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "pod", Namespace: svc.Namespace, UID: "pod-uid",
		Labels:          ChildResourcesLabelSelector.MatchLabels,
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
	}}
	injected := errors.New("cache read failed")
	var failServices, failPods, failOwner bool
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc, rs, pod).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			switch list.(type) {
			case *v1alpha2.LLMInferenceServiceList:
				if failServices {
					return injected
				}
			case *corev1.PodList:
				if failPods {
					return injected
				}
			}
			return c.List(ctx, list, opts...)
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if failOwner {
				return injected
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	registry := prometheus.NewPedanticRegistry()
	require.NoError(t, registry.Register(NewInfoMetricsCollector(c)))
	assertHealth := func(wantHealth float64, wantPod bool) {
		t.Helper()
		families, err := registry.Gather()
		require.NoError(t, err)
		metrics := map[string][]*dto.Metric{}
		for _, family := range families {
			metrics[family.GetName()] = family.GetMetric()
		}
		health := metrics["kserve_llminferenceservice_pod_inventory_up"]
		require.Len(t, health, 1)
		assert.Empty(t, health[0].GetLabel())
		assert.Equal(t, wantHealth, health[0].GetGauge().GetValue())
		assert.Equal(t, wantPod, len(metrics["kserve_llminferenceservice_pod_info"]) == 1)
	}

	assertHealth(1, true)
	failServices = true
	assertHealth(0, false)
	failServices, failPods = false, true
	assertHealth(0, false)
	failPods, failOwner = false, true
	assertHealth(0, false)
	failOwner = false
	assertHealth(1, true)
	require.NoError(t, c.Delete(t.Context(), rs))
	assertHealth(1, false) // An owner deleted between observations is not a cache failure.
	require.NoError(t, c.Delete(t.Context(), pod))
	assertHealth(1, false)
}

func TestResolveModelName(t *testing.T) {
	t.Run("uses spec.model.name when set", func(t *testing.T) {
		modelName := "my-custom-model"
		svc := cpuLLMInferenceService("svc-name", "ns")
		svc.Spec.Model.Name = &modelName
		assert.Equal(t, "my-custom-model", resolveModelName(svc))
	})

	t.Run("falls back to metadata.name", func(t *testing.T) {
		svc := cpuLLMInferenceService("svc-name", "ns")
		assert.Equal(t, "svc-name", resolveModelName(svc))
	})
}
