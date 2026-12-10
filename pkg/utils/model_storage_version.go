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

package utils

import (
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
)

const (
	VersionedStorageInitializerCommand = "/storage-initializer/scripts/versioned-initializer-entrypoint"
	VersionedStorageSourceArgPrefix    = "--kserve-storage-source-v1="
)

// VersionedStorageSource pairs the original URI and a version across the pod boundary.
// The transport currently exercises only a direct GCS object with a test downloader.
type VersionedStorageSource struct {
	URI     string `json:"uri"`
	Version string `json:"version"`
}

func (source VersionedStorageSource) Validate() error {
	uri, err := url.Parse(source.URI)
	if err != nil || !strings.HasPrefix(source.URI, "gs://") || uri.Hostname() == "" || uri.EscapedPath() == "" || strings.HasSuffix(uri.EscapedPath(), "/") ||
		uri.RawQuery != "" || uri.ForceQuery || strings.Contains(source.URI, "#") || uri.User != nil || uri.Port() != "" {
		return errors.New("version transport prototype requires a direct GCS object URI without a query or fragment")
	}
	generation, err := strconv.ParseInt(source.Version, 10, 64)
	if err != nil || generation < 1 || strings.HasPrefix(source.Version, "+") {
		return errors.New("GCS generation must be a positive decimal int64")
	}
	return nil
}

func ParseVersionedStorageSource(annotation string) (VersionedStorageSource, error) {
	var source VersionedStorageSource
	if err := json.Unmarshal([]byte(annotation), &source); err != nil {
		return source, errors.New("invalid versioned storage source annotation")
	}
	return source, source.Validate()
}
