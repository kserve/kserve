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

package v1beta1

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ValidateModelStorageVersion rejects explicit selectors before admission or
// reconciliation can hand them to a downloader that ignores them.
func (isvc *InferenceService) ValidateModelStorageVersion() error {
	if err := validateComponentStorageVersions("spec.predictor", &isvc.Spec.Predictor); err != nil {
		return err
	}
	for i := range isvc.Spec.Canary {
		if err := validateComponentStorageVersions(fmt.Sprintf("spec.canary[%d].predictor", i), &isvc.Spec.Canary[i].Predictor); err != nil {
			return err
		}
	}
	if isvc.Spec.Explainer != nil {
		return validateComponentStorageVersions("spec.explainer", isvc.Spec.Explainer)
	}
	return nil
}

func validateComponentStorageVersions(component string, spec Component) error {
	for _, implementation := range spec.GetImplementations() {
		storage := implementation.GetStorageSpec()
		if storage == nil || storage.Version == nil {
			continue
		}
		return fmt.Errorf("%s storage.version: %w", component, validateProposedStorageVersion(*storage.Version, implementation.GetStorageUri(), storage))
	}
	return nil
}

func validateProposedStorageVersion(version string, uri *string, storage *ModelStorageSpec) error {
	if strings.TrimSpace(version) == "" {
		return errors.New("must be a non-empty string")
	}
	if strings.TrimSpace(version) != version {
		return errors.New("must not have leading or trailing whitespace")
	}
	if uri == nil || *uri == "" || storage.Path != nil {
		return errors.New("requires a direct storageUri without storage.path in this prototype")
	}
	parsed, err := url.Parse(*uri)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return errors.New("requires a valid storage URI with a scheme and host")
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return errors.New("storageUri has an invalid query")
	}
	for key := range query {
		if strings.EqualFold(key, "versionId") || (parsed.Scheme == "gs" && strings.EqualFold(key, "generation")) {
			return errors.New("URI already specifies a version")
		}
	}
	if (parsed.Scheme == "hf" || parsed.Scheme == "modelscope") && strings.Contains(parsed.Path, ":") {
		return errors.New("URI already specifies a version")
	}
	if parsed.Scheme == "gs" {
		if parsed.Path == "" || strings.HasSuffix(parsed.Path, "/") {
			return errors.New("GCS generation requires an exact object key")
		}
		generation, err := strconv.ParseInt(version, 10, 64)
		if err != nil || generation < 1 || strings.HasPrefix(version, "+") {
			return errors.New("GCS generation must be a positive decimal int64")
		}
	}
	return errors.New("requires a version-aware downloader and is disabled in this prototype")
}
