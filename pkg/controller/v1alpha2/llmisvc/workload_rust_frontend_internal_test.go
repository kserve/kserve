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
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
)

func TestRustFrontendSelected(t *testing.T) {
	rustEnv := func(value string, valueFrom *corev1.EnvVarSource) corev1.Container {
		return corev1.Container{
			Env: []corev1.EnvVar{{
				Name:      vllmRustFrontendEnv,
				Value:     value,
				ValueFrom: valueFrom,
			}},
		}
	}

	t.Run("mirrors vLLM's bool(int(value)) parsing", func(t *testing.T) {
		for _, tc := range []struct {
			value string
			want  bool
		}{
			// Non-zero integers select the Rust frontend.
			{"1", true},
			{"2", true},
			{"01", true},
			{"-1", true},
			{" 1 ", true},
			{"+1", true},
			// Zero variants keep the Python frontend.
			{"0", false},
			{"00", false},
			{"-0", false},
			// "auto" leaves the choice to vLLM; unset/empty stays Python.
			{"auto", false},
			{"AUTO", false},
			{"", false},
			// Values vLLM's own int() parse rejects: do not guess.
			{"true", false},
			{"yes", false},
			{"on", false},
			{"1.5", false},
			{"0x10", false},
			{"garbage", false},
		} {
			c := rustEnv(tc.value, nil)
			assert.Equal(t, tc.want, rustFrontendSelected(&c),
				"VLLM_USE_RUST_FRONTEND=%q", tc.value)
		}
		assert.False(t, rustFrontendSelected(&corev1.Container{}), "unset env keeps the Python frontend")
		assert.False(t, rustFrontendSelected(nil), "a nil container is not a Rust-frontend container")
	})

	t.Run("envFrom references are not statically resolvable", func(t *testing.T) {
		c := rustEnv("", &corev1.EnvVarSource{
			ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "frontend-config"},
				Key:                  "rust",
			},
		})
		assert.False(t, rustFrontendSelected(&c),
			"envFrom-backed values must not count; the launch script re-checks at runtime")
	})

	t.Run("other env vars are ignored", func(t *testing.T) {
		c := corev1.Container{
			Env: []corev1.EnvVar{
				{Name: "SOME_OTHER_ENV", Value: "1"},
				{Name: vllmRustFrontendEnv, Value: "1"},
			},
		}
		assert.True(t, rustFrontendSelected(&c))
	})
}
