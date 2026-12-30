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

package validation

import (
	_ "crypto/sha256" // Register SHA-256 for go-digest.
	"errors"
	"strings"

	"github.com/distribution/reference"

	"github.com/kserve/kserve/pkg/constants"
)

// IsOCIAdapterURI identifies the two LoRA schemes that always use ImageVolumes.
func IsOCIAdapterURI(uri string) bool {
	return strings.HasPrefix(uri, constants.OciURIPrefix) || strings.HasPrefix(uri, constants.OciNativeURIPrefix)
}

// ValidateOCIAdapterURI checks the complete image reference before it reaches the kubelet.
func ValidateOCIAdapterURI(uri string) error {
	if !IsOCIAdapterURI(uri) {
		return nil
	}
	_, image, _ := strings.Cut(uri, "://")
	ref, err := reference.Parse(image)
	pinned, ok := ref.(reference.Digested)
	if err != nil || !ok || pinned.Digest().Algorithm() != "sha256" {
		return errors.New("OCI URI must be a valid image reference with an immutable sha256 digest")
	}
	return nil
}
