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
		Args: []string{"--block-size=64", "--prefix-caching-hash-algo=sha256_cbor"},
		Env:  []corev1.EnvVar{{Name: "PYTHONHASHSEED", Value: "42"}},
	}}}
	spec.Prefill = &WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{
		Name: "main",
		Args: []string{"--block-size=128", "--prefix-caching-hash-algo=sha256_cbor"},
		Env:  []corev1.EnvVar{{Name: "PYTHONHASHSEED", Value: "42"}},
	}}}}

	mismatches := PreciseRoutingParameterMismatches(spec)
	require.Len(t, mismatches, 1)
	assert.Contains(t, mismatches[0], "block size")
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
