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

package v1alpha2

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
)

func preciseSpec() LLMInferenceServiceSpec {
	return LLMInferenceServiceSpec{
		Router: &RouterSpec{Scheduler: &SchedulerSpec{
			TokenizerPool: &TokenizerPoolSpec{},
		}},
	}
}

func TestValidatePreciseRoutingReplicaGuard(t *testing.T) {
	tests := []struct {
		name    string
		prev    *LLMInferenceServiceSpec
		mutate  func(*LLMInferenceServiceSpec)
		wantErr bool
	}{
		{
			name: "one replica is valid",
			mutate: func(spec *LLMInferenceServiceSpec) {
				spec.Router.Scheduler.Replicas = ptr.To[int32](1)
			},
		},
		{
			name: "create with multiple replicas is rejected",
			mutate: func(spec *LLMInferenceServiceSpec) {
				spec.Router.Scheduler.Replicas = ptr.To[int32](2)
			},
			wantErr: true,
		},
		{
			name: "scale from one to two is rejected",
			prev: func() *LLMInferenceServiceSpec {
				spec := preciseSpec()
				spec.Router.Scheduler.Replicas = ptr.To[int32](1)
				return &spec
			}(),
			mutate: func(spec *LLMInferenceServiceSpec) {
				spec.Router.Scheduler.Replicas = ptr.To[int32](2)
			},
			wantErr: true,
		},
		{
			name: "adding the preset to a two-replica service is rejected",
			prev: func() *LLMInferenceServiceSpec {
				spec := preciseSpec()
				spec.Router.Scheduler.TokenizerPool = nil
				spec.Router.Scheduler.Replicas = ptr.To[int32](2)
				return &spec
			}(),
			mutate: func(spec *LLMInferenceServiceSpec) {
				spec.Router.Scheduler.Replicas = ptr.To[int32](2)
			},
			wantErr: true,
		},
		{
			name: "an existing violation stays editable",
			prev: func() *LLMInferenceServiceSpec {
				spec := preciseSpec()
				spec.Router.Scheduler.Replicas = ptr.To[int32](2)
				return &spec
			}(),
			mutate: func(spec *LLMInferenceServiceSpec) {
				spec.Router.Scheduler.Replicas = ptr.To[int32](3)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := preciseSpec()
			tt.mutate(&spec)
			errs := ValidatePreciseRouting(tt.prev, &spec, field.NewPath("spec"))
			if tt.wantErr {
				require.NotEmpty(t, errs)
			} else {
				assert.Empty(t, errs)
			}
		})
	}
}

func TestValidatePreciseRoutingRejectsInvalidTimeout(t *testing.T) {
	spec := preciseSpec()
	spec.Router.Scheduler.TokenizerPool.TokenizationTimeout = &metav1.Duration{Duration: 0}

	errs := ValidatePreciseRouting(nil, &spec, field.NewPath("spec"))
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Field, "tokenizationTimeout")
}

func TestPreciseRoutingParameterMismatches(t *testing.T) {
	spec := preciseSpec()
	spec.Template = &corev1.PodSpec{Containers: []corev1.Container{{
		Name: "main",
		Env:  []corev1.EnvVar{{Name: "PYTHONHASHSEED", Value: "42"}},
	}}}
	spec.Prefill = &WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{
		Name: "main",
		Env:  []corev1.EnvVar{{Name: "PYTHONHASHSEED", Value: "7"}},
	}}}}

	mismatches := PreciseRoutingParameterMismatches(spec)
	require.Len(t, mismatches, 1)
	assert.Contains(t, mismatches[0], "hash seed")
}

// The EPP recomputes its keys from the tokens of each KV event, in canonical
// blocks of blockSizeTokens. Engine blocks that are a multiple of it are
// re-chunked, so roles may differ in block size as long as the canonical size
// divides them all; vLLM's hash algorithm never reaches the EPP's keys.
// See pkg/kvevents/pool.go in llm-d-router v1.1.0.
func TestEngineBlockGeometryAcrossRoles(t *testing.T) {
	tests := []struct {
		name          string
		decode        []string
		prefill       []string
		wantBlockSize int32
	}{
		{name: "nothing pinned", wantBlockSize: 0},
		{name: "one role pinned", decode: []string{"--block-size=64"}, wantBlockSize: 64},
		{name: "multiples", decode: []string{"--block-size=64"}, prefill: []string{"--block-size=128"}, wantBlockSize: 64},
		{name: "neither divides the other", decode: []string{"--block-size=24"}, prefill: []string{"--block-size=64"}, wantBlockSize: 8},
		{
			name:    "hash algorithms differ",
			decode:  []string{"--prefix-caching-hash-algo=sha256"},
			prefill: []string{"--prefix-caching-hash-algo=sha256_cbor"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := preciseSpec()
			spec.Template = &corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Args: tt.decode}}}
			spec.Prefill = &WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Args: tt.prefill}}}}

			params := ResolvePreciseRoutingParameters(spec)

			assert.Empty(t, params.Mismatches)
			assert.Equal(t, tt.wantBlockSize, params.BlockSize)
		})
	}
}

// The pool renders prompts for the EPP while each engine renders its own, so
// both must tokenize alike or the EPP looks up blocks no engine wrote.
func TestRenderingFlagMismatches(t *testing.T) {
	tests := []struct {
		name         string
		decode       []string
		prefill      []string
		pool         []string
		wantRole     string
		wantPool     string
		wantNoChange bool
	}{
		{name: "nothing pinned", wantNoChange: true},
		{name: "roles agree", decode: []string{"--chat-template=a.jinja"}, prefill: []string{"--chat-template=a.jinja"}, wantNoChange: true},
		{name: "one role pins", decode: []string{"--tokenizer-mode", "mistral"}, wantNoChange: true},
		{name: "chat template differs", decode: []string{"--chat-template=a.jinja"}, prefill: []string{"--chat-template=b.jinja"}, wantRole: "chat template"},
		{name: "tokenizer differs", decode: []string{"--tokenizer", "org/a"}, prefill: []string{"--tokenizer", "org/b"}, wantRole: "tokenizer"},
		{name: "tokenizer mode differs", decode: []string{"--tokenizer-mode=auto"}, prefill: []string{"--tokenizer-mode=mistral"}, wantRole: "tokenizer mode"},
		{name: "pool agrees", decode: []string{"--chat-template=a.jinja"}, pool: []string{"--chat-template=a.jinja"}, wantNoChange: true},
		{name: "pool pins alone", pool: []string{"--chat-template=a.jinja"}, wantNoChange: true},
		{name: "pool differs", decode: []string{"--chat-template=a.jinja"}, pool: []string{"--chat-template=b.jinja"}, wantPool: "chat template"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := preciseSpec()
			spec.Template = &corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Args: tt.decode}}}
			spec.Prefill = &WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Args: tt.prefill}}}}
			spec.Router.Scheduler.Tokenizer = &TokenizerSpec{Template: &corev1.PodSpec{
				Containers: []corev1.Container{{Name: "main", Args: tt.pool}},
			}}

			roles := PreciseRoutingParameterMismatches(spec)
			pool := PreciseRoutingPoolMismatches(spec)

			if tt.wantNoChange {
				assert.Empty(t, roles)
				assert.Empty(t, pool)
				return
			}
			if tt.wantRole != "" {
				require.Len(t, roles, 1)
				assert.True(t, strings.HasPrefix(roles[0], tt.wantRole+" differs"), roles[0])
			}
			if tt.wantPool != "" {
				require.Len(t, pool, 1)
				assert.Contains(t, pool[0], tt.wantPool)
				assert.Empty(t, ValidatePreciseRouting(nil, &spec, field.NewPath("spec")))
			}
		})
	}
}

func TestTokenizerPoolResourcesRoundTrip(t *testing.T) {
	spec := preciseSpec()
	spec.Router.Scheduler.TokenizerPool.Replicas = ptr.To[int32](2)
	spec.Router.Scheduler.TokenizerPool.Resources = &corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
	}
	spec.Router.Scheduler.TokenizerPool.TokenizationTimeout = &metav1.Duration{Duration: 5 * time.Second}

	assert.True(t, IsPreciseRoutingEnabled(spec))
	assert.False(t, HasPreciseReplicaViolation(spec))
}

func TestVLLMRelease(t *testing.T) {
	tests := []struct {
		image string
		want  string
	}{
		{image: "docker.io/vllm/vllm-openai-cpu:v0.31.0", want: "0.31.0"},
		{image: "vllm/vllm-openai:v0.31.0", want: "0.31.0"},
		{image: "vllm/vllm-openai:0.31", want: "0.31"},
		{image: "vllm/vllm-openai:v0.31.0-cpu", want: "0.31.0"},
		{image: "registry.example.com:5000/vllm/openai:v0.31.0", want: "0.31.0"},
		// No release to compare: a digest pin, a floating tag, or no tag at all.
		{image: "vllm/vllm-openai@sha256:" + strings.Repeat("a", 64), want: ""},
		{image: "vllm/vllm-openai:latest", want: ""},
		{image: "vllm/vllm-openai", want: ""},
		{image: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.image, func(t *testing.T) {
			release, ok := VLLMRelease(tt.image)
			assert.Equal(t, tt.want, release)
			assert.Equal(t, tt.want != "", ok)
		})
	}
}

func TestPreciseRoutingPoolMismatches(t *testing.T) {
	poolSpecWithImages := func(workload, pool string) LLMInferenceServiceSpec {
		spec := preciseSpec()
		spec.Template = &corev1.PodSpec{Containers: []corev1.Container{{
			Name: "main", Image: workload,
		}}}
		spec.Router.Scheduler.Tokenizer = &TokenizerSpec{Template: &corev1.PodSpec{
			Containers: []corev1.Container{{Name: "main", Image: pool}},
		}}
		return spec
	}

	t.Run("same release is not a mismatch", func(t *testing.T) {
		spec := poolSpecWithImages("vllm/vllm-openai:v0.31.0", "vllm/vllm-openai-cpu:v0.31.0")
		assert.Empty(t, PreciseRoutingPoolMismatches(spec))
	})

	t.Run("differing release is reported", func(t *testing.T) {
		spec := poolSpecWithImages("vllm/vllm-openai:v0.32.1", "vllm/vllm-openai-cpu:v0.31.0")
		mismatches := PreciseRoutingPoolMismatches(spec)
		require.Len(t, mismatches, 1)
		assert.Contains(t, mismatches[0], "0.31.0")
		assert.Contains(t, mismatches[0], "0.32.1")
	})

	// An unparseable tag on either side means no comparison, not a mismatch:
	// digest pins and product tags are both legitimate.
	t.Run("unparseable release is not a mismatch", func(t *testing.T) {
		spec := poolSpecWithImages("my-registry/vllm:prod", "vllm/vllm-openai-cpu:v0.31.0")
		assert.Empty(t, PreciseRoutingPoolMismatches(spec))
	})

	t.Run("no pool is not a mismatch", func(t *testing.T) {
		spec := preciseSpec()
		spec.Template = &corev1.PodSpec{Containers: []corev1.Container{{
			Name: "main", Image: "vllm/vllm-openai:v0.31.0",
		}}}
		assert.Empty(t, PreciseRoutingPoolMismatches(spec))
	})

	// A release mismatch must not block admission: the pool image is pinned by
	// the preset and the user corrects it, so rejecting would wedge upgrades.
	t.Run("release mismatch does not fail validation", func(t *testing.T) {
		spec := poolSpecWithImages("vllm/vllm-openai:v0.32.1", "vllm/vllm-openai-cpu:v0.31.0")
		assert.Empty(t, ValidatePreciseRouting(nil, &spec, field.NewPath("spec")))
	})
}

// An existing object that already violates the single-replica rule stays
// editable: the guard fires on new violations only.
func TestPreciseReplicaGuardDoesNotWedgeExistingConfig(t *testing.T) {
	violating := func() *LLMInferenceServiceConfig {
		spec := preciseSpec()
		spec.Router.Scheduler.Replicas = ptr.To[int32](2)
		return &LLMInferenceServiceConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "cfg", Namespace: "ns"},
			Spec:       spec,
		}
	}

	validator := &LLMInferenceServiceConfigValidator{}
	prev := violating()
	next := violating()
	next.Spec.Router.Scheduler.TokenizerPool.TokenizationTimeout = &metav1.Duration{Duration: time.Second}

	_, err := validator.ValidateUpdate(t.Context(), prev, next)
	require.NoError(t, err, "editing a config that already had replicas>1 must not be rejected")

	_, err = validator.ValidateCreate(t.Context(), violating())
	require.Error(t, err, "creating a new violating config must still be rejected")
}

func TestKVEventsPort(t *testing.T) {
	tests := []struct {
		name      string
		container corev1.Container
		want      int32
		wantOK    bool
	}{
		{
			name:      "separate value",
			container: corev1.Container{Args: []string{"--kv-events-config", `{"endpoint":"tcp://*:6000"}`}},
			want:      6000, wantOK: true,
		},
		{
			name:      "equals form",
			container: corev1.Container{Args: []string{`--kv-events-config={"endpoint":"tcp://*:6001"}`}},
			want:      6001, wantOK: true,
		},
		{
			// The controller injects the config this way; the kubelet expands it.
			name: "env reference",
			container: corev1.Container{
				Args: []string{"--kv-events-config", "$(KV_EVENTS_CONFIG)"},
				Env:  []corev1.EnvVar{{Name: "KV_EVENTS_CONFIG", Value: `{"endpoint":"tcp://*:5557"}`}},
			},
			want: 5557, wantOK: true,
		},
		{name: "not configured", container: corev1.Container{}},
		{
			name:      "non-tcp endpoint",
			container: corev1.Container{Args: []string{"--kv-events-config", `{"endpoint":"inproc://cache"}`}},
		},
		{
			name:      "unresolvable env reference",
			container: corev1.Container{Args: []string{"--kv-events-config", "$(MISSING)"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := KVEventsPort(&tt.container)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

// The EPP subscribes on one port for every pod, so roles publishing on
// different ports cannot all be reached.
func TestKVEventsPortMismatchAcrossRoles(t *testing.T) {
	spec := preciseSpec()
	spec.Template = &corev1.PodSpec{Containers: []corev1.Container{{
		Name: "main",
		Args: []string{"--kv-events-config", `{"endpoint":"tcp://*:5557"}`},
	}}}
	spec.Prefill = &WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{
		Name: "main",
		Args: []string{"--kv-events-config", `{"endpoint":"tcp://*:6000"}`},
	}}}}

	mismatches := PreciseRoutingParameterMismatches(spec)
	require.Len(t, mismatches, 1)
	assert.Contains(t, mismatches[0], "KV-event port")
}
