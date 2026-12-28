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

package v1alpha2

import (
	"knative.dev/pkg/apis"

	"github.com/kserve/kserve/pkg/constants"
)

// ModelURI returns the source of the base model.
func (s *LLMInferenceServiceSpec) ModelURI() string {
	return ResolveModelURI(s.Model.URI, s.StorageURIs)
}

// ResolveModelURI selects the URI mounted at the default model path for the list form.
func ResolveModelURI(uri apis.URL, sources []StorageURI) string {
	for _, source := range sources {
		if source.MountPath == constants.DefaultModelLocalMountPath || source.MountPath == "" {
			return source.URI
		}
	}
	return uri.String()
}
