/*
Copyright 2023 The KServe Authors.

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

import "strings"

// MatchStorageURI checks if storageUri matches or is a subdirectory of cachedUri.
// Returns true if storageUri equals cachedUri or is a subdirectory of it.
func MatchStorageURI(cachedUri, storageUri string) bool {
	// A query string (e.g. ?strictPrefix=true) can change what is downloaded and
	// cannot be part of a PVC subpath, so only reuse a cache for the identical URI.
	if strings.Contains(cachedUri, "?") || strings.Contains(storageUri, "?") {
		return cachedUri == storageUri
	}
	cachedUri = strings.TrimSuffix(cachedUri, "/")
	storageUri = strings.TrimSuffix(storageUri, "/")
	if strings.HasPrefix(storageUri, cachedUri) {
		if len(storageUri) == len(cachedUri) {
			return true
		}
		if len(cachedUri) < len(storageUri) && string(storageUri[len(cachedUri)]) == "/" {
			return true
		}
	}
	return false
}
