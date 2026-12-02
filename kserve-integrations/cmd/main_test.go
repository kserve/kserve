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

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
)

func TestNewSchemeRecognizesKServeWorkloads(t *testing.T) {
	scheme, err := newScheme(nil)
	require.NoError(t, err)
	assert.True(t, scheme.Recognizes(v1beta1.SchemeGroupVersion.WithKind("InferenceService")))
	assert.True(t, scheme.Recognizes(v1alpha2.SchemeGroupVersion.WithKind("LLMInferenceService")))
}
