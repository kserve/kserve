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

package pod

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
)

func TestHasHTTPStorageURI(t *testing.T) {
	for _, tt := range []struct {
		name string
		uris []v1beta1.StorageUri
		want bool
	}{
		{name: "empty", want: false},
		{name: "S3 only", uris: []v1beta1.StorageUri{{Uri: "s3://bucket/model"}}, want: false},
		{name: "HTTP among multiple sources", uris: []v1beta1.StorageUri{{Uri: "s3://bucket/model"}, {Uri: "https://models.example/model"}}, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasHTTPStorageURI(tt.uris); got != tt.want {
				t.Errorf("hasHTTPStorageURI() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestInjectHTTPStorageURIAllowlistOverridesEmptyPolicy(t *testing.T) {
	container := &corev1.Container{
		EnvFrom: []corev1.EnvFromSource{{Prefix: "INHERITED_"}},
	}
	if err := injectHTTPStorageURIAllowlist(container, nil); err != nil {
		t.Fatalf("injectHTTPStorageURIAllowlist() error = %v", err)
	}
	want := corev1.EnvVar{Name: constants.HTTPStorageURIAllowlistEnvVar, Value: `[]`}
	if !slices.Contains(container.Env, want) {
		t.Fatalf("env = %v, want explicit empty policy %v", container.Env, want)
	}
}

func TestCanOmitEmptyHTTPStorageURIAllowlist(t *testing.T) {
	image := constants.StorageInitializerContainerImage + ":v0.21.0"
	for _, tt := range []struct {
		name      string
		container corev1.Container
		allowlist []string
		want      bool
	}{
		{name: "built-in default", container: corev1.Container{Image: image}, want: true},
		{name: "configured policy", container: corev1.Container{Image: image}, allowlist: []string{"models.example"}},
		{name: "custom image", container: corev1.Container{Image: "example/custom:latest"}},
		{name: "inherited env", container: corev1.Container{Image: image, EnvFrom: []corev1.EnvFromSource{{}}}},
		{name: "explicit env", container: corev1.Container{Image: image, Env: []corev1.EnvVar{
			{Name: constants.HTTPStorageURIAllowlistEnvVar, Value: `["models.example"]`},
		}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := canOmitEmptyHTTPStorageURIAllowlist(&tt.container, tt.allowlist); got != tt.want {
				t.Fatalf("canOmitEmptyHTTPStorageURIAllowlist() = %t, want %t", got, tt.want)
			}
		})
	}
}
