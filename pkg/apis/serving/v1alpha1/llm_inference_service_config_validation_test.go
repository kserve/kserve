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

package v1alpha1

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func TestValidateKVCacheOffloadingFromConfig(t *testing.T) {
	t.Parallel()

	validator := &LLMInferenceServiceConfigValidator{}
	makeConfig := func(kv *KVCacheOffloadingSpec, parallelism *ParallelismSpec) *LLMInferenceServiceConfig {
		return &LLMInferenceServiceConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "preset", Namespace: "default"},
			Spec: LLMInferenceServiceSpec{
				WorkloadSpec: WorkloadSpec{
					Parallelism:       parallelism,
					KVCacheOffloading: kv,
				},
			},
		}
	}
	emptyDir := func(size string) *KVCacheOffloadingSpec {
		return &KVCacheOffloadingSpec{
			CPU: resource.MustParse("10Gi"),
			Secondary: []SecondaryTierSpec{{
				FileSystem: &FileSystemTierSpec{
					EmptyDir: &EmptyDirTierSpec{Size: resource.MustParse(size)},
				},
			}},
		}
	}

	t.Run("valid emptyDir size", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, validator.validate(t.Context(), makeConfig(emptyDir("10Gi"), nil)))
	})

	t.Run("zero emptyDir size", func(t *testing.T) {
		t.Parallel()
		err := validator.validate(t.Context(), makeConfig(emptyDir("0"), nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.kvCacheOffloading.secondary[0].fileSystem.emptyDir.size")
	})

	t.Run("emptyDir size smaller than local rank count", func(t *testing.T) {
		t.Parallel()
		parallelism := &ParallelismSpec{
			Tensor:    ptr.To(int32(2)),
			DataLocal: ptr.To(int32(2)),
		}
		err := validator.validate(t.Context(), makeConfig(emptyDir("3"), parallelism))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.kvCacheOffloading.secondary[0].fileSystem.emptyDir.size")
	})
}
