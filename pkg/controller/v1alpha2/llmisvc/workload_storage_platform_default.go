//go:build !distro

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
	corev1 "k8s.io/api/core/v1"

	kserveTypes "github.com/kserve/kserve/pkg/types"
)

// customizePlatformStorageInitializer is a no-op in upstream builds. Distribution
// builds (compiled with -tags distro) can adjust the storage-initializer, for
// example to mount a platform CA bundle.
//
// It runs for a single Hugging Face or ModelScope download and for multiple
// downloads, once the storage-initializer is rendered and injectCaBundle has run,
// also when the default service account is not found. The arguments are the
// namespace, the live storage-initializer (nil when there is none), the pod spec
// being rendered, its storage-initializer and the storage initializer config. An
// implementation may add volumes to the pod spec and mounts and environment
// variables to the rendered container. The live container lets it leave the pod
// template of a running service unchanged.
func customizePlatformStorageInitializer(_ string, _ *corev1.Container, _ *corev1.PodSpec, _ *corev1.Container, _ *kserveTypes.StorageInitializerConfig) {
}
