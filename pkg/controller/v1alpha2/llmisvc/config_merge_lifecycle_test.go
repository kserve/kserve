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

package llmisvc_test

import (
	"testing"

	"k8s.io/utils/ptr"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
)

func TestMergeSpecsPreservesLifecycleEnabledPresence(t *testing.T) {
	tests := []struct {
		name     string
		override *bool
		want     bool
	}{
		{name: "omitted value inherits enabled preset", override: nil, want: true},
		{name: "explicit false disables enabled preset", override: ptr.To(false), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{
					LoRA: &v1alpha2.LoRASpec{LifecycleEnabled: ptr.To(true)},
				},
			}
			override := v1alpha2.LLMInferenceServiceSpec{
				Model: v1alpha2.LLMModelSpec{
					LoRA: &v1alpha2.LoRASpec{LifecycleEnabled: tt.override},
				},
			}

			got, err := llmisvc.MergeSpecs(t.Context(), base, override)
			if err != nil {
				t.Fatalf("MergeSpecs() error = %v", err)
			}
			if got.Model.LoRA == nil || got.Model.LoRA.LifecycleEnabled == nil {
				t.Fatal("MergeSpecs() LifecycleEnabled = nil, want a value inherited from the preset")
			}
			if *got.Model.LoRA.LifecycleEnabled != tt.want {
				t.Errorf("MergeSpecs() LifecycleEnabled = %t, want %t", *got.Model.LoRA.LifecycleEnabled, tt.want)
			}
		})
	}
}
