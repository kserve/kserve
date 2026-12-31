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
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/yaml"

	ktesting "github.com/kserve/kserve/pkg/testing"

	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
	"github.com/kserve/kserve/pkg/credentials"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	pkgtest "github.com/kserve/kserve/pkg/testing"
)

func findMainContainerForConfigMergeTest(t *testing.T, containers []corev1.Container) *corev1.Container {
	t.Helper()
	for i := range containers {
		if containers[i].Name == "main" {
			return &containers[i]
		}
	}
	t.Fatalf("main container not found in %v", containers)
	return nil
}

func TestMergeSpecs(t *testing.T) {
	tests := []struct {
		name    string
		cfgs    []v1alpha2.LLMInferenceServiceSpec
		want    v1alpha2.LLMInferenceServiceSpec
		wantErr bool
	}{
		{
			name:    "no configs",
			cfgs:    []v1alpha2.LLMInferenceServiceSpec{},
			want:    v1alpha2.LLMInferenceServiceSpec{},
			wantErr: false,
		},
		{
			name: "single config",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}}},
			},
			want:    v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}}},
			wantErr: false,
		},
		{
			name: "two configs simple merge",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}}},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
			},
			wantErr: false,
		},
		{
			name: "two configs simple merge with sub-field override",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
					Router: &v1alpha2.RouterSpec{
						Route:     &v1alpha2.GatewayRoutesSpec{},
						Gateway:   &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{},
					},
				},
				{
					Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{
								Spec: &igwapi.InferencePoolSpec{
									TargetPorts: []igwapi.Port{{Number: 9999}},
								},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
				Router: &v1alpha2.RouterSpec{
					Route:   &v1alpha2.GatewayRoutesSpec{},
					Gateway: &v1alpha2.GatewaySpec{},
					Scheduler: &v1alpha2.SchedulerSpec{
						Pool: &v1alpha2.InferencePoolSpec{
							Spec: &igwapi.InferencePoolSpec{
								TargetPorts: []igwapi.Port{{Number: 9999}},
							},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "two configs with override",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](1),
					},
				},
				{
					Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-b"}},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](2),
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-b"}},
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Replicas: ptr.To[int32](2),
				},
			},
			wantErr: false,
		},
		{
			name: "three configs chained merge",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}}},
				{
					Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-b"}},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-b"}},
			},
			wantErr: false,
		},
		{
			name: "deep merge with podspec template",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				// Base configuration
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](1),
						Template: &corev1.PodSpec{
							InitContainers: []corev1.Container{
								{
									Name:  "storage-initializer",
									Image: "kserve/storage-initializer:latest",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceStorage: resource.MustParse("1Mi"),
										},
									},
								},
							},
							Containers: []corev1.Container{
								{
									Name:  "kserve-container",
									Image: "base:0.1",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU: resource.MustParse("1"),
										},
									},
								},
							},
							Tolerations: []corev1.Toleration{
								{Key: "team", Operator: corev1.TolerationOpEqual, Value: "a"},
							},
						},
					},
				},
				// Override configuration
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](2),
						Template: &corev1.PodSpec{
							InitContainers: []corev1.Container{
								{
									Name: "storage-initializer",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceStorage: resource.MustParse("1Gi"),
										},
									},
								},
							},
							Containers: []corev1.Container{
								// This container should replace the base one due to the same name
								{
									Name:  "kserve-container",
									Image: "override:1.0",
									Env: []corev1.EnvVar{
										{Name: "FOO", Value: "bar"},
									},
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU: resource.MustParse("2"), // Override CPU
										},
									},
								},
								// This is a new container that should be added
								{
									Name:  "transformer",
									Image: "transformer:latest",
								},
							},
							// Tolerations should be REPLACED, not merged, as there is no patchMergeKey
							Tolerations: []corev1.Toleration{
								{Key: "gpu", Operator: corev1.TolerationOpExists},
							},
							PriorityClassName: "high-priority", // Add a new field
						},
					},
				},
			},
			// Expected result of the merge
			want: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Replicas: ptr.To[int32](2),
					Template: &corev1.PodSpec{
						InitContainers: []corev1.Container{
							{
								Name:  "storage-initializer",
								Image: "kserve/storage-initializer:latest", // Image is preserved from base
								Resources: corev1.ResourceRequirements{ // Resources are updated from override
									Requests: corev1.ResourceList{
										corev1.ResourceStorage: resource.MustParse("1Gi"),
									},
								},
							},
						},
						Containers: []corev1.Container{
							{
								Name:  "kserve-container",
								Image: "override:1.0",
								Env: []corev1.EnvVar{
									{Name: "FOO", Value: "bar"},
								},
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("2"),
									},
								},
							},
							{
								Name:  "transformer",
								Image: "transformer:latest",
							},
						},
						// Tolerations slice is replaced by the override
						Tolerations: []corev1.Toleration{
							{Key: "gpu", Operator: corev1.TolerationOpExists},
						},
						PriorityClassName: "high-priority",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "merge with prefill spec",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				// Base has only a decode workload
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](1),
						Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container", Image: "decode:0.1"}}},
					},
				},
				// Override adds a prefill workload
				{
					Prefill: &v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](4),
						Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container", Image: "prefill:0.1"}}},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				// Base workload spec is preserved
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Replicas: ptr.To[int32](1),
					Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container", Image: "decode:0.1"}}},
				},
				// Prefill spec is added
				Prefill: &v1alpha2.WorkloadSpec{
					Replicas: ptr.To[int32](4),
					Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container", Image: "prefill:0.1"}}},
				},
			},
		},
		{
			name: "merge with worker spec",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				// Base has the main head/decode template
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container", Image: "head:0.1"}}},
					},
				},
				// Override adds a worker spec
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container", Image: "worker:0.1"}}},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					// Head template is preserved
					Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container", Image: "head:0.1"}}},
					// Worker spec is added
					Worker: &corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container", Image: "worker:0.1"}}},
				},
			},
		},
		{
			name: "merge with parallelism spec",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				// Base defines tensor parallelism
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{
							Tensor: ptr.To[int32](2),
						},
					},
				},
				// Override defines pipeline parallelism
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{
							Pipeline: ptr.To[int32](4),
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					// Both parallelism values should be present
					Parallelism: &v1alpha2.ParallelismSpec{
						Tensor:   ptr.To[int32](2),
						Pipeline: ptr.To[int32](4),
					},
				},
			},
		},
		{
			name: "deep merge of prefill spec",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				// Base defines a prefill workload with replicas and a container with a resource request
				{
					Prefill: &v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](2),
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "prefill-container",
									Image: "prefill:0.1",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
									},
								},
							},
						},
					},
				},
				// Override changes replica count and adds an environment variable to the container
				{
					Prefill: &v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](4),
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "prefill-container",
									Env: []corev1.EnvVar{
										{Name: "PREFILL_MODE", Value: "FAST"},
									},
								},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Prefill: &v1alpha2.WorkloadSpec{
					Replicas: ptr.To[int32](4), // Replicas are overridden
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "prefill-container",
								Image: "prefill:0.1", // Image is preserved from base
								Env: []corev1.EnvVar{ // Env var is added from override
									{Name: "PREFILL_MODE", Value: "FAST"},
								},
								Resources: corev1.ResourceRequirements{ // Resources are preserved from base
									Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "4 chained merge router, epp, multi node",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Router: &v1alpha2.RouterSpec{
						Route:   &v1alpha2.GatewayRoutesSpec{},
						Gateway: &v1alpha2.GatewaySpec{},
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{
							Tensor:   ptr.To[int32](1),
							Pipeline: ptr.To[int32](1),
						},
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU: resource.MustParse("1"),
											"nvidia.com/gpu":   resource.MustParse("1"),
										},
									},
								},
							},
						},
					},
				},
				{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{
								Spec: &igwapi.InferencePoolSpec{
									TargetPorts: nil,
									EndpointPickerRef: &igwapi.EndpointPickerRef{
										FailureMode: igwapi.EndpointPickerFailClose,
									},
								},
							},
							Template: &corev1.PodSpec{
								Containers: []corev1.Container{
									{
										Name: "main",
									},
								},
							},
						},
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{
							Tensor:   ptr.To[int32](4),
							Pipeline: ptr.To[int32](2),
						},
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU: resource.MustParse("1"),
											"nvidia.com/gpu":   resource.MustParse("4"),
										},
									},
								},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Route:   &v1alpha2.GatewayRoutesSpec{},
					Gateway: &v1alpha2.GatewaySpec{},
					Scheduler: &v1alpha2.SchedulerSpec{
						Pool: &v1alpha2.InferencePoolSpec{
							Spec: &igwapi.InferencePoolSpec{
								TargetPorts: nil,
								EndpointPickerRef: &igwapi.EndpointPickerRef{
									FailureMode: igwapi.EndpointPickerFailClose,
								},
							},
						},
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
								},
							},
						},
					},
				},
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Parallelism: &v1alpha2.ParallelismSpec{
						Tensor:   ptr.To[int32](4),
						Pipeline: ptr.To[int32](2),
					},
					Worker: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "main",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("1"),
										"nvidia.com/gpu":   resource.MustParse("4"),
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "4 chained merge router with scheduler, http route and gateway ref, multi node",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Router: &v1alpha2.RouterSpec{
						Route: &v1alpha2.GatewayRoutesSpec{
							HTTP: &v1alpha2.HTTPRouteSpec{
								Spec: &gwapiv1.HTTPRouteSpec{
									CommonRouteSpec: gwapiv1.CommonRouteSpec{
										ParentRefs: []gwapiv1.ParentReference{
											{
												Name: "my-parent",
											},
										},
									},
									Hostnames: nil,
									Rules:     nil,
								},
								Refs: []corev1.LocalObjectReference{{Name: "my-route"}},
							},
						},
						Gateway: &v1alpha2.GatewaySpec{
							Refs: []v1alpha2.GatewayObjectReference{{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "my-gateway"}}},
						},
					},
				},
				{
					Router: &v1alpha2.RouterSpec{
						Route: &v1alpha2.GatewayRoutesSpec{
							HTTP: &v1alpha2.HTTPRouteSpec{
								Refs: []corev1.LocalObjectReference{{Name: "my-second-route"}},
							},
						},
						Gateway: &v1alpha2.GatewaySpec{
							Refs: []v1alpha2.GatewayObjectReference{{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "my-second-gateway"}}},
						},
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{
							Tensor:   ptr.To[int32](1),
							Pipeline: ptr.To[int32](1),
						},
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU: resource.MustParse("1"),
											"nvidia.com/gpu":   resource.MustParse("1"),
										},
									},
								},
							},
						},
					},
				},
				{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{
								Ref: &corev1.LocalObjectReference{
									Name: "my-pool",
								},
							},
						},
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{
							Tensor:   ptr.To[int32](4),
							Pipeline: ptr.To[int32](2),
						},
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU: resource.MustParse("1"),
											"nvidia.com/gpu":   resource.MustParse("4"),
										},
									},
								},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Route: &v1alpha2.GatewayRoutesSpec{
						HTTP: &v1alpha2.HTTPRouteSpec{
							Spec: &gwapiv1.HTTPRouteSpec{
								CommonRouteSpec: gwapiv1.CommonRouteSpec{
									ParentRefs: []gwapiv1.ParentReference{
										{
											Name: "my-parent",
										},
									},
								},
								Hostnames: nil,
								Rules:     nil,
							},
							Refs: []corev1.LocalObjectReference{{Name: "my-second-route"}},
						},
					},
					Gateway: &v1alpha2.GatewaySpec{
						Refs: []v1alpha2.GatewayObjectReference{{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "my-second-gateway"}}},
					},
					Scheduler: &v1alpha2.SchedulerSpec{
						Pool: &v1alpha2.InferencePoolSpec{
							Ref: &corev1.LocalObjectReference{
								Name: "my-pool",
							},
						},
					},
				},
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Parallelism: &v1alpha2.ParallelismSpec{
						Tensor:   ptr.To[int32](4),
						Pipeline: ptr.To[int32](2),
					},
					Worker: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "main",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("1"),
										"nvidia.com/gpu":   resource.MustParse("4"),
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "merge requests and limits",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Router: &v1alpha2.RouterSpec{
						Route:   &v1alpha2.GatewayRoutesSpec{},
						Gateway: &v1alpha2.GatewaySpec{},
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Parallelism: &v1alpha2.ParallelismSpec{
							Tensor:   ptr.To[int32](1),
							Pipeline: ptr.To[int32](1),
						},
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU: resource.MustParse("1"),
											"nvidia.com/gpu":   resource.MustParse("1"),
										},
										Limits: corev1.ResourceList{
											"nvidia.com/gpu": resource.MustParse("1"),
										},
									},
									Env: []corev1.EnvVar{
										{Name: "a", Value: "1"},
										{Name: "z", Value: "42"},
									},
									Args: []string{
										"a", "b",
									},
								},
							},
						},
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceMemory: resource.MustParse("1Gi"),
										},
										Limits: corev1.ResourceList{
											corev1.ResourceCPU: resource.MustParse("2"),
										},
									},
									Env: []corev1.EnvVar{
										{Name: "b", Value: "2"},
										{Name: "z", Value: ""},
									},
									Args: []string{
										"x", "y",
									},
								},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Route:   &v1alpha2.GatewayRoutesSpec{},
					Gateway: &v1alpha2.GatewaySpec{},
				},
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Parallelism: &v1alpha2.ParallelismSpec{
						Tensor:   ptr.To[int32](1),
						Pipeline: ptr.To[int32](1),
					},
					Worker: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "main",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceMemory: resource.MustParse("1Gi"),
										corev1.ResourceCPU:    resource.MustParse("1"),
										"nvidia.com/gpu":      resource.MustParse("1"),
									},
									Limits: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("2"),
										"nvidia.com/gpu":   resource.MustParse("1"),
									},
								},
								Env: []corev1.EnvVar{
									{Name: "b", Value: "2"},
									{Name: "a", Value: "1"},
									{Name: "z", Value: "42"},
								},
								Args: []string{
									"x", "y",
								},
							},
						},
					},
				},
			},
		},
		{
			name: "merge LoRA adapters",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Model: v1alpha2.LLMModelSpec{
						URI: apis.URL{Path: "base-model"},
						LoRA: &v1alpha2.LoRASpec{
							Adapters: []v1alpha2.LLMModelSpec{
								{URI: apis.URL{Path: "lora-model"}},
							},
						},
					},
				},
				{
					Model: v1alpha2.LLMModelSpec{
						LoRA: &v1alpha2.LoRASpec{
							Adapters: []v1alpha2.LLMModelSpec{
								{URI: apis.URL{Path: "lora-model2"}},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{
					URI: apis.URL{Path: "base-model"},
					LoRA: &v1alpha2.LoRASpec{
						Adapters: []v1alpha2.LLMModelSpec{
							{URI: apis.URL{Path: "lora-model2"}},
						},
					},
				},
			},
		},
		{
			name: "merge model URI",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Model: v1alpha2.LLMModelSpec{
						URI: apis.URL{Scheme: "hf", Host: "hub.com", Path: "/model-a"},
					},
				},
				{
					Model: v1alpha2.LLMModelSpec{
						URI: apis.URL{Scheme: "s3", Host: "bucket.com", Path: "/model-b"},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{
					URI: apis.URL{Scheme: "s3", Host: "bucket.com", Path: "/model-b"},
				},
			},
		},
		{
			name: "merge baseRefs",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					BaseRefs: []corev1.LocalObjectReference{
						{Name: "base-config-1"},
						{Name: "base-config-2"},
					},
				},
				{
					BaseRefs: []corev1.LocalObjectReference{
						{Name: "override-config-1"},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				BaseRefs: []corev1.LocalObjectReference{
					{Name: "override-config-1"},
				},
			},
		},
		{
			name: "merge ingress spec",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Router: &v1alpha2.RouterSpec{
						Ingress: &v1alpha2.IngressSpec{
							Refs: []v1alpha2.UntypedObjectReference{
								{Name: "base-ingress", Namespace: "base-ns"},
							},
						},
					},
				},
				{
					Router: &v1alpha2.RouterSpec{
						Ingress: &v1alpha2.IngressSpec{
							Refs: []v1alpha2.UntypedObjectReference{
								{Name: "override-ingress", Namespace: "override-ns"},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Ingress: &v1alpha2.IngressSpec{
						Refs: []v1alpha2.UntypedObjectReference{
							{Name: "override-ingress", Namespace: "override-ns"},
						},
					},
				},
			},
		},
		{
			name: "merge with nil pointer handling",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Model: v1alpha2.LLMModelSpec{
						URI:  apis.URL{Path: "model-uri"},
						Name: ptr.To("base-name"),
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](1),
					},
				},
				{
					Model: v1alpha2.LLMModelSpec{
						Name: nil, // nil pointer should not override non-nil base
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](3),
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{
					URI:  apis.URL{Path: "model-uri"},
					Name: ptr.To("base-name"), // Base value should be preserved
				},
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Replicas: ptr.To[int32](3),
				},
			},
		},
		{
			name: "merge complex nested structures",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Model: v1alpha2.LLMModelSpec{
						URI:  apis.URL{Path: "base-model"},
						Name: ptr.To("base-name"),
						// Criticality: ptr.To(igwapi.Sheddable),
						LoRA: &v1alpha2.LoRASpec{
							Adapters: []v1alpha2.LLMModelSpec{
								{URI: apis.URL{Path: "lora-model"}},
							},
						},
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](1),
						Parallelism: &v1alpha2.ParallelismSpec{
							Tensor: ptr.To[int32](2),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Gateway: &v1alpha2.GatewaySpec{
							Refs: []v1alpha2.GatewayObjectReference{{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "base-gw"}}},
						},
					},
				},
				{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("override-name"),
						// Criticality: ptr.To(igwapi.Critical),
						LoRA: &v1alpha2.LoRASpec{
							Adapters: []v1alpha2.LLMModelSpec{
								{URI: apis.URL{Path: "lora-model2"}},
							},
						},
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](5),
						Parallelism: &v1alpha2.ParallelismSpec{
							Pipeline: ptr.To[int32](4),
						},
					},
					Router: &v1alpha2.RouterSpec{
						Route: &v1alpha2.GatewayRoutesSpec{
							HTTP: &v1alpha2.HTTPRouteSpec{
								Refs: []corev1.LocalObjectReference{{Name: "override-route"}},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{
					URI:  apis.URL{Path: "base-model"}, // Base URI preserved
					Name: ptr.To("override-name"),      // Override name
					// Criticality: ptr.To(igwapi.Critical),
					LoRA: &v1alpha2.LoRASpec{
						Adapters: []v1alpha2.LLMModelSpec{
							{URI: apis.URL{Path: "lora-model2"}},
						},
					},
				},
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Replicas: ptr.To[int32](5),
					Parallelism: &v1alpha2.ParallelismSpec{
						Tensor:   ptr.To[int32](2), // Base tensor preserved
						Pipeline: ptr.To[int32](4), // Override pipeline
					},
				},
				Router: &v1alpha2.RouterSpec{
					Gateway: &v1alpha2.GatewaySpec{
						Refs: []v1alpha2.GatewayObjectReference{{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "base-gw"}}},
					},
					Route: &v1alpha2.GatewayRoutesSpec{
						HTTP: &v1alpha2.HTTPRouteSpec{
							Refs: []corev1.LocalObjectReference{{Name: "override-route"}},
						},
					},
				},
			},
		},
		{
			name: "merge empty structures",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Model: v1alpha2.LLMModelSpec{},
				},
				{
					Model: v1alpha2.LLMModelSpec{
						URI: apis.URL{Path: "populated-model"},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{
					URI: apis.URL{Path: "populated-model"},
				},
			},
		},
		{
			name: "merge with zero values vs nil pointers",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: ptr.To[int32](0), // Zero value, but non-nil pointer
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Replicas: nil, // Nil pointer should not override zero value
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Replicas: ptr.To[int32](0), // Zero value should be preserved
				},
			},
		},
		{
			name: "merge pod spec with nil containers",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Image: "busybox",
									Name:  "busybox",
								},
							},
							InitContainers: []corev1.Container{
								{
									Image: "busybox-init",
									Name:  "busybox-init",
								},
							},
							Volumes: []corev1.Volume{
								{
									Name: "vol1",
								},
							},
						},
						Replicas: ptr.To[int32](1),
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{},
						Replicas: nil,
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Image: "busybox",
								Name:  "busybox",
							},
						},
						InitContainers: []corev1.Container{
							{
								Image: "busybox-init",
								Name:  "busybox-init",
							},
						},
						Volumes: []corev1.Volume{
							{
								Name: "vol1",
							},
						},
					},
					Replicas: ptr.To[int32](1),
				},
			},
		},
		{
			name: "merge pod spec with empty containers",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Image: "busybox",
									Name:  "busybox",
								},
							},
							InitContainers: []corev1.Container{
								{
									Image: "busybox-init",
									Name:  "busybox-init",
								},
							},
							Volumes: []corev1.Volume{
								{
									Name: "vol1",
								},
							},
						},
						Replicas: ptr.To[int32](1),
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{},
						},
						Replicas: nil,
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Image: "busybox",
								Name:  "busybox",
							},
						},
						InitContainers: []corev1.Container{
							{
								Image: "busybox-init",
								Name:  "busybox-init",
							},
						},
						Volumes: []corev1.Volume{
							{
								Name: "vol1",
							},
						},
					},
					Replicas: ptr.To[int32](1),
				},
			},
		},
		{
			name: "merge pod spec, add container",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Image: "busybox",
									Name:  "busybox",
								},
							},
							InitContainers: []corev1.Container{
								{
									Image: "busybox-sidecar",
									Name:  "busybox-sidecar",
								},
							},
						},
						Replicas: ptr.To[int32](2),
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Image: "busybox-2",
									Name:  "busybox-2",
								},
							},
							InitContainers: []corev1.Container{},
						},
						Replicas: nil,
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Image: "busybox-2",
								Name:  "busybox-2",
							},
							{
								Image: "busybox",
								Name:  "busybox",
							},
						},
						InitContainers: []corev1.Container{
							{
								Image: "busybox-sidecar",
								Name:  "busybox-sidecar",
							},
						},
					},
					Replicas: ptr.To[int32](2),
				},
			},
		},
		{
			name: "merge pod spec, add container",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Image: "busybox",
									Name:  "busybox",
								},
							},
							InitContainers: []corev1.Container{
								{
									Image: "busybox-sidecar",
									Name:  "busybox-sidecar",
								},
							},
						},
						Replicas: ptr.To[int32](2),
					},
				},
				{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Image: "busybox-2",
									Name:  "busybox-2",
								},
							},
							InitContainers: []corev1.Container{},
						},
						Replicas: nil,
					},
				},
				{},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Image: "busybox-2",
								Name:  "busybox-2",
							},
							{
								Image: "busybox",
								Name:  "busybox",
							},
						},
						InitContainers: []corev1.Container{
							{
								Image: "busybox-sidecar",
								Name:  "busybox-sidecar",
							},
						},
					},
					Replicas: ptr.To[int32](2),
				},
			},
		},
		{
			name: "custom pool selector overrides base empty selector",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				// Base config with pool spec but no selector
				{
					Router: &v1alpha2.RouterSpec{
						Route:   &v1alpha2.GatewayRoutesSpec{},
						Gateway: &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{
								Spec: &igwapi.InferencePoolSpec{
									TargetPorts: []igwapi.Port{{Number: 8000}},
								},
							},
							Template: &corev1.PodSpec{
								Containers: []corev1.Container{{Name: "main"}},
							},
						},
					},
				},
				// Override with custom selector for multi-GPU-vendor pooling
				{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{
								Spec: &igwapi.InferencePoolSpec{
									Selector: igwapi.LabelSelector{
										MatchLabels: map[igwapi.LabelKey]igwapi.LabelValue{
											"llm-pool":            "qwen2-7b",
											"kserve.io/component": "workload",
										},
									},
									TargetPorts: []igwapi.Port{{Number: 8000}},
								},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Route:   &v1alpha2.GatewayRoutesSpec{},
					Gateway: &v1alpha2.GatewaySpec{},
					Scheduler: &v1alpha2.SchedulerSpec{
						Pool: &v1alpha2.InferencePoolSpec{
							Spec: &igwapi.InferencePoolSpec{
								Selector: igwapi.LabelSelector{
									MatchLabels: map[igwapi.LabelKey]igwapi.LabelValue{
										"llm-pool":            "qwen2-7b",
										"kserve.io/component": "workload",
									},
								},
								TargetPorts: []igwapi.Port{{Number: 8000}},
							},
						},
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{Name: "main"}},
						},
					},
				},
			},
		},
		{
			name: "custom pool selector merge base selector",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				// Base config with pool spec but no selector
				{
					Router: &v1alpha2.RouterSpec{
						Route:   &v1alpha2.GatewayRoutesSpec{},
						Gateway: &v1alpha2.GatewaySpec{},
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{
								Spec: &igwapi.InferencePoolSpec{
									Selector: igwapi.LabelSelector{
										MatchLabels: map[igwapi.LabelKey]igwapi.LabelValue{
											"x": "x",
										},
									},
									TargetPorts: []igwapi.Port{{Number: 8000}},
								},
							},
							Template: &corev1.PodSpec{
								Containers: []corev1.Container{{Name: "main"}},
							},
						},
					},
				},
				// Override with custom selector for multi-GPU-vendor pooling
				{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{
								Spec: &igwapi.InferencePoolSpec{
									Selector: igwapi.LabelSelector{
										MatchLabels: map[igwapi.LabelKey]igwapi.LabelValue{
											"llm-pool":            "qwen2-7b",
											"kserve.io/component": "workload",
										},
									},
									TargetPorts: []igwapi.Port{{Number: 8000}},
								},
							},
						},
					},
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Route:   &v1alpha2.GatewayRoutesSpec{},
					Gateway: &v1alpha2.GatewaySpec{},
					Scheduler: &v1alpha2.SchedulerSpec{
						Pool: &v1alpha2.InferencePoolSpec{
							Spec: &igwapi.InferencePoolSpec{
								Selector: igwapi.LabelSelector{
									MatchLabels: map[igwapi.LabelKey]igwapi.LabelValue{
										"llm-pool":            "qwen2-7b",
										"kserve.io/component": "workload",
										"x":                   "x",
									},
								},
								TargetPorts: []igwapi.Port{{Number: 8000}},
							},
						},
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{Name: "main"}},
						},
					},
				},
			},
		},
		{
			// SetDefaults runs on the override spec before the merge patch is built, so a
			// suspend value that got defaulted rather than user-set would appear in every
			// patch and clobber the base. It must stay absent when nobody set it.
			name: "suspend stays unset when no spec sets it",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}}},
				{Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}}},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
			},
		},
		{
			name: "override sets suspend over a base that does not",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}}},
				{
					Model:   v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
					Suspend: ptr.To(true),
				},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model:   v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
				Suspend: ptr.To(true),
			},
		},
		{
			// Service spec as the base with a baseRef config merged on top, as combineBaseRefsConfig does.
			name: "service suspend survives a baseRef config merged on top",
			cfgs: []v1alpha2.LLMInferenceServiceSpec{
				{
					Model:   v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
					Suspend: ptr.To(true),
				},
				{Model: v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}}},
			},
			want: v1alpha2.LLMInferenceServiceSpec{
				Model:   v1alpha2.LLMModelSpec{URI: apis.URL{Path: "model-a"}},
				Suspend: ptr.To(true),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			ctx = log.IntoContext(ctx, pkgtest.NewTestLogger(t))

			got, err := llmisvc.MergeSpecs(ctx, tt.cfgs...)
			if (err != nil) != tt.wantErr {
				t.Errorf("MergeSpecs() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("MergeSpecs() got = \n%#v\n, want \n%#v\nDiff (-want, +got):\n%s", got, tt.want, diff)
			}
		})
	}
}

func TestMergeSpecsSchedulerEnvOverrideReplacesBaseEnvVar(t *testing.T) {
	base := v1alpha2.LLMInferenceServiceSpec{
		Router: &v1alpha2.RouterSpec{
			Scheduler: &v1alpha2.SchedulerSpec{
				Template: &corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "main",
							Args: []string{"--keep-me"},
							Env: []corev1.EnvVar{{
								Name: "GOMEMLIMIT",
								ValueFrom: &corev1.EnvVarSource{
									ResourceFieldRef: &corev1.ResourceFieldSelector{
										Resource: "limits.memory",
										Divisor:  resource.MustParse("1"),
									},
								},
							}},
						},
						{
							Name: "sidecar",
							Env: []corev1.EnvVar{{
								Name: "GOMEMLIMIT",
								ValueFrom: &corev1.EnvVarSource{
									ResourceFieldRef: &corev1.ResourceFieldSelector{
										Resource: "limits.memory",
										Divisor:  resource.MustParse("1"),
									},
								},
							}},
						},
					},
				},
			},
		},
	}
	override := v1alpha2.LLMInferenceServiceSpec{
		Router: &v1alpha2.RouterSpec{
			Scheduler: &v1alpha2.SchedulerSpec{
				Template: &corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "main",
						Env: []corev1.EnvVar{{
							Name:  "GOMEMLIMIT",
							Value: "8GiB",
						}},
					}},
				},
			},
		},
	}

	got, err := llmisvc.MergeSpecs(t.Context(), base, override)
	if err != nil {
		t.Fatalf("MergeSpecs() error = %v", err)
	}

	container := got.Router.Scheduler.Template.Containers[0]
	if !slices.Contains(container.Args, "--keep-me") {
		t.Errorf("args = %q, want base args preserved", container.Args)
	}
	if !slices.Contains(container.Env, corev1.EnvVar{Name: "GOMEMLIMIT", Value: "8GiB"}) {
		t.Errorf("env = %#v, want the user value to replace the base EnvVar", container.Env)
	}
	for _, env := range container.Env {
		if env.Name == "GOMEMLIMIT" && env.ValueFrom != nil {
			t.Errorf("GOMEMLIMIT = %#v, want valueFrom removed when the user sets value", env)
		}
	}

	sidecar := got.Router.Scheduler.Template.Containers[1]
	var sidecarGOMEMLIMIT *corev1.EnvVar
	for i := range sidecar.Env {
		if sidecar.Env[i].Name == "GOMEMLIMIT" {
			sidecarGOMEMLIMIT = &sidecar.Env[i]
			break
		}
	}
	if sidecarGOMEMLIMIT == nil || sidecarGOMEMLIMIT.ValueFrom == nil ||
		sidecarGOMEMLIMIT.ValueFrom.ResourceFieldRef == nil ||
		sidecarGOMEMLIMIT.ValueFrom.ResourceFieldRef.Resource != "limits.memory" {
		t.Errorf("sidecar GOMEMLIMIT = %#v, want its limits.memory valueFrom preserved", sidecarGOMEMLIMIT)
	}
}

func TestMergeSpecsSchedulerEnvValueFromSourceOverride(t *testing.T) {
	base := v1alpha2.LLMInferenceServiceSpec{
		Router: &v1alpha2.RouterSpec{
			Scheduler: &v1alpha2.SchedulerSpec{
				Template: &corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "main",
						Env: []corev1.EnvVar{{
							Name: "HF_TOKEN",
							ValueFrom: &corev1.EnvVarSource{
								SecretKeyRef: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{Name: "hf-token"},
									Key:                  "token",
								},
							},
						}},
					}},
				},
			},
		},
	}
	tests := []struct {
		name     string
		override corev1.EnvVar
		want     corev1.EnvVar
	}{
		{
			name: "same source preserves inherited fields",
			override: corev1.EnvVar{
				Name: "HF_TOKEN",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{Key: "HF_TOKEN"},
				},
			},
			want: corev1.EnvVar{
				Name: "HF_TOKEN",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: "hf-token"},
						Key:                  "HF_TOKEN",
					},
				},
			},
		},
		{
			name: "different source replaces inherited source",
			override: corev1.EnvVar{
				Name: "HF_TOKEN",
				ValueFrom: &corev1.EnvVarSource{
					ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: "hf-config"},
						Key:                  "HF_TOKEN",
					},
				},
			},
			want: corev1.EnvVar{
				Name: "HF_TOKEN",
				ValueFrom: &corev1.EnvVarSource{
					ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: "hf-config"},
						Key:                  "HF_TOKEN",
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			override := v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{{
								Name: "main",
								Env:  []corev1.EnvVar{tt.override},
							}},
						},
					},
				},
			}

			got, err := llmisvc.MergeSpecs(t.Context(), base, override)
			if err != nil {
				t.Fatalf("MergeSpecs() error = %v", err)
			}

			container := got.Router.Scheduler.Template.Containers[0]
			if len(container.Env) != 1 {
				t.Fatalf("env = %#v, want exactly one env var", container.Env)
			}
			if diff := cmp.Diff(tt.want, container.Env[0]); diff != "" {
				t.Errorf("env diff (-want +got):\n%s", diff)
			}
		})
	}
}

// TestMergeSpecsEnvSourceOverrideKeepsSlot covers overrides that change an env
// var's value source: the merged entry stays where the base declared it, so a
// $(VAR) reference after it still resolves and env order does not change.
func TestMergeSpecsEnvSourceOverrideKeepsSlot(t *testing.T) {
	type spec = v1alpha2.LLMInferenceServiceSpec
	secret := &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}, Key: "k"}}
	secretKeyOnly := &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{Key: "k2"}}
	secretK2 := &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}, Key: "k2"}}
	configMap := &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "c"}, Key: "k"}}
	b := func(value string, from *corev1.EnvVarSource) corev1.EnvVar {
		return corev1.EnvVar{Name: "B", Value: value, ValueFrom: from}
	}
	a, c := corev1.EnvVar{Name: "A", Value: "a"}, corev1.EnvVar{Name: "C", Value: "$(B)"}

	sources := []struct {
		name                 string
		base, override, want corev1.EnvVar
	}{
		{"empty to secret", b("", nil), b("", secret), b("", secret)},
		{"value to secret", b("b", nil), b("", secret), b("", secret)},
		{"secret to value", b("", secret), b("b", nil), b("b", nil)},
		{"secret to configMap", b("", secret), b("", configMap), b("", configMap)},
		{"same source keeps inherited fields", b("", secret), b("", secretKeyOnly), b("", secretK2)},
		{"override without a source keeps the base", b("", secret), b("", nil), b("", secret)},
		{"empty valueFrom keeps the base", b("", secret), b("", &corev1.EnvVarSource{}), b("", secret)},
	}
	templates := []struct {
		name string
		spec func(*corev1.PodSpec) spec
	}{
		{"template", func(p *corev1.PodSpec) spec { return spec{Template: p} }},
		{"worker", func(p *corev1.PodSpec) spec { return spec{Worker: p} }},
		{"prefill template", func(p *corev1.PodSpec) spec { return spec{Prefill: &v1alpha2.WorkloadSpec{Template: p}} }},
		{"prefill worker", func(p *corev1.PodSpec) spec { return spec{Prefill: &v1alpha2.WorkloadSpec{Worker: p}} }},
		{"scheduler", func(p *corev1.PodSpec) spec {
			return spec{Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{Template: p}}}
		}},
		{"tokenizer", func(p *corev1.PodSpec) spec {
			return spec{Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{Tokenizer: &v1alpha2.TokenizerSpec{Template: p}}}}
		}},
	}
	pod := func(field string, env ...corev1.EnvVar) *corev1.PodSpec {
		containers := []corev1.Container{{Name: "main", Env: env}}
		if field == "initContainers" {
			return &corev1.PodSpec{InitContainers: containers}
		}
		return &corev1.PodSpec{Containers: containers}
	}

	for _, tmpl := range templates {
		for _, field := range []string{"containers", "initContainers"} {
			for _, src := range sources {
				t.Run(tmpl.name+"/"+field+"/"+src.name, func(t *testing.T) {
					base := tmpl.spec(pod(field, a, src.base, c))
					before := base.DeepCopy()

					got, err := llmisvc.MergeSpecs(t.Context(), base, tmpl.spec(pod(field, src.override)))
					if err != nil {
						t.Fatalf("MergeSpecs() error = %v", err)
					}

					if diff := cmp.Diff(tmpl.spec(pod(field, a, src.want, c)), got, cmpopts.EquateEmpty()); diff != "" {
						t.Errorf("merged spec (-want +got):\n%s", diff)
					}
					if diff := cmp.Diff(*before, base); diff != "" {
						t.Errorf("MergeSpecs() changed its base argument (-before +after):\n%s", diff)
					}
				})
			}
		}
	}
}

func TestGetWorkloadLabelSelectorUsedAsDefaultPoolSelector(t *testing.T) {
	// Verify that GetWorkloadLabelSelector returns the labels used as default
	// InferencePool selector in combineBaseRefsConfig (config_merge.go:232-244).
	// When a user provides custom MatchLabels (e.g., for multi-GPU-vendor pooling),
	// the default selector is not applied because MatchLabels is non-empty.
	meta := metav1.ObjectMeta{Name: "test-svc", Namespace: "default"}
	selector := llmisvc.GetWorkloadLabelSelector(meta, nil)

	g := NewWithT(t)
	g.Expect(selector).To(HaveKeyWithValue("app.kubernetes.io/name", "test-svc"))
	g.Expect(selector).To(HaveKeyWithValue("app.kubernetes.io/part-of", "llminferenceservice"))
	g.Expect(selector).To(HaveKeyWithValue("kserve.io/component", "workload"))
	g.Expect(selector).To(HaveLen(3))
}

func TestReplaceVariables(t *testing.T) {
	tests := []struct {
		name    string
		llmSvc  *v1alpha2.LLMInferenceService
		cfg     *v1alpha2.LLMInferenceServiceConfig
		extra   *llmisvc.Config
		want    *v1alpha2.LLMInferenceServiceConfig
		wantErr bool
		// jsonRendererOnly marks a case that calls a deprecatedTemplateFuncs entry,
		// which only the JSON renderer provides.
		jsonRendererOnly bool
	}{
		{
			name: "Replace model name",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("{{ .Spec.Model.Name }}"),
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{
									"--served-model-name",
									"{{ .Spec.Model.Name }}",
								}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("meta-llama/Llama-3.2-3B-Instruct"),
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("meta-llama/Llama-3.2-3B-Instruct"),
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{
									"--served-model-name",
									"meta-llama/Llama-3.2-3B-Instruct",
								}},
							},
						},
					},
				},
			},
		},
		{
			name: "template with ChildName function",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: "{{ ChildName .Name `-sa` }}",
							Containers: []corev1.Container{
								{
									Name: "main",
									Env: []corev1.EnvVar{
										{Name: "DEPLOYMENT_NAME", Value: "{{ ChildName .Name `-deployment` }}"},
									},
								},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-llm",
					Namespace: "test-ns",
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							ServiceAccountName: "test-llm-sa",
							Containers: []corev1.Container{
								{
									Name: "main",
									Env: []corev1.EnvVar{
										{Name: "DEPLOYMENT_NAME", Value: "test-llm-deployment"},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "template in arrays",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{
										"--model-name={{ .Name }}",
										"--namespace={{ .Namespace }}",
										"--config-path=/config/{{ .Name }}.yaml",
									},
									Env: []corev1.EnvVar{
										{Name: "MODEL_NAME", Value: "{{ .Name }}"},
										{Name: "NAMESPACE", Value: "{{ .Namespace }}"},
									},
								},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "gpt-model",
					Namespace: "ml-team",
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{
										"--model-name=gpt-model",
										"--namespace=ml-team",
										"--config-path=/config/gpt-model.yaml",
									},
									Env: []corev1.EnvVar{
										{Name: "MODEL_NAME", Value: "gpt-model"},
										{Name: "NAMESPACE", Value: "ml-team"},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "template with complex nested model spec",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("{{ .Spec.Model.Name }}"),
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{
										"--served-model-name={{ .Spec.Model.Name }}",
										"--model-path={{ .Spec.Model.URI.Host }}{{ .Spec.Model.URI.Path }}",
									},
								},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("meta-llama/Llama-3.2-3B-Instruct"),
						URI:  mustParseURL("hf://meta-llama/Llama-3.2-3B-Instruct"),
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("meta-llama/Llama-3.2-3B-Instruct"),
					},
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{
										"--served-model-name=meta-llama/Llama-3.2-3B-Instruct",
										"--model-path=meta-llama/Llama-3.2-3B-Instruct",
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "template with nil pointer access should not error if default value is provided",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To(`{{ if .Spec.Model.Name }}{{ .Spec.Model.Name }}{{ else }}default-model{{ end }}`),
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: nil, // Nil pointer
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("default-model"),
					},
				},
			},
		},
		{
			name: "template with router configurations",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Route: &v1alpha2.GatewayRoutesSpec{
							HTTP: &v1alpha2.HTTPRouteSpec{
								Refs: []corev1.LocalObjectReference{
									{Name: "{{ .Name }}-route"},
								},
							},
						},
						Gateway: &v1alpha2.GatewaySpec{
							Refs: []v1alpha2.GatewayObjectReference{
								{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "{{ .Name }}-gateway", Namespace: "{{ .Namespace }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "router-test",
					Namespace: "routing-ns",
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Route: &v1alpha2.GatewayRoutesSpec{
							HTTP: &v1alpha2.HTTPRouteSpec{
								Refs: []corev1.LocalObjectReference{
									{Name: "router-test-route"},
								},
							},
						},
						Gateway: &v1alpha2.GatewaySpec{
							Refs: []v1alpha2.GatewayObjectReference{
								{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "router-test-gateway", Namespace: "routing-ns"}},
							},
						},
					},
				},
			},
		},
		{
			name: "template with multiple variables in single string",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Env: []corev1.EnvVar{
										{Name: "FULL_NAME", Value: "{{ .Namespace }}/{{ .Name }}"},
										{Name: "CONFIG_PATH", Value: "/config/{{ .Namespace }}-{{ .Name }}.yaml"},
									},
								},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "multi-var",
					Namespace: "test-ns",
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Env: []corev1.EnvVar{
										{Name: "FULL_NAME", Value: "test-ns/multi-var"},
										{Name: "CONFIG_PATH", Value: "/config/test-ns-multi-var.yaml"},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "template with invalid syntax should error",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("{{ .Name"), // Invalid template syntax - missing closing brace
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test"},
			},
			wantErr: true,
		},
		{
			name: "template with non-existent field should error",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{
						Name: ptr.To("{{ .NonExistentField }}"),
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test"},
			},
			wantErr: true,
		},
		{
			name: "template in baseRefs",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					BaseRefs: []corev1.LocalObjectReference{
						{Name: "{{ .Name }}-base-config"},
						{Name: "{{ .Namespace }}-shared-config"},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "base-ref-test",
					Namespace: "template-ns",
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					BaseRefs: []corev1.LocalObjectReference{
						{Name: "base-ref-test-base-config"},
						{Name: "template-ns-shared-config"},
					},
				},
			},
		},
		{
			name: "shutdownTimeout uses default when spec.template is nil",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "{{ shutdownTimeout .Spec.Template 15 }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				// spec.template not set — shutdownTimeout falls back to default tgps=60: 60-15-min(5,60)=40
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "40"}},
							},
						},
					},
				},
			},
		},
		{
			name: "shutdownTimeout uses spec.template.terminationGracePeriodSeconds when set",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "{{ shutdownTimeout .Spec.Template 15 }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							TerminationGracePeriodSeconds: ptr.To(int64(120)),
						},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "100"}},
							},
						},
					},
				},
			},
		},
		{
			name: "shutdownTimeout uses default when spec.worker is nil",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "{{ shutdownTimeout .Spec.Worker 15 }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				// spec.worker not set — shutdownTimeout falls back to default tgps=60: 60-15-min(5,60)=40
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "40"}},
							},
						},
					},
				},
			},
		},
		{
			name: "shutdownTimeout uses spec.worker.terminationGracePeriodSeconds when set",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "{{ shutdownTimeout .Spec.Worker 15 }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{
							TerminationGracePeriodSeconds: ptr.To(int64(120)),
						},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "100"}},
							},
						},
					},
				},
			},
		},
		{
			name: "shutdownTimeout uses default when no spec provided (nil arg)",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "{{ shutdownTimeout nil 15 }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "40"}},
							},
						},
					},
				},
			},
		},
		{
			name: "shutdownTimeout uses spec.prefill.template.terminationGracePeriodSeconds when set",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "{{ if .Spec.Prefill }}{{ shutdownTimeout .Spec.Prefill.Template 15 }}{{ else }}{{ shutdownTimeout nil 15 }}{{ end }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Prefill: &v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							TerminationGracePeriodSeconds: ptr.To(int64(120)),
						},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "100"}},
							},
						},
					},
				},
			},
		},
		{
			name: "shutdownTimeout uses spec.prefill.worker.terminationGracePeriodSeconds when set",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "{{ if .Spec.Prefill }}{{ shutdownTimeout .Spec.Prefill.Worker 15 }}{{ else }}{{ shutdownTimeout nil 15 }}{{ end }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Prefill: &v1alpha2.WorkloadSpec{
						Worker: &corev1.PodSpec{
							TerminationGracePeriodSeconds: ptr.To(int64(120)),
						},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "100"}},
							},
						},
					},
				},
			},
		},
		{
			name: "shutdownTimeout uses default when spec.prefill is nil (prefill via base ref only)",
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "{{ if .Spec.Prefill }}{{ shutdownTimeout .Spec.Prefill.Template 15 }}{{ else }}{{ shutdownTimeout nil 15 }}{{ end }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"--shutdown-timeout", "40"}},
							},
						},
					},
				},
			},
		},
		{
			name:             "kvTransferConfig returns empty string when kvCacheOffloading is nil",
			jsonRendererOnly: true,
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"{{ kvTransferConfig .Spec.KVCacheOffloading }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{""}},
							},
						},
					},
				},
			},
		},
		{
			// Zero cpu was accepted before cpu became a validated field, so pinned
			// presets exist that render it. The frozen function must keep emitting
			// the same flag; returning empty here would drop --kv-transfer-config
			// from the entrypoint and roll the workload on a controller upgrade.
			name:             "kvTransferConfig renders a zero cpu rather than failing",
			jsonRendererOnly: true,
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"{{ kvTransferConfig .Spec.KVCacheOffloading }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{`--kv-transfer-config '{\"kv_connector\":\"OffloadingConnector\",\"kv_connector_extra_config\":{\"cpu_bytes_to_use\":0,\"spec_name\":\"TieringOffloadingSpec\"},\"kv_role\":\"kv_both\"}'`}},
							},
						},
					},
				},
			},
		},
		{
			name:             "kvTransferConfig renders --kv-transfer-config from kvCacheOffloading",
			jsonRendererOnly: true,
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"{{ kvTransferConfig .Spec.KVCacheOffloading }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{
							CPU: resource.MustParse("10Gi"),
						},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								// Keys are alphabetical (json.Marshal on a map); quotes stay escaped as \"
								// so the value is safe in the KV_TRANSFER_ARGS="..." bash assignment.
								{Args: []string{`--kv-transfer-config '{\"kv_connector\":\"OffloadingConnector\",\"kv_connector_extra_config\":{\"cpu_bytes_to_use\":10737418240,\"spec_name\":\"TieringOffloadingSpec\"},\"kv_role\":\"kv_both\"}'`}},
							},
						},
					},
				},
			},
		},
		{
			name:             "kvTransferConfig includes eviction policy when set",
			jsonRendererOnly: true,
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"{{ kvTransferConfig .Spec.KVCacheOffloading }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{
							CPU:            resource.MustParse("5Gi"),
							EvictionPolicy: "arc",
						},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								// json.Marshal sorts map keys alphabetically: cpu_bytes_to_use < eviction_policy < spec_name
								{Args: []string{`--kv-transfer-config '{\"kv_connector\":\"OffloadingConnector\",\"kv_connector_extra_config\":{\"cpu_bytes_to_use\":5368709120,\"eviction_policy\":\"arc\",\"spec_name\":\"TieringOffloadingSpec\"},\"kv_role\":\"kv_both\"}'`}},
							},
						},
					},
				},
			},
		},
		{
			name:             "kvTransferConfig renders single emptyDir secondary tier",
			jsonRendererOnly: true,
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"{{ kvTransferConfig .Spec.KVCacheOffloading }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{
							CPU: resource.MustParse("10Gi"),
							Secondary: []v1alpha2.SecondaryTierSpec{
								{FileSystem: &v1alpha2.FileSystemTierSpec{
									EmptyDir: &v1alpha2.EmptyDirTierSpec{Size: resource.MustParse("100Gi")},
								}},
							},
						},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								// secondary_tiers[0]: root_dir defaults to /mnt/kv-cache-0
								{Args: []string{`--kv-transfer-config '{\"kv_connector\":\"OffloadingConnector\",\"kv_connector_extra_config\":{\"cpu_bytes_to_use\":10737418240,\"secondary_tiers\":[{\"root_dir\":\"/mnt/kv-cache-0\",\"type\":\"fs\"}],\"spec_name\":\"TieringOffloadingSpec\"},\"kv_role\":\"kv_both\"}'`}},
							},
						},
					},
				},
			},
		},
		{
			name:             "kvTransferConfig renders multiple secondary tiers with indexed root_dirs",
			jsonRendererOnly: true,
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"{{ kvTransferConfig .Spec.KVCacheOffloading }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{
							CPU: resource.MustParse("10Gi"),
							Secondary: []v1alpha2.SecondaryTierSpec{
								{FileSystem: &v1alpha2.FileSystemTierSpec{
									EmptyDir: &v1alpha2.EmptyDirTierSpec{Size: resource.MustParse("200Gi")},
								}},
								{FileSystem: &v1alpha2.FileSystemTierSpec{
									EmptyDir: &v1alpha2.EmptyDirTierSpec{Size: resource.MustParse("200Gi")},
								}},
							},
						},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{`--kv-transfer-config '{\"kv_connector\":\"OffloadingConnector\",\"kv_connector_extra_config\":{\"cpu_bytes_to_use\":10737418240,\"secondary_tiers\":[{\"root_dir\":\"/mnt/kv-cache-0\",\"type\":\"fs\"},{\"root_dir\":\"/mnt/kv-cache-1\",\"type\":\"fs\"}],\"spec_name\":\"TieringOffloadingSpec\"},\"kv_role\":\"kv_both\"}'`}},
							},
						},
					},
				},
			},
		},
		{
			name:             "kvTransferConfig pvc.ref tier renders fs type with index-based root_dir",
			jsonRendererOnly: true,
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{"{{ kvTransferConfig .Spec.KVCacheOffloading }}"}},
							},
						},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{
							CPU: resource.MustParse("10Gi"),
							Secondary: []v1alpha2.SecondaryTierSpec{
								{FileSystem: &v1alpha2.FileSystemTierSpec{
									PVC: &v1alpha2.PVCTierSpec{
										Ref: &v1alpha2.PVCRefTierSpec{Name: "my-pvc"},
									},
								}},
							},
						},
					},
				},
			},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Args: []string{`--kv-transfer-config '{\"kv_connector\":\"OffloadingConnector\",\"kv_connector_extra_config\":{\"cpu_bytes_to_use\":10737418240,\"secondary_tiers\":[{\"root_dir\":\"/mnt/kv-cache-0\",\"type\":\"fs\"}],\"spec_name\":\"TieringOffloadingSpec\"},\"kv_role\":\"kv_both\"}'`}},
							},
						},
					},
				},
			},
		},
		{
			name:             "legacy pinned template input is unchanged by baseRef-only kvCacheOffloading",
			jsonRendererOnly: true,
			cfg: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{CPU: resource.MustParse("10Gi")},
						Template: &corev1.PodSpec{Containers: []corev1.Container{{
							Args: []string{"{{ kvTransferConfig .Spec.KVCacheOffloading }}"},
						}}},
					},
				},
			},
			llmSvc: &v1alpha2.LLMInferenceService{},
			want: &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{CPU: resource.MustParse("10Gi")},
						Template: &corev1.PodSpec{Containers: []corev1.Container{{
							Args: []string{""},
						}}},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		for _, renderer := range templateRenderers {
			if tt.jsonRendererOnly && renderer.name != "json" {
				continue
			}
			t.Run(tt.name+"/"+renderer.name, func(t *testing.T) {
				got, err := llmisvc.ReplaceVariables(tt.llmSvc, tt.cfg, renderer.config(tt.extra))
				if (err != nil) != tt.wantErr {
					t.Errorf("ReplaceVariables() error = %v, wantErr %v", err, tt.wantErr)
					return
				}
				if !tt.wantErr {
					if diff := cmp.Diff(tt.want, got); diff != "" {
						t.Errorf("ReplaceVariables() got = %#v, want %#v\nDiff:\n%s", got, tt.want, diff)
					}
				}
			})
		}
	}
}

// templateRenderers runs a ReplaceVariables test under both template renderers.
// Every case not marked jsonRendererOnly, and every shipped preset, must render the
// same under either, so the RecursiveConfigRender gate changes no workload that does
// not rely on the JSON round trip.
var templateRenderers = []struct {
	name   string
	config func(*llmisvc.Config) *llmisvc.Config
}{
	{
		name:   "json",
		config: func(c *llmisvc.Config) *llmisvc.Config { return c },
	},
	{
		name: "recursive",
		config: func(c *llmisvc.Config) *llmisvc.Config {
			out := llmisvc.Config{}
			if c != nil {
				out = *c
			}
			out.FeatureGates.RecursiveConfigRender = true
			return &out
		},
	},
}

// TestReplaceVariables_RecursiveRenderTakesValuesLiterally covers what the
// RecursiveConfigRender gate exists for: a value carrying JSON metacharacters breaks
// the JSON round trip, and renders as it is under the recursive renderer.
func TestReplaceVariables_RecursiveRenderTakesValuesLiterally(t *testing.T) {
	value := "say \"hi\"\\n\nbye"
	cfg := &v1alpha2.LLMInferenceServiceConfig{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			WorkloadSpec: v1alpha2.WorkloadSpec{
				Template: &corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "main",
						Args: []string{`{{ index .ObjectMeta.Annotations "example" }}`},
					}},
				},
			},
		},
	}
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "test-llm",
			Namespace:   "test-ns",
			Annotations: map[string]string{"example": value},
		},
	}

	_, err := llmisvc.ReplaceVariables(llmSvc, cfg, templateRenderers[0].config(&llmisvc.Config{}))
	if err == nil {
		t.Error("JSON renderer: expected the unescaped value to break the JSON round trip")
	}

	got, err := llmisvc.ReplaceVariables(llmSvc, cfg, templateRenderers[1].config(&llmisvc.Config{}))
	if err != nil {
		t.Fatalf("recursive renderer: unexpected error: %v", err)
	}
	if diff := cmp.Diff(value, got.Spec.Template.Containers[0].Args[0]); diff != "" {
		t.Errorf("recursive renderer changed the value (-want +got):\n%s", diff)
	}
}

// TestReplaceVariables_RecursiveRenderMapKeys covers map keys, which the JSON
// renderer templates along with everything else in the document.
func TestReplaceVariables_RecursiveRenderMapKeys(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "test-llm", Namespace: "test-ns"},
	}
	recursive := templateRenderers[1].config(&llmisvc.Config{})

	t.Run("keys are rendered", func(t *testing.T) {
		cfg := &v1alpha2.LLMInferenceServiceConfig{
			Spec: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Labels: map[string]string{"example.com/{{ .Name }}": "{{ .Namespace }}"},
				},
			},
		}
		for _, renderer := range templateRenderers {
			got, err := llmisvc.ReplaceVariables(llmSvc, cfg, renderer.config(&llmisvc.Config{}))
			if err != nil {
				t.Fatalf("%s: unexpected error: %v", renderer.name, err)
			}
			if diff := cmp.Diff(map[string]string{"example.com/test-llm": "test-ns"}, got.Spec.Labels); diff != "" {
				t.Errorf("%s: labels (-want +got):\n%s", renderer.name, diff)
			}
		}
	})

	t.Run("two keys rendering to the same key is an error", func(t *testing.T) {
		cfg := &v1alpha2.LLMInferenceServiceConfig{
			Spec: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Labels: map[string]string{
						"example.com/test-llm":    "a",
						"example.com/{{ .Name }}": "b",
					},
				},
			},
		}
		if _, err := llmisvc.ReplaceVariables(llmSvc, cfg, recursive); err == nil {
			t.Error("expected an error for a key rendered twice")
		}
	})
}

// TestReplaceVariables_RecursiveRenderSkipsMetadata covers kubectl's
// last-applied-configuration annotation, which holds a copy of the spec with the
// quotes inside its actions escaped. That text is not a valid template, and nothing
// reads templates from the rendered metadata, so only the spec is rendered.
func TestReplaceVariables_RecursiveRenderSkipsMetadata(t *testing.T) {
	lastApplied := `{"spec":{"labels":{"example":"{{ index .ObjectMeta.Annotations \"example\" }}"}}}`
	cfg := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "test-config",
			Annotations: map[string]string{"kubectl.kubernetes.io/last-applied-configuration": lastApplied},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			WorkloadSpec: v1alpha2.WorkloadSpec{
				Labels: map[string]string{"example": `{{ index .ObjectMeta.Annotations "example" }}`},
			},
		},
	}
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "test-llm",
			Namespace:   "test-ns",
			Annotations: map[string]string{"example": "value"},
		},
	}

	got, err := llmisvc.ReplaceVariables(llmSvc, cfg, templateRenderers[1].config(&llmisvc.Config{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if diff := cmp.Diff(map[string]string{"example": "value"}, got.Spec.Labels); diff != "" {
		t.Errorf("spec labels (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(cfg.ObjectMeta, got.ObjectMeta); diff != "" {
		t.Errorf("metadata changed (-want +got):\n%s", diff)
	}
}

// TestReplaceVariables_RecursiveRenderReportsFirstFailingKey covers several failing
// fields in one map. The reported field must not depend on map iteration order, or the
// PresetsCombined message would change between reconciles.
func TestReplaceVariables_RecursiveRenderReportsFirstFailingKey(t *testing.T) {
	labels := map[string]string{}
	for _, key := range []string{"e", "c", "a", "d", "b"} {
		labels[key] = "{{ .Missing }}"
	}
	cfg := &v1alpha2.LLMInferenceServiceConfig{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			WorkloadSpec: v1alpha2.WorkloadSpec{Labels: labels},
		},
	}
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "test-llm", Namespace: "test-ns"},
	}
	recursive := templateRenderers[1].config(&llmisvc.Config{})

	for range 20 {
		_, err := llmisvc.ReplaceVariables(llmSvc, cfg, recursive)
		if err == nil {
			t.Fatal("expected an error for the failing labels")
		}
		if !strings.Contains(err.Error(), "template: spec.labels.a:") {
			t.Fatalf("expected the error for spec.labels.a, got: %v", err)
		}
	}
}

// TestReplaceVariables_ConfigRendererAnnotation covers the service annotation that
// overrides the RecursiveConfigRender gate in both directions.
func TestReplaceVariables_ConfigRendererAnnotation(t *testing.T) {
	// The value breaks the JSON round trip and renders as it is under the recursive
	// renderer, so the outcome shows which renderer ran.
	value := "say \"hi\""
	cfg := &v1alpha2.LLMInferenceServiceConfig{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			WorkloadSpec: v1alpha2.WorkloadSpec{
				Labels: map[string]string{"example": `{{ index .ObjectMeta.Annotations "example" }}`},
			},
		},
	}

	for _, tt := range []struct {
		name          string
		gate          bool
		annotation    *string
		wantRecursive bool
		wantErr       string
	}{
		{name: "gate off, no annotation", gate: false, wantRecursive: false},
		{name: "gate on, no annotation", gate: true, wantRecursive: true},
		{name: "annotation recursive wins over gate off", gate: false, annotation: ptr.To("recursive"), wantRecursive: true},
		{name: "annotation json wins over gate on", gate: true, annotation: ptr.To("json"), wantRecursive: false},
		{name: "annotation is trimmed and case-insensitive", gate: false, annotation: ptr.To(" Recursive "), wantRecursive: true},
		{name: "empty annotation defers to the gate", gate: true, annotation: ptr.To(""), wantRecursive: true},
		{name: "unsupported annotation is an error", gate: true, annotation: ptr.To("walk"), wantErr: llmisvc.AnnotationConfigRenderer},
	} {
		t.Run(tt.name, func(t *testing.T) {
			annotations := map[string]string{"example": value}
			if tt.annotation != nil {
				annotations[llmisvc.AnnotationConfigRenderer] = *tt.annotation
			}
			llmSvc := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test-llm", Namespace: "test-ns", Annotations: annotations},
			}
			reconcilerConfig := &llmisvc.Config{}
			reconcilerConfig.FeatureGates.RecursiveConfigRender = tt.gate

			got, err := llmisvc.ReplaceVariables(llmSvc, cfg, reconcilerConfig)

			switch {
			case tt.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected an error mentioning %q, got: %v", tt.wantErr, err)
				}
			case tt.wantRecursive:
				if err != nil {
					t.Fatalf("recursive renderer: unexpected error: %v", err)
				}
				if diff := cmp.Diff(value, got.Spec.Labels["example"]); diff != "" {
					t.Errorf("recursive renderer changed the value (-want +got):\n%s", diff)
				}
			default:
				if err == nil {
					t.Error("JSON renderer: expected the unescaped value to break the JSON round trip")
				}
			}
		})
	}
}

// TestValidateConfigTemplates covers the LLMInferenceServiceConfig webhook check. A
// service can pick either renderer, so a config is admitted when one of them renders it.
func TestValidateConfigTemplates(t *testing.T) {
	podWithArgs := func(arg string) *v1alpha2.LLMInferenceServiceConfig {
		return &v1alpha2.LLMInferenceServiceConfig{
			Spec: v1alpha2.LLMInferenceServiceSpec{
				WorkloadSpec: v1alpha2.WorkloadSpec{
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{{Name: "main", Args: []string{arg}}},
					},
				},
			},
		}
	}

	for _, tt := range []struct {
		name string
		cfg  *v1alpha2.LLMInferenceServiceConfig
		// wantErr maps the gate setting to the expected error text, or "" to admit.
		wantErr map[bool]string
	}{
		{
			name:    "works under both renderers",
			cfg:     podWithArgs("{{ .Name }}"),
			wantErr: map[bool]string{false: "", true: ""},
		},
		{
			name:    "works only under the recursive renderer",
			cfg:     podWithArgs(`{{ "\"" }}`),
			wantErr: map[bool]string{false: "", true: ""},
		},
		{
			name:    "works only under the JSON renderer",
			cfg:     podWithArgs("{{ kvTransferConfig .Spec.KVCacheOffloading }}"),
			wantErr: map[bool]string{false: "", true: ""},
		},
		{
			name: "fails under both reports the cluster default",
			cfg:  podWithArgs("{{ .Missing }}"),
			wantErr: map[bool]string{
				false: "template: config:",
				true:  "template: spec.template.containers[0].args[0]:",
			},
		},
	} {
		for _, gate := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/gate %t", tt.name, gate), func(t *testing.T) {
				reconcilerConfig := &llmisvc.Config{}
				reconcilerConfig.FeatureGates.RecursiveConfigRender = gate

				err := llmisvc.ValidateConfigTemplates(tt.cfg, reconcilerConfig)

				want := tt.wantErr[gate]
				if want == "" {
					if err != nil {
						t.Fatalf("expected the config to be admitted, got: %v", err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("expected an error containing %q, got: %v", want, err)
				}
			})
		}
	}
}

// TestReplaceVariables_KVTransferConfigBashSafe guards against the shell eating the
// quotes in the rendered --kv-transfer-config JSON. The config template assigns the
// value with KV_TRANSFER_ARGS="..." and then eval's the command line; if the quotes
// aren't escaped, vLLM receives invalid JSON. This runs that same shape and checks the
// JSON that reaches vLLM still parses.
func TestReplaceVariables_KVTransferConfigBashSafe(t *testing.T) {
	g := NewWithT(t)

	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	// Same shape as the config template. After eval, $2 is the JSON argument that
	// follows --kv-transfer-config, i.e. what vllm serve parses.
	script := `KV_TRANSFER_ARGS="{{ kvTransferConfig .Spec.KVCacheOffloading }}"
eval "set -- ${KV_TRANSFER_ARGS}"
printf '%s' "$2"`

	cfg := &v1alpha2.LLMInferenceServiceConfig{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			WorkloadSpec: v1alpha2.WorkloadSpec{
				Template: &corev1.PodSpec{
					Containers: []corev1.Container{
						{Command: []string{"/bin/bash", "-c", script}},
					},
				},
			},
		},
	}
	llmSvc := &v1alpha2.LLMInferenceService{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			WorkloadSpec: v1alpha2.WorkloadSpec{
				KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{
					CPU:            resource.MustParse("10Gi"),
					EvictionPolicy: "lru",
				},
			},
		},
	}

	got, err := llmisvc.ReplaceVariables(llmSvc, cfg, nil)
	g.Expect(err).ToNot(HaveOccurred())

	renderedScript := got.Spec.Template.Containers[0].Command[2]
	g.Expect(renderedScript).To(ContainSubstring(`--kv-transfer-config '`))

	out, err := exec.CommandContext(t.Context(), bashPath, "-c", renderedScript).CombinedOutput() // #nosec G204 -- test input, not user data
	g.Expect(err).ToNot(HaveOccurred(), "bash execution failed: %s", string(out))

	// vLLM parses this argument as JSON; it must be valid and preserve the keys.
	var parsed map[string]any
	g.Expect(json.Unmarshal(out, &parsed)).To(Succeed(), "vllm would reject: %q", string(out))
	g.Expect(parsed).To(HaveKeyWithValue("kv_connector", "OffloadingConnector"))
	g.Expect(parsed).To(HaveKeyWithValue("kv_role", "kv_both"))
	g.Expect(parsed).To(HaveKey("kv_connector_extra_config"))
	extra := parsed["kv_connector_extra_config"]
	g.Expect(extra).To(And(
		HaveKeyWithValue("spec_name", "TieringOffloadingSpec"),
		HaveKeyWithValue("eviction_policy", "lru"),
	))
}

// The slot path writes raw JSON into an env var value rather than into the
// entrypoint text, so it needs none of the escaping the template contract does.
// Both must survive eval and come out as JSON vLLM can parse.
func TestKVTransferSlotBashSafe(t *testing.T) {
	g := NewWithT(t)

	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	cfg := &v1alpha2.LLMInferenceServiceConfig{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			WorkloadSpec: v1alpha2.WorkloadSpec{
				KVCacheOffloading: &v1alpha2.KVCacheOffloadingSpec{
					CPU:            resource.MustParse("10Gi"),
					EvictionPolicy: "lru",
				},
				Template: &corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "main",
						Env:  []corev1.EnvVar{{Name: llmisvc.KVTransferArgsEnvVarForTest}},
					}},
				},
			},
		},
	}
	g.Expect(llmisvc.ApplyKVCacheCarriersForTest(cfg)).To(Succeed())

	slot := cfg.Spec.Template.Containers[0].Env[0]
	g.Expect(slot.Value).To(ContainSubstring(`--kv-transfer-config '`))

	// Same shape as the config template: the env value is expanded inside eval,
	// where the wrapping single quotes protect the JSON's double quotes.
	script := `eval "set -- ${` + slot.Name + `}"
printf '%s' "$2"`
	cmd := exec.CommandContext(t.Context(), bashPath, "-c", script) // #nosec G204 -- test input, not user data
	cmd.Env = append(cmd.Environ(), slot.Name+"="+slot.Value)
	out, err := cmd.CombinedOutput()
	g.Expect(err).ToNot(HaveOccurred(), "bash execution failed: %s", string(out))

	var parsed map[string]any
	g.Expect(json.Unmarshal(out, &parsed)).To(Succeed(), "vllm would reject: %q", string(out))
	g.Expect(parsed).To(HaveKeyWithValue("kv_connector", "OffloadingConnector"))
	g.Expect(parsed["kv_connector_extra_config"]).To(And(
		HaveKeyWithValue("spec_name", "CPUOffloadingSpec"),
		HaveKeyWithValue("eviction_policy", "lru"),
	))
}

// TestReplaceVariables_NixlTransferConfigBashSafe runs the P/D templates' actual
// KV_TRANSFER_ARGS shape through bash, with the same inlined connector constant the presets
// carry and VLLM_VERSION pinned to the dev string llm-d images report so the NixlConnector
// branch (not the 0.22.0 OffloadingConnector gate) is under test. It covers both sides of
// the NIXL probe: unconditional injection kills non-NIXL images ("RuntimeError: NIXL is not
// available"), so "no NIXL, no injection" is asserted here rather than left to e2e.
// TestPresetsInlineNixlConnector proves the constant used here is the one the presets render.
func TestReplaceVariables_NixlTransferConfigBashSafe(t *testing.T) {
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	// Mirrors the decode/prefill templates: user-supplied config wins, then the
	// version-gated carrier slot, then the NIXL-gated P/D fallback. The slot is left
	// unset here, which is a P/D topology without kvCacheOffloading.
	// Kept as joined lines rather than one raw literal: golangci-lint's --fix rewrites a
	// multi-line raw string here and drops a line in the process, leaving unbalanced if/fi.
	scriptTmpl := strings.Join([]string{
		`VLLM_VERSION="0.1.dev1+g51f799c1a"`,
		`KV_TRANSFER_ARGS=""`,
		`if [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv-transfer-config"* ]] && [[ "${VLLM_ADDITIONAL_ARGS:-}" != *"--kv_transfer_config"* ]] && [[ "$*" != *"--kv-transfer-config"* ]] && [[ "$*" != *"--kv_transfer_config"* ]]; then`,
		`  if [ -n "${KSERVE_KV_TRANSFER_ARGS:-}" ]; then`,
		`    if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.22.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.22.0" ]; then`,
		`      KV_TRANSFER_ARGS="${KSERVE_KV_TRANSFER_ARGS}"`,
		`    fi`,
		`  fi`,
		`  if [ -z "${KV_TRANSFER_ARGS}" ]; then`,
		`    NIXL_PY=$(command -v python3 || command -v python || true)`,
		`    if [ -n "${NIXL_PY}" ] && "${NIXL_PY}" -c "import nixl" >/dev/null 2>&1; then`,
		`      KV_TRANSFER_ARGS="KV_CONNECTOR_ARG"`,
		`    fi`,
		`  fi`,
		`fi`,
		`eval "set -- ${KV_TRANSFER_ARGS}"`,
		`printf '%s' "$2"`,
	}, "\n")

	// Shim python3 on PATH so the probe can be driven both ways without NIXL installed.
	stubPython := func(t *testing.T, importSucceeds bool) string {
		t.Helper()
		dir := t.TempDir()
		body := "#!/bin/sh\nexit 1\n"
		if importSucceeds {
			body = "#!/bin/sh\nexit 0\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "python3"), []byte(body), 0o755); err != nil { //nolint:gosec // G306: probe stub must be executable
			t.Fatalf("writing python3 stub: %v", err)
		}
		return dir
	}

	for _, tc := range []struct {
		name string
		arg  string // the literal --kv-transfer-config the preset inlines for this side
		role string
	}{
		{name: "decode consumes KV", arg: `--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"}'`, role: "kv_consumer"},
		{name: "prefill produces KV", arg: `--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"}'`, role: "kv_producer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)

			cfg := &v1alpha2.LLMInferenceServiceConfig{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					WorkloadSpec: v1alpha2.WorkloadSpec{
						Template: &corev1.PodSpec{
							Containers: []corev1.Container{
								{Command: []string{"/bin/bash", "-c", strings.ReplaceAll(scriptTmpl, "KV_CONNECTOR_ARG", tc.arg)}},
							},
						},
					},
				},
			}

			// No kvCacheOffloading: this is a plain P/D topology, the #5987 reproducer.
			got, err := llmisvc.ReplaceVariables(&v1alpha2.LLMInferenceService{}, cfg, nil)
			g.Expect(err).ToNot(HaveOccurred())
			renderedScript := got.Spec.Template.Containers[0].Command[2]

			run := func(pathDir string, extraEnv ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), bashPath, "-c", renderedScript) // #nosec G204 -- test input, not user data
				cmd.Env = append(cmd.Environ(), "PATH="+pathDir+string(os.PathListSeparator)+os.Getenv("PATH"))
				cmd.Env = append(cmd.Env, extraEnv...)
				out, runErr := cmd.CombinedOutput()
				g.Expect(runErr).ToNot(HaveOccurred(), "bash execution failed: %s", string(out))
				// The template echoes its decision; the connector JSON is the final line.
				lines := strings.Split(string(out), "\n")
				return lines[len(lines)-1]
			}

			// NIXL present: the connector is injected and the JSON survives bash intact.
			var parsed map[string]any
			jsonArg := run(stubPython(t, true))
			g.Expect(json.Unmarshal([]byte(jsonArg), &parsed)).To(Succeed(), "vllm would reject: %q", jsonArg)
			g.Expect(parsed).To(HaveKeyWithValue("kv_connector", "NixlConnector"))
			g.Expect(parsed).To(HaveKeyWithValue("kv_role", tc.role))

			// NIXL absent: inject nothing. Injecting here is what breaks CPU engines.
			g.Expect(run(stubPython(t, false))).To(BeEmpty(),
				"a connector was injected on an image without NIXL")

			// A user-supplied connector must still win over the injected default.
			g.Expect(run(stubPython(t, true), `VLLM_ADDITIONAL_ARGS=--kv-transfer-config '{"kv_connector":"MyConnector"}'`)).To(BeEmpty(),
				"KServe overrode a user-supplied --kv-transfer-config")
		})
	}
}

// TestPresetsInlineNixlConnector renders the real decode/prefill presets and asserts the
// engine-side NixlConnector --kv-transfer-config is inlined in the container command with the
// role each side owns. The connector is a preset constant (not a controller template func), so
// changing it can only come from editing the preset — a pinned preset never re-renders behind
// the user. Follows the preset-rendering pattern of TestSingleNodeTensorParallelRendered.
func TestPresetsInlineNixlConnector(t *testing.T) {
	presetsDir := filepath.Join(ktesting.ProjectRoot(), "config", "llmisvcconfig")

	tests := []struct {
		name    string
		file    string
		llmSvc  *v1alpha2.LLMInferenceService
		wantArg string
	}{
		{
			name: "decode template inlines the consumer connector",
			file: "config-llm-decode-template.yaml",
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("model")},
				},
			},
			wantArg: `--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_consumer\"}'`,
		},
		{
			name: "prefill template inlines the producer connector",
			file: "config-llm-prefill-template.yaml",
			llmSvc: &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model:   v1alpha2.LLMModelSpec{Name: ptr.To("model")},
					Prefill: &v1alpha2.WorkloadSpec{},
				},
			},
			wantArg: `--kv-transfer-config '{\"kv_connector\":\"NixlConnector\",\"kv_role\":\"kv_producer\"}'`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)

			data, err := os.ReadFile(filepath.Clean(filepath.Join(presetsDir, tt.file)))
			g.Expect(err).ToNot(HaveOccurred())
			config := loadConfig(t, data, tt.file)

			got, err := llmisvc.ReplaceVariables(tt.llmSvc, config, &llmisvc.Config{})
			g.Expect(err).ToNot(HaveOccurred())

			var containers []corev1.Container
			switch {
			case got.Spec.Prefill != nil && got.Spec.Prefill.Template != nil:
				containers = got.Spec.Prefill.Template.Containers
			case got.Spec.Template != nil:
				containers = got.Spec.Template.Containers
			}
			g.Expect(containers).ToNot(BeEmpty())

			g.Expect(strings.Join(findMainContainerForConfigMergeTest(t, containers).Command, " ")).To(ContainSubstring(tt.wantArg))
		})
	}
}

func mustParseURL(s string) apis.URL {
	u, err := apis.ParseURL(s)
	if err != nil {
		panic(err)
	}
	return *u
}

func TestAdditionalData(t *testing.T) {
	tests := []struct {
		name             string
		config           string
		reconcilerConfig llmisvc.Config
		wantErr          bool
		want             func(llmSvc *v1alpha2.LLMInferenceServiceConfig, g *GomegaWithT)
	}{
		{
			name: "additional structs replacements",
			config: `apiVersion: serving.kserve.io/v1alpha1
kind: LLMInferenceServiceConfig
metadata:
  name: test-config
  namespace: "{{ .GlobalConfig.SystemNamespace }}"
spec:
  router:
    route:
      http:
        spec:
          parentRefs:
            - group: gateway.networking.k8s.io
              kind: Gateway
              name: "{{ .GlobalConfig.IngressGatewayName }}"
              namespace: "{{ .GlobalConfig.IngressGatewayNamespace }}"`,
			reconcilerConfig: llmisvc.Config{
				SystemNamespace:         "my-kserve",
				IngressGatewayName:      "my-gateway",
				IngressGatewayNamespace: "my-ns",
			},
			want: func(llmSvc *v1alpha2.LLMInferenceServiceConfig, g *GomegaWithT) {
				httpRouteSpec := llmSvc.Spec.Router.Route.HTTP.Spec
				expectedGatewayRef := gwapiv1.ParentReference{
					Name:      "my-gateway",
					Namespace: ptr.To(gwapiv1.Namespace("my-ns")),
				}
				g.Expect(httpRouteSpec).To(ktesting.HaveGatewayRefs(expectedGatewayRef))
				g.Expect(llmSvc.Namespace).To(Equal("my-kserve"))
			},
		},
		{
			name: "template with non-existing key should error",
			config: `apiVersion: serving.kserve.io/v1alpha1
kind: LLMInferenceServiceConfig
metadata:
  name: "{{ .GlobalConfig.NonExistentConfig.SomeField }}"
spec:
  model:
    name: "static-model"`,
			wantErr: true,
			want:    func(llmSvc *v1alpha2.LLMInferenceServiceConfig, g *GomegaWithT) {},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			preset := &v1alpha2.LLMInferenceServiceConfig{}
			if err := yaml.Unmarshal([]byte(tt.config), preset); err != nil {
				t.Errorf("Failed to unmarshal YAML: %v", err)
				return
			}

			llmSvc := &v1alpha2.LLMInferenceService{}
			got, err := llmisvc.ReplaceVariables(llmSvc, preset, &tt.reconcilerConfig)
			if (err != nil) != tt.wantErr {
				t.Errorf("ReplaceVariables() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			tt.want(got, NewGomegaWithT(t))
		})
	}
}

func TestToParentRefs(t *testing.T) {
	tests := []struct {
		name string
		refs []v1alpha2.GatewayObjectReference
		want []gwapiv1.ParentReference
	}{
		{
			name: "single gateway ref",
			refs: []v1alpha2.GatewayObjectReference{
				{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "my-gateway", Namespace: "my-ns"}},
			},
			want: []gwapiv1.ParentReference{
				{
					Name:      "my-gateway",
					Namespace: ptr.To(gwapiv1.Namespace("my-ns")),
					Group:     ptr.To(gwapiv1.Group("gateway.networking.k8s.io")),
					Kind:      ptr.To(gwapiv1.Kind("Gateway")),
				},
			},
		},
		{
			name: "multiple gateway refs",
			refs: []v1alpha2.GatewayObjectReference{
				{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "gw-1", Namespace: "ns-1"}},
				{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "gw-2", Namespace: "ns-2"}},
			},
			want: []gwapiv1.ParentReference{
				{
					Name:      "gw-1",
					Namespace: ptr.To(gwapiv1.Namespace("ns-1")),
					Group:     ptr.To(gwapiv1.Group("gateway.networking.k8s.io")),
					Kind:      ptr.To(gwapiv1.Kind("Gateway")),
				},
				{
					Name:      "gw-2",
					Namespace: ptr.To(gwapiv1.Namespace("ns-2")),
					Group:     ptr.To(gwapiv1.Group("gateway.networking.k8s.io")),
					Kind:      ptr.To(gwapiv1.Kind("Gateway")),
				},
			},
		},
		{
			name: "gateway ref with empty namespace",
			refs: []v1alpha2.GatewayObjectReference{
				{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "my-gateway", Namespace: ""}},
			},
			want: []gwapiv1.ParentReference{
				{
					Name:      "my-gateway",
					Namespace: nil,
					Group:     ptr.To(gwapiv1.Group("gateway.networking.k8s.io")),
					Kind:      ptr.To(gwapiv1.Kind("Gateway")),
				},
			},
		},
		{
			name: "empty refs returns empty slice",
			refs: []v1alpha2.GatewayObjectReference{},
			want: []gwapiv1.ParentReference{},
		},
		{
			name: "nil refs returns empty slice",
			refs: nil,
			want: []gwapiv1.ParentReference{},
		},
		{
			name: "gateway ref with sectionName targets specific listener",
			refs: []v1alpha2.GatewayObjectReference{
				{
					UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "shared-gateway", Namespace: "gw-ns"},
					SectionName:            ptr.To(gwapiv1.SectionName("https")),
				},
			},
			want: []gwapiv1.ParentReference{
				{
					Name:        "shared-gateway",
					Namespace:   ptr.To(gwapiv1.Namespace("gw-ns")),
					Group:       ptr.To(gwapiv1.Group("gateway.networking.k8s.io")),
					Kind:        ptr.To(gwapiv1.Kind("Gateway")),
					SectionName: ptr.To(gwapiv1.SectionName("https")),
				},
			},
		},
		{
			name: "mixed refs - with and without sectionName",
			refs: []v1alpha2.GatewayObjectReference{
				{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "gw-all", Namespace: "ns-1"}},
				{
					UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "gw-specific", Namespace: "ns-2"},
					SectionName:            ptr.To(gwapiv1.SectionName("http")),
				},
			},
			want: []gwapiv1.ParentReference{
				{
					Name:        "gw-all",
					Namespace:   ptr.To(gwapiv1.Namespace("ns-1")),
					Group:       ptr.To(gwapiv1.Group("gateway.networking.k8s.io")),
					Kind:        ptr.To(gwapiv1.Kind("Gateway")),
					SectionName: nil,
				},
				{
					Name:        "gw-specific",
					Namespace:   ptr.To(gwapiv1.Namespace("ns-2")),
					Group:       ptr.To(gwapiv1.Group("gateway.networking.k8s.io")),
					Kind:        ptr.To(gwapiv1.Kind("Gateway")),
					SectionName: ptr.To(gwapiv1.SectionName("http")),
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := llmisvc.ToParentRefs(tt.refs)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("ToParentRefs() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestParentRefRewritingGuard(t *testing.T) {
	tests := []struct {
		name             string
		gatewayHasRefs   bool
		httpRouteHasSpec bool
		wantRewrite      bool
	}{
		{
			name:             "gateway refs + route spec -> rewrite",
			gatewayHasRefs:   true,
			httpRouteHasSpec: true,
			wantRewrite:      true,
		},
		{
			name:             "gateway refs + route refs (no spec) -> skip rewrite",
			gatewayHasRefs:   true,
			httpRouteHasSpec: false,
			wantRewrite:      false,
		},
		{
			name:             "no gateway refs + route spec -> skip rewrite",
			gatewayHasRefs:   false,
			httpRouteHasSpec: true,
			wantRewrite:      false,
		},
		{
			name:             "no gateway refs + no route spec -> skip rewrite",
			gatewayHasRefs:   false,
			httpRouteHasSpec: false,
			wantRewrite:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gateway := &v1alpha2.GatewaySpec{}
			if tt.gatewayHasRefs {
				gateway.Refs = []v1alpha2.GatewayObjectReference{
					{UntypedObjectReference: v1alpha2.UntypedObjectReference{Name: "my-gw", Namespace: "my-ns"}},
				}
			}

			httpRoute := &v1alpha2.HTTPRouteSpec{}
			if tt.httpRouteHasSpec {
				httpRoute.Spec = &gwapiv1.HTTPRouteSpec{
					CommonRouteSpec: gwapiv1.CommonRouteSpec{
						ParentRefs: []gwapiv1.ParentReference{
							{Name: "old-default-gateway"},
						},
					},
				}
			} else {
				httpRoute.Refs = []corev1.LocalObjectReference{{Name: "my-route"}}
			}

			shouldRewrite := httpRoute.HasSpec() && gateway.HasRefs()
			if shouldRewrite != tt.wantRewrite {
				t.Errorf("expected rewrite=%v, got %v", tt.wantRewrite, shouldRewrite)
			}

			if shouldRewrite {
				parentRefs := llmisvc.ToParentRefs(gateway.Refs)
				if len(parentRefs) != len(gateway.Refs) {
					t.Errorf("expected %d parent refs, got %d", len(gateway.Refs), len(parentRefs))
				}
			}
		})
	}
}

func TestReplaceVariables_TemplateInjection(t *testing.T) {
	tests := []struct {
		name   string
		config string
		// inMetadata marks an injection in metadata, which the recursive renderer
		// does not execute, so it must come back as written.
		inMetadata bool
	}{
		{
			name: "access CredentialConfig via template injection",
			config: `apiVersion: serving.kserve.io/v1alpha1
kind: LLMInferenceServiceConfig
metadata:
  name: "{{ .GlobalConfig.CredentialConfig.StorageSpecSecretName }}"
spec:
  model:
    name: "safe-model"`,
			inMetadata: true,
		},
		{
			name: "access StorageConfig via template injection",
			config: `apiVersion: serving.kserve.io/v1alpha1
kind: LLMInferenceServiceConfig
metadata:
  name: injected
spec:
  model:
    name: "{{ .GlobalConfig.StorageConfig }}"`,
		},
	}

	for _, tt := range tests {
		for _, renderer := range templateRenderers {
			t.Run(tt.name+"/"+renderer.name, func(t *testing.T) {
				preset := &v1alpha2.LLMInferenceServiceConfig{}
				if err := yaml.Unmarshal([]byte(tt.config), preset); err != nil {
					t.Fatalf("Failed to unmarshal YAML: %v", err)
				}

				reconcilerConfig := &llmisvc.Config{
					SystemNamespace:         "kserve",
					IngressGatewayName:      "kserve-gateway",
					IngressGatewayNamespace: "kserve",
					CredentialConfig:        &credentials.CredentialConfig{StorageSpecSecretName: "super-secret"},
				}

				llmSvc := &v1alpha2.LLMInferenceService{}
				got, err := llmisvc.ReplaceVariables(llmSvc, preset, renderer.config(reconcilerConfig))
				if tt.inMetadata && renderer.name == "recursive" {
					if err != nil {
						t.Fatalf("ReplaceVariables() unexpected error: %v", err)
					}
					if got.Name != preset.Name {
						t.Errorf("metadata.name = %q, want it unrendered as %q", got.Name, preset.Name)
					}
					return
				}
				if err == nil {
					t.Errorf("ReplaceVariables() should reject template accessing sensitive GlobalConfig fields, but succeeded")
				}
			})
		}
	}
}

func TestWellKnownConfigResolver_Attach(t *testing.T) {
	tests := []struct {
		name              string
		disableVersioning bool
		llmSvc            *v1alpha2.LLMInferenceService
		wantAnnotations   func(t *testing.T, annotations map[string]string)
	}{
		{
			name:              "versioning disabled is a no-op",
			disableVersioning: true,
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{},
			},
			wantAnnotations: func(t *testing.T, annotations map[string]string) {
				if annotations != nil {
					t.Errorf("expected nil annotations when versioning disabled, got %v", annotations)
				}
			},
		},
		{
			name: "pins all well-known configs on first call",
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{},
			},
			wantAnnotations: func(t *testing.T, annotations map[string]string) {
				if annotations == nil {
					t.Fatal("expected annotations to be set")
				}
				for _, name := range llmisvc.WellKnownDefaultConfigs.UnsortedList() {
					suffix := strings.TrimPrefix(name, "kserve-")
					key := llmisvc.StaticWellKnownConfigResolverPrefix + suffix
					if got, ok := annotations[key]; !ok {
						t.Errorf("missing annotation key %q", key)
					} else if got != name {
						t.Errorf("annotation %q = %q, want %q", key, got, name)
					}
				}
			},
		},
		{
			name: "idempotent: calling Attach twice does not change annotations",
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{},
			},
			wantAnnotations: func(t *testing.T, annotations map[string]string) {
				// This test calls Attach twice (handled in the test body below);
				// the check ensures values didn't change.
				if annotations == nil {
					t.Fatal("expected annotations to be set")
				}
				for _, name := range llmisvc.WellKnownDefaultConfigs.UnsortedList() {
					suffix := strings.TrimPrefix(name, "kserve-")
					key := llmisvc.StaticWellKnownConfigResolverPrefix + suffix
					if got := annotations[key]; got != name {
						t.Errorf("annotation %q = %q, want %q after second Attach", key, got, name)
					}
				}
			},
		},
		{
			name: "preserves pre-populated annotations",
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{
					Status: duckv1.Status{
						Annotations: map[string]string{
							llmisvc.StaticWellKnownConfigResolverPrefix + "config-llm-template": "custom-prefix-config-llm-template",
							"unrelated-key": "unrelated-value",
						},
					},
				},
			},
			wantAnnotations: func(t *testing.T, annotations map[string]string) {
				if annotations == nil {
					t.Fatal("expected annotations to be set")
				}
				// The pre-populated annotation should be preserved, not overwritten.
				if got := annotations[llmisvc.StaticWellKnownConfigResolverPrefix+"config-llm-template"]; got != "custom-prefix-config-llm-template" {
					t.Errorf("pre-populated annotation was overwritten: got %q, want %q", got, "custom-prefix-config-llm-template")
				}
				// Unrelated annotations should be preserved.
				if got := annotations["unrelated-key"]; got != "unrelated-value" {
					t.Errorf("unrelated annotation was lost: got %q, want %q", got, "unrelated-value")
				}
				// Other well-known configs should still be populated.
				suffix := "config-llm-scheduler"
				key := llmisvc.StaticWellKnownConfigResolverPrefix + suffix
				if got, ok := annotations[key]; !ok {
					t.Errorf("missing annotation key %q", key)
				} else if got != "kserve-"+suffix {
					t.Errorf("annotation %q = %q, want %q", key, got, "kserve-"+suffix)
				}
			},
		},
		{
			name: "annotations pinned with old prefix survive new Attach",
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{
					Status: duckv1.Status{
						Annotations: func() map[string]string {
							// Simulate annotations pinned with an old prefix (e.g., "old-prefix-").
							m := map[string]string{}
							for _, name := range llmisvc.WellKnownDefaultConfigs.UnsortedList() {
								suffix := strings.TrimPrefix(name, "kserve-")
								key := llmisvc.StaticWellKnownConfigResolverPrefix + suffix
								m[key] = "old-prefix-" + suffix
							}
							return m
						}(),
					},
				},
			},
			wantAnnotations: func(t *testing.T, annotations map[string]string) {
				if annotations == nil {
					t.Fatal("expected annotations to be set")
				}
				// All annotations should retain the old prefix values.
				for _, name := range llmisvc.WellKnownDefaultConfigs.UnsortedList() {
					suffix := strings.TrimPrefix(name, "kserve-")
					key := llmisvc.StaticWellKnownConfigResolverPrefix + suffix
					want := "old-prefix-" + suffix
					if got := annotations[key]; got != want {
						t.Errorf("annotation %q = %q, want %q (old-prefix value should survive)", key, got, want)
					}
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.disableVersioning {
				cleanup := llmisvc.SetUseVersionedConfigForTest(false)
				defer cleanup()
			}

			wr := &llmisvc.WellKnownConfigResolver{}
			wr.Attach(tt.llmSvc)

			// For the idempotency test, call Attach a second time.
			if tt.name == "idempotent: calling Attach twice does not change annotations" {
				// Snapshot after first call.
				firstCallAnnotations := make(map[string]string, len(tt.llmSvc.Status.Annotations))
				for k, v := range tt.llmSvc.Status.Annotations {
					firstCallAnnotations[k] = v
				}
				wr.Attach(tt.llmSvc)
				// Verify annotations didn't change.
				if diff := cmp.Diff(firstCallAnnotations, tt.llmSvc.Status.Annotations); diff != "" {
					t.Errorf("Attach() second call changed annotations (-first +second):\n%s", diff)
				}
			}

			tt.wantAnnotations(t, tt.llmSvc.Status.Annotations)
		})
	}
}

func TestWellKnownConfigResolver_Resolve(t *testing.T) {
	tests := []struct {
		name              string
		disableVersioning bool
		llmSvc            *v1alpha2.LLMInferenceService
		inputName         string
		want              string
	}{
		{
			name:              "versioning disabled returns name as-is",
			disableVersioning: true,
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{
					Status: duckv1.Status{
						Annotations: map[string]string{
							llmisvc.StaticWellKnownConfigResolverPrefix + "config-llm-template": "kserve-config-llm-template",
						},
					},
				},
			},
			inputName: "kserve-config-llm-template",
			want:      "kserve-config-llm-template",
		},
		{
			name: "nil annotations returns name as-is",
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{},
			},
			inputName: "kserve-config-llm-template",
			want:      "kserve-config-llm-template",
		},
		{
			name: "returns pinned name from annotations",
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{
					Status: duckv1.Status{
						Annotations: map[string]string{
							llmisvc.StaticWellKnownConfigResolverPrefix + "config-llm-template": "kserve-config-llm-template",
						},
					},
				},
			},
			inputName: "kserve-config-llm-template",
			want:      "kserve-config-llm-template",
		},
		{
			name: "returns pinned name even when current prefix differs",
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{
					Status: duckv1.Status{
						Annotations: map[string]string{
							llmisvc.StaticWellKnownConfigResolverPrefix + "config-llm-template": "old-prefix-config-llm-template",
						},
					},
				},
			},
			inputName: "kserve-config-llm-template",
			want:      "old-prefix-config-llm-template",
		},
		{
			name: "suffix not found in annotations returns name as-is",
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{
					Status: duckv1.Status{
						Annotations: map[string]string{
							llmisvc.StaticWellKnownConfigResolverPrefix + "config-llm-scheduler": "kserve-config-llm-scheduler",
						},
					},
				},
			},
			inputName: "kserve-config-llm-template",
			want:      "kserve-config-llm-template",
		},
		{
			name: "name without known prefix strips nothing and looks up full suffix",
			llmSvc: &v1alpha2.LLMInferenceService{
				Status: v1alpha2.LLMInferenceServiceStatus{
					Status: duckv1.Status{
						Annotations: map[string]string{
							llmisvc.StaticWellKnownConfigResolverPrefix + "custom-config": "pinned-custom-config",
						},
					},
				},
			},
			inputName: "custom-config",
			want:      "pinned-custom-config",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.disableVersioning {
				cleanup := llmisvc.SetUseVersionedConfigForTest(false)
				defer cleanup()
			}

			wr := &llmisvc.WellKnownConfigResolver{}
			got := wr.Resolve(tt.llmSvc, tt.inputName)
			if got != tt.want {
				t.Errorf("Resolve(%q) = %q, want %q", tt.inputName, got, tt.want)
			}
		})
	}
}

const tlsTemplateFixture = `apiVersion: serving.kserve.io/v1alpha1
kind: LLMInferenceServiceConfig
metadata:
  name: test
spec:
  router:
    scheduler:
      template:
        containers:
          - name: main
            args:
              - '{{ if .GlobalConfig.EnableTLS }}--enable-cert-reload=true{{- end }}'
              - '{{ if .GlobalConfig.EnableTLS }}--secure-serving=true{{- end }}'
              - '{{ if .GlobalConfig.EnableTLS }}--cert-path=/var/run/kserve/tls{{- end }}'
              - '{{ if .GlobalConfig.EnableTLS }}--metrics-cert-dir=/var/run/kserve/tls{{- end }}'
`

const tlsProfileSchedulerFixture = `apiVersion: serving.kserve.io/v1alpha1
kind: LLMInferenceServiceConfig
metadata:
  name: test
spec:
  router:
    scheduler:
      template:
        containers:
          - name: main
            args:
              - '{{ if .GlobalConfig.EnableTLS }}--secure-serving=true{{- end }}'
              - '{{ if .GlobalConfig.EnableTLS }}--cert-path=/var/run/kserve/tls{{- end }}'
              - '{{ if .GlobalConfig.TLSMinVersion }}--tls-min-version={{ .GlobalConfig.TLSMinVersion }}{{ else }}__KSERVE_OMIT_ARG__{{ end }}'
              - '{{ if .GlobalConfig.TLSCipherSuites }}--tls-cipher-suites={{ .GlobalConfig.TLSCipherSuites }}{{ else }}__KSERVE_OMIT_ARG__{{ end }}'
`

const eppMaxRequestBodySizeSchedulerFixture = `apiVersion: serving.kserve.io/v1alpha1
kind: LLMInferenceServiceConfig
metadata:
  name: test
spec:
  router:
    scheduler:
      template:
        containers:
          - name: main
            args:
              - '{{ if .GlobalConfig.EPPMaxRequestBodySize }}--max-request-body-size={{ .GlobalConfig.EPPMaxRequestBodySize }}{{ else }}--max-request-body-size=0{{ end }}'
`

const tlsProfileVLLMFixture = `apiVersion: serving.kserve.io/v1alpha1
kind: LLMInferenceServiceConfig
metadata:
  name: test
spec:
  template:
    containers:
      - name: main
        command:
          - /bin/bash
          - "-c"
          - |-
            VLLM_VERSION=$(vllm --version 2>/dev/null | tail -1 | awk '{print $NF}')
            {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}TLS_CIPHER_ARGS=""
            # --ssl-ciphers was added in vLLM 0.15.0; keep the probe for product builds with differing flags.
            if [[ "$VLLM_VERSION" =~ ^[0-9]+\.[0-9]+ ]] && [ "$(printf '%s\n%s\n' "0.15.0" "${VLLM_VERSION}" | sort -V | head -1)" = "0.15.0" ]; then
              TLS_CIPHER_HELP="$(vllm serve --help=all 2>&1 || true)"
              case "${TLS_CIPHER_HELP}" in
                *--ssl-ciphers*) TLS_CIPHER_ARGS="--ssl-ciphers {{ .GlobalConfig.TLSCipherSuitesOpenSSL }}" ;;
                *) echo "[tls-profile] warning: this vLLM does not support --ssl-ciphers; continuing without the configured cipher policy" >&2 ;;
              esac
            else
              echo "[tls-profile] warning: vLLM ${VLLM_VERSION} is older than 0.15.0 and does not support --ssl-ciphers; continuing without the configured cipher policy" >&2
            fi
            {{ end }}
            exec vllm serve /mnt/models \
              {{ if .GlobalConfig.EnableTLS }}--ssl-keyfile /var/run/kserve/tls/tls.key{{- end }} \
              {{ if and .GlobalConfig.EnableTLS .GlobalConfig.TLSCipherSuitesOpenSSL }}${TLS_CIPHER_ARGS}{{- end }} \
              $@
          - "--"
`

func TestReplaceVariables_TLSConditional(t *testing.T) {
	tests := []struct {
		name      string
		enableTLS bool
		wantArgs  []string
	}{
		{
			name:      "TLS on: all flags render with TLS values",
			enableTLS: true,
			wantArgs: []string{
				"--enable-cert-reload=true",
				"--secure-serving=true",
				"--cert-path=/var/run/kserve/tls",
				"--metrics-cert-dir=/var/run/kserve/tls",
			},
		},
		{
			name:      "TLS off: all flags render empty",
			enableTLS: false,
			wantArgs: []string{
				"",
				"",
				"",
				"",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			preset := &v1alpha2.LLMInferenceServiceConfig{}
			if err := yaml.Unmarshal([]byte(tlsTemplateFixture), preset); err != nil {
				t.Fatalf("failed to unmarshal fixture: %v", err)
			}

			llmSvc := &v1alpha2.LLMInferenceService{}
			cfg := &llmisvc.Config{EnableTLS: tt.enableTLS}

			got, err := llmisvc.ReplaceVariables(llmSvc, preset, cfg)
			if err != nil {
				t.Fatalf("ReplaceVariables() error = %v", err)
			}

			containers := got.Spec.Router.Scheduler.Template.Containers
			if len(containers) == 0 {
				t.Fatal("expected at least one container in rendered config")
			}
			args := containers[0].Args
			if len(args) != len(tt.wantArgs) {
				t.Fatalf("got %d args, want %d: %q", len(args), len(tt.wantArgs), args)
			}
			for i, want := range tt.wantArgs {
				if args[i] != want {
					t.Errorf("arg[%d] = %q, want %q", i, args[i], want)
				}
			}
		})
	}
}

func TestReplaceVariables_PDSidecarTLSConditional(t *testing.T) {
	const pdSidecarFixture = `apiVersion: serving.kserve.io/v1alpha1
kind: LLMInferenceServiceConfig
metadata:
  name: test
spec:
  router:
    scheduler:
      template:
        containers:
          - name: sidecar
            args:
              - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=decoder{{- end }}'
              - '{{ if .GlobalConfig.EnableTLS }}--enable-tls=prefiller{{- end }}'
`
	tests := []struct {
		name      string
		enableTLS bool
		wantArgs  []string
	}{
		{
			name:      "TLS on",
			enableTLS: true,
			wantArgs:  []string{"--enable-tls=decoder", "--enable-tls=prefiller"},
		},
		{
			name:      "TLS off",
			enableTLS: false,
			wantArgs:  []string{"", ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			preset := &v1alpha2.LLMInferenceServiceConfig{}
			if err := yaml.Unmarshal([]byte(pdSidecarFixture), preset); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			got, err := llmisvc.ReplaceVariables(&v1alpha2.LLMInferenceService{}, preset, &llmisvc.Config{EnableTLS: tt.enableTLS})
			if err != nil {
				t.Fatalf("ReplaceVariables: %v", err)
			}
			args := got.Spec.Router.Scheduler.Template.Containers[0].Args
			if len(args) != len(tt.wantArgs) {
				t.Fatalf("got %d args, want %d: %q", len(args), len(tt.wantArgs), args)
			}
			for i, want := range tt.wantArgs {
				if args[i] != want {
					t.Errorf("arg[%d] = %q, want %q", i, args[i], want)
				}
			}
		})
	}
}

func TestReplaceVariables_TLSProfileScheduler(t *testing.T) {
	tests := []struct {
		name            string
		tlsMinVersion   string
		tlsCipherSuites string
		enableTLS       bool
		wantArgs        []string
	}{
		{
			name:            "TLS profile fields populated",
			enableTLS:       true,
			tlsMinVersion:   "VersionTLS12",
			tlsCipherSuites: "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384",
			wantArgs: []string{
				"--secure-serving=true",
				"--cert-path=/var/run/kserve/tls",
				"--tls-min-version=VersionTLS12",
				"--tls-cipher-suites=TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384",
			},
		},
		{
			name:      "TLS profile fields empty - flags omitted",
			enableTLS: true,
			wantArgs: []string{
				"--secure-serving=true",
				"--cert-path=/var/run/kserve/tls",
			},
		},
		{
			name:            "TLS disabled - profile flags still render independently",
			enableTLS:       false,
			tlsMinVersion:   "VersionTLS13",
			tlsCipherSuites: "TLS_AES_128_GCM_SHA256",
			wantArgs: []string{
				"",
				"",
				"--tls-min-version=VersionTLS13",
				"--tls-cipher-suites=TLS_AES_128_GCM_SHA256",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			preset := &v1alpha2.LLMInferenceServiceConfig{}
			if err := yaml.Unmarshal([]byte(tlsProfileSchedulerFixture), preset); err != nil {
				t.Fatalf("failed to unmarshal fixture: %v", err)
			}

			cfg := &llmisvc.Config{
				EnableTLS:       tt.enableTLS,
				TLSMinVersion:   tt.tlsMinVersion,
				TLSCipherSuites: tt.tlsCipherSuites,
			}

			got, err := llmisvc.ReplaceVariables(&v1alpha2.LLMInferenceService{}, preset, cfg)
			if err != nil {
				t.Fatalf("ReplaceVariables() error = %v", err)
			}

			args := got.Spec.Router.Scheduler.Template.Containers[0].Args
			if len(args) != len(tt.wantArgs) {
				t.Fatalf("got %d args, want %d: %q", len(args), len(tt.wantArgs), args)
			}
			for i, want := range tt.wantArgs {
				if args[i] != want {
					t.Errorf("arg[%d] = %q, want %q", i, args[i], want)
				}
			}
		})
	}
}

func TestReplaceVariables_EPPMaxRequestBodySize(t *testing.T) {
	tests := []struct {
		name string
		size string
		want []string
	}{
		{
			name: "unset disables the cap",
			want: []string{"--max-request-body-size=0"},
		},
		{
			name: "zero disables the cap",
			size: "0",
			want: []string{"--max-request-body-size=0"},
		},
		{
			name: "configured size renders one flag",
			size: "64MiB",
			want: []string{"--max-request-body-size=64MiB"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			preset := &v1alpha2.LLMInferenceServiceConfig{}
			if err := yaml.Unmarshal([]byte(eppMaxRequestBodySizeSchedulerFixture), preset); err != nil {
				t.Fatalf("failed to unmarshal fixture: %v", err)
			}

			got, err := llmisvc.ReplaceVariables(
				&v1alpha2.LLMInferenceService{},
				preset,
				&llmisvc.Config{EPPMaxRequestBodySize: tt.size},
			)
			if err != nil {
				t.Fatalf("ReplaceVariables() error = %v", err)
			}

			args := got.Spec.Router.Scheduler.Template.Containers[0].Args
			if diff := cmp.Diff(tt.want, args); diff != "" {
				t.Errorf("args diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReplaceVariables_TLSProfileVLLM(t *testing.T) {
	tests := []struct {
		name            string
		tlsCipherSuites string
		enableTLS       bool
		wantContains    string
		wantNotContains string
	}{
		{
			name:            "cipher suites rendered in vllm command",
			enableTLS:       true,
			tlsCipherSuites: "ECDHE+AESGCM:ECDHE+CHACHA20",
			wantContains:    "--ssl-ciphers ECDHE+AESGCM:ECDHE+CHACHA20",
		},
		{
			name:            "cipher suites are version gated and probed",
			enableTLS:       true,
			tlsCipherSuites: "ECDHE+AESGCM:ECDHE+CHACHA20",
			wantContains:    "[ \"$(printf '%s\\n%s\\n' \"0.15.0\" \"${VLLM_VERSION}\" | sort -V | head -1)\" = \"0.15.0\" ]",
		},
		{
			name:            "empty cipher suites - flag omitted",
			enableTLS:       true,
			wantNotContains: "--ssl-ciphers",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			preset := &v1alpha2.LLMInferenceServiceConfig{}
			if err := yaml.Unmarshal([]byte(tlsProfileVLLMFixture), preset); err != nil {
				t.Fatalf("failed to unmarshal fixture: %v", err)
			}

			cfg := &llmisvc.Config{
				EnableTLS:              tt.enableTLS,
				TLSCipherSuitesOpenSSL: tt.tlsCipherSuites,
			}

			got, err := llmisvc.ReplaceVariables(&v1alpha2.LLMInferenceService{}, preset, cfg)
			if err != nil {
				t.Fatalf("ReplaceVariables() error = %v", err)
			}

			cmd := got.Spec.Template.Containers[0].Command[2]
			if tt.wantContains != "" && !strings.Contains(cmd, tt.wantContains) {
				t.Errorf("command should contain %q, got:\n%s", tt.wantContains, cmd)
			}
			if tt.wantNotContains != "" && strings.Contains(cmd, tt.wantNotContains) {
				t.Errorf("command should not contain %q, got:\n%s", tt.wantNotContains, cmd)
			}
		})
	}
}

func TestSelectSingleNodeTemplateNames(t *testing.T) {
	tests := []struct {
		name    string
		runtime *string
		want    []string
	}{
		{name: "nil runtime defaults to vllm template", runtime: nil, want: []string{"kserve-config-llm-template"}},
		{name: "empty runtime defaults to vllm template", runtime: ptr.To(""), want: []string{"kserve-config-llm-template"}},
		{name: "unknown runtime name defaults to vllm template", runtime: ptr.To("some-other-runtime"), want: []string{"kserve-config-llm-template"}},
		{name: "kserve-llm-sglang runtime selects sglang template", runtime: ptr.To(llmisvc.SGLangServingRuntimeName), want: []string{"kserve-config-sglang-template"}},
		{name: "kserve-llm-omni runtime layers the omni overlay on the vllm template", runtime: ptr.To(llmisvc.OmniServingRuntimeName), want: []string{"kserve-config-llm-template", "kserve-config-llm-omni-template"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := llmisvc.SelectSingleNodeTemplateNames(tt.runtime)
			if !slices.Equal(got, tt.want) {
				t.Errorf("SelectSingleNodeTemplateNames(%v) = %v, want %v", tt.runtime, got, tt.want)
			}
		})
	}
}
