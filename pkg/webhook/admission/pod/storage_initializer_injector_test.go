/*
Copyright 2021 The KServe Authors.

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
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrs "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/kmp"
	"knative.dev/pkg/ptr"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/credentials"
	"github.com/kserve/kserve/pkg/credentials/gcs"
	"github.com/kserve/kserve/pkg/credentials/s3"
	kserveTypes "github.com/kserve/kserve/pkg/types"
	"github.com/kserve/kserve/pkg/utils"
)

const (
	StorageInitializerDefaultCPURequest              = "100m"
	StorageInitializerDefaultCPULimit                = "1"
	StorageInitializerDefaultMemoryRequest           = "200Mi"
	StorageInitializerDefaultMemoryLimit             = "1Gi"
	StorageInitializerDefaultCaBundleConfigMapName   = ""
	StorageInitializerDefaultCaBundleVolumeMountPath = "/etc/ssl/custom-certs"
)

var (
	storageInitializerConfig = &kserveTypes.StorageInitializerConfig{
		CpuRequest:              StorageInitializerDefaultCPURequest,
		CpuLimit:                StorageInitializerDefaultCPULimit,
		MemoryRequest:           StorageInitializerDefaultMemoryRequest,
		MemoryLimit:             StorageInitializerDefaultMemoryLimit,
		CaBundleConfigMapName:   StorageInitializerDefaultCaBundleConfigMapName,
		CaBundleVolumeMountPath: StorageInitializerDefaultCaBundleVolumeMountPath,
	}

	resourceRequirement = corev1.ResourceRequirements{
		Limits: map[corev1.ResourceName]resource.Quantity{
			corev1.ResourceCPU:    resource.MustParse(StorageInitializerDefaultCPULimit),
			corev1.ResourceMemory: resource.MustParse(StorageInitializerDefaultMemoryLimit),
		},
		Requests: map[corev1.ResourceName]resource.Quantity{
			corev1.ResourceCPU:    resource.MustParse(StorageInitializerDefaultCPURequest),
			corev1.ResourceMemory: resource.MustParse(StorageInitializerDefaultMemoryRequest),
		},
	}
)

func TestStorageInitializerInjector(t *testing.T) {
	scenarios := map[string]struct {
		original *corev1.Pod
		expected *corev1.Pod
	}{
		"MissingAnnotations": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
		},
		"AlreadyInjected": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
					InitContainers: []corev1.Container{
						{
							Name: "storage-initializer",
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
					InitContainers: []corev1.Container{
						{
							Name: "storage-initializer",
						},
					},
				},
			},
		},
		"StorageInitializerInjected": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},

		"StorageInitializerInjectedReadOnlyUnset": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      constants.StorageInitializerVolumeName,
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      constants.StorageInitializerVolumeName,
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: constants.StorageInitializerVolumeName,
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},

		"StorageInitializerInjectedReadOnlyFalse": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.StorageReadonlyAnnotationKey:                     "false",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      constants.StorageInitializerVolumeName,
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  false,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      constants.StorageInitializerVolumeName,
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: constants.StorageInitializerVolumeName,
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},

		"StorageInitializerInjectedReadOnlyTrue": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.StorageReadonlyAnnotationKey:                     "true",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      constants.StorageInitializerVolumeName,
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      constants.StorageInitializerVolumeName,
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: constants.StorageInitializerVolumeName,
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},

		"StorageInitializerInjectedAndMountsPvc": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "some/path/on/pvc",
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-pvc-source",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: "mypvcname",
									ReadOnly:  false,
								},
							},
						},
					},
				},
			},
		},
		"StorageSpecInjected": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "default",
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "<scheme-placeholder>://foo/bar",
						constants.StorageSpecAnnotationKey:                         "true",
						constants.StorageSpecParamAnnotationKey:                    `{"type": "s3", "bucket": "my-bucket"}`,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "<scheme-placeholder>://foo/bar",
						constants.StorageSpecAnnotationKey:                         "true",
						constants.StorageSpecParamAnnotationKey:                    `{"type": "s3", "bucket": "my-bucket"}`,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"s3://my-bucket/foo/bar", constants.DefaultModelLocalMountPath},
							Env: []corev1.EnvVar{
								{
									Name:  credentials.StorageOverrideConfigEnvKey,
									Value: `{"bucket":"my-bucket","type":"s3"}`,
								},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
	}

	for name, scenario := range scenarios {
		injector := &StorageInitializerInjector{
			credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{
				Data: map[string]string{},
			}),
			config: storageInitializerConfig,
			client: c,
		}
		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}
		if diff, _ := kmp.SafeDiff(scenario.expected.Spec, scenario.original.Spec); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}
	}
}

func TestStorageInitializerFailureCases(t *testing.T) {
	scenarios := map[string]struct {
		original            *corev1.Pod
		expectedErrorPrefix string
	}{
		"MissingUserContainer": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "random-container",
						},
					},
				},
			},
			expectedErrorPrefix: "Invalid configuration: cannot find container",
		},
	}

	for name, scenario := range scenarios {
		injector := &StorageInitializerInjector{
			credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{
				Data: map[string]string{},
			}),
			config: storageInitializerConfig,
			client: c,
		}
		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			if !strings.HasPrefix(err.Error(), scenario.expectedErrorPrefix) {
				t.Errorf("Test %q unexpected failure [%s], expected: %s", name, err.Error(), scenario.expectedErrorPrefix)
			}
		} else {
			t.Errorf("Test %q should have failed with: %s", name, scenario.expectedErrorPrefix)
		}
	}
}

func TestStorageInitializerCopiesIRSAConfiguration(t *testing.T) {
	const serviceAccountName = "storage-initializer-irsa-test"

	serviceAccount := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      serviceAccountName,
			Namespace: "default",
			Annotations: map[string]string{
				credentials.AwsIrsaAnnotationKey: "arn:aws:iam::123456789012:role/kserve-test",
			},
		},
	}
	_, err := clientset.CoreV1().ServiceAccounts("default").Create(t.Context(), serviceAccount, metav1.CreateOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = clientset.CoreV1().ServiceAccounts("default").Delete(t.Context(), serviceAccountName, metav1.DeleteOptions{})
	})

	// Simulate a pod that the AWS pod identity webhook already mutated:
	// the serving container carries the IRSA env vars and the projected
	// token mount, but the storage-initializer is added afterwards.
	const tokenFile = "/var/run/secrets/eks.amazonaws.com/serviceaccount/token" // #nosec G101 -- test fixture path, not a credential.
	const tokenMountPath = "/var/run/secrets/eks.amazonaws.com/serviceaccount"  // #nosec G101 -- test fixture path, not a credential.
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Annotations: map[string]string{
				constants.StorageInitializerSourceUriInternalAnnotationKey: "s3://bucket/model",
			},
		},
		Spec: corev1.PodSpec{
			ServiceAccountName: serviceAccountName,
			Containers: []corev1.Container{
				{
					Name: constants.InferenceServiceContainerName,
					Env: []corev1.EnvVar{
						{Name: irsaRoleArnEnv, Value: "arn:aws:iam::123456789012:role/kserve-test"},
						{Name: irsaWebIdentityTokenFileEnv, Value: tokenFile},
						{Name: irsaRegionEnv, Value: "us-west-2"},
						{Name: irsaDefaultRegionEnv, Value: "us-west-2"},
						{Name: irsaSTSRegionalEndpointsEnv, Value: "regional"},
					},
					VolumeMounts: []corev1.VolumeMount{
						{Name: "aws-iam-token", MountPath: tokenMountPath, ReadOnly: true},
					},
				},
			},
			Volumes: []corev1.Volume{
				{
					Name: "aws-iam-token",
					VolumeSource: corev1.VolumeSource{
						Projected: &corev1.ProjectedVolumeSource{
							Sources: []corev1.VolumeProjection{{
								ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
									Audience: "sts.amazonaws.com",
									Path:     "token",
								},
							}},
						},
					},
				},
			},
		},
	}

	injector := &StorageInitializerInjector{
		credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
		config:            storageInitializerConfig,
		client:            c,
	}
	require.NoError(t, injector.InjectStorageInitializer(t.Context(), pod))
	require.Len(t, pod.Spec.InitContainers, 1)

	initContainer := pod.Spec.InitContainers[0]
	for _, expected := range []corev1.EnvVar{
		{Name: irsaRoleArnEnv, Value: "arn:aws:iam::123456789012:role/kserve-test"},
		{Name: irsaWebIdentityTokenFileEnv, Value: tokenFile},
		{Name: irsaRegionEnv, Value: "us-west-2"},
		{Name: irsaDefaultRegionEnv, Value: "us-west-2"},
		{Name: irsaSTSRegionalEndpointsEnv, Value: "regional"},
	} {
		assert.Contains(t, initContainer.Env, expected)
	}
	assert.Contains(t, initContainer.VolumeMounts, corev1.VolumeMount{
		Name:      "aws-iam-token",
		MountPath: tokenMountPath,
		ReadOnly:  true,
	})
}

func TestStorageInitializerIRSAConfigHonorsSkipContainers(t *testing.T) {
	const tokenFile = "/var/run/secrets/eks.amazonaws.com/serviceaccount/token" // #nosec G101 -- test fixture path, not a credential.
	const tokenMountPath = "/var/run/secrets/eks.amazonaws.com/serviceaccount"  // #nosec G101 -- test fixture path, not a credential.

	scenarios := map[string]struct {
		skipContainersAnnotation string
		expectPropagation        bool
	}{
		"InitContainerListed": {
			skipContainersAnnotation: "storage-initializer",
			expectPropagation:        false,
		},
		"InitContainerListedAmongOthers": {
			skipContainersAnnotation: "other-container,storage-initializer,transformer",
			expectPropagation:        false,
		},
		"OtherContainersOnly": {
			skipContainersAnnotation: "other-container",
			expectPropagation:        true,
		},
		// The AWS pod identity webhook does not trim CSV fields, so a value
		// with a space before the container name does not match and the
		// webhook does not skip the container.
		"NameWithLeadingSpaceDoesNotMatch": {
			skipContainersAnnotation: "other-container, storage-initializer",
			expectPropagation:        true,
		},
		// The AWS pod identity webhook treats an unparseable value as "skip
		// no containers". KServe mirrors that behavior.
		"MalformedValueSkipsNothing": {
			skipContainersAnnotation: `"unclosed-quote`,
			expectPropagation:        true,
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "default",
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "s3://bucket/model",
						awsSkipContainersAnnotation:                                scenario.skipContainersAnnotation,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{Name: irsaRoleArnEnv, Value: "arn:aws:iam::123456789012:role/kserve-test"},
								{Name: irsaWebIdentityTokenFileEnv, Value: tokenFile},
							},
							VolumeMounts: []corev1.VolumeMount{
								{Name: "aws-iam-token", MountPath: tokenMountPath, ReadOnly: true},
							},
						},
					},
				},
			}

			injector := &StorageInitializerInjector{
				credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
				config:            storageInitializerConfig,
				client:            c,
			}
			require.NoError(t, injector.InjectStorageInitializer(t.Context(), pod))
			require.Len(t, pod.Spec.InitContainers, 1)

			initContainer := pod.Spec.InitContainers[0]
			hasRoleArn := false
			hasTokenMount := false
			for _, env := range initContainer.Env {
				if env.Name == irsaRoleArnEnv {
					hasRoleArn = true
				}
			}
			for _, mount := range initContainer.VolumeMounts {
				if mount.Name == "aws-iam-token" {
					hasTokenMount = true
				}
			}

			assert.Equal(t, scenario.expectPropagation, hasRoleArn,
				"IRSA env propagation must match the skip-containers expectation")
			assert.Equal(t, scenario.expectPropagation, hasTokenMount,
				"token mount propagation must match the skip-containers expectation")
		})
	}
}

// irsaTestTokenFile and irsaTestTokenMountPath are the canonical AWS web
// identity token locations used by the direct propagateIRSAConfig tests.
const irsaTestTokenFile = "/var/run/secrets/eks.amazonaws.com/serviceaccount/token" // #nosec G101 -- test fixture path, not a credential.

func irsaTestSourceContainer() corev1.Container {
	return corev1.Container{
		Name: constants.InferenceServiceContainerName,
		Env: []corev1.EnvVar{
			{Name: irsaRoleArnEnv, Value: "arn:aws:iam::123456789012:role/kserve-test"},
			{Name: irsaWebIdentityTokenFileEnv, Value: irsaTestTokenFile},
			{Name: irsaRegionEnv, Value: "us-east-2"},
			{Name: irsaDefaultRegionEnv, Value: "us-east-2"},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "aws-iam-token", MountPath: "/var/run/secrets/eks.amazonaws.com/serviceaccount", ReadOnly: true},
		},
	}
}

const (
	podIdentityTestTokenMountPath = "/var/run/secrets/pods.eks.amazonaws.com/serviceaccount"  // #nosec G101 -- test fixture path, not a credential.
	podIdentityTestTokenFile      = podIdentityTestTokenMountPath + "/eks-pod-identity-token" // #nosec G101 -- test fixture path, not a credential.
	podIdentityTestCredentialsURI = "http://169.254.170.23/v1/credentials"                    // #nosec G101 -- test fixture value, not a credential.
)

func podIdentityTestSourceContainer() corev1.Container {
	return corev1.Container{
		Name: constants.InferenceServiceContainerName,
		Env: []corev1.EnvVar{
			{Name: podIdentityCredentialsFullURIEnv, Value: podIdentityTestCredentialsURI},
			{Name: podIdentityAuthorizationTokenFileEnv, Value: podIdentityTestTokenFile},
			{Name: irsaRegionEnv, Value: "us-east-2"},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "eks-pod-identity-token", MountPath: podIdentityTestTokenMountPath, ReadOnly: true},
		},
	}
}

func envValue(container *corev1.Container, name string) (string, bool) {
	for i := range container.Env {
		if container.Env[i].Name == name {
			return container.Env[i].Value, true
		}
	}
	return "", false
}

func mountAtPath(container *corev1.Container, mountPath string) bool {
	for i := range container.VolumeMounts {
		if container.VolumeMounts[i].MountPath == mountPath {
			return true
		}
	}
	return false
}

func TestPropagateIRSAConfigRegionPairIsAtomic(t *testing.T) {
	// The storage configuration already set AWS_DEFAULT_REGION on the init
	// container from the storage region annotation. The AWS pod identity
	// webhook leaves both region variables alone when either is set, and the
	// AWS SDKs give AWS_REGION precedence, so copying only AWS_REGION would
	// set the region from two different sources.
	initContainer := &corev1.Container{
		Name: constants.StorageInitializerContainerName,
		Env:  []corev1.EnvVar{{Name: irsaDefaultRegionEnv, Value: "eu-central-1"}},
	}
	podSpec := &corev1.PodSpec{Containers: []corev1.Container{irsaTestSourceContainer()}}

	propagateIRSAConfig(podSpec, initContainer, nil)

	if _, ok := envValue(initContainer, irsaRoleArnEnv); !ok {
		t.Error("expected the role ARN to be copied")
	}
	if _, ok := envValue(initContainer, irsaWebIdentityTokenFileEnv); !ok {
		t.Error("expected the token file env to be copied")
	}
	if value, ok := envValue(initContainer, irsaRegionEnv); ok {
		t.Errorf("expected no AWS_REGION to be copied when the init container already defines a region, got %q", value)
	}
	if value, ok := envValue(initContainer, irsaDefaultRegionEnv); !ok || value != "eu-central-1" {
		t.Errorf("expected the existing AWS_DEFAULT_REGION to be kept, got %q", value)
	}

	// Without a pre-existing region variable, both region variables are copied.
	initContainer = &corev1.Container{Name: constants.StorageInitializerContainerName}
	propagateIRSAConfig(podSpec, initContainer, nil)
	if _, ok := envValue(initContainer, irsaRegionEnv); !ok {
		t.Error("expected AWS_REGION to be copied when the init container defines no region")
	}
	if _, ok := envValue(initContainer, irsaDefaultRegionEnv); !ok {
		t.Error("expected AWS_DEFAULT_REGION to be copied when the init container defines no region")
	}
}

func TestPropagateIRSAConfigSelectsMostSpecificTokenMount(t *testing.T) {
	tokenMountPath := "/var/run/secrets/eks.amazonaws.com/serviceaccount" // #nosec G101 -- test fixture path, not a credential.

	// A serving container can carry other mounts at ancestor paths, for
	// example a secret mounted at /var/run/secrets. The projected token
	// mount at the token file's directory is the more specific mount and
	// must be the one copied.
	source := irsaTestSourceContainer()
	source.VolumeMounts = []corev1.VolumeMount{
		{Name: "other-secret", MountPath: "/var/run/secrets", ReadOnly: true},
		{Name: "aws-iam-token", MountPath: tokenMountPath, ReadOnly: true},
	}
	initContainer := &corev1.Container{Name: constants.StorageInitializerContainerName}

	propagateIRSAConfig(&corev1.PodSpec{Containers: []corev1.Container{source}}, initContainer, nil)

	if !mountAtPath(initContainer, tokenMountPath) {
		t.Error("expected the token mount at the token file's directory to be copied")
	}
	if mountAtPath(initContainer, "/var/run/secrets") {
		t.Error("expected the ancestor mount not to be copied when the exact token mount exists")
	}

	// When only an ancestor mount covers the token file, for example a
	// user-managed volume, that mount is the one copied.
	source = irsaTestSourceContainer()
	source.VolumeMounts = []corev1.VolumeMount{
		{Name: "user-volume", MountPath: "/var/run/secrets", ReadOnly: true},
	}
	initContainer = &corev1.Container{Name: constants.StorageInitializerContainerName}

	propagateIRSAConfig(&corev1.PodSpec{Containers: []corev1.Container{source}}, initContainer, nil)

	if !mountAtPath(initContainer, "/var/run/secrets") {
		t.Error("expected the covering ancestor mount to be copied when no exact token mount exists")
	}
}

func TestPropagateIRSAConfigAddsCanonicalMountOnNameCollision(t *testing.T) {
	tokenMountPath := "/var/run/secrets/eks.amazonaws.com/serviceaccount" // #nosec G101 -- test fixture path, not a credential.

	// The init container already mounts a volume named aws-iam-token at a
	// different path. Deduplication is by path, not by volume name: the same
	// volume may be mounted twice, and the environment still points at the
	// canonical token path.
	initContainer := &corev1.Container{
		Name: constants.StorageInitializerContainerName,
		VolumeMounts: []corev1.VolumeMount{
			{Name: "aws-iam-token", MountPath: "/custom/token-dir", ReadOnly: true},
		},
	}
	podSpec := &corev1.PodSpec{Containers: []corev1.Container{irsaTestSourceContainer()}}

	propagateIRSAConfig(podSpec, initContainer, nil)

	if !mountAtPath(initContainer, tokenMountPath) {
		t.Error("expected the canonical token mount to be added despite the name collision at another path")
	}
	if !mountAtPath(initContainer, "/custom/token-dir") {
		t.Error("expected the pre-existing mount to be kept")
	}
}

func TestPropagateIRSAConfigReusesPreexistingTokenMount(t *testing.T) {
	tokenMountPath := "/var/run/secrets/eks.amazonaws.com/serviceaccount" // #nosec G101 -- test fixture path, not a credential.

	// A custom storage-initializer patch can pre-mount the token volume at
	// the canonical path without the IRSA environment variables. That mount
	// already exposes the token file exactly as on the source container, so
	// the environment must be copied and the mount must not be appended a
	// second time.
	initContainer := &corev1.Container{
		Name: constants.StorageInitializerContainerName,
		VolumeMounts: []corev1.VolumeMount{
			{Name: "aws-iam-token", MountPath: tokenMountPath, ReadOnly: true},
		},
	}
	podSpec := &corev1.PodSpec{Containers: []corev1.Container{irsaTestSourceContainer()}}

	propagateIRSAConfig(podSpec, initContainer, nil)

	if _, ok := envValue(initContainer, irsaRoleArnEnv); !ok {
		t.Error("expected the role ARN to be copied when the init container already mounts the token volume")
	}
	if value, ok := envValue(initContainer, irsaWebIdentityTokenFileEnv); !ok || value != irsaTestTokenFile {
		t.Errorf("expected the token file env to be copied when the init container already mounts the token volume, got %q", value)
	}
	if _, ok := envValue(initContainer, irsaRegionEnv); !ok {
		t.Error("expected AWS_REGION to be copied when the init container already mounts the token volume")
	}
	if _, ok := envValue(initContainer, irsaDefaultRegionEnv); !ok {
		t.Error("expected AWS_DEFAULT_REGION to be copied when the init container already mounts the token volume")
	}

	mountsAtTokenPath := 0
	for i := range initContainer.VolumeMounts {
		if initContainer.VolumeMounts[i].MountPath == tokenMountPath {
			mountsAtTokenPath++
		}
	}
	if mountsAtTokenPath != 1 {
		t.Errorf("expected the pre-existing token mount to be reused without a duplicate, got %d mounts at %s", mountsAtTokenPath, tokenMountPath)
	}
}

func TestPropagateIRSAConfigSkipsEnvWithoutReadableToken(t *testing.T) {
	tokenMountPath := "/var/run/secrets/eks.amazonaws.com/serviceaccount" // #nosec G101 -- test fixture path, not a credential.

	// The source container carries the IRSA environment, but the init
	// container cannot receive a mount that exposes the token file: no
	// source mount covers the token file, another volume already occupies
	// the mount path, or the token volume is mounted under a different sub
	// path. Copying the environment alone would name a token file the SDK
	// cannot read.
	sourceWithoutMount := irsaTestSourceContainer()
	sourceWithoutMount.VolumeMounts = nil

	scenarios := map[string]struct {
		source        corev1.Container
		initContainer *corev1.Container
	}{
		"NoSourceMountCoversTheTokenFile": {
			source: sourceWithoutMount,
			initContainer: &corev1.Container{
				Name: constants.StorageInitializerContainerName,
			},
		},
		"TokenMountPathAlreadyOccupied": {
			source: irsaTestSourceContainer(),
			initContainer: &corev1.Container{
				Name: constants.StorageInitializerContainerName,
				VolumeMounts: []corev1.VolumeMount{
					{Name: "other-volume", MountPath: tokenMountPath, ReadOnly: true},
				},
			},
		},
		// The same token volume mounted at the same path but under a
		// different sub path exposes a different part of the volume, so the
		// token file is not at the path the environment names.
		"SameVolumeMountedWithDifferentSubPath": {
			source: irsaTestSourceContainer(),
			initContainer: &corev1.Container{
				Name: constants.StorageInitializerContainerName,
				VolumeMounts: []corev1.VolumeMount{
					{Name: "aws-iam-token", MountPath: tokenMountPath, SubPath: "other", ReadOnly: true},
				},
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			originalMountCount := len(scenario.initContainer.VolumeMounts)
			propagateIRSAConfig(&corev1.PodSpec{Containers: []corev1.Container{scenario.source}}, scenario.initContainer, nil)

			for _, env := range scenario.initContainer.Env {
				assert.NotContains(t, irsaEnvNames, env.Name)
			}
			assert.Len(t, scenario.initContainer.VolumeMounts, originalMountCount,
				"no mount must be added when the token file cannot be exposed")
		})
	}
}

func TestPropagateIRSAConfigEKSPodIdentity(t *testing.T) {
	// Clusters that use EKS Pod Identity instead of IRSA have the same
	// admission-ordering gap: the EKS Pod Identity webhook sets the container
	// credentials pair on the serving container, and the init container
	// added afterwards would have no credentials. The pair and the mount of
	// its authorization token file must be copied like the web identity pair.
	initContainer := &corev1.Container{Name: constants.StorageInitializerContainerName}
	podSpec := &corev1.PodSpec{Containers: []corev1.Container{podIdentityTestSourceContainer()}}

	propagateIRSAConfig(podSpec, initContainer, nil)

	if value, ok := envValue(initContainer, podIdentityCredentialsFullURIEnv); !ok || value != podIdentityTestCredentialsURI {
		t.Errorf("expected the EKS Pod Identity credentials URI to be copied, got %q", value)
	}
	if value, ok := envValue(initContainer, podIdentityAuthorizationTokenFileEnv); !ok || value != podIdentityTestTokenFile {
		t.Errorf("expected the EKS Pod Identity authorization token file to be copied, got %q", value)
	}
	if !mountAtPath(initContainer, podIdentityTestTokenMountPath) {
		t.Error("expected the EKS Pod Identity token mount to be copied")
	}
	for _, env := range initContainer.Env {
		if env.Name == irsaRoleArnEnv || env.Name == irsaWebIdentityTokenFileEnv {
			t.Errorf("expected no web identity variables to be copied when the source carries none, got %s", env.Name)
		}
	}
}

func TestPropagateIRSAConfigWebIdentityMountPreferred(t *testing.T) {
	// When a container carries both credential mechanisms, the AWS SDK
	// credential chain resolves the web identity pair first (boto3 checks
	// assume-role-with-web-identity before container credentials), so the
	// mount that must be copied is the one that exposes the web identity
	// token file. Copying the EKS Pod Identity mount instead would leave the
	// mechanism in use without its token.
	source := irsaTestSourceContainer()
	source.Env = append(source.Env,
		corev1.EnvVar{Name: podIdentityCredentialsFullURIEnv, Value: podIdentityTestCredentialsURI},
		corev1.EnvVar{Name: podIdentityAuthorizationTokenFileEnv, Value: podIdentityTestTokenFile},
	)
	source.VolumeMounts = append(source.VolumeMounts, corev1.VolumeMount{
		Name: "eks-pod-identity-token", MountPath: podIdentityTestTokenMountPath, ReadOnly: true,
	})
	initContainer := &corev1.Container{Name: constants.StorageInitializerContainerName}

	propagateIRSAConfig(&corev1.PodSpec{Containers: []corev1.Container{source}}, initContainer, nil)

	if !mountAtPath(initContainer, "/var/run/secrets/eks.amazonaws.com/serviceaccount") {
		t.Error("expected the web identity token mount to be copied when both mechanisms are configured")
	}
	if mountAtPath(initContainer, podIdentityTestTokenMountPath) {
		t.Error("expected the EKS Pod Identity token mount not to be copied when both mechanisms are configured")
	}
	assert.Len(t, initContainer.VolumeMounts, 1,
		"only the mount of the token file of the credentials mechanism in use must be copied")
}

func TestPropagateIRSAConfigCopiesEndpointOverrides(t *testing.T) {
	// The AWS_ENDPOINT_URL* overrides are user-set on the serving container,
	// for example to route S3 and STS traffic through VPC endpoints. The
	// storage-initializer's SDK clients must resolve the same endpoints, or
	// the model download fails on clusters whose only path to AWS is the
	// override.
	source := irsaTestSourceContainer()
	source.Env = append(source.Env,
		corev1.EnvVar{Name: awsEndpointURLEnv, Value: "https://aws-endpoint.example.com"},
		corev1.EnvVar{Name: awsEndpointURLSTSEnv, Value: "https://sts-endpoint.example.com"},
		corev1.EnvVar{Name: awsEndpointURLS3Env, Value: "https://s3-endpoint.example.com"},
	)
	initContainer := &corev1.Container{Name: constants.StorageInitializerContainerName}

	propagateIRSAConfig(&corev1.PodSpec{Containers: []corev1.Container{source}}, initContainer, nil)

	for name, want := range map[string]string{
		awsEndpointURLEnv:    "https://aws-endpoint.example.com",
		awsEndpointURLSTSEnv: "https://sts-endpoint.example.com",
		awsEndpointURLS3Env:  "https://s3-endpoint.example.com",
	} {
		if value, ok := envValue(initContainer, name); !ok || value != want {
			t.Errorf("expected %s to be copied with value %q, got %q (present: %t)", name, want, value, ok)
		}
	}
}

func TestPropagateIRSAConfigCopiesFIPSEndpointSetting(t *testing.T) {
	// AWS_USE_FIPS_ENDPOINT is a user-set compliance flag that makes AWS SDK
	// clients use FIPS endpoints. It must reach the storage-initializer so
	// the model download follows the same compliance posture as the serving
	// container instead of silently using standard endpoints. Where AWS
	// offers no FIPS endpoints for a service, the SDK fails to connect
	// rather than falls back, and the AWS_ENDPOINT_URL* overrides give
	// workloads a per-service opt-out.
	source := irsaTestSourceContainer()
	source.Env = append(source.Env,
		corev1.EnvVar{Name: awsUseFIPSEndpointEnv, Value: "true"},
	)
	initContainer := &corev1.Container{Name: constants.StorageInitializerContainerName}

	propagateIRSAConfig(&corev1.PodSpec{Containers: []corev1.Container{source}}, initContainer, nil)

	if value, ok := envValue(initContainer, awsUseFIPSEndpointEnv); !ok || value != "true" {
		t.Errorf("expected %s to be copied with value %q, got %q (present: %t)", awsUseFIPSEndpointEnv, "true", value, ok)
	}
}

func TestPropagateIRSAConfigPreservesProjectedTokenVolume(t *testing.T) {
	tokenMountPath := "/var/run/secrets/eks.amazonaws.com/serviceaccount" // #nosec G101 -- test fixture path, not a credential.

	// The token volume is a projected service-account-token volume whose
	// audience the identity webhook derives from the ServiceAccount
	// annotation, so it can be any non-default audience. The propagation
	// copies the mount reference onto the init container; it must never
	// rewrite the pod-level volume, whose projected sources carry the
	// audience the cluster's identity webhook chose.
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{irsaTestSourceContainer()},
		Volumes: []corev1.Volume{
			{
				Name: "aws-iam-token",
				VolumeSource: corev1.VolumeSource{
					Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{
							{
								ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
									Path:     "token",
									Audience: "custom-audience",
								},
							},
						},
					},
				},
			},
		},
	}
	initContainer := &corev1.Container{
		Name: constants.StorageInitializerContainerName,
		VolumeMounts: []corev1.VolumeMount{
			{Name: "aws-iam-token", MountPath: tokenMountPath, ReadOnly: true},
		},
	}

	propagateIRSAConfig(podSpec, initContainer, nil)

	if _, ok := envValue(initContainer, irsaRoleArnEnv); !ok {
		t.Error("expected the role ARN to be copied when the init container already mounts the token volume")
	}
	mountsAtTokenPath := 0
	for i := range initContainer.VolumeMounts {
		if initContainer.VolumeMounts[i].MountPath == tokenMountPath {
			mountsAtTokenPath++
		}
	}
	if mountsAtTokenPath != 1 {
		t.Errorf("expected the pre-existing token mount to be reused without a duplicate, got %d mounts at %s", mountsAtTokenPath, tokenMountPath)
	}

	// The pod-level volume keeps its projected source with the original
	// audience: recreating the volume from a template would drop the
	// audience the cluster's identity webhook requested.
	if len(podSpec.Volumes) != 1 {
		t.Fatalf("expected the pod to keep exactly one volume, got %d", len(podSpec.Volumes))
	}
	volume := podSpec.Volumes[0]
	if volume.Name != "aws-iam-token" {
		t.Errorf("expected the token volume to keep its name, got %q", volume.Name)
	}
	if volume.Projected == nil || len(volume.Projected.Sources) != 1 || volume.Projected.Sources[0].ServiceAccountToken == nil {
		t.Fatalf("expected the token volume to keep its projected service-account-token source")
	}
	projection := volume.Projected.Sources[0].ServiceAccountToken
	if projection.Audience != "custom-audience" {
		t.Errorf("expected the projected token audience to be preserved, got %q", projection.Audience)
	}
	if projection.Path != "token" {
		t.Errorf("expected the projected token path to be preserved, got %q", projection.Path)
	}
}

func TestStorageInitializerIRSAConfigNoOpWithoutSource(t *testing.T) {
	// No serving container carries the IRSA environment, so KServe must not
	// add IRSA credentials or the token mount to the init container.
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Annotations: map[string]string{
				constants.StorageInitializerSourceUriInternalAnnotationKey: "s3://bucket/model",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: constants.InferenceServiceContainerName,
					Env: []corev1.EnvVar{
						{Name: "CUSTOM_ENV", Value: "custom-value"},
					},
				},
			},
		},
	}

	injector := &StorageInitializerInjector{
		credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
		config:            storageInitializerConfig,
		client:            c,
	}
	require.NoError(t, injector.InjectStorageInitializer(t.Context(), pod))
	require.Len(t, pod.Spec.InitContainers, 1)

	initContainer := pod.Spec.InitContainers[0]
	for _, env := range initContainer.Env {
		assert.NotContains(t, irsaEnvNames, env.Name)
	}
	for _, mount := range initContainer.VolumeMounts {
		assert.NotEqual(t, "aws-iam-token", mount.Name)
	}
}

func TestCustomSpecStorageUriInjection(t *testing.T) {
	scenarios := map[string]struct {
		original                      *corev1.Pod
		expectedStorageUriEnvVariable *corev1.EnvVar
	}{
		"CustomSpecStorageUriSet": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  constants.CustomSpecStorageUriEnvVarKey,
									Value: "pvc://mypvcname/some/path/on/pvc",
								},
							},
						},
					},
				},
			},
			expectedStorageUriEnvVariable: &corev1.EnvVar{
				Name:  constants.CustomSpecStorageUriEnvVarKey,
				Value: constants.DefaultModelLocalMountPath,
			},
		},
		"CustomSpecStorageUriEmpty": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  constants.CustomSpecStorageUriEnvVarKey,
									Value: "",
								},
							},
						},
					},
				},
			},
			expectedStorageUriEnvVariable: &corev1.EnvVar{
				Name:  constants.CustomSpecStorageUriEnvVarKey,
				Value: "",
			},
		},
		"CustomSpecStorageUriNotSet": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  "TestRandom",
									Value: "val",
								},
							},
						},
					},
				},
			},
			expectedStorageUriEnvVariable: nil,
		},
	}

	for name, scenario := range scenarios {
		injector := &StorageInitializerInjector{
			credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{
				Data: map[string]string{},
			}),
			config: storageInitializerConfig,
			client: c,
		}
		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}

		var originalEnvVar *corev1.EnvVar
		for _, envVar := range scenario.original.Spec.Containers[0].Env {
			if envVar.Name == constants.CustomSpecStorageUriEnvVarKey {
				originalEnvVar = &envVar
			}
		}
		if diff, _ := kmp.SafeDiff(scenario.expectedStorageUriEnvVariable, originalEnvVar); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}
	}
}

func makePod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test",
			Namespace: "default",
			Annotations: map[string]string{
				constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: constants.InferenceServiceContainerName,
				},
			},
		},
	}
}

func TestCredentialInjection(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	scenarios := map[string]struct {
		sa       *corev1.ServiceAccount
		secret   *corev1.Secret
		original *corev1.Pod
		expected *corev1.Pod
	}{
		"Test s3 secrets injection": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default",
					Namespace: "default",
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      "s3-secret",
						Namespace: "default",
					},
				},
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "s3-secret",
					Namespace: "default",
					Annotations: map[string]string{
						s3.InferenceServiceS3SecretEndpointAnnotation: "s3.aws.com",
					},
				},
				Data: map[string][]byte{
					"awsAccessKeyID":     {},
					"awsSecretAccessKey": {},
				},
			},
			original: makePod(),
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "default",
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:                     "storage-initializer",
							Image:                    constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:                     []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
							Env: []corev1.EnvVar{
								{
									Name: s3.AWSAccessKeyId,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsAccessKeyID",
										},
									},
								},
								{
									Name: s3.AWSSecretAccessKey,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsSecretAccessKey",
										},
									},
								},
								{
									Name:  s3.S3Endpoint,
									Value: "s3.aws.com",
								},
								{
									Name:  s3.AWSEndpointUrl,
									Value: "https://s3.aws.com",
								},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"Test GCS secrets injection": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default",
					Namespace: "default",
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      "user-gcp-sa",
						Namespace: "default",
					},
				},
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "user-gcp-sa",
					Namespace: "default",
				},
				Data: map[string][]byte{
					"gcloud-application-credentials.json": {},
				},
			},
			original: makePod(),
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:                     "storage-initializer",
							Image:                    constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:                     []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
								{
									Name:      gcs.GCSCredentialVolumeName,
									ReadOnly:  true,
									MountPath: gcs.GCSCredentialVolumeMountPath,
								},
							},
							Env: []corev1.EnvVar{
								{
									Name:  gcs.GCSCredentialEnvKey,
									Value: gcs.GCSCredentialVolumeMountPath + "gcloud-application-credentials.json",
								},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
						{
							Name: gcs.GCSCredentialVolumeName,
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{ //nolint:gosec // G101: fake test credential
									SecretName: "user-gcp-sa",
								},
							},
						},
					},
				},
			},
		},
		"TestStorageSpecSecretInjection": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{ // Service account not used
					Name:      "default",
					Namespace: "default",
				},
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "storage-config",
					Namespace: "default",
				},
				StringData: map[string]string{
					"my-storage": `{"type": "s3", "bucket": "my-bucket", "region": "na"}`,
				},
			},
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "default",
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "<scheme-placeholder>://foo/bar",
						constants.StorageSpecAnnotationKey:                         "true",
						constants.StorageSpecParamAnnotationKey:                    `{"some-param": "some-val"}`,
						constants.StorageSpecKeyAnnotationKey:                      "my-storage",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "<scheme-placeholder>://foo/bar",
						constants.StorageSpecAnnotationKey:                         "true",
						constants.StorageSpecParamAnnotationKey:                    `{"some-param":"some-val"}`,
						constants.StorageSpecKeyAnnotationKey:                      "my-storage",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"s3://my-bucket/foo/bar", constants.DefaultModelLocalMountPath},
							Env: []corev1.EnvVar{
								{
									Name: credentials.StorageConfigEnvKey,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{Name: "storage-config"},
											Key:                  "my-storage",
										},
									},
								},
								{
									Name:  credentials.StorageOverrideConfigEnvKey,
									Value: `{"some-param":"some-val"}`,
								},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"TestStorageSpecDefaultSecretInjection": {
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{ // Service account not used
					Name:      "default",
					Namespace: "default",
				},
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "storage-config",
					Namespace: "default",
				},
				StringData: map[string]string{
					credentials.DefaultStorageSecretKey: `{"type": "s3", "bucket": "my-bucket", "region": "na"}`,
				},
			},
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "default",
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "<scheme-placeholder>://foo/bar",
						constants.StorageSpecAnnotationKey:                         "true",
						constants.StorageSpecParamAnnotationKey:                    `{"some-param": "some-val"}`,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "<scheme-placeholder>://foo/bar",
						constants.StorageSpecAnnotationKey:                         "true",
						constants.StorageSpecParamAnnotationKey:                    `{"some-param":"some-val"}`,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"s3://my-bucket/foo/bar", constants.DefaultModelLocalMountPath},
							Env: []corev1.EnvVar{
								{
									Name: credentials.StorageConfigEnvKey,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{Name: "storage-config"},
											Key:                  credentials.DefaultStorageSecretKey,
										},
									},
								},
								{
									Name:  credentials.StorageOverrideConfigEnvKey,
									Value: `{"some-param":"some-val"}`,
								},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
	}

	configMap := &corev1.ConfigMap{
		Data: map[string]string{ //nolint:gosec // G101: fake test credential
			"credentials": `{
				"gcs" : {"gcsCredentialFileName": "gcloud-application-credentials.json"},
				"s3" : {
					"s3AccessKeyIDName": "awsAccessKeyID",
					"s3SecretAccessKeyName": "awsSecretAccessKey"
				}
			}`,
		},
	}

	builder := credentials.NewCredentialBuilder(c, clientset, configMap)
	for name, scenario := range scenarios {
		g.Expect(c.Create(t.Context(), scenario.sa)).NotTo(gomega.HaveOccurred())
		g.Expect(c.Create(t.Context(), scenario.secret)).NotTo(gomega.HaveOccurred())

		injector := &StorageInitializerInjector{
			credentialBuilder: builder,
			config:            storageInitializerConfig,
			client:            c,
		}
		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected failure [%s]", name, err.Error())
		}
		if diff, _ := kmp.SafeDiff(scenario.expected.Spec, scenario.original.Spec); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}

		g.Expect(c.Delete(t.Context(), scenario.sa)).NotTo(gomega.HaveOccurred())
		g.Expect(c.Delete(t.Context(), scenario.secret)).NotTo(gomega.HaveOccurred())
	}
}

func TestStorageInitializerConfigmap(t *testing.T) {
	scenarios := map[string]struct {
		original *corev1.Pod
		expected *corev1.Pod
	}{
		"StorageInitializerConfig": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     "kserve/storage-initializer@sha256:xxx",
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
	}

	for name, scenario := range scenarios {
		injector := &StorageInitializerInjector{
			credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{
				Data: map[string]string{},
			}),
			config: &kserveTypes.StorageInitializerConfig{
				Image:                   "kserve/storage-initializer@sha256:xxx",
				CpuRequest:              StorageInitializerDefaultCPURequest,
				CpuLimit:                StorageInitializerDefaultCPULimit,
				MemoryRequest:           StorageInitializerDefaultMemoryRequest,
				MemoryLimit:             StorageInitializerDefaultMemoryLimit,
				CaBundleConfigMapName:   StorageInitializerDefaultCaBundleConfigMapName,
				CaBundleVolumeMountPath: StorageInitializerDefaultCaBundleVolumeMountPath,
			},
			client: c,
		}
		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}
		if diff, _ := kmp.SafeDiff(scenario.expected.Spec, scenario.original.Spec); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}
	}
}

func TestGetStorageInitializerConfigs(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	cases := []struct {
		name      string
		configMap *corev1.ConfigMap
		matchers  []types.GomegaMatcher
	}{
		{
			name: "Valid Storage Initializer Config",
			configMap: &corev1.ConfigMap{
				TypeMeta:   metav1.TypeMeta{},
				ObjectMeta: metav1.ObjectMeta{},
				Data: map[string]string{
					v1beta1.StorageInitializerConfigMapKeyName: `{
						"Image":        		 "gcr.io/kserve/storage-initializer:latest",
						"CpuRequest":   		 "100m",
						"CpuLimit":      		 "1",
						"MemoryRequest": 		 "200Mi",
						"MemoryLimit":   		 "1Gi",
						"CpuModelcar": 			 "100m",
						"MemoryModelcar": 		 "50Mi",
						"CaBundleConfigMapName": "",
						"CaBundleVolumeMountPath": "/etc/ssl/custom-certs"
					}`,
				},
				BinaryData: map[string][]byte{},
			},
			matchers: []types.GomegaMatcher{
				gomega.Equal(&kserveTypes.StorageInitializerConfig{
					Image:                   "gcr.io/kserve/storage-initializer:latest",
					CpuRequest:              "100m",
					CpuLimit:                "1",
					MemoryRequest:           "200Mi",
					MemoryLimit:             "1Gi",
					CpuModelcar:             "100m",
					MemoryModelcar:          "50Mi",
					CaBundleConfigMapName:   "",
					CaBundleVolumeMountPath: "/etc/ssl/custom-certs",
				}),
				gomega.BeNil(),
			},
		},
		{
			name: "Invalid Resource Value",
			configMap: &corev1.ConfigMap{
				TypeMeta:   metav1.TypeMeta{},
				ObjectMeta: metav1.ObjectMeta{},
				Data: map[string]string{
					v1beta1.StorageInitializerConfigMapKeyName: `{
						"Image":        		 "gcr.io/kserve/storage-initializer:latest",
						"CpuRequest":   		 "100m",
						"CpuLimit":      		 "1",
						"MemoryRequest": 		 "200MC",
						"MemoryLimit":   		 "1Gi",
						"CpuModelcar": 			 "100m",
						"MemoryModelcar": 		 "50Mi",
						"CaBundleConfigMapName":      "",
						"CaBundleVolumeMountPath": "/etc/ssl/custom-certs"
					}`,
				},
				BinaryData: map[string][]byte{},
			},
			matchers: []types.GomegaMatcher{
				gomega.Equal(&kserveTypes.StorageInitializerConfig{
					Image:                   "gcr.io/kserve/storage-initializer:latest",
					CpuRequest:              "100m",
					CpuLimit:                "1",
					MemoryRequest:           "200MC",
					MemoryLimit:             "1Gi",
					CpuModelcar:             "100m",
					MemoryModelcar:          "50Mi",
					CaBundleConfigMapName:   "",
					CaBundleVolumeMountPath: "/etc/ssl/custom-certs",
				}),
				gomega.HaveOccurred(),
			},
		},
		{
			name: "Empty Modelcar Fields Should Not Cause Validation Error",
			configMap: &corev1.ConfigMap{
				TypeMeta:   metav1.TypeMeta{},
				ObjectMeta: metav1.ObjectMeta{},
				Data: map[string]string{
					v1beta1.StorageInitializerConfigMapKeyName: `{
						"Image":                   "gcr.io/kserve/storage-initializer:latest",
						"CpuRequest":              "100m",
						"CpuLimit":                "1",
						"MemoryRequest":           "200Mi",
						"MemoryLimit":             "1Gi",
						"CpuModelcar":             "",
						"MemoryModelcar":          "",
						"CaBundleConfigMapName":   "",
						"CaBundleVolumeMountPath": "/etc/ssl/custom-certs"
					}`,
				},
				BinaryData: map[string][]byte{},
			},
			matchers: []types.GomegaMatcher{
				gomega.Equal(&kserveTypes.StorageInitializerConfig{
					Image:                   "gcr.io/kserve/storage-initializer:latest",
					CpuRequest:              "100m",
					CpuLimit:                "1",
					MemoryRequest:           "200Mi",
					MemoryLimit:             "1Gi",
					CpuModelcar:             "",
					MemoryModelcar:          "",
					CaBundleConfigMapName:   "",
					CaBundleVolumeMountPath: "/etc/ssl/custom-certs",
				}),
				gomega.BeNil(),
			},
		},
		{
			name: "Missing Modelcar Fields Should Not Cause Validation Error",
			configMap: &corev1.ConfigMap{
				TypeMeta:   metav1.TypeMeta{},
				ObjectMeta: metav1.ObjectMeta{},
				Data: map[string]string{
					v1beta1.StorageInitializerConfigMapKeyName: `{
						"Image":                   "gcr.io/kserve/storage-initializer:latest",
						"CpuRequest":              "100m",
						"CpuLimit":                "1",
						"MemoryRequest":           "200Mi",
						"MemoryLimit":             "1Gi",
						"CaBundleConfigMapName":   "",
						"CaBundleVolumeMountPath": "/etc/ssl/custom-certs"
					}`,
				},
				BinaryData: map[string][]byte{},
			},
			matchers: []types.GomegaMatcher{
				gomega.Equal(&kserveTypes.StorageInitializerConfig{
					Image:                   "gcr.io/kserve/storage-initializer:latest",
					CpuRequest:              "100m",
					CpuLimit:                "1",
					MemoryRequest:           "200Mi",
					MemoryLimit:             "1Gi",
					CpuModelcar:             "",
					MemoryModelcar:          "",
					CaBundleConfigMapName:   "",
					CaBundleVolumeMountPath: "/etc/ssl/custom-certs",
				}),
				gomega.BeNil(),
			},
		},
		{
			name: "Invalid Non-Empty Modelcar Fields Should Cause Validation Error",
			configMap: &corev1.ConfigMap{
				TypeMeta:   metav1.TypeMeta{},
				ObjectMeta: metav1.ObjectMeta{},
				Data: map[string]string{
					v1beta1.StorageInitializerConfigMapKeyName: `{
						"Image":                   "gcr.io/kserve/storage-initializer:latest",
						"CpuRequest":              "100m",
						"CpuLimit":                "1",
						"MemoryRequest":           "200Mi",
						"MemoryLimit":             "1Gi",
						"CpuModelcar":             "invalid",
						"MemoryModelcar":          "50Mi",
						"CaBundleConfigMapName":   "",
						"CaBundleVolumeMountPath": "/etc/ssl/custom-certs"
					}`,
				},
				BinaryData: map[string][]byte{},
			},
			matchers: []types.GomegaMatcher{
				gomega.Equal(&kserveTypes.StorageInitializerConfig{
					Image:                   "gcr.io/kserve/storage-initializer:latest",
					CpuRequest:              "100m",
					CpuLimit:                "1",
					MemoryRequest:           "200Mi",
					MemoryLimit:             "1Gi",
					CpuModelcar:             "invalid",
					MemoryModelcar:          "50Mi",
					CaBundleConfigMapName:   "",
					CaBundleVolumeMountPath: "/etc/ssl/custom-certs",
				}),
				gomega.HaveOccurred(),
			},
		},
	}

	for _, tc := range cases {
		loggerConfigs, err := v1beta1.GetStorageInitializerConfigs(tc.configMap)
		g.Expect(err).Should(tc.matchers[1])
		g.Expect(loggerConfigs).Should(tc.matchers[0])
	}
}

func TestParsePvcURI(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	cases := []struct {
		name     string
		uri      string
		matchers []types.GomegaMatcher
	}{
		{
			name: "Valid PVC URI",
			uri:  "pvc://test/model/model1",
			matchers: []types.GomegaMatcher{
				gomega.Equal("test"),
				gomega.Equal("model/model1"),
				gomega.BeNil(),
			},
		},
		{
			name: "Valid PVC URI with Shortest Path",
			uri:  "pvc://test",
			matchers: []types.GomegaMatcher{
				gomega.Equal("test"),
				gomega.Equal(""),
				gomega.BeNil(),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pvcName, pvcPath, err := utils.ParsePvcURI(tc.uri)
			g.Expect(pvcName).Should(tc.matchers[0])
			g.Expect(pvcPath).Should(tc.matchers[1])
			g.Expect(err).Should(tc.matchers[2])
		})
	}
}

func TestCaBundleConfigMapVolumeMountInStorageInitializer(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	configMap := &corev1.ConfigMap{
		Data: map[string]string{ //nolint:gosec // G101: fake test credential
			"credentials": `{
				"gcs" : {"gcsCredentialFileName": "gcloud-application-credentials.json"},
				"s3" : {
					"s3AccessKeyIDName": "awsAccessKeyID",
					"s3SecretAccessKeyName": "awsSecretAccessKey"
				}
			}`,
		},
	}
	scenarios := map[string]struct {
		storageConfig *kserveTypes.StorageInitializerConfig
		secret        *corev1.Secret
		sa            *corev1.ServiceAccount
		original      *corev1.Pod
		expected      *corev1.Pod
	}{
		"DoNotMountWithCaBundleConfigMapVolumeWhenCaBundleConfigMapNameNotSet": {
			storageConfig: storageInitializerConfig,
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "s3-secret",
					Namespace: "default",
				},
				Data: map[string][]byte{
					"awsAccessKeyID":     {},
					"awsSecretAccessKey": {},
				},
			},
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default",
					Namespace: "default",
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      "s3-secret",
						Namespace: "default",
					},
				},
			},
			original: makePod(),
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Env: []corev1.EnvVar{
								{
									Name: s3.AWSAccessKeyId,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsAccessKeyID",
										},
									},
								},
								{
									Name: s3.AWSSecretAccessKey,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsSecretAccessKey",
										},
									},
								},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"MountsCaBundleConfigMapVolumeWhenCaBundleConfigMapNameSet": {
			storageConfig: &kserveTypes.StorageInitializerConfig{
				Image:                 "kserve/storage-initializer:latest",
				CpuRequest:            "100m",
				CpuLimit:              "1",
				MemoryRequest:         "200Mi",
				MemoryLimit:           "1Gi",
				CaBundleConfigMapName: "custom-certs", // enable CA bundle config volume mount
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "s3-secret",
					Namespace: "default",
				},
				Data: map[string][]byte{
					"awsAccessKeyID":     {},
					"awsSecretAccessKey": {},
				},
			},
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default",
					Namespace: "default",
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      "s3-secret",
						Namespace: "default",
					},
				},
			},
			original: makePod(),
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Env: []corev1.EnvVar{
								{
									Name: s3.AWSAccessKeyId,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsAccessKeyID",
										},
									},
								},
								{
									Name: s3.AWSSecretAccessKey,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsSecretAccessKey",
										},
									},
								},
								{Name: "CA_BUNDLE_CONFIGMAP_NAME", Value: constants.DefaultGlobalCaBundleConfigMapName},
								{Name: "CA_BUNDLE_VOLUME_MOUNT_POINT", Value: "/etc/ssl/custom-certs"},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
								{
									Name:      CaBundleVolumeName,
									MountPath: constants.DefaultCaBundleVolumeMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
						{
							Name: CaBundleVolumeName,
							VolumeSource: corev1.VolumeSource{
								ConfigMap: &corev1.ConfigMapVolumeSource{
									LocalObjectReference: corev1.LocalObjectReference{
										Name: constants.DefaultGlobalCaBundleConfigMapName,
									},
								},
							},
						},
					},
				},
			},
		},
		"MountsCaBundleConfigMapVolumeByAnnotation": {
			storageConfig: &kserveTypes.StorageInitializerConfig{
				Image:         "kserve/storage-initializer:latest",
				CpuRequest:    "100m",
				CpuLimit:      "1",
				MemoryRequest: "200Mi",
				MemoryLimit:   "1Gi",
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "s3-secret",
					Namespace: "default",
					Annotations: map[string]string{
						s3.InferenceServiceS3CABundleConfigMapAnnotation: "cabundle-annotation",
					},
				},
				Data: map[string][]byte{
					"awsAccessKeyID":     {},
					"awsSecretAccessKey": {},
				},
			},
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default",
					Namespace: "default",
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      "s3-secret",
						Namespace: "default",
					},
				},
			},
			original: makePod(),
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Env: []corev1.EnvVar{
								{
									Name: s3.AWSAccessKeyId,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsAccessKeyID",
										},
									},
								},
								{
									Name: s3.AWSSecretAccessKey,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsSecretAccessKey",
										},
									},
								},
								{Name: "AWS_CA_BUNDLE_CONFIGMAP", Value: "cabundle-annotation"},
								{Name: "CA_BUNDLE_CONFIGMAP_NAME", Value: "cabundle-annotation"},
								{Name: "CA_BUNDLE_VOLUME_MOUNT_POINT", Value: "/etc/ssl/custom-certs"},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
								{
									Name:      CaBundleVolumeName,
									MountPath: constants.DefaultCaBundleVolumeMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
						{
							Name: CaBundleVolumeName,
							VolumeSource: corev1.VolumeSource{
								ConfigMap: &corev1.ConfigMapVolumeSource{
									LocalObjectReference: corev1.LocalObjectReference{
										Name: "cabundle-annotation",
									},
								},
							},
						},
					},
				},
			},
		},
		"MountsCaBundleConfigMapVolumeByAnnotationInstreadOfConfigMap": {
			storageConfig: &kserveTypes.StorageInitializerConfig{
				Image:                 "kserve/storage-initializer:latest",
				CpuRequest:            "100m",
				CpuLimit:              "1",
				MemoryRequest:         "200Mi",
				MemoryLimit:           "1Gi",
				CaBundleConfigMapName: "custom-certs", // enable CA bundle configmap volume mount
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "s3-secret",
					Namespace: "default",
					Annotations: map[string]string{
						s3.InferenceServiceS3CABundleConfigMapAnnotation: "cabundle-annotation",
					},
				},
				Data: map[string][]byte{
					"awsAccessKeyID":     {},
					"awsSecretAccessKey": {},
				},
			},
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default",
					Namespace: "default",
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      "s3-secret",
						Namespace: "default",
					},
				},
			},
			original: makePod(),
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Env: []corev1.EnvVar{
								{
									Name: s3.AWSAccessKeyId,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsAccessKeyID",
										},
									},
								},
								{
									Name: s3.AWSSecretAccessKey,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsSecretAccessKey",
										},
									},
								},
								{Name: "AWS_CA_BUNDLE_CONFIGMAP", Value: "cabundle-annotation"},
								{Name: "CA_BUNDLE_CONFIGMAP_NAME", Value: "cabundle-annotation"},
								{Name: "CA_BUNDLE_VOLUME_MOUNT_POINT", Value: "/etc/ssl/custom-certs"},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
								{
									Name:      CaBundleVolumeName,
									MountPath: constants.DefaultCaBundleVolumeMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
						{
							Name: CaBundleVolumeName,
							VolumeSource: corev1.VolumeSource{
								ConfigMap: &corev1.ConfigMapVolumeSource{
									LocalObjectReference: corev1.LocalObjectReference{
										Name: "cabundle-annotation",
									},
								},
							},
						},
					},
				},
			},
		},
		"DoNotSetMountsCaBundleConfigMapVolumePathByAnnotationIfCaBundleConfigMapNameDidNotSet": {
			storageConfig: storageInitializerConfig,
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "s3-secret",
					Namespace: "default",
					Annotations: map[string]string{
						s3.InferenceServiceS3CABundleAnnotation: "/path/to/ca.crt",
					},
				},
				Data: map[string][]byte{
					"awsAccessKeyID":     {},
					"awsSecretAccessKey": {},
				},
			},
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default",
					Namespace: "default",
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      "s3-secret",
						Namespace: "default",
					},
				},
			},
			original: makePod(),
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Env: []corev1.EnvVar{
								{
									Name: s3.AWSAccessKeyId,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsAccessKeyID",
										},
									},
								},
								{
									Name: s3.AWSSecretAccessKey,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsSecretAccessKey",
										},
									},
								},
								{Name: "AWS_CA_BUNDLE", Value: "/path/to/ca.crt"},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"SetMountsCaBundleConfigMapVolumePathByAnnotationInstreadOfConfigMap": {
			storageConfig: &kserveTypes.StorageInitializerConfig{
				Image:                   "kserve/storage-initializer:latest",
				CpuRequest:              "100m",
				CpuLimit:                "1",
				MemoryRequest:           "200Mi",
				MemoryLimit:             "1Gi",
				CaBundleConfigMapName:   "custom-certs", // enable CA bundle configmap volume mount
				CaBundleVolumeMountPath: "/path/to",     // set CA bundle configmap volume mount path
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "s3-secret",
					Namespace: "default",
					Annotations: map[string]string{
						s3.InferenceServiceS3CABundleAnnotation: "/annotation/path/to/annotation-ca.crt",
					},
				},
				Data: map[string][]byte{
					"awsAccessKeyID":     {},
					"awsSecretAccessKey": {},
				},
			},
			sa: &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default",
					Namespace: "default",
				},
				Secrets: []corev1.ObjectReference{
					{
						Name:      "s3-secret",
						Namespace: "default",
					},
				},
			},
			original: makePod(),
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Env: []corev1.EnvVar{
								{
									Name: s3.AWSAccessKeyId,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsAccessKeyID",
										},
									},
								},
								{
									Name: s3.AWSSecretAccessKey,
									ValueFrom: &corev1.EnvVarSource{
										SecretKeyRef: &corev1.SecretKeySelector{
											LocalObjectReference: corev1.LocalObjectReference{
												Name: "s3-secret",
											},
											Key: "awsSecretAccessKey",
										},
									},
								},
								{Name: "AWS_CA_BUNDLE", Value: "/annotation/path/to/annotation-ca.crt"},
								{Name: "CA_BUNDLE_CONFIGMAP_NAME", Value: constants.DefaultGlobalCaBundleConfigMapName},
								{Name: "CA_BUNDLE_VOLUME_MOUNT_POINT", Value: "/annotation/path/to"},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
								{
									Name:      CaBundleVolumeName,
									MountPath: "/annotation/path/to",
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
						{
							Name: CaBundleVolumeName,
							VolumeSource: corev1.VolumeSource{
								ConfigMap: &corev1.ConfigMapVolumeSource{
									LocalObjectReference: corev1.LocalObjectReference{
										Name: constants.DefaultGlobalCaBundleConfigMapName,
									},
								},
							},
						},
					},
				},
			},
		},
	}

	builder := credentials.NewCredentialBuilder(c, clientset, configMap)
	for name, scenario := range scenarios {
		g.Expect(c.Create(t.Context(), scenario.sa)).NotTo(gomega.HaveOccurred())
		g.Expect(c.Create(t.Context(), scenario.secret)).NotTo(gomega.HaveOccurred())

		injector := &StorageInitializerInjector{
			credentialBuilder: builder,
			config:            scenario.storageConfig,
			client:            c,
		}
		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected failure [%s]", name, err.Error())
		}
		if diff, _ := kmp.SafeDiff(scenario.expected.Spec, scenario.original.Spec); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}

		g.Expect(c.Delete(t.Context(), scenario.secret)).NotTo(gomega.HaveOccurred())
		g.Expect(c.Delete(t.Context(), scenario.sa)).NotTo(gomega.HaveOccurred())
	}
}

func TestDirectVolumeMountForPvc(t *testing.T) {
	scenarios := map[string]struct {
		original *corev1.Pod
		expected *corev1.Pod
	}{
		"StorageInitializerNotInjectedAndMountsPvcViaVolumeMount": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "some/path/on/pvc",
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-pvc-source",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: "mypvcname",
									ReadOnly:  false,
								},
							},
						},
					},
				},
			},
		},
		"StorageInitializerNotInjectedAndMountsPvcViaVolumeMountShortestPath": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "", // volume's root
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-pvc-source",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: "mypvcname",
									ReadOnly:  false,
								},
							},
						},
					},
				},
			},
		},
		"StorageInitializerNotInjectedAndMountsPvcViaVolumeMountReadOnlyFalse": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
						constants.StorageReadonlyAnnotationKey:                     "false",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "some/path/on/pvc",
									ReadOnly:  false,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-pvc-source",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: "mypvcname",
									ReadOnly:  false,
								},
							},
						},
					},
				},
			},
		},
		"StorageInitializerNotInjectedAndMountsPvcViaVolumeMountReadOnlyTrue": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
						constants.StorageReadonlyAnnotationKey:                     "true",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "some/path/on/pvc",
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-pvc-source",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: "mypvcname",
									ReadOnly:  false,
								},
							},
						},
					},
				},
			},
		},
	}

	for name, scenario := range scenarios {
		injector := &StorageInitializerInjector{
			credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{
				Data: map[string]string{},
			}),
			config: &kserveTypes.StorageInitializerConfig{},
			client: c,
		}
		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}
		if diff, _ := kmp.SafeDiff(scenario.expected.Spec, scenario.original.Spec); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}
	}
}

func TestTransformerCollocation(t *testing.T) {
	scenarios := map[string]struct {
		storageConfig *kserveTypes.StorageInitializerConfig
		original      *corev1.Pod
		expected      *corev1.Pod
	}{
		"Transformer collocation with pvc": {
			storageConfig: storageInitializerConfig,
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  constants.CustomSpecStorageUriEnvVarKey,
									Value: "pvc://mypvcname/some/path/on/pvc",
								},
							},
						},
						{
							Name:  constants.TransformerContainerName,
							Image: "test/image:latest",
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  constants.CustomSpecStorageUriEnvVarKey,
									Value: constants.DefaultModelLocalMountPath,
								},
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "some/path/on/pvc",
									ReadOnly:  true,
								},
							},
						},
						{
							Name:  constants.TransformerContainerName,
							Image: "test/image:latest",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "some/path/on/pvc",
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-pvc-source",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: "mypvcname",
									ReadOnly:  false,
								},
							},
						},
					},
				},
			},
		},
		"Transformer collocation with pvc direct mount": {
			storageConfig: &kserveTypes.StorageInitializerConfig{},
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  constants.CustomSpecStorageUriEnvVarKey,
									Value: "pvc://mypvcname/some/path/on/pvc",
								},
							},
						},
						{
							Name:  constants.TransformerContainerName,
							Image: "test/image:latest",
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  constants.CustomSpecStorageUriEnvVarKey,
									Value: constants.DefaultModelLocalMountPath,
								},
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "some/path/on/pvc",
									ReadOnly:  true,
								},
							},
						},
						{
							Name:  constants.TransformerContainerName,
							Image: "test/image:latest",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "some/path/on/pvc",
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-pvc-source",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: "mypvcname",
									ReadOnly:  false,
								},
							},
						},
					},
				},
			},
		},
		"No collocation": {
			storageConfig: storageInitializerConfig,
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "pvc://mypvcname/some/path/on/pvc",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  constants.CustomSpecStorageUriEnvVarKey,
									Value: "pvc://mypvcname/some/path/on/pvc",
								},
							},
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							Env: []corev1.EnvVar{
								{
									Name:  constants.CustomSpecStorageUriEnvVarKey,
									Value: constants.DefaultModelLocalMountPath,
								},
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-pvc-source",
									MountPath: "/mnt/models",
									SubPath:   "some/path/on/pvc",
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-pvc-source",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: "mypvcname",
									ReadOnly:  false,
								},
							},
						},
					},
				},
			},
		},
	}

	for name, scenario := range scenarios {
		injector := &StorageInitializerInjector{
			credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{
				Data: map[string]string{},
			}),
			config: scenario.storageConfig,
			client: c,
		}
		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}
		if diff, _ := kmp.SafeDiff(scenario.expected.Spec, scenario.original.Spec); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}
	}
}

func TestGetStorageContainerSpec(t *testing.T) {
	g := gomega.NewWithT(t)
	customSpec := v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "custom",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Image: "kserve/custom:latest",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("200Mi"),
					},
				},
				SecurityContext: &corev1.SecurityContext{
					RunAsNonRoot: ptr.Bool(true),
				},
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{{Prefix: "custom://"}},
		},
	}
	s3AzureSpec := v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "s3-azure",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Image: "kserve/storage-initializer:latest",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("200Mi"),
					},
				},
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{{Prefix: "s3://"}, {Regex: "https://(.+?).blob.core.windows.net/(.+)"}},
		},
	}

	if err := c.Create(t.Context(), &s3AzureSpec); err != nil {
		t.Fatalf("unable to create cluster storage container: %v", err)
	}
	if err := c.Create(t.Context(), &customSpec); err != nil {
		t.Fatalf("unable to create cluster storage container: %v", err)
	}
	defer func() {
		if err := c.Delete(t.Context(), &s3AzureSpec); err != nil {
			t.Errorf("unable to delete cluster storage container: %v", err)
		}
		if err := c.Delete(t.Context(), &customSpec); err != nil {
			t.Errorf("unable to delete cluster storage container: %v", err)
		}
	}()
	scenarios := map[string]struct {
		storageUri   string
		expectedSpec *corev1.Container
	}{
		"s3": {
			storageUri:   "s3://foo",
			expectedSpec: &s3AzureSpec.Spec.Container,
		},
		"custom": {
			storageUri:   "custom://foo",
			expectedSpec: &customSpec.Spec.Container,
		},
		"nonExistent": {
			storageUri:   "abc://",
			expectedSpec: nil,
		},
	}
	for name, scenario := range scenarios {
		var container *corev1.Container
		var err error

		if container, err = GetContainerSpecForStorageUri(t.Context(), scenario.storageUri, c); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}
		g.Expect(container).To(gomega.Equal(scenario.expectedSpec))
	}
}

func TestExplicitStorageContainerName(t *testing.T) {
	// Create two CSCs that both match "hf://" - "default" and "hf-custom"
	// Without explicit selection, "default" wins alphabetically (the bug in #5299)
	defaultCSC := &v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "default",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Name:  "storage-initializer",
				Image: "kserve/storage-initializer:latest",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("100Mi"),
						corev1.ResourceCPU:    resource.MustParse("100m"),
					},
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("1Gi"),
						corev1.ResourceCPU:    resource.MustParse("1"),
					},
				},
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{
				{Prefix: "gs://"},
				{Prefix: "s3://"},
				{Prefix: "hf://"},
			},
		},
	}
	hfCustomCSC := &v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "hf-custom",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Name:  "storage-initializer",
				Image: "kserve/hf-custom:latest",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
				},
				Env: []corev1.EnvVar{
					{Name: "HF_TOKEN", Value: "test-token"},
				},
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{
				{Prefix: "hf://"},
			},
		},
	}
	disabledCSC := &v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "disabled-csc",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Name:  "storage-initializer",
				Image: "kserve/disabled:latest",
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{
				{Prefix: "hf://"},
			},
		},
		Disabled: ptr.Bool(true),
	}
	s3OnlyCSC := &v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "s3-only",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Name:  "storage-initializer",
				Image: "kserve/s3-only:latest",
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{
				{Prefix: "s3://"},
			},
		},
	}
	downloadJobCSC := &v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "download-job",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Name:  "storage-initializer",
				Image: "kserve/download-job:latest",
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{
				{Prefix: "hf://"},
			},
			WorkloadType: v1alpha1.LocalModelDownloadJob,
		},
	}

	require.NoError(t, c.Create(t.Context(), defaultCSC))
	require.NoError(t, c.Create(t.Context(), hfCustomCSC))
	require.NoError(t, c.Create(t.Context(), disabledCSC))
	require.NoError(t, c.Create(t.Context(), s3OnlyCSC))
	require.NoError(t, c.Create(t.Context(), downloadJobCSC))
	defer func() {
		_ = c.Delete(t.Context(), defaultCSC)
		_ = c.Delete(t.Context(), hfCustomCSC)
		_ = c.Delete(t.Context(), disabledCSC)
		_ = c.Delete(t.Context(), s3OnlyCSC)
		_ = c.Delete(t.Context(), downloadJobCSC)
	}()

	t.Run("auto-match returns first alphabetical CSC when name not specified", func(t *testing.T) {
		spec, err := GetStorageContainerSpec(t.Context(), "hf://my-model", nil, c)
		require.NoError(t, err)
		require.NotNil(t, spec)
		// "default" sorts before "hf-custom", so auto-match returns default
		assert.Equal(t, "kserve/storage-initializer:latest", spec.Container.Image)
	})

	t.Run("explicit name returns the correct CSC", func(t *testing.T) {
		name := "hf-custom"
		spec, err := GetStorageContainerSpec(t.Context(), "hf://my-model", &name, c)
		require.NoError(t, err)
		require.NotNil(t, spec)
		assert.Equal(t, "kserve/hf-custom:latest", spec.Container.Image)
		assert.Equal(t, resource.MustParse("2Gi"), spec.Container.Resources.Requests[corev1.ResourceMemory])
	})

	t.Run("explicit name for non-existent CSC returns error", func(t *testing.T) {
		name := "does-not-exist"
		spec, err := GetStorageContainerSpec(t.Context(), "hf://my-model", &name, c)
		assert.Error(t, err)
		assert.Nil(t, spec)
		assert.Contains(t, err.Error(), "not found")
	})

	t.Run("explicit name for disabled CSC returns error", func(t *testing.T) {
		name := "disabled-csc"
		spec, err := GetStorageContainerSpec(t.Context(), "hf://my-model", &name, c)
		assert.Error(t, err)
		assert.Nil(t, spec)
		assert.Contains(t, err.Error(), "disabled")
	})

	t.Run("explicit name for CSC that does not support the URI returns error", func(t *testing.T) {
		name := "s3-only"
		spec, err := GetStorageContainerSpec(t.Context(), "hf://my-model", &name, c)
		assert.Error(t, err)
		assert.Nil(t, spec)
		assert.Contains(t, err.Error(), "does not support")
	})

	t.Run("explicit name for CSC with wrong workloadType returns error", func(t *testing.T) {
		name := "download-job"
		spec, err := GetStorageContainerSpec(t.Context(), "hf://my-model", &name, c)
		assert.Error(t, err)
		assert.Nil(t, spec)
		assert.Contains(t, err.Error(), "workloadType")
	})
}

func TestStorageContainerCRDInjection(t *testing.T) {
	customSpec := v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "custom",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Image: "kserve/storage-initializer:latest",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("200Mi"),
					},
				},
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{{Prefix: "custom://"}},
		},
	}
	s3AzureSpec := v1alpha1.ClusterStorageContainer{
		ObjectMeta: metav1.ObjectMeta{
			Name: "s3-azure",
		},
		Spec: v1alpha1.StorageContainerSpec{
			Container: corev1.Container{
				Image: "kserve/storage-initializer:latest",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("500Mi"),
					},
				},
				Env: []corev1.EnvVar{
					{Name: "name", Value: "value"},
				},
			},
			SupportedUriFormats: []v1alpha1.SupportedUriFormat{{Prefix: "s3://"}, {Regex: "https://(.+?).blob.core.windows.net/(.+)"}},
		},
	}
	if err := c.Create(t.Context(), &s3AzureSpec); err != nil {
		t.Fatalf("unable to create cluster storage container: %v", err)
	}
	if err := c.Create(t.Context(), &customSpec); err != nil {
		t.Fatalf("unable to create cluster storage container: %v", err)
	}
	defer func() {
		if err := c.Delete(t.Context(), &s3AzureSpec); err != nil {
			t.Errorf("unable to delete cluster storage container: %v", err)
		}
		if err := c.Delete(t.Context(), &customSpec); err != nil {
			t.Errorf("unable to delete cluster storage container: %v", err)
		}
	}()

	scenarios := map[string]struct {
		original *corev1.Pod
		expected *corev1.Pod
	}{
		"s3": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "s3://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "s3://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:  "storage-initializer",
							Image: constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:  []string{"s3://foo", constants.DefaultModelLocalMountPath},
							Resources: corev1.ResourceRequirements{
								Limits: map[corev1.ResourceName]resource.Quantity{
									corev1.ResourceCPU:    resource.MustParse(StorageInitializerDefaultCPULimit),
									corev1.ResourceMemory: resource.MustParse("500Mi"), // From CRD
								},
								Requests: map[corev1.ResourceName]resource.Quantity{
									corev1.ResourceCPU:    resource.MustParse(StorageInitializerDefaultCPURequest),
									corev1.ResourceMemory: resource.MustParse(StorageInitializerDefaultMemoryRequest),
								},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
							Env: []corev1.EnvVar{
								{Name: "name", Value: "value"},
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"Default config if storage uri not matched in CRs": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "https://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "https://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"https://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement, // from configMap instead of the CR
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
	}
	for name, scenario := range scenarios {
		injector := &StorageInitializerInjector{
			credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{
				Data: map[string]string{},
			}),
			config: storageInitializerConfig,
			client: c,
		}

		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}
		if diff, _ := kmp.SafeDiff(scenario.expected.Spec, scenario.original.Spec); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}
	}
}

func TestAddOrReplaceEnv(t *testing.T) {
	tests := []struct {
		name       string
		container  *corev1.Container
		envKey     string
		envValue   string
		wantEnvLen int
		wantValue  string
	}{
		{
			name:       "nil env array",
			container:  &corev1.Container{},
			envKey:     "TEST_KEY",
			envValue:   "test_value",
			wantEnvLen: 1,
			wantValue:  "test_value",
		},
		{
			name: "env array without key",
			container: &corev1.Container{
				Env: []corev1.EnvVar{
					{Name: "EXISTING_KEY", Value: "existing_value"},
				},
			},
			envKey:     "TEST_KEY",
			envValue:   "test_value",
			wantEnvLen: 2,
			wantValue:  "test_value",
		},
		{
			name: "env array with existing key",
			container: &corev1.Container{
				Env: []corev1.EnvVar{
					{Name: "TEST_KEY", Value: "old_value"},
				},
			},
			envKey:     "TEST_KEY",
			envValue:   "new_value",
			wantEnvLen: 1,
			wantValue:  "new_value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			utils.AddOrReplaceEnv(tt.container, tt.envKey, tt.envValue)

			if len(tt.container.Env) != tt.wantEnvLen {
				t.Errorf("Expected env length %d, but got %d", tt.wantEnvLen, len(tt.container.Env))
			}

			for _, envVar := range tt.container.Env {
				if envVar.Name == tt.envKey && envVar.Value != tt.wantValue {
					t.Errorf("Expected value for %s to be %s, but got %s", tt.envKey, tt.wantValue, envVar.Value)
				}
			}
		})
	}
}

func TestInjectModelcar(t *testing.T) {
	// Test when annotation key is not set
	{
		pod := &corev1.Pod{}
		mi := &StorageInitializerInjector{}
		err := mi.InjectModelcar(pod)
		if err != nil {
			t.Errorf("Expected nil error but got %v", err)
		}
		if len(pod.Spec.Containers) != 0 {
			t.Errorf("Expected no containers but got %d", len(pod.Spec.Containers))
		}
	}

	// Test when srcURI does not start with OciURIPrefix
	{
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					constants.StorageInitializerSourceUriInternalAnnotationKey: "s3://bla/blub",
				},
			},
		}
		mi := &StorageInitializerInjector{}
		err := mi.InjectModelcar(pod)
		if err != nil {
			t.Errorf("Expected nil error but got %v", err)
		}
		if len(pod.Spec.Containers) != 0 {
			t.Errorf("Expected no containers but got %d", len(pod.Spec.Containers))
		}
	}

	// Test when srcURI starts with OciURIPrefix
	{
		pod := createTestPodForModelcar()
		mi := &StorageInitializerInjector{
			config: &kserveTypes.StorageInitializerConfig{},
		}
		err := mi.InjectModelcar(pod)
		if err != nil {
			t.Errorf("Expected nil error but got %v", err)
		}

		// Check that an emptyDir volume has been attached
		if len(pod.Spec.Volumes) != 1 || pod.Spec.Volumes[0].Name != constants.StorageInitializerVolumeName {
			t.Errorf("Expected one volume with name %s, but got %v", constants.StorageInitializerVolumeName, pod.Spec.Volumes)
		}

		// Check that a sidecar container has been injected
		if len(pod.Spec.Containers) != 2 {
			t.Errorf("Expected two containers but got %d", len(pod.Spec.Containers))
		}

		// Check that an init container has been injected, and it is the model container
		switch {
		case len(pod.Spec.InitContainers) != 1:
			t.Errorf("Expected one init container but got %d", len(pod.Spec.InitContainers))
		case pod.Spec.InitContainers[0].Name != constants.ModelcarInitContainerName:
			t.Errorf("Expected the init container to be the model but got %s", pod.Spec.InitContainers[0].Name)
		default:
			// Check that resources are correctly set.
			if _, ok := pod.Spec.InitContainers[0].Resources.Limits[corev1.ResourceCPU]; !ok {
				t.Error("The model container does not have CPU limit set")
			}
			if _, ok := pod.Spec.InitContainers[0].Resources.Limits[corev1.ResourceMemory]; !ok {
				t.Error("The model container does not have Memory limit set")
			}
			if _, ok := pod.Spec.InitContainers[0].Resources.Requests[corev1.ResourceCPU]; !ok {
				t.Error("The model container does not have CPU request set")
			}
			if _, ok := pod.Spec.InitContainers[0].Resources.Requests[corev1.ResourceMemory]; !ok {
				t.Error("The model container does not have Memory request set")
			}

			// Check args
			joinedArgs := strings.Join(pod.Spec.InitContainers[0].Args, " ")
			if !strings.Contains(joinedArgs, "Prefetched") {
				t.Errorf("The model container args are not correctly setup. Got: %s", joinedArgs)
			}
		}

		// Check that the user-container has an env var set
		found := false
		if pod.Spec.Containers[0].Env != nil {
			for _, env := range pod.Spec.Containers[0].Env {
				if env.Name == constants.ModelInitModeEnvVarKey && env.Value == "async" {
					found = true
					break
				}
			}
		}
		if !found {
			t.Errorf("Expected env var %s=async but did not find it", constants.ModelInitModeEnvVarKey)
		}

		// Check volume mounts in both containers
		if len(pod.Spec.Containers[0].VolumeMounts) != 1 || len(pod.Spec.Containers[1].VolumeMounts) != 1 {
			t.Errorf("Expected one volume mount in each container but got user-container: %d, sidecar-container: %d",
				len(pod.Spec.Containers[0].VolumeMounts), len(pod.Spec.Containers[1].VolumeMounts))
		}

		// Check ShareProcessNamespace
		if pod.Spec.ShareProcessNamespace == nil || *pod.Spec.ShareProcessNamespace != true {
			t.Errorf("Expected ShareProcessNamespace to be true but got %v", pod.Spec.ShareProcessNamespace)
		}
	}
}

func createTestPodForModelcar() *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				constants.StorageInitializerSourceUriInternalAnnotationKey: constants.OciURIPrefix + "myrepo/mymodelimage",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		},
	}
	return pod
}

func createTestPodForModelcarWithTransformer() *corev1.Pod {
	pod := createTestPodForModelcar()
	pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: constants.TransformerContainerName})
	return pod
}

func TestModelcarVolumeMounts(t *testing.T) {
	t.Run("Test that volume mounts has been added (no transformer)", func(t *testing.T) {
		pod := createTestPodForModelcar()
		assert.Nil(t, utils.GetContainerWithName(&pod.Spec, constants.TransformerContainerName))
		checkVolumeMounts(t, pod, []string{constants.ModelcarContainerName, constants.InferenceServiceContainerName})
	})

	t.Run("Test that volume mounts has been added (with transformer)", func(t *testing.T) {
		pod := createTestPodForModelcarWithTransformer()
		checkVolumeMounts(t, pod, []string{constants.ModelcarContainerName, constants.InferenceServiceContainerName, constants.TransformerContainerName})
	})
}

func checkVolumeMounts(t *testing.T, pod *corev1.Pod, containerNames []string) {
	injector := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{}}
	err := injector.InjectModelcar(pod)
	require.NoError(t, err)

	for _, containerName := range containerNames {
		container := utils.GetContainerWithName(&pod.Spec, containerName)
		assert.NotNil(t, container)
		volumeMounts := container.VolumeMounts
		assert.NotEmpty(t, volumeMounts)
		assert.Len(t, volumeMounts, 1)
		assert.Equal(t, volumeMounts[0].MountPath, utils.GetParentDirectory(constants.DefaultModelLocalMountPath))
	}
}

func TestModelcarIdempotency(t *testing.T) {
	t.Run("Test that calling the modelcar injector twice results with the same input pod, the injected pod is the same", func(t *testing.T) {
		podReference := createTestPodForModelcarWithTransformer()
		pod := createTestPodForModelcarWithTransformer()

		injector := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{}}

		// Inject modelcar twice
		err := injector.InjectModelcar(pod)
		require.NoError(t, err)
		err = injector.InjectModelcar(pod)
		require.NoError(t, err)

		// Reference modelcar
		err = injector.InjectModelcar(podReference)
		require.NoError(t, err)

		// It should not make a difference if the modelcar is injected once or twice
		assert.True(t, reflect.DeepEqual(podReference, pod))
	})
}

func TestStorageInitializerInjectorWithModelcarConfig(t *testing.T) {
	t.Run("Test empty config", func(t *testing.T) {
		config := &kserveTypes.StorageInitializerConfig{}
		injector := &StorageInitializerInjector{config: config}

		pod := createTestPodForModelcar()
		err := injector.InjectModelcar(pod)
		require.NoError(t, err)

		// Assertions
		modelcarContainer := utils.GetContainerWithName(&pod.Spec, constants.ModelcarContainerName)
		assert.NotNil(t, modelcarContainer)
		assert.Equal(t, resource.MustParse(constants.CpuModelcarDefault), modelcarContainer.Resources.Limits["cpu"])
		assert.Equal(t, resource.MustParse(constants.MemoryModelcarDefault), modelcarContainer.Resources.Limits["memory"])
		assert.Equal(t, resource.MustParse(constants.CpuModelcarDefault), modelcarContainer.Resources.Requests["cpu"])
		assert.Equal(t, resource.MustParse(constants.MemoryModelcarDefault), modelcarContainer.Resources.Requests["memory"])
		assert.Nil(t, modelcarContainer.SecurityContext)
	})

	t.Run("Test uidModelcar config", func(t *testing.T) {
		config := &kserveTypes.StorageInitializerConfig{UidModelcar: ptr.Int64(10)}
		injector := &StorageInitializerInjector{config: config}

		pod := createTestPodForModelcar()
		err := injector.InjectModelcar(pod)
		require.NoError(t, err)

		// Assertions
		modelcarContainer := utils.GetContainerWithName(&pod.Spec, constants.ModelcarContainerName)
		userContainer := utils.GetContainerWithName(&pod.Spec, constants.InferenceServiceContainerName)
		assert.NotNil(t, modelcarContainer)
		assert.NotNil(t, userContainer)
		assert.Equal(t, int64(10), *modelcarContainer.SecurityContext.RunAsUser)
		assert.Equal(t, int64(10), *userContainer.SecurityContext.RunAsUser)
	})

	t.Run("Test CPU and Memory config", func(t *testing.T) {
		config := &kserveTypes.StorageInitializerConfig{CpuModelcar: "50m", MemoryModelcar: "50Mi"}
		injector := &StorageInitializerInjector{config: config}

		pod := createTestPodForModelcar()
		err := injector.InjectModelcar(pod)
		require.NoError(t, err)

		// Assertions
		modelcarContainer := utils.GetContainerWithName(&pod.Spec, constants.ModelcarContainerName)
		assert.NotNil(t, modelcarContainer)
		assert.Equal(t, resource.MustParse("50m"), modelcarContainer.Resources.Limits["cpu"])
		assert.Equal(t, resource.MustParse("50Mi"), modelcarContainer.Resources.Requests["memory"])
		assert.Equal(t, resource.MustParse("50m"), modelcarContainer.Resources.Limits["cpu"])
		assert.Equal(t, resource.MustParse("50Mi"), modelcarContainer.Resources.Requests["memory"])
	})
}

func TestGetContainerWithName(t *testing.T) {
	// Test case: Container exists
	{
		pod := &corev1.Pod{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: "container-1"},
					{Name: "container-2"},
				},
			},
		}

		seekName := "container-1"
		got := utils.GetContainerWithName(&pod.Spec, seekName)

		if got == nil {
			t.Errorf("Expected a container, but got nil")
		} else if got.Name != seekName {
			t.Errorf("Expected container name %s, but got %s", seekName, got.Name)
		}
	}

	// Test case: Container does not exist
	{
		pod := &corev1.Pod{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: "container-1"},
					{Name: "container-2"},
				},
			},
		}

		seekName := "non-existent-container"
		got := utils.GetContainerWithName(&pod.Spec, seekName)

		if got != nil {
			t.Errorf("Expected nil, but got a container")
		}
	}
}

func TestStorageInitializerUIDForIstioCNI(t *testing.T) {
	scenarios := map[string]struct {
		original *corev1.Pod
		expected *corev1.Pod
	}{
		"StorageInitializerCniUidSet": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioSidecarStatusAnnotation:                     "{\"containers\": [\"istio-sidecar\"]}",
						constants.IstioInterceptionModeAnnotation:                  constants.IstioInterceptModeRedirect,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"StorageInitializerCniUidDefault": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioSidecarStatusAnnotation:                     "{\"containers\": [\"istio-sidecar\"]}",
						constants.IstioInterceptionModeAnnotation:                  constants.IstioInterceptModeRedirect,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
						{
							Name: "istio-sidecar",
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
						{
							Name: "istio-sidecar",
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:                     "storage-initializer",
							Image:                    constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:                     []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources:                resourceRequirement,
							TerminationMessagePolicy: "FallbackToLogsOnError",
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(1337),
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"StorageInitializerUidNotSetIfIstioInitPresent": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioSidecarStatusAnnotation:                     "{\"containers\": [\"istio-sidecar\"]}",
						constants.IstioInterceptionModeAnnotation:                  constants.IstioInterceptModeRedirect,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name: constants.IstioInitContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name: constants.IstioInitContainerName,
						},
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"StorageInitializerUidNotSetIfProxyMissing": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioSidecarStatusAnnotation:                     "{\"containers\": [\"istio-sidecar\"]}",
						constants.IstioInterceptionModeAnnotation:                  constants.IstioInterceptModeRedirect,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"StorageInitializerUidNotSetIfProxyNameMissing": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioSidecarStatusAnnotation:                     "{\"containers\": []}",
						constants.IstioInterceptionModeAnnotation:                  constants.IstioInterceptModeRedirect,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"StorageInitializerUidNotSetIfIstioStatusBlank": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioSidecarStatusAnnotation:                     "{}",
						constants.IstioInterceptionModeAnnotation:                  constants.IstioInterceptModeRedirect,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"StorageInitializerUidNotSetIfInterceptModeNotRedirect": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioSidecarStatusAnnotation:                     "{\"containers\": [\"istio-sidecar\"]}",
						constants.IstioInterceptionModeAnnotation:                  "OTHER_REDIRECT",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"StorageInitializerUidNotSetIfInterceptModeMissing": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioSidecarStatusAnnotation:                     "{\"containers\": [\"istio-sidecar\"]}",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"StorageInitializerUidNotSetIfIstioStatusMissing": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioInterceptionModeAnnotation:                  constants.IstioInterceptModeRedirect,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
		"StorageInitializerUidNotSetIfIstioStatusEmpty": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
						constants.IstioSidecarStatusAnnotation:                     "{\"containers\": []}",
						constants.IstioInterceptionModeAnnotation:                  constants.IstioInterceptModeRedirect,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
				},
			},
			expected: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
									ReadOnly:  true,
								},
							},
						},
						{
							Name: "istio-sidecar",
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: ptr.Int64(501),
							},
						},
					},
					InitContainers: []corev1.Container{
						{
							Name:      "storage-initializer",
							Image:     constants.StorageInitializerContainerImage + ":" + constants.StorageInitializerContainerImageVersion,
							Args:      []string{"gs://foo", constants.DefaultModelLocalMountPath},
							Resources: resourceRequirement,
							Env: []corev1.EnvVar{
								{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
								{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
								{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
							},
							TerminationMessagePolicy: "FallbackToLogsOnError",
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "kserve-provision-location",
									MountPath: constants.DefaultModelLocalMountPath,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "kserve-provision-location",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
	}

	for name, scenario := range scenarios {
		injector := &StorageInitializerInjector{
			credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{
				Data: map[string]string{},
			}),
			config: storageInitializerConfig,
			client: c,
		}
		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}
		if err := injector.SetIstioCniSecurityContext(scenario.original); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}
		if diff, _ := kmp.SafeDiff(scenario.expected.Spec, scenario.original.Spec); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}
	}
}

func TestLocalModelPVC(t *testing.T) {
	storageConfig := &kserveTypes.StorageInitializerConfig{}
	scenarios := map[string]struct {
		storageUri               string
		localModelLabel          string
		localModelSourceUriLabel string
		pvcName                  string
		expectedSubPath          string
	}{
		"basic": {
			storageUri:               "s3://foo",
			localModelLabel:          "bar",
			localModelSourceUriLabel: "s3://foo",
			pvcName:                  "model-h100",
			expectedSubPath:          "models/" + v1alpha1.GetStorageKey("s3://foo") + "/",
		},
		"extra / at the end": {
			storageUri:               "s3://foo/",
			localModelLabel:          "bar",
			localModelSourceUriLabel: "s3://foo",
			pvcName:                  "model-h100",
			expectedSubPath:          "models/" + v1alpha1.GetStorageKey("s3://foo") + "/",
		},
		"subfolder": {
			storageUri:               "s3://foo/model1",
			localModelLabel:          "bar",
			localModelSourceUriLabel: "s3://foo",
			pvcName:                  "model-h100",
			expectedSubPath:          "models/" + v1alpha1.GetStorageKey("s3://foo") + "/model1",
		},
		"subfolder2": {
			storageUri:               "s3://foo/model1",
			localModelLabel:          "bar",
			localModelSourceUriLabel: "s3://foo/",
			pvcName:                  "model-h100",
			expectedSubPath:          "models/" + v1alpha1.GetStorageKey("s3://foo/") + "/model1",
		},
		"extra / at the end of source uri": {
			storageUri:               "s3://foo",
			localModelLabel:          "bar",
			localModelSourceUriLabel: "s3://foo/",
			pvcName:                  "model-h100",
			expectedSubPath:          "models/" + v1alpha1.GetStorageKey("s3://foo/") + "/",
		},
	}

	podScenarios := make(map[string]struct {
		original *corev1.Pod
		expected *corev1.Pod
	})

	for name, scenario := range scenarios {
		original := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					constants.StorageInitializerSourceUriInternalAnnotationKey: scenario.storageUri,
					constants.LocalModelSourceUriAnnotationKey:                 scenario.localModelSourceUriLabel,
					constants.LocalModelPVCNameAnnotationKey:                   scenario.pvcName,
				},
				Labels: map[string]string{
					constants.LocalModelLabel: scenario.localModelLabel,
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name: constants.InferenceServiceContainerName,
					},
				},
			},
		}
		expected := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					constants.StorageInitializerSourceUriInternalAnnotationKey: scenario.storageUri,
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name: constants.InferenceServiceContainerName,
						VolumeMounts: []corev1.VolumeMount{
							{
								Name:      "kserve-pvc-source",
								MountPath: constants.DefaultModelLocalMountPath,
								ReadOnly:  true,
								SubPath:   scenario.expectedSubPath,
							},
						},
					},
				},
				Volumes: []corev1.Volume{
					{
						Name: "kserve-pvc-source",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: scenario.pvcName, ReadOnly: false},
						},
					},
				},
			},
		}

		podScenarios[name] = struct {
			original *corev1.Pod
			expected *corev1.Pod
		}{original: original, expected: expected}
	}
	for name, scenario := range podScenarios {
		injector := &StorageInitializerInjector{
			credentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{
				Data: map[string]string{},
			}),
			config: storageConfig,
			client: c,
		}

		if err := injector.InjectStorageInitializer(t.Context(), scenario.original); err != nil {
			t.Errorf("Test %q unexpected result: %s", name, err)
		}
		if diff, _ := kmp.SafeDiff(scenario.expected.Spec, scenario.original.Spec); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}
	}
}

// localModelGatePod builds a pod bound to a local model cache, mirroring the
// annotations the InferenceService defaulter and predictor reconciler produce.
func localModelGatePod(namespaceLabel string) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "local-model-gate-pod",
			Namespace: "default",
			Annotations: map[string]string{
				constants.StorageInitializerSourceUriInternalAnnotationKey: "s3://foo",
				constants.LocalModelSourceUriAnnotationKey:                 "s3://foo",
				constants.LocalModelPVCNameAnnotationKey:                   "shared-pvc",
			},
			Labels: map[string]string{
				constants.LocalModelLabel: "gate-cache",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: constants.InferenceServiceContainerName,
				},
			},
		},
	}
	if namespaceLabel != "" {
		pod.Labels[constants.LocalModelNamespaceLabel] = namespaceLabel
	}
	return pod
}

func createLocalModelGateCache(t *testing.T, cache *v1alpha1.LocalModelNamespaceCache) {
	t.Helper()
	// Create decodes the server response into the object, dropping the status
	// that was set in memory; re-apply it via the status subresource.
	status := cache.Status
	if err := c.Create(t.Context(), cache); err != nil {
		t.Fatalf("failed to create LocalModelNamespaceCache: %v", err)
	}
	cache.Status = status
	if err := c.Status().Update(t.Context(), cache); err != nil {
		t.Fatalf("failed to update LocalModelNamespaceCache status: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Delete(t.Context(), cache)
	})
}

// getOrCreateLocalModelGatePVC returns the shared claim used by the gate
// tests, creating it on first use. Subtests share the live client c, so a
// second creation of the same-named claim must reuse the existing object
// (with its real UID) instead of failing with AlreadyExists.
func getOrCreateLocalModelGatePVC(t *testing.T) *corev1.PersistentVolumeClaim {
	t.Helper()
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-pvc", Namespace: "default"},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
		},
	}
	err := c.Create(t.Context(), pvc)
	if apierrs.IsAlreadyExists(err) {
		if err := c.Get(t.Context(), k8stypes.NamespacedName{Name: pvc.Name, Namespace: pvc.Namespace}, pvc); err != nil {
			t.Fatalf("failed to get PVC: %v", err)
		}
		return pvc
	}
	if err != nil {
		t.Fatalf("failed to create PVC: %v", err)
	}
	t.Cleanup(func() { _ = c.Delete(t.Context(), pvc) })
	return pvc
}

// A CacheRequired pod bound to a shared-PVC cache must only be admitted once
// the cache's import record attests a completed import onto the current claim:
// admission fails closed instead of letting the pod download from its original
// source URI, and keeps working while the cache is not Ready but the record
// still names the live claim. Pods without the policy (the FallbackToSource
// default) are not gated at all.
func TestLocalModelPVCReadinessGate(t *testing.T) {
	storageConfig := &kserveTypes.StorageInitializerConfig{}
	pvcRef := "shared-pvc"

	newCache := func(name string, ready bool) *v1alpha1.LocalModelNamespaceCache {
		cache := &v1alpha1.LocalModelNamespaceCache{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: v1alpha1.LocalModelNamespaceCacheSpec{
				SourceModelUri: "s3://foo",
				PVCRef:         &pvcRef,
			},
		}
		if ready {
			cache.Status.MarkReady(1)
		} else {
			cache.Status.MarkNotReady(v1alpha1.ReasonImportRunning, "Import Job is running", 1)
		}
		return cache
	}

	cacheRequiredPod := func(namespaceLabel string) *corev1.Pod {
		pod := localModelGatePod(namespaceLabel)
		if pod.Annotations == nil {
			pod.Annotations = map[string]string{}
		}
		pod.Annotations[constants.LocalModelCachePolicyInternalAnnotationKey] = constants.LocalModelCachePolicyCacheRequired
		return pod
	}

	t.Run("not-ready shared-PVC cache without import record rejects the pod", func(t *testing.T) {
		createLocalModelGateCache(t, newCache("gate-cache-not-ready", false))
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-not-ready"
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil {
			t.Error("expected an error while the shared-PVC cache is not ready")
		} else if !strings.Contains(err.Error(), "does not attest the model as imported onto its current claim") || !strings.Contains(err.Error(), "ImportRunning") {
			t.Errorf("expected an actionable not-ready error, got: %v", err)
		}
		if len(pod.Spec.Volumes) != 0 {
			t.Error("the pod must not be rewritten while the cache is not ready")
		}
	})

	t.Run("ready shared-PVC cache without import record rejects the pod until the record lands", func(t *testing.T) {
		// MarkReady sets the condition, but no import record exists for the
		// claim: a pod created in that window (or served from a webhook replica
		// whose cache lags the controller) must fail closed rather than mount a
		// claim of unknown contents.
		ready := newCache("gate-cache-ready-no-record", true)
		createLocalModelGateCache(t, ready)
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-ready-no-record"
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), "does not attest the model as imported onto its current claim") {
			t.Errorf("expected an import-record error, got: %v", err)
		}
		if len(pod.Spec.Volumes) != 0 {
			t.Error("the pod must not be rewritten while no import record attests the claim")
		}
	})

	t.Run("not-ready cache with import record for the live claim admits the pod", func(t *testing.T) {
		notReady := newCache("gate-cache-import-record", false)
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: pvcRef, Namespace: "default"},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
				Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
			},
		}
		if err := c.Create(t.Context(), pvc); err != nil {
			t.Fatalf("failed to create PVC: %v", err)
		}
		t.Cleanup(func() { _ = c.Delete(t.Context(), pvc) })
		notReady.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: pvc.UID}
		createLocalModelGateCache(t, notReady)
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-import-record"
		if err := injector.gateLocalModelCacheWaiting(t.Context(), pod); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		// The gate only admits; the injection pipeline (needMutate path) does
		// the actual rewriting, so the pod spec is left untouched here.
	})

	t.Run("import record naming a recreated claim rejects the pod", func(t *testing.T) {
		notReady := newCache("gate-cache-stale-record", false)
		notReady.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "uid-of-the-old-claim"}
		createLocalModelGateCache(t, notReady)
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-stale-record"
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), "does not attest the model as imported onto its current claim") {
			t.Errorf("expected an import-record error, got: %v", err)
		}
		if len(pod.Spec.Volumes) != 0 {
			t.Error("the pod must not be rewritten while the claim holds no imported data")
		}
	})

	t.Run("ready cache with import record for a recreated claim rejects the pod", func(t *testing.T) {
		// The Ready condition is stale (it still attests the import that landed
		// on the old claim); the recreated PVC is empty, so the gate must fail
		// closed instead of mounting it until the cache reconciler catches up.
		staleReady := newCache("gate-cache-ready-stale-record", true)
		getOrCreateLocalModelGatePVC(t)
		staleReady.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "uid-of-the-old-claim"}
		createLocalModelGateCache(t, staleReady)
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-ready-stale-record"
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), "does not attest the model as imported onto its current claim") {
			t.Errorf("expected an import-record error despite the Ready condition, got: %v", err)
		}
		if len(pod.Spec.Volumes) != 0 {
			t.Error("the pod must not be rewritten while the claim holds no imported data")
		}
	})

	t.Run("ready cache with import record for the live claim admits the pod", func(t *testing.T) {
		ready := newCache("gate-cache-ready-record", true)
		pvc := getOrCreateLocalModelGatePVC(t)
		ready.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: pvc.UID}
		createLocalModelGateCache(t, ready)
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-ready-record"
		if err := injector.gateLocalModelCacheWaiting(t.Context(), pod); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		// The gate only admits; the injection pipeline (needMutate path) does
		// the actual rewriting, so the pod spec is left untouched here.
	})

	t.Run("default policy (no internal annotation) has no gate", func(t *testing.T) {
		createLocalModelGateCache(t, newCache("gate-cache-default-policy", false))
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := localModelGatePod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-default-policy"
		if err := injector.gateLocalModelCacheWaiting(t.Context(), pod); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		// No gate: the pod is left to the injection pipeline.
	})

	t.Run("internal FallbackToSource annotation has no gate", func(t *testing.T) {
		createLocalModelGateCache(t, newCache("gate-cache-fallback", false))
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := localModelGatePod("default")
		pod.Annotations[constants.LocalModelCachePolicyInternalAnnotationKey] = constants.LocalModelCachePolicyFallbackToSource
		pod.Labels[constants.LocalModelLabel] = "gate-cache-fallback"
		if err := injector.gateLocalModelCacheWaiting(t.Context(), pod); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		// No gate: the pod is left to the injection pipeline.
	})

	t.Run("malformed internal policy value fails closed", func(t *testing.T) {
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := localModelGatePod("default")
		pod.Annotations[constants.LocalModelCachePolicyInternalAnnotationKey] = "definitely-not-a-policy"
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Errorf("expected a malformed-policy error, got: %v", err)
		}
	})

	t.Run("namespace-scoped node-local cache has no import gate", func(t *testing.T) {
		createLocalModelGateCache(t, &v1alpha1.LocalModelNamespaceCache{
			ObjectMeta: metav1.ObjectMeta{Name: "gate-cache-node-local", Namespace: "default"},
			Spec: v1alpha1.LocalModelNamespaceCacheSpec{
				SourceModelUri: "s3://foo",
				NodeGroups:     []string{"gpu1"},
			},
		})
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-node-local"
		if err := injector.gateLocalModelCacheWaiting(t.Context(), pod); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		// No gate: the pod is left to the injection pipeline.
	})

	t.Run("cluster-scoped binding has no import gate", func(t *testing.T) {
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("")
		if err := injector.gateLocalModelCacheWaiting(t.Context(), pod); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("missing cache rejects the pod", func(t *testing.T) {
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "no-such-cache"
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), "get LocalModelNamespaceCache") {
			t.Errorf("expected a cache lookup error, got: %v", err)
		}
	})

	t.Run("cross-namespace cache label is rejected without a lookup", func(t *testing.T) {
		createLocalModelGateCache(t, newCache("gate-cache-foreign", true))
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		// The pod runs in "default" but claims a cache in another namespace: the
		// gate must refuse the lookup instead of disclosing that namespace's
		// cache state.
		pod := cacheRequiredPod("some-other-namespace")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-foreign"
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), "only served from the pod's own namespace") {
			t.Errorf("expected a cross-namespace rejection, got: %v", err)
		}
		if len(pod.Spec.Volumes) != 0 {
			t.Error("the pod must not be rewritten on a cross-namespace rejection")
		}
	})

	t.Run("LLMInferenceService workload pod is gated without the InferenceService label", func(t *testing.T) {
		// llmisvc serving pods carry the local model labels and the internal
		// policy annotation but neither the InferenceService pod label nor the
		// legacy storage-initializer source annotation, so needMutate skips
		// them; the gate runs in Mutator.Handle before needMutate and covers
		// them too.
		createLocalModelGateCache(t, newCache("gate-cache-llmisvc", false))
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		delete(pod.Annotations, constants.StorageInitializerSourceUriInternalAnnotationKey)
		delete(pod.Annotations, constants.LocalModelSourceUriAnnotationKey)
		delete(pod.Annotations, constants.LocalModelPVCNameAnnotationKey)
		pod.Labels[constants.LocalModelLabel] = "gate-cache-llmisvc"
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), "does not attest the model as imported onto its current claim") {
			t.Errorf("expected a not-ready error, got: %v", err)
		}
	})

	t.Run("LoRA adapter cache without an import record rejects the pod", func(t *testing.T) {
		// The base model is served from a Ready cache whose record attests the
		// live claim; the adapter is bound to a cache with no record, so the
		// pod is rejected instead of mounting an incomplete adapter.
		ready := newCache("gate-cache-adapter-base", true)
		pvc := getOrCreateLocalModelGatePVC(t)
		ready.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: pvc.UID}
		createLocalModelGateCache(t, ready)
		createLocalModelGateCache(t, newCache("gate-cache-adapter", false))
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-adapter-base"
		pod.Annotations[constants.LocalModelLoRAAnnotationKey] = `{"sql-lora":{"cache":"gate-cache-adapter","namespace":"default"}}`
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), `LoRA adapter "sql-lora"`) ||
			!strings.Contains(err.Error(), "does not attest the model as imported onto its current claim") {
			t.Errorf("expected an adapter import-record error, got: %v", err)
		}
	})

	t.Run("LoRA adapter cache with an import record for the live claim admits the pod", func(t *testing.T) {
		ready := newCache("gate-cache-adapter-ok", true)
		pvc := getOrCreateLocalModelGatePVC(t)
		ready.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: pvc.UID}
		createLocalModelGateCache(t, ready)
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-adapter-ok"
		pod.Annotations[constants.LocalModelLoRAAnnotationKey] = `{"sql-lora":{"cache":"gate-cache-adapter-ok","namespace":"default"}}`
		if err := injector.gateLocalModelCacheWaiting(t.Context(), pod); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("cluster-scoped LoRA adapter entry has no import gate", func(t *testing.T) {
		ready := newCache("gate-cache-adapter-cluster", false)
		createLocalModelGateCache(t, ready)
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		// The adapter entry has no namespace: it references a cluster-scoped
		// LocalModelCache (node-local), which the gate does not cover.
		pod := cacheRequiredPod("")
		pod.Annotations[constants.LocalModelLoRAAnnotationKey] = `{"sql-lora":{"cache":"some-cluster-cache"}}`
		if err := injector.gateLocalModelCacheWaiting(t.Context(), pod); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("unbound CacheRequired pod with a downloadable source URI is held", func(t *testing.T) {
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		delete(pod.Labels, constants.LocalModelLabel)
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), "is not bound to one") || !strings.Contains(err.Error(), "s3://foo") {
			t.Errorf("expected a wait error naming the model source URI, got: %v", err)
		}
	})

	t.Run("unbound CacheRequired pod with a pvc source URI is admitted", func(t *testing.T) {
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		delete(pod.Labels, constants.LocalModelLabel)
		delete(pod.Annotations, constants.LocalModelPVCNameAnnotationKey)
		pod.Annotations[constants.StorageInitializerSourceUriInternalAnnotationKey] = "pvc://models/model"
		if err := injector.gateLocalModelCacheWaiting(t.Context(), pod); err != nil {
			t.Errorf("unexpected error for a pvc:// model: %v", err)
		}
	})

	t.Run("unbound CacheRequired pod with an oci source URI is held", func(t *testing.T) {
		// oci:// (including the explicit oci+native / oci+modelcar modes) is
		// not exempt: a node without the image pulls the whole model onto its
		// root disk, which is what CacheRequired exists to prevent (#6280).
		for _, uri := range []string{"oci://registry/model:tag", "oci+native://registry/model:tag", "oci+modelcar://registry/model:tag"} {
			injector := &StorageInitializerInjector{config: storageConfig, client: c}

			pod := cacheRequiredPod("default")
			delete(pod.Labels, constants.LocalModelLabel)
			delete(pod.Annotations, constants.LocalModelPVCNameAnnotationKey)
			pod.Annotations[constants.StorageInitializerSourceUriInternalAnnotationKey] = uri
			err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
			if err == nil || !strings.Contains(err.Error(), "is not bound to one") || !strings.Contains(err.Error(), uri) {
				t.Errorf("expected a wait error naming the model source URI for %s, got: %v", uri, err)
			}
		}
	})

	t.Run("wait-intent pod is held even when the import record attests the claim", func(t *testing.T) {
		// A service first bound while the cache was degraded (e.g.
		// ReimportBlocked) has never served from the claim. The record still
		// attesting the live claim admits older consumers, but not this one:
		// its pods wait until the cache reports Ready and the reconciler
		// clears the wait intent.
		notReady := newCache("gate-cache-wait-intent", false)
		pvc := &corev1.PersistentVolumeClaim{}
		if err := c.Get(t.Context(), k8stypes.NamespacedName{Name: pvcRef, Namespace: "default"}, pvc); err != nil {
			t.Fatalf("failed to get PVC: %v", err)
		}
		notReady.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: pvc.UID}
		createLocalModelGateCache(t, notReady)
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("default")
		pod.Labels[constants.LocalModelLabel] = "gate-cache-wait-intent"
		pod.Annotations[constants.LocalModelCacheWaitIntentInternalAnnotationKey] = constants.LocalModelCacheWaitIntentValue
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), "wait intent") {
			t.Errorf("expected a wait-intent error, got: %v", err)
		}
	})

	t.Run("malformed LoRA annotation fails closed", func(t *testing.T) {
		injector := &StorageInitializerInjector{config: storageConfig, client: c}

		pod := cacheRequiredPod("")
		delete(pod.Labels, constants.LocalModelLabel)
		pod.Annotations[constants.LocalModelLoRAAnnotationKey] = `{"sql-lora":{`
		err := injector.gateLocalModelCacheWaiting(t.Context(), pod)
		if err == nil || !strings.Contains(err.Error(), constants.LocalModelLoRAAnnotationKey) || !strings.Contains(err.Error(), "parse") {
			t.Errorf("expected a LoRA-annotation parse error, got: %v", err)
		}
	})
}

func TestCommonStorageInitialization(t *testing.T) {
	scenarios := map[string]struct {
		storageURIs           []v1beta1.StorageUri
		isLegacyURI           bool
		isReadOnly            bool
		expectedInitContainer bool
		expectedVolumeCount   int
		expectedMountPaths    []string
		expectedSubPaths      []string
		expectError           bool
		errorContains         string
	}{
		"Multiple Cloud Storage URIs": {
			storageURIs: []v1beta1.StorageUri{
				{Uri: "s3://bucket/model", MountPath: "/mnt/models/base"},
				{Uri: "gs://bucket/adapter", MountPath: "/mnt/models/adapter"},
			},
			isLegacyURI:           false,
			expectedInitContainer: true,
			expectedVolumeCount:   1,                       // Single shared volume for cloud storage URIs
			expectedMountPaths:    []string{"/mnt/models"}, // Common root path
		},
		"Mixed PVC and Cloud Storage": {
			storageURIs: []v1beta1.StorageUri{
				{Uri: "pvc://model-pvc/model", MountPath: "/mnt/models/model"},
				{Uri: "s3://bucket/adapter", MountPath: "/mnt/models/adapter"},
			},
			isLegacyURI:           false,
			expectedInitContainer: true,
			expectedVolumeCount:   2,                                                    // One for PVC, one for cloud storage
			expectedMountPaths:    []string{"/mnt/models/model", "/mnt/models/adapter"}, // PVC gets individual mount, single cloud URI gets individual mount
			expectedSubPaths:      []string{"model", ""},
		},
		"Multiple PVC URIs": {
			storageURIs: []v1beta1.StorageUri{
				{Uri: "pvc://model-pvc1/model1", MountPath: "/mnt/models/model1"},
				{Uri: "pvc://model-pvc2/model2", MountPath: "/mnt/models/model2"},
			},
			isLegacyURI:           false,
			expectedInitContainer: false, // No init container for PVC-only
			expectedVolumeCount:   2,     // One volume per PVC
			expectedMountPaths:    []string{"/mnt/models/model1", "/mnt/models/model2"},
			expectedSubPaths:      []string{"model1", "model2"},
		},
		"Multiple PVC URIs with nested and root paths": {
			storageURIs: []v1beta1.StorageUri{
				{Uri: "pvc://model-pvc/models/llama/v1", MountPath: "/mnt/models/base"},
				{Uri: "pvc://adapter-pvc", MountPath: "/mnt/models/adapter"},
			},
			isLegacyURI:           false,
			expectedInitContainer: false,
			expectedVolumeCount:   2,
			expectedMountPaths:    []string{"/mnt/models/base", "/mnt/models/adapter"},
			expectedSubPaths:      []string{"models/llama/v1", ""},
		},
		"Three Storage URIs with Mixed Types": {
			storageURIs: []v1beta1.StorageUri{
				{Uri: "pvc://base-model/model", MountPath: "/mnt/models/base"},
				{Uri: "s3://bucket/lora-adapter", MountPath: "/mnt/models/lora"},
				{Uri: "gs://bucket/tokenizer", MountPath: "/mnt/models/tokenizer"},
			},
			isLegacyURI:           false,
			expectedInitContainer: true,
			expectedVolumeCount:   2, // One for PVC, one for cloud storage
			expectedMountPaths:    []string{"/mnt/models/base", "/mnt/models"},
			expectedSubPaths:      []string{"model", ""},
		},
		"Empty Storage URIs": {
			storageURIs:           []v1beta1.StorageUri{},
			isLegacyURI:           false,
			expectedInitContainer: false,
			expectedVolumeCount:   0,
			expectedMountPaths:    []string{},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			// Setup test pod with kserve-container
			podSpec := &corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name:  constants.InferenceServiceContainerName,
						Image: "test-image",
						Env: []corev1.EnvVar{
							{Name: constants.CustomSpecStorageUriEnvVarKey, Value: "placeholder"},
						},
					},
				},
			}

			// Setup parameters
			params := &StorageInitializerParams{
				Namespace:            "default",
				StorageURIs:          scenario.storageURIs,
				IsReadOnly:           scenario.isReadOnly,
				IsLegacyURI:          scenario.isLegacyURI,
				PodSpec:              podSpec,
				CredentialBuilder:    credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
				Client:               c,
				Config:               storageInitializerConfig,
				IsvcAnnotations:      map[string]string{},
				StorageSpec:          nil,
				StorageContainerSpec: nil,
			}

			// Execute the function
			err := CommonStorageInitialization(t.Context(), params)

			// Verify error expectations
			if scenario.expectError {
				assert.Error(t, err)
				if scenario.errorContains != "" {
					assert.Contains(t, err.Error(), scenario.errorContains)
				}
				return
			}
			require.NoError(t, err)

			// Verify init container expectations
			if scenario.expectedInitContainer {
				assert.NotEmpty(t, podSpec.InitContainers, "Expected init container to be added")
				initContainer := podSpec.InitContainers[0]
				assert.Equal(t, constants.StorageInitializerContainerName, initContainer.Name)
				assert.Equal(t, constants.StorageInitializerContainerImage+":"+constants.StorageInitializerContainerImageVersion, initContainer.Image)

				// Verify resource limits and requests
				assert.Equal(t, resourceRequirement.Requests, initContainer.Resources.Requests)
				assert.Equal(t, resourceRequirement.Limits, initContainer.Resources.Limits)

				// Verify init container args for multiple URIs
				if !scenario.isLegacyURI && len(scenario.storageURIs) > 0 {
					// For multiple URIs, verify args contain all URI/path pairs
					for _, storageURI := range scenario.storageURIs {
						if !strings.HasPrefix(storageURI.Uri, "pvc://") {
							assert.Contains(t, initContainer.Args, storageURI.Uri, "Expected URI in args")
							assert.Contains(t, initContainer.Args, storageURI.MountPath, "Expected path in args")
						}
					}
				}
			} else {
				assert.Empty(t, podSpec.InitContainers, "Expected no init container")
			}

			// Verify volume count
			assert.Len(t, podSpec.Volumes, scenario.expectedVolumeCount, "Volume count mismatch")

			// Verify volume mounts on user container
			if len(scenario.expectedMountPaths) > 0 {
				userContainer := &podSpec.Containers[0]
				assert.Equal(t, len(scenario.expectedMountPaths), len(userContainer.VolumeMounts), "Volume mount count mismatch")

				// Verify each mount path and readonly setting
				for i, expectedPath := range scenario.expectedMountPaths {
					if i < len(userContainer.VolumeMounts) {
						mount := userContainer.VolumeMounts[i]
						assert.Equal(t, expectedPath, mount.MountPath, "Mount path mismatch at index %d", i)
						assert.Equal(t, scenario.isReadOnly, mount.ReadOnly, "Volume mount readonly setting mismatch for %s", mount.MountPath)
					}
				}
				for i, expectedSubPath := range scenario.expectedSubPaths {
					if i < len(userContainer.VolumeMounts) {
						mount := userContainer.VolumeMounts[i]
						assert.Equal(t, expectedSubPath, mount.SubPath, "Sub path mismatch for %s", mount.MountPath)
					}
				}
			}

			// Environment variable is only set for legacy URI mode
			// Modern multi-URI mode doesn't use environment variables
			if scenario.isLegacyURI && len(scenario.expectedMountPaths) > 0 {
				userContainer := &podSpec.Containers[0]
				found := false
				for _, envVar := range userContainer.Env {
					if envVar.Name == constants.CustomSpecStorageUriEnvVarKey {
						// Legacy mode should always use /mnt/models
						assert.Equal(t, constants.DefaultModelLocalMountPath, envVar.Value, "Environment variable value mismatch")
						found = true
						break
					}
				}
				assert.True(t, found, "Expected environment variable not found")
			}
		})
	}
}

func TestCommonStorageInitializationWithCustomStorageContainer(t *testing.T) {
	// Setup custom storage container
	customStorageContainer := &v1alpha1.StorageContainerSpec{
		Container: corev1.Container{
			Name:  "custom-multi-downloader",
			Image: "custom/storage-initializer:v1",
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("500Mi"),
					corev1.ResourceCPU:    resource.MustParse("2"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("200Mi"),
					corev1.ResourceCPU:    resource.MustParse("500m"),
				},
			},
			Env: []corev1.EnvVar{
				{Name: "CUSTOM_ENV", Value: "custom_value"},
			},
		},
		SupportsMultiModelDownload: ptr.Bool(true),
	}

	// Test multiple URIs with custom storage container
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:  constants.InferenceServiceContainerName,
				Image: "test-image",
				Env: []corev1.EnvVar{
					{Name: constants.CustomSpecStorageUriEnvVarKey, Value: "placeholder"},
				},
			},
		},
	}

	params := &StorageInitializerParams{
		Namespace: "default",
		StorageURIs: []v1beta1.StorageUri{
			{Uri: "s3://bucket/model1", MountPath: "/mnt/models/model1"},
			{Uri: "gs://bucket/model2", MountPath: "/mnt/models/model2"},
		},
		IsReadOnly:           false,
		IsLegacyURI:          false,
		PodSpec:              podSpec,
		CredentialBuilder:    credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
		Client:               c,
		Config:               storageInitializerConfig,
		IsvcAnnotations:      map[string]string{},
		StorageSpec:          nil,
		StorageContainerSpec: customStorageContainer,
	}

	err := CommonStorageInitialization(t.Context(), params)
	require.NoError(t, err)

	// Verify custom container was used
	assert.Len(t, podSpec.InitContainers, 1)
	initContainer := podSpec.InitContainers[0]

	// Verify it uses the custom container spec
	assert.Equal(t, "custom-multi-downloader", initContainer.Name)
	assert.Equal(t, "custom/storage-initializer:v1", initContainer.Image)

	// Verify resources from custom container
	assert.Equal(t, resource.MustParse("500Mi"), initContainer.Resources.Limits[corev1.ResourceMemory])
	assert.Equal(t, resource.MustParse("2"), initContainer.Resources.Limits[corev1.ResourceCPU])
	assert.Equal(t, resource.MustParse("200Mi"), initContainer.Resources.Requests[corev1.ResourceMemory])
	assert.Equal(t, resource.MustParse("500m"), initContainer.Resources.Requests[corev1.ResourceCPU])

	// Verify custom env var is present
	foundCustomEnv := false
	for _, env := range initContainer.Env {
		if env.Name == "CUSTOM_ENV" && env.Value == "custom_value" {
			foundCustomEnv = true
			break
		}
	}
	assert.True(t, foundCustomEnv, "Custom env var not found")

	// Verify args contain all URIs and paths
	assert.Contains(t, initContainer.Args, "s3://bucket/model1")
	assert.Contains(t, initContainer.Args, "/mnt/models/model1")
	assert.Contains(t, initContainer.Args, "gs://bucket/model2")
	assert.Contains(t, initContainer.Args, "/mnt/models/model2")

	// Verify volume mounts on user container
	assert.Len(t, podSpec.Containers[0].VolumeMounts, 1)
	assert.Equal(t, "/mnt/models", podSpec.Containers[0].VolumeMounts[0].MountPath)
}

func TestCommonStorageInitializationErrorCases(t *testing.T) {
	scenarios := map[string]struct {
		setupPodSpec     func() *corev1.PodSpec
		storageURIs      []v1beta1.StorageUri
		storageContainer *v1alpha1.StorageContainerSpec
		expectError      bool
		errorContains    string
	}{
		"Missing Required Container": {
			setupPodSpec: func() *corev1.PodSpec {
				return &corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "other-container", Image: "test"},
					},
				}
			},
			storageURIs: []v1beta1.StorageUri{
				{Uri: "s3://bucket/model", MountPath: "/mnt/models"},
			},
			expectError:   true,
			errorContains: "cannot find container",
		},
		"Multiple URIs Unsupported Storage Container": {
			setupPodSpec: func() *corev1.PodSpec {
				return &corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: constants.InferenceServiceContainerName, Image: "test"},
					},
				}
			},
			storageURIs: []v1beta1.StorageUri{
				{Uri: "s3://bucket/model1", MountPath: "/mnt/models/model1"},
				{Uri: "s3://bucket/model2", MountPath: "/mnt/models/model2"},
			},
			storageContainer: &v1alpha1.StorageContainerSpec{
				Container:                  corev1.Container{Name: "custom-storage"},
				SupportsMultiModelDownload: ptr.Bool(false),
			},
			expectError:   true,
			errorContains: "does not support multi-model download",
		},
		"Agent Already Injected": {
			setupPodSpec: func() *corev1.PodSpec {
				return &corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: constants.InferenceServiceContainerName, Image: "test"},
					},
				}
			},
			storageURIs: []v1beta1.StorageUri{
				{Uri: "s3://bucket/model", MountPath: "/mnt/models"},
			},
			expectError: false, // Should not error, just skip injection
		},
		"Init Container Already Present": {
			setupPodSpec: func() *corev1.PodSpec {
				return &corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: constants.InferenceServiceContainerName, Image: "test"},
					},
					InitContainers: []corev1.Container{
						{Name: constants.StorageInitializerContainerName, Image: "existing"},
					},
				}
			},
			storageURIs: []v1beta1.StorageUri{
				{Uri: "s3://bucket/model", MountPath: "/mnt/models"},
			},
			expectError: false, // Should not error, just skip injection
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			podSpec := scenario.setupPodSpec()

			annotations := map[string]string{}
			if name == "Agent Already Injected" {
				annotations[constants.AgentShouldInjectAnnotationKey] = "true"
			}

			params := &StorageInitializerParams{
				Namespace:            "default",
				StorageURIs:          scenario.storageURIs,
				IsReadOnly:           false,
				IsLegacyURI:          false,
				PodSpec:              podSpec,
				CredentialBuilder:    credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
				Client:               c,
				Config:               storageInitializerConfig,
				IsvcAnnotations:      annotations,
				StorageSpec:          nil,
				StorageContainerSpec: scenario.storageContainer,
			}

			err := CommonStorageInitialization(t.Context(), params)

			if scenario.expectError {
				require.Error(t, err)
				if scenario.errorContains != "" {
					assert.Contains(t, err.Error(), scenario.errorContains)
				}
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestStorageInitializerWithUserDefinedHFEnvVars tests that user-defined HF environment variables
// don't conflict with the default HF env vars. This is a regression test for issue #4761.
func TestStorageInitializerWithUserDefinedHFEnvVars(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		original             *corev1.Pod
		storageContainerSpec *v1alpha1.StorageContainerSpec
		expectedEnvVars      []corev1.EnvVar
	}{
		"UserOverridesHFEnvVarWithValue": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			storageContainerSpec: &v1alpha1.StorageContainerSpec{
				Container: corev1.Container{
					Env: []corev1.EnvVar{
						{
							Name:  "HF_HUB_ENABLE_HF_TRANSFER",
							Value: "0", // User overrides to disable
						},
					},
				},
			},
			expectedEnvVars: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "0"},        // User value should be preserved
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},          // Default value added
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"}, // Default value added
			},
		},
		"UserDefinesHFEnvVarWithValueFrom": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			storageContainerSpec: &v1alpha1.StorageContainerSpec{
				Container: corev1.Container{
					Env: []corev1.EnvVar{
						{
							Name: "HF_HUB_ENABLE_HF_TRANSFER",
							ValueFrom: &corev1.EnvVarSource{
								ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{Name: "hf-config"},
									Key:                  "transfer-enabled",
								},
							},
						},
					},
				},
			},
			expectedEnvVars: []corev1.EnvVar{
				{
					Name: "HF_HUB_ENABLE_HF_TRANSFER",
					ValueFrom: &corev1.EnvVarSource{
						ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "hf-config"},
							Key:                  "transfer-enabled",
						},
					},
				},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
			},
		},
		"NoUserDefinedHFEnvVars": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			storageContainerSpec: nil,
			expectedEnvVars: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			params := &StorageInitializerParams{
				Namespace:            "default",
				StorageURIs:          []v1beta1.StorageUri{{Uri: "gs://foo", MountPath: constants.DefaultModelLocalMountPath}},
				IsReadOnly:           true,
				IsLegacyURI:          true,
				PodSpec:              &scenario.original.Spec,
				CredentialBuilder:    credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
				Client:               c,
				Config:               storageInitializerConfig,
				IsvcAnnotations:      map[string]string{},
				StorageSpec:          nil,
				StorageContainerSpec: scenario.storageContainerSpec,
			}

			err := CommonStorageInitialization(t.Context(), params)
			require.NoError(t, err)

			// Find the storage-initializer init container
			var storageInitContainer *corev1.Container
			for i := range scenario.original.Spec.InitContainers {
				if scenario.original.Spec.InitContainers[i].Name == constants.StorageInitializerContainerName {
					storageInitContainer = &scenario.original.Spec.InitContainers[i]
					break
				}
			}

			require.NotNil(t, storageInitContainer, "storage-initializer init container should exist")

			// Verify that the expected environment variables are present
			for _, expectedEnv := range scenario.expectedEnvVars {
				found := false
				for _, actualEnv := range storageInitContainer.Env {
					if actualEnv.Name == expectedEnv.Name {
						found = true
						// Check that the value matches
						if expectedEnv.Value != "" {
							g.Expect(actualEnv.Value).To(gomega.Equal(expectedEnv.Value),
								"Env var %s should have value %s", expectedEnv.Name, expectedEnv.Value)
							g.Expect(actualEnv.ValueFrom).To(gomega.BeNil(),
								"Env var %s should not have ValueFrom when Value is set", expectedEnv.Name)
						} else if expectedEnv.ValueFrom != nil {
							g.Expect(actualEnv.ValueFrom).To(gomega.Equal(expectedEnv.ValueFrom),
								"Env var %s should have correct ValueFrom", expectedEnv.Name)
							g.Expect(actualEnv.Value).To(gomega.BeEmpty(),
								"Env var %s should not have Value when ValueFrom is set", expectedEnv.Name)
						}
						break
					}
				}
				g.Expect(found).To(gomega.BeTrue(), "Expected env var %s not found", expectedEnv.Name)
			}
		})
	}
}

// TestPropagateInferenceServiceAuthEnvToStorageInitializer checks that auth env
// vars set on the InferenceService serving container are copied onto the
// storage-initializer, including Secret-backed values. See issue #6260.
func TestPropagateInferenceServiceAuthEnvToStorageInitializer(t *testing.T) {
	hfTokenFromSecret := corev1.EnvVar{
		Name: "HF_TOKEN",
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "hf-secret"},
				Key:                  "HF_TOKEN",
			},
		},
	}
	legacyHubToken := corev1.EnvVar{
		Name:  "HUGGING_FACE_HUB_TOKEN",
		Value: "legacy-token",
	}
	clusterToken := corev1.EnvVar{
		Name:  "HF_TOKEN",
		Value: "cluster-token",
	}
	legacyClusterToken := corev1.EnvVar{
		Name:  "HUGGING_FACE_HUB_TOKEN",
		Value: "legacy-cluster-token",
	}

	predictor := func(env ...corev1.EnvVar) corev1.Container {
		return corev1.Container{
			Name: constants.InferenceServiceContainerName,
			Env:  env,
		}
	}

	scenarios := map[string]struct {
		containers           []corev1.Container
		storageContainerSpec *v1alpha1.StorageContainerSpec
		storageURIs          []v1beta1.StorageUri
		multi                bool
		wantEnv              []corev1.EnvVar
		absent               []string
	}{
		"CopiesSecretBackedHFTokenFromPredictor": {
			containers: []corev1.Container{
				predictor(hfTokenFromSecret, corev1.EnvVar{Name: "MODEL_NAME", Value: "llama"}),
			},
			wantEnv: []corev1.EnvVar{hfTokenFromSecret},
			absent:  []string{"MODEL_NAME"},
		},
		"CopiesLegacyHuggingFaceHubToken": {
			containers: []corev1.Container{predictor(legacyHubToken)},
			wantEnv:    []corev1.EnvVar{legacyHubToken},
		},
		"PrefersHFTokenOverLegacyAliasFromPredictor": {
			containers: []corev1.Container{predictor(legacyHubToken, hfTokenFromSecret)},
			wantEnv:    []corev1.EnvVar{hfTokenFromSecret},
			absent:     []string{"HUGGING_FACE_HUB_TOKEN"},
		},
		"DoesNotOverrideClusterStorageContainerToken": {
			containers: []corev1.Container{predictor(hfTokenFromSecret)},
			storageContainerSpec: &v1alpha1.StorageContainerSpec{
				Container: corev1.Container{
					Env: []corev1.EnvVar{clusterToken},
				},
			},
			wantEnv: []corev1.EnvVar{clusterToken},
		},
		"DoesNotOverrideClusterStorageContainerLegacyTokenWithHFToken": {
			containers: []corev1.Container{predictor(hfTokenFromSecret)},
			storageContainerSpec: &v1alpha1.StorageContainerSpec{
				Container: corev1.Container{
					Env: []corev1.EnvVar{legacyClusterToken},
				},
			},
			wantEnv: []corev1.EnvVar{legacyClusterToken},
			absent:  []string{"HF_TOKEN"},
		},
		"DoesNotOverrideClusterStorageContainerHFTokenWithLegacyToken": {
			containers: []corev1.Container{predictor(legacyHubToken)},
			storageContainerSpec: &v1alpha1.StorageContainerSpec{
				Container: corev1.Container{
					Env: []corev1.EnvVar{clusterToken},
				},
			},
			wantEnv: []corev1.EnvVar{clusterToken},
			absent:  []string{"HUGGING_FACE_HUB_TOKEN"},
		},
		"DoesNotCopyHFTokenForNonHuggingFaceStorage": {
			containers:  []corev1.Container{predictor(hfTokenFromSecret)},
			storageURIs: []v1beta1.StorageUri{{Uri: "s3://bucket/model", MountPath: "/mnt/models"}},
			absent:      []string{"HF_TOKEN"},
		},
		"PredictorTokenWinsOverTransformer": {
			containers: []corev1.Container{
				predictor(corev1.EnvVar{Name: "HF_TOKEN", Value: "predictor-token"}),
				{
					Name: constants.TransformerContainerName,
					Env:  []corev1.EnvVar{{Name: "HF_TOKEN", Value: "transformer-token"}},
				},
			},
			wantEnv: []corev1.EnvVar{{Name: "HF_TOKEN", Value: "predictor-token"}},
		},
		"CopiesTokenFromTransformerWhenPredictorHasNone": {
			containers: []corev1.Container{
				predictor(),
				{
					Name: constants.TransformerContainerName,
					Env:  []corev1.EnvVar{hfTokenFromSecret},
				},
			},
			wantEnv: []corev1.EnvVar{hfTokenFromSecret},
		},
		"CopiesTokenFromWorkerContainer": {
			containers: []corev1.Container{{
				Name: constants.WorkerContainerName,
				Env:  []corev1.EnvVar{hfTokenFromSecret},
			}},
			wantEnv: []corev1.EnvVar{hfTokenFromSecret},
		},
		"CopiesTokenOnMultiStorageURI": {
			containers: []corev1.Container{predictor(hfTokenFromSecret)},
			storageURIs: []v1beta1.StorageUri{
				{Uri: "hf://org/base", MountPath: "/mnt/models"},
				{Uri: "hf://org/adapter", MountPath: "/mnt/models/adapter"},
			},
			multi:   true,
			wantEnv: []corev1.EnvVar{hfTokenFromSecret},
		},
		"CopiesTokenWhenAnyStorageURIIsHuggingFace": {
			containers: []corev1.Container{predictor(hfTokenFromSecret)},
			storageURIs: []v1beta1.StorageUri{
				{Uri: "s3://bucket/base", MountPath: "/mnt/models"},
				{Uri: "hf://org/adapter", MountPath: "/mnt/models/adapter"},
			},
			multi:   true,
			wantEnv: []corev1.EnvVar{hfTokenFromSecret},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			podSpec := &corev1.PodSpec{Containers: scenario.containers}
			storageURIs := scenario.storageURIs
			if len(storageURIs) == 0 {
				storageURIs = []v1beta1.StorageUri{{
					Uri:       "hf://meta-llama/Llama-2-7b-hf",
					MountPath: constants.DefaultModelLocalMountPath,
				}}
			}

			params := &StorageInitializerParams{
				Namespace:            "default",
				StorageURIs:          storageURIs,
				IsReadOnly:           true,
				IsLegacyURI:          !scenario.multi,
				PodSpec:              podSpec,
				CredentialBuilder:    credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
				Client:               c,
				Config:               storageInitializerConfig,
				IsvcAnnotations:      map[string]string{},
				StorageContainerSpec: scenario.storageContainerSpec,
			}

			require.NoError(t, CommonStorageInitialization(t.Context(), params))

			initContainer := utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName)
			require.NotNil(t, initContainer, "storage-initializer init container should exist")

			for _, expected := range scenario.wantEnv {
				actual := findEnv(initContainer.Env, expected.Name)
				require.NotNil(t, actual, "expected env %s on storage-initializer", expected.Name)
				g.Expect(actual.Value).To(gomega.Equal(expected.Value))
				g.Expect(actual.ValueFrom).To(gomega.Equal(expected.ValueFrom))
			}
			for _, absent := range scenario.absent {
				g.Expect(findEnv(initContainer.Env, absent)).To(gomega.BeNil(), "env %s should not be copied", absent)
			}

			// The serving container keeps its own env; download auth is a copy.
			if predictorContainer := utils.GetContainerWithName(podSpec, constants.InferenceServiceContainerName); predictorContainer != nil {
				for _, original := range scenario.containers {
					if original.Name != constants.InferenceServiceContainerName {
						continue
					}
					for _, envVar := range original.Env {
						if !hasStorageAuthEnvVar([]corev1.EnvVar{envVar}) {
							continue
						}
						actual := findEnv(predictorContainer.Env, envVar.Name)
						require.NotNil(t, actual, "predictor should still have %s", envVar.Name)
						g.Expect(actual.Value).To(gomega.Equal(envVar.Value))
						g.Expect(actual.ValueFrom).To(gomega.Equal(envVar.ValueFrom))
					}
				}
			}
		})
	}
}

// TestStorageInitializerWithUserDefinedCABundleEnvVars tests that user-defined CA bundle environment variables
// don't conflict with the default CA bundle env vars. This applies the same defensive pattern as issue #4761.
func TestStorageInitializerWithUserDefinedCABundleEnvVars(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scenarios := map[string]struct {
		original             *corev1.Pod
		storageContainerSpec *v1alpha1.StorageContainerSpec
		storageConfig        *kserveTypes.StorageInitializerConfig
		expectedEnvVars      []corev1.EnvVar
	}{
		"UserOverridesCABundleConfigMapNameWithValue": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			storageContainerSpec: &v1alpha1.StorageContainerSpec{
				Container: corev1.Container{
					Env: []corev1.EnvVar{
						{
							Name:  constants.CaBundleConfigMapNameEnvVarKey,
							Value: "user-custom-ca-bundle",
						},
					},
				},
			},
			storageConfig: &kserveTypes.StorageInitializerConfig{
				CpuRequest:              StorageInitializerDefaultCPURequest,
				CpuLimit:                StorageInitializerDefaultCPULimit,
				MemoryRequest:           StorageInitializerDefaultMemoryRequest,
				MemoryLimit:             StorageInitializerDefaultMemoryLimit,
				CaBundleConfigMapName:   "default-ca-bundle",
				CaBundleVolumeMountPath: StorageInitializerDefaultCaBundleVolumeMountPath,
			},
			expectedEnvVars: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
				{Name: constants.CaBundleConfigMapNameEnvVarKey, Value: "user-custom-ca-bundle"},                            // User value preserved
				{Name: constants.CaBundleVolumeMountPathEnvVarKey, Value: StorageInitializerDefaultCaBundleVolumeMountPath}, // Default added
			},
		},
		"UserDefinesCABundleEnvVarWithValueFrom": {
			original: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constants.StorageInitializerSourceUriInternalAnnotationKey: "gs://foo",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: constants.InferenceServiceContainerName,
						},
					},
				},
			},
			storageContainerSpec: &v1alpha1.StorageContainerSpec{
				Container: corev1.Container{
					Env: []corev1.EnvVar{
						{
							Name: constants.CaBundleVolumeMountPathEnvVarKey,
							ValueFrom: &corev1.EnvVarSource{
								ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{Name: "ca-config"},
									Key:                  "mount-path",
								},
							},
						},
					},
				},
			},
			storageConfig: &kserveTypes.StorageInitializerConfig{
				CpuRequest:              StorageInitializerDefaultCPURequest,
				CpuLimit:                StorageInitializerDefaultCPULimit,
				MemoryRequest:           StorageInitializerDefaultMemoryRequest,
				MemoryLimit:             StorageInitializerDefaultMemoryLimit,
				CaBundleConfigMapName:   "default-ca-bundle",
				CaBundleVolumeMountPath: StorageInitializerDefaultCaBundleVolumeMountPath,
			},
			expectedEnvVars: []corev1.EnvVar{
				{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
				{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
				{Name: constants.CaBundleConfigMapNameEnvVarKey, Value: constants.DefaultGlobalCaBundleConfigMapName},
				{
					Name: constants.CaBundleVolumeMountPathEnvVarKey,
					ValueFrom: &corev1.EnvVarSource{
						ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "ca-config"},
							Key:                  "mount-path",
						},
					},
				},
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			params := &StorageInitializerParams{
				Namespace:            "default",
				StorageURIs:          []v1beta1.StorageUri{{Uri: "gs://foo", MountPath: constants.DefaultModelLocalMountPath}},
				IsReadOnly:           true,
				IsLegacyURI:          true,
				PodSpec:              &scenario.original.Spec,
				CredentialBuilder:    credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
				Client:               c,
				Config:               scenario.storageConfig,
				IsvcAnnotations:      map[string]string{},
				StorageSpec:          nil,
				StorageContainerSpec: scenario.storageContainerSpec,
			}

			err := CommonStorageInitialization(t.Context(), params)
			require.NoError(t, err)

			// Find the storage-initializer init container
			var storageInitContainer *corev1.Container
			for i := range scenario.original.Spec.InitContainers {
				if scenario.original.Spec.InitContainers[i].Name == constants.StorageInitializerContainerName {
					storageInitContainer = &scenario.original.Spec.InitContainers[i]
					break
				}
			}

			require.NotNil(t, storageInitContainer, "storage-initializer init container should exist")

			// Verify that the expected environment variables are present
			for _, expectedEnv := range scenario.expectedEnvVars {
				found := false
				for _, actualEnv := range storageInitContainer.Env {
					if actualEnv.Name == expectedEnv.Name {
						found = true
						// Check that the value matches
						if expectedEnv.Value != "" {
							g.Expect(actualEnv.Value).To(gomega.Equal(expectedEnv.Value),
								"Env var %s should have value %s", expectedEnv.Name, expectedEnv.Value)
							g.Expect(actualEnv.ValueFrom).To(gomega.BeNil(),
								"Env var %s should not have ValueFrom when Value is set", expectedEnv.Name)
						} else if expectedEnv.ValueFrom != nil {
							g.Expect(actualEnv.ValueFrom).To(gomega.Equal(expectedEnv.ValueFrom),
								"Env var %s should have correct ValueFrom", expectedEnv.Name)
							g.Expect(actualEnv.Value).To(gomega.BeEmpty(),
								"Env var %s should not have Value when ValueFrom is set", expectedEnv.Name)
						}
						break
					}
				}
				g.Expect(found).To(gomega.BeTrue(), "Expected env var %s not found", expectedEnv.Name)
			}
		})
	}
}

// TestInjectModelcarMultiNode tests the multinode scenario fixes for OCI model storage
func TestInjectModelcarMultiNode(t *testing.T) {
	t.Run("Test InjectModelcar with worker-container only (multi-node scenario)", func(t *testing.T) {
		pod := createTestPodForModelcarWithWorkerContainer()
		injector := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{}}

		err := injector.InjectModelcar(pod)
		require.NoError(t, err)

		// Verify that modelcar was injected for worker container
		modelcarContainer := utils.GetContainerWithName(&pod.Spec, constants.ModelcarContainerName)
		assert.NotNil(t, modelcarContainer, "Modelcar container should be created")

		workerContainer := utils.GetContainerWithName(&pod.Spec, constants.WorkerContainerName)
		assert.NotNil(t, workerContainer, "Worker container should exist")

		// Verify that worker container has the correct volume mounts
		found := false
		for _, mount := range workerContainer.VolumeMounts {
			if mount.Name == constants.StorageInitializerVolumeName {
				found = true
				break
			}
		}
		assert.True(t, found, "Worker container should have storage initializer volume mount")

		// Verify that the volume was created
		assert.Len(t, pod.Spec.Volumes, 1, "Should have exactly one volume")
		assert.Equal(t, constants.StorageInitializerVolumeName, pod.Spec.Volumes[0].Name)
	})

	t.Run("Test InjectModelcar error when no valid container found", func(t *testing.T) {
		pod := createTestPodForModelcarNoValidContainer()
		injector := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{}}

		err := injector.InjectModelcar(pod)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Invalid configuration: cannot find container: kserve-container")
	})

	t.Run("Test InjectModelcar prioritizes kserve-container over worker-container", func(t *testing.T) {
		pod := createTestPodForModelcarWithBothContainers()
		injector := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{}}

		err := injector.InjectModelcar(pod)
		require.NoError(t, err)

		// Both containers should have volume mounts but kserve-container should be prioritized
		kserveContainer := utils.GetContainerWithName(&pod.Spec, constants.InferenceServiceContainerName)
		workerContainer := utils.GetContainerWithName(&pod.Spec, constants.WorkerContainerName)

		assert.NotNil(t, kserveContainer)
		assert.NotNil(t, workerContainer)

		// Check that kserve-container got the volume mount
		kserveHasMount := false
		for _, mount := range kserveContainer.VolumeMounts {
			if mount.Name == constants.StorageInitializerVolumeName {
				kserveHasMount = true
				break
			}
		}
		assert.True(t, kserveHasMount, "kserve-container should have storage initializer volume mount")
	})

	t.Run("Test InjectModelcar with transformer and worker containers", func(t *testing.T) {
		pod := createTestPodForModelcarWithWorkerAndTransformer()
		injector := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{}}

		err := injector.InjectModelcar(pod)
		require.NoError(t, err)

		// Check both worker and transformer containers got volume mounts
		workerContainer := utils.GetContainerWithName(&pod.Spec, constants.WorkerContainerName)
		transformerContainer := utils.GetContainerWithName(&pod.Spec, constants.TransformerContainerName)

		assert.NotNil(t, workerContainer)
		assert.NotNil(t, transformerContainer)

		// Both should have volume mounts
		workerHasMount := false
		for _, mount := range workerContainer.VolumeMounts {
			if mount.Name == constants.StorageInitializerVolumeName {
				workerHasMount = true
				break
			}
		}
		assert.True(t, workerHasMount, "Worker container should have storage initializer volume mount")

		transformerHasMount := false
		for _, mount := range transformerContainer.VolumeMounts {
			if mount.Name == constants.StorageInitializerVolumeName {
				transformerHasMount = true
				break
			}
		}
		assert.True(t, transformerHasMount, "Transformer container should have storage initializer volume mount")
	})
}

// Helper functions for multi-node testing

func createTestPodForModelcarWithWorkerContainer() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				constants.StorageInitializerSourceUriInternalAnnotationKey: constants.OciURIPrefix + "myrepo/mymodelimage",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.WorkerContainerName},
			},
		},
	}
}

func createTestPodForModelcarNoValidContainer() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				constants.StorageInitializerSourceUriInternalAnnotationKey: constants.OciURIPrefix + "myrepo/mymodelimage",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "some-other-container"},
			},
		},
	}
}

func createTestPodForModelcarWithBothContainers() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				constants.StorageInitializerSourceUriInternalAnnotationKey: constants.OciURIPrefix + "myrepo/mymodelimage",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
				{Name: constants.WorkerContainerName},
			},
		},
	}
}

func createTestPodForModelcarWithWorkerAndTransformer() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				constants.StorageInitializerSourceUriInternalAnnotationKey: constants.OciURIPrefix + "myrepo/mymodelimage",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.WorkerContainerName},
				{Name: constants.TransformerContainerName},
			},
		},
	}
}

// TestCommonStorageInitializationWithOciURI tests the fix for issue #5200:
// storageUris with oci:// should inject modelcar and model volume mounts.
func TestCommonStorageInitializationWithOciURI(t *testing.T) {
	t.Run("OCI URI via storageUris injects modelcar", func(t *testing.T) {
		podSpec := corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}

		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: "oci://rhuss/kserving-example-sklearn:1.0", MountPath: constants.DefaultModelLocalMountPath},
			},
			IsReadOnly:      true,
			PodSpec:         &podSpec,
			Config:          &kserveTypes.StorageInitializerConfig{EnableOciImageSource: true},
			IsvcAnnotations: map[string]string{},
			IsLegacyURI:     false,
		}

		err := CommonStorageInitialization(t.Context(), params)
		require.NoError(t, err)

		// Modelcar sidecar container should be injected
		modelcarContainer := utils.GetContainerWithName(&podSpec, constants.ModelcarContainerName)
		assert.NotNil(t, modelcarContainer, "modelcar sidecar container should be injected")

		// Modelcar init container should be injected for pre-fetching
		assert.Len(t, podSpec.InitContainers, 1, "modelcar init container should be injected")
		assert.Equal(t, constants.ModelcarInitContainerName, podSpec.InitContainers[0].Name)

		// ShareProcessNamespace should be enabled
		assert.NotNil(t, podSpec.ShareProcessNamespace)
		assert.True(t, *podSpec.ShareProcessNamespace, "ShareProcessNamespace should be true")

		// User container should have async model init mode env var
		userContainer := utils.GetContainerWithName(&podSpec, constants.InferenceServiceContainerName)
		assert.NotNil(t, userContainer)
		found := false
		for _, env := range userContainer.Env {
			if env.Name == constants.ModelInitModeEnvVarKey && env.Value == "async" {
				found = true
				break
			}
		}
		assert.True(t, found, "user container should have MODEL_INIT_MODE=async env var")

		// Volume should exist
		assert.NotEmpty(t, podSpec.Volumes, "shared volume should be added")
	})

	t.Run("OCI URI via storageUris with transformer injects modelcar for both", func(t *testing.T) {
		podSpec := corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
				{Name: constants.TransformerContainerName},
			},
		}

		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: "oci://rhuss/kserving-example-sklearn:1.0", MountPath: constants.DefaultModelLocalMountPath},
			},
			IsReadOnly:      true,
			PodSpec:         &podSpec,
			Config:          &kserveTypes.StorageInitializerConfig{EnableOciImageSource: true},
			IsvcAnnotations: map[string]string{},
			IsLegacyURI:     false,
		}

		err := CommonStorageInitialization(t.Context(), params)
		require.NoError(t, err)

		// Both user container and transformer container should have volume mounts
		userContainer := utils.GetContainerWithName(&podSpec, constants.InferenceServiceContainerName)
		transformerContainer := utils.GetContainerWithName(&podSpec, constants.TransformerContainerName)
		assert.NotNil(t, userContainer)
		assert.NotNil(t, transformerContainer)
		assert.NotEmpty(t, userContainer.VolumeMounts, "user container should have volume mounts")
		assert.NotEmpty(t, transformerContainer.VolumeMounts, "transformer container should have volume mounts")
	})

	t.Run("Legacy OCI URI path still returns nil (handled by webhook)", func(t *testing.T) {
		podSpec := corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}

		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: "oci://rhuss/kserving-example-sklearn:1.0", MountPath: constants.DefaultModelLocalMountPath},
			},
			IsReadOnly:      true,
			PodSpec:         &podSpec,
			Config:          &kserveTypes.StorageInitializerConfig{EnableOciImageSource: true},
			IsvcAnnotations: map[string]string{},
			IsLegacyURI:     true,
		}

		err := CommonStorageInitialization(t.Context(), params)
		require.NoError(t, err)

		// Should NOT inject modelcar — legacy path is handled by InjectModelcar webhook
		modelcarContainer := utils.GetContainerWithName(&podSpec, constants.ModelcarContainerName)
		assert.Nil(t, modelcarContainer, "legacy path should not inject modelcar directly")
	})

	t.Run("OCI URI via storageUris with worker container only", func(t *testing.T) {
		podSpec := corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.WorkerContainerName},
			},
		}

		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: "oci://myrepo/mymodel:latest", MountPath: constants.DefaultModelLocalMountPath},
			},
			IsReadOnly:      true,
			PodSpec:         &podSpec,
			Config:          &kserveTypes.StorageInitializerConfig{EnableOciImageSource: true},
			IsvcAnnotations: map[string]string{},
			IsLegacyURI:     false,
		}

		err := CommonStorageInitialization(t.Context(), params)
		require.NoError(t, err)

		// Modelcar sidecar should be injected, targeting the worker container
		modelcarContainer := utils.GetContainerWithName(&podSpec, constants.ModelcarContainerName)
		assert.NotNil(t, modelcarContainer, "modelcar sidecar should be injected for worker container")

		// Worker container should have the async env var
		workerContainer := utils.GetContainerWithName(&podSpec, constants.WorkerContainerName)
		assert.NotNil(t, workerContainer)
		found := false
		for _, env := range workerContainer.Env {
			if env.Name == constants.ModelInitModeEnvVarKey && env.Value == "async" {
				found = true
				break
			}
		}
		assert.True(t, found, "worker container should have MODEL_INIT_MODE=async env var")
	})
}

// findEnv returns the env var with the given name, or nil if not present.
func findEnv(envs []corev1.EnvVar, name string) *corev1.EnvVar {
	for i := range envs {
		if envs[i].Name == name {
			return &envs[i]
		}
	}
	return nil
}

// TestMergeContainerSpecs_EnvHandling is a regression test for issue #5516:
// when the storage-initializer init container's env (typically injected from
// the ServiceAccount's storage secret) is merged with a ClusterStorageContainer's
// env, no resulting entry may have both `value` and `valueFrom` set — Kubernetes
// admission rejects such pods. The merge must reconcile by env name so that
// CRD overrides cleanly replace the conflicting field on the target.
func TestMergeContainerSpecs_EnvHandling(t *testing.T) {
	secretKeyRef := func(secret, key string) *corev1.EnvVarSource {
		return &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: secret},
				Key:                  key,
			},
		}
	}
	fieldRef := func(path string) *corev1.EnvVarSource {
		return &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: path}}
	}

	scenarios := map[string]struct {
		targetEnv []corev1.EnvVar
		crdEnv    []corev1.EnvVar
		assert    func(t *testing.T, merged []corev1.EnvVar)
	}{
		"valueFrom overrides value on same name": {
			targetEnv: []corev1.EnvVar{
				{Name: "AWS_ACCESS_KEY_ID", Value: "literal-from-sa-secret"},
				{Name: "AWS_SECRET_ACCESS_KEY", Value: "literal-from-sa-secret"},
			},
			crdEnv: []corev1.EnvVar{
				{Name: "AWS_ACCESS_KEY_ID", ValueFrom: secretKeyRef("my-creds", "access-key")},
			},
			assert: func(t *testing.T, merged []corev1.EnvVar) {
				overridden := findEnv(merged, "AWS_ACCESS_KEY_ID")
				require.NotNil(t, overridden)
				assert.Empty(t, overridden.Value, "Value must be cleared when CRD supplies ValueFrom")
				require.NotNil(t, overridden.ValueFrom)
				require.NotNil(t, overridden.ValueFrom.SecretKeyRef)
				assert.Equal(t, "my-creds", overridden.ValueFrom.SecretKeyRef.Name)
				assert.Equal(t, "access-key", overridden.ValueFrom.SecretKeyRef.Key)

				preserved := findEnv(merged, "AWS_SECRET_ACCESS_KEY")
				require.NotNil(t, preserved)
				assert.Equal(t, "literal-from-sa-secret", preserved.Value)
				assert.Nil(t, preserved.ValueFrom)
			},
		},
		"value overrides valueFrom on same name": {
			targetEnv: []corev1.EnvVar{
				{Name: "AWS_ACCESS_KEY_ID", ValueFrom: secretKeyRef("sa-creds", "access-key")},
			},
			crdEnv: []corev1.EnvVar{
				{Name: "AWS_ACCESS_KEY_ID", Value: "literal-override"},
			},
			assert: func(t *testing.T, merged []corev1.EnvVar) {
				overridden := findEnv(merged, "AWS_ACCESS_KEY_ID")
				require.NotNil(t, overridden)
				assert.Equal(t, "literal-override", overridden.Value)
				assert.Nil(t, overridden.ValueFrom, "ValueFrom must be cleared when CRD supplies a literal Value")
			},
		},
		"disjoint env names with valueFrom in CRD": {
			targetEnv: []corev1.EnvVar{
				{Name: "AWS_ACCESS_KEY_ID", Value: "literal-from-sa-secret"},
				{Name: "AWS_SECRET_ACCESS_KEY", Value: "literal-from-sa-secret"},
				{Name: "S3_ENDPOINT", Value: "https://s3.example.com"},
			},
			crdEnv: []corev1.EnvVar{
				{Name: "CUSTOM_SECRET", ValueFrom: secretKeyRef("custom-secret", "token")},
				{Name: "POD_IP", ValueFrom: fieldRef("status.podIP")},
			},
			assert: func(t *testing.T, merged []corev1.EnvVar) {
				for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "S3_ENDPOINT"} {
					e := findEnv(merged, name)
					require.NotNil(t, e, "credential env %q should be preserved after merge", name)
					assert.NotEmpty(t, e.Value, "credential env %q should retain its literal Value", name)
					assert.Nil(t, e.ValueFrom, "credential env %q must not have ValueFrom set", name)
				}

				customSecret := findEnv(merged, "CUSTOM_SECRET")
				require.NotNil(t, customSecret)
				assert.Empty(t, customSecret.Value)
				require.NotNil(t, customSecret.ValueFrom)
				require.NotNil(t, customSecret.ValueFrom.SecretKeyRef)
				assert.Equal(t, "custom-secret", customSecret.ValueFrom.SecretKeyRef.Name)
				assert.Equal(t, "token", customSecret.ValueFrom.SecretKeyRef.Key)

				podIP := findEnv(merged, "POD_IP")
				require.NotNil(t, podIP)
				assert.Empty(t, podIP.Value)
				require.NotNil(t, podIP.ValueFrom)
				require.NotNil(t, podIP.ValueFrom.FieldRef)
				assert.Equal(t, "status.podIP", podIP.ValueFrom.FieldRef.FieldPath)
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			target := &corev1.Container{
				Name:  constants.StorageInitializerContainerName,
				Image: "kserve/storage-initializer:latest",
				Env:   scenario.targetEnv,
			}
			crd := &corev1.Container{
				Name: "custom-storage-initializer",
				Env:  scenario.crdEnv,
			}

			merged, err := utils.MergeContainerWithPatch(*target, *crd)
			require.NoError(t, err)
			*target = merged

			for _, e := range target.Env {
				if e.Value != "" && e.ValueFrom != nil {
					t.Errorf("env %q has both Value=%q and ValueFrom set; "+
						"Kubernetes admission will reject this", e.Name, e.Value)
				}
			}

			scenario.assert(t, target.Env)
		})
	}
}

func TestApplyConfidentialConfig(t *testing.T) {
	scenarios := map[string]struct {
		initContainer corev1.Container
		annotations   map[string]string
		expectedImage string
		expectedEnvs  map[string]string
	}{
		"no confidential annotation": {
			initContainer: corev1.Container{
				Name:  constants.StorageInitializerContainerName,
				Image: "kserve/storage-initializer:latest",
			},
			annotations:   map[string]string{},
			expectedImage: "kserve/storage-initializer:latest",
			expectedEnvs:  map[string]string{},
		},
		"confidential enabled sets env vars without swapping image": {
			initContainer: corev1.Container{
				Name:  constants.StorageInitializerContainerName,
				Image: "kserve/storage-initializer:latest",
			},
			annotations: map[string]string{
				constants.ConfidentialEnabledAnnotationKey:    "true",
				constants.ConfidentialResourceIdAnnotationKey: "kbs:///default/key/model-key",
			},
			expectedImage: "kserve/storage-initializer:latest",
			expectedEnvs: map[string]string{
				constants.ConfidentialEnabledEnvVar:    "true",
				constants.ConfidentialResourceIdEnvVar: "kbs:///default/key/model-key",
			},
		},
		"confidential enabled without resourceId": {
			initContainer: corev1.Container{
				Name:  constants.StorageInitializerContainerName,
				Image: "kserve/storage-initializer:latest",
			},
			annotations: map[string]string{
				constants.ConfidentialEnabledAnnotationKey: "true",
			},
			expectedImage: "kserve/storage-initializer:latest",
			expectedEnvs: map[string]string{
				constants.ConfidentialEnabledEnvVar: "true",
			},
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			container := scenario.initContainer.DeepCopy()
			applyConfidentialConfig(container, scenario.annotations)

			assert.Equal(t, scenario.expectedImage, container.Image, "unexpected image")

			envMap := make(map[string]string)
			for _, env := range container.Env {
				envMap[env.Name] = env.Value
			}
			for key, expectedVal := range scenario.expectedEnvs {
				assert.Equal(t, expectedVal, envMap[key], "unexpected env var %s", key)
			}
			// Ensure no unexpected confidential env vars
			for _, env := range container.Env {
				if env.Name == constants.ConfidentialEnabledEnvVar || env.Name == constants.ConfidentialResourceIdEnvVar {
					_, expected := scenario.expectedEnvs[env.Name]
					assert.True(t, expected, "unexpected env var %s", env.Name)
				}
			}
		})
	}
}

// TestInjectModelcarOciNative verifies that InjectModelcar dispatches oci+native:// URIs
// to the ImageVolume materializer and produces the expected pod mutations.
func TestInjectModelcarOciNative(t *testing.T) {
	t.Run("oci+native:// annotation mounts ImageVolume", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					constants.StorageInitializerSourceUriInternalAnnotationKey: constants.OciNativeURIPrefix + "registry.io/mymodel:v1",
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: constants.InferenceServiceContainerName},
				},
			},
		}
		mi := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{}}
		err := mi.InjectModelcar(pod)
		require.NoError(t, err)
		var imgVol *corev1.Volume
		for i := range pod.Spec.Volumes {
			if pod.Spec.Volumes[i].Image != nil {
				imgVol = &pod.Spec.Volumes[i]
				break
			}
		}
		require.NotNil(t, imgVol, "pod should have an ImageVolume")
		assert.Equal(t, "registry.io/mymodel:v1", imgVol.Image.Reference)
		c := utils.GetContainerWithName(&pod.Spec, constants.InferenceServiceContainerName)
		require.NotNil(t, c)
		var found bool
		for _, m := range c.VolumeMounts {
			if m.Name == imgVol.Name {
				found = true
				assert.True(t, m.ReadOnly)
				break
			}
		}
		assert.True(t, found, "kserve-container should have VolumeMount for the ImageVolume")
	})

	t.Run("bare oci:// with OciModelMode=native mounts ImageVolume", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					constants.StorageInitializerSourceUriInternalAnnotationKey: constants.OciURIPrefix + "registry.io/mymodel:v1",
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: constants.InferenceServiceContainerName},
				},
			},
		}
		mi := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{OciModelMode: kserveTypes.OciModelModeNative}}
		err := mi.InjectModelcar(pod)
		require.NoError(t, err)
		var imgVol *corev1.Volume
		for i := range pod.Spec.Volumes {
			if pod.Spec.Volumes[i].Image != nil {
				imgVol = &pod.Spec.Volumes[i]
				break
			}
		}
		require.NotNil(t, imgVol, "pod should have an ImageVolume")
		assert.Equal(t, "registry.io/mymodel:v1", imgVol.Image.Reference)
	})

	t.Run("bare oci:// with enableModelcar=true still uses modelcar (backcompat)", func(t *testing.T) {
		pod := createTestPodForModelcar()
		mi := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{EnableOciImageSource: true}}
		err := mi.InjectModelcar(pod)
		require.NoError(t, err)
		modelcarContainer := utils.GetContainerWithName(&pod.Spec, constants.ModelcarContainerName)
		assert.NotNil(t, modelcarContainer, "modelcar sidecar should be injected for backcompat path")
	})
}

// TestCommonStorageInitializationWithOciNativeURI verifies dispatch for oci+native:// in the storageUris path.
func TestCommonStorageInitializationWithOciNativeURI(t *testing.T) {
	t.Run("oci+native:// storageUri mounts ImageVolume", func(t *testing.T) {
		podSpec := corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}
		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: constants.OciNativeURIPrefix + "registry.io/mymodel:v1", MountPath: constants.DefaultModelLocalMountPath},
			},
			PodSpec:         &podSpec,
			Config:          &kserveTypes.StorageInitializerConfig{},
			IsvcAnnotations: map[string]string{},
			IsLegacyURI:     false,
		}
		err := CommonStorageInitialization(t.Context(), params)
		require.NoError(t, err)
		var imgVol *corev1.Volume
		for i := range podSpec.Volumes {
			if podSpec.Volumes[i].Image != nil {
				imgVol = &podSpec.Volumes[i]
				break
			}
		}
		require.NotNil(t, imgVol, "podSpec should have an ImageVolume after oci+native:// dispatch")
		assert.Equal(t, "registry.io/mymodel:v1", imgVol.Image.Reference)
	})

	t.Run("bare oci:// with OciModelMode=native mounts ImageVolume", func(t *testing.T) {
		podSpec := corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}
		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: constants.OciURIPrefix + "registry.io/mymodel:v1", MountPath: constants.DefaultModelLocalMountPath},
			},
			PodSpec:         &podSpec,
			Config:          &kserveTypes.StorageInitializerConfig{OciModelMode: kserveTypes.OciModelModeNative},
			IsvcAnnotations: map[string]string{},
			IsLegacyURI:     false,
		}
		err := CommonStorageInitialization(t.Context(), params)
		require.NoError(t, err)
		var imgVol *corev1.Volume
		for i := range podSpec.Volumes {
			if podSpec.Volumes[i].Image != nil {
				imgVol = &podSpec.Volumes[i]
				break
			}
		}
		require.NotNil(t, imgVol, "podSpec should have an ImageVolume after oci:// native dispatch")
		assert.Equal(t, "registry.io/mymodel:v1", imgVol.Image.Reference)
	})

	t.Run("oci+native:// legacy path returns nil (handled by annotation webhook)", func(t *testing.T) {
		podSpec := corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}
		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: constants.OciNativeURIPrefix + "registry.io/mymodel:v1", MountPath: constants.DefaultModelLocalMountPath},
			},
			PodSpec:         &podSpec,
			Config:          &kserveTypes.StorageInitializerConfig{},
			IsvcAnnotations: map[string]string{},
			IsLegacyURI:     true,
		}
		err := CommonStorageInitialization(t.Context(), params)
		require.NoError(t, err)
	})
}

// TestCommonStorageInitializationSkipsOciNativeURI is a regression test for the
// bug where oci+native:// URIs were not matched by the strings.HasPrefix("oci://")
// guard and fell through into CreateInitContainerWithConfig, causing
// resource.MustParse("") to panic with an empty StorageInitializerConfig.
func TestCommonStorageInitializationSkipsOciNativeURI(t *testing.T) {
	cfg := &kserveTypes.StorageInitializerConfig{
		Image:         "kserve/storage-initializer:latest",
		CpuRequest:    "100m",
		CpuLimit:      "1",
		MemoryRequest: "200Mi",
		MemoryLimit:   "1Gi",
	}
	podSpec := corev1.PodSpec{
		Containers: []corev1.Container{
			{Name: constants.InferenceServiceContainerName},
		},
	}
	params := &StorageInitializerParams{
		Namespace: "default",
		StorageURIs: []v1beta1.StorageUri{
			{Uri: constants.OciNativeURIPrefix + "registry.io/mymodel:v1", MountPath: constants.DefaultModelLocalMountPath},
		},
		PodSpec:         &podSpec,
		Config:          cfg,
		IsvcAnnotations: map[string]string{},
		IsLegacyURI:     false,
	}
	require.NotPanics(t, func() {
		err := CommonStorageInitialization(t.Context(), params)
		require.NoError(t, err)
	}, "CommonStorageInitialization must not panic for oci+native:// URIs")

	// The URI must be routed to the native handler (ImageVolume), not an init container.
	assert.Empty(t, podSpec.InitContainers, "oci+native:// must not produce a storage-initializer init container")
	var imgVol *corev1.Volume
	for i := range podSpec.Volumes {
		if podSpec.Volumes[i].Image != nil {
			imgVol = &podSpec.Volumes[i]
			break
		}
	}
	require.NotNil(t, imgVol, "oci+native:// must produce an ImageVolume on the pod spec")
}

func requireOciCsiModel(t *testing.T, spec *corev1.PodSpec, containerNames ...string) {
	t.Helper()
	require.Len(t, spec.Volumes, 1, "only the CSI volume is expected")
	vol := spec.Volumes[0]
	require.NotNil(t, vol.CSI, "model volume must be an inline CSI volume")
	assert.Equal(t, constants.OciCsiDriverName, vol.CSI.Driver)
	require.NotNil(t, vol.CSI.ReadOnly)
	assert.True(t, *vol.CSI.ReadOnly)
	assert.Equal(t, map[string]string{constants.OciCsiReferenceAttribute: "registry.io/org/mymodel:v1"}, vol.CSI.VolumeAttributes)
	assert.Empty(t, spec.InitContainers, "csi mode must not add init containers")
	assert.Nil(t, spec.ShareProcessNamespace, "csi mode must not share the process namespace")
	for _, name := range containerNames {
		c := utils.GetContainerWithName(spec, name)
		require.NotNil(t, c, name)
		assert.Equal(t, []corev1.VolumeMount{{Name: vol.Name, MountPath: constants.DefaultModelLocalMountPath, ReadOnly: true}}, c.VolumeMounts, name)
	}
	assert.Len(t, spec.Containers, len(containerNames), "csi mode must not add sidecars")
}

func TestInjectModelcarOciCsi(t *testing.T) {
	tests := []struct {
		name   string
		uri    string
		config *kserveTypes.StorageInitializerConfig
	}{
		{
			name:   "oci+csi:// annotation",
			uri:    constants.OciCsiURIPrefix + "registry.io/org/mymodel:v1",
			config: &kserveTypes.StorageInitializerConfig{},
		},
		{
			name:   "bare oci:// with OciModelMode=csi",
			uri:    constants.OciURIPrefix + "registry.io/org/mymodel:v1",
			config: &kserveTypes.StorageInitializerConfig{OciModelMode: kserveTypes.OciModelModeCsi},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{constants.StorageInitializerSourceUriInternalAnnotationKey: tc.uri},
				},
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: constants.InferenceServiceContainerName},
					{Name: constants.TransformerContainerName},
				}},
			}
			mi := &StorageInitializerInjector{config: tc.config}
			require.NoError(t, mi.InjectModelcar(pod))
			requireOciCsiModel(t, &pod.Spec, constants.InferenceServiceContainerName, constants.TransformerContainerName)

			require.NoError(t, mi.InjectModelcar(pod), "re-invocation must be idempotent")
			requireOciCsiModel(t, &pod.Spec, constants.InferenceServiceContainerName, constants.TransformerContainerName)
		})
	}
}

func TestInjectModelcarOciCsiCustomDriverName(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{constants.StorageInitializerSourceUriInternalAnnotationKey: constants.OciCsiURIPrefix + "registry.io/org/mymodel:v1"},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: constants.InferenceServiceContainerName}}},
	}
	mi := &StorageInitializerInjector{config: &kserveTypes.StorageInitializerConfig{OciCsiDriverName: "model.csi.example.org"}}
	require.NoError(t, mi.InjectModelcar(pod))

	require.Len(t, pod.Spec.Volumes, 1)
	require.NotNil(t, pod.Spec.Volumes[0].CSI)
	assert.Equal(t, "model.csi.example.org", pod.Spec.Volumes[0].CSI.Driver)
	assert.Equal(t, map[string]string{constants.OciCsiReferenceAttribute: "registry.io/org/mymodel:v1"}, pod.Spec.Volumes[0].CSI.VolumeAttributes)
	assert.Empty(t, pod.Spec.InitContainers)
}

func TestCommonStorageInitializationOciCsi(t *testing.T) {
	cfg := &kserveTypes.StorageInitializerConfig{
		Image:         "kserve/storage-initializer:latest",
		CpuRequest:    "100m",
		CpuLimit:      "1",
		MemoryRequest: "200Mi",
		MemoryLimit:   "1Gi",
	}
	csiCfg := *cfg
	csiCfg.OciModelMode = kserveTypes.OciModelModeCsi

	tests := []struct {
		name   string
		uri    string
		config *kserveTypes.StorageInitializerConfig
	}{
		{name: "oci+csi:// storageUri", uri: constants.OciCsiURIPrefix + "registry.io/org/mymodel:v1", config: cfg},
		{name: "bare oci:// with OciModelMode=csi", uri: constants.OciURIPrefix + "registry.io/org/mymodel:v1", config: &csiCfg},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			podSpec := corev1.PodSpec{Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
				{Name: constants.TransformerContainerName},
			}}
			params := &StorageInitializerParams{
				Namespace:       "default",
				StorageURIs:     []v1beta1.StorageUri{{Uri: tc.uri, MountPath: constants.DefaultModelLocalMountPath}},
				PodSpec:         &podSpec,
				Config:          tc.config,
				IsvcAnnotations: map[string]string{},
			}
			require.NoError(t, CommonStorageInitialization(t.Context(), params))
			requireOciCsiModel(t, &podSpec, constants.InferenceServiceContainerName, constants.TransformerContainerName)
		})
	}

	t.Run("legacy path leaves the pod to InjectModelcar", func(t *testing.T) {
		podSpec := corev1.PodSpec{Containers: []corev1.Container{{Name: constants.InferenceServiceContainerName}}}
		params := &StorageInitializerParams{
			Namespace:       "default",
			StorageURIs:     []v1beta1.StorageUri{{Uri: constants.OciCsiURIPrefix + "registry.io/org/mymodel:v1", MountPath: constants.DefaultModelLocalMountPath}},
			PodSpec:         &podSpec,
			Config:          cfg,
			IsvcAnnotations: map[string]string{},
			IsLegacyURI:     true,
		}
		require.NoError(t, CommonStorageInitialization(t.Context(), params))
		assert.Empty(t, podSpec.Volumes)
		assert.Empty(t, podSpec.InitContainers)
	})

	t.Run("two oci+csi:// sources under one parent are allowed without OciModelMode=csi", func(t *testing.T) {
		podSpec := corev1.PodSpec{Containers: []corev1.Container{{Name: constants.InferenceServiceContainerName}}}
		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: constants.OciCsiURIPrefix + "registry.io/org/a:v1", MountPath: "/mnt/models/a"},
				{Uri: constants.OciCsiURIPrefix + "registry.io/org/b:v1", MountPath: "/mnt/models/b"},
			},
			PodSpec:         &podSpec,
			Config:          cfg,
			IsvcAnnotations: map[string]string{},
		}
		require.NoError(t, CommonStorageInitialization(t.Context(), params))
		assert.Len(t, podSpec.Volumes, 2)
		assert.Empty(t, podSpec.InitContainers)
	})

	t.Run("downloads under a read-only csi mount are rejected", func(t *testing.T) {
		podSpec := corev1.PodSpec{Containers: []corev1.Container{{Name: constants.InferenceServiceContainerName}}}
		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: constants.OciCsiURIPrefix + "registry.io/org/a:v1", MountPath: constants.DefaultModelLocalMountPath},
				{Uri: "s3://bucket/adapter-a", MountPath: constants.DefaultModelLocalMountPath + "/adapter-a"},
				{Uri: "s3://bucket/adapter-b", MountPath: constants.DefaultModelLocalMountPath + "/adapter-b"},
			},
			PodSpec:         &podSpec,
			Config:          cfg,
			IsvcAnnotations: map[string]string{},
		}
		err := CommonStorageInitialization(t.Context(), params)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read-only CSI volume")
		assert.Empty(t, podSpec.InitContainers)
	})

	t.Run("a download below a read-only csi mount gets its own volume", func(t *testing.T) {
		podSpec := corev1.PodSpec{Containers: []corev1.Container{{Name: constants.InferenceServiceContainerName}}}
		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: constants.OciCsiURIPrefix + "registry.io/org/a:v1", MountPath: constants.DefaultModelLocalMountPath},
				{Uri: "s3://bucket/adapter", MountPath: constants.DefaultModelLocalMountPath + "/adapter"},
			},
			CredentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
			PodSpec:           &podSpec,
			Config:            cfg,
			IsvcAnnotations:   map[string]string{},
		}
		require.NoError(t, CommonStorageInitialization(t.Context(), params))
		assert.Len(t, podSpec.InitContainers, 1)
		assert.Len(t, podSpec.Volumes, 2)
	})

	t.Run("same mount path across mixed modes is rejected", func(t *testing.T) {
		podSpec := corev1.PodSpec{Containers: []corev1.Container{{Name: constants.InferenceServiceContainerName}}}
		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: constants.OciCsiURIPrefix + "registry.io/org/a:v1", MountPath: "/mnt/models/base"},
				{Uri: constants.OciNativeURIPrefix + "registry.io/org/b:v1", MountPath: "/mnt/models/base"},
			},
			PodSpec:         &podSpec,
			Config:          cfg,
			IsvcAnnotations: map[string]string{},
		}
		err := CommonStorageInitialization(t.Context(), params)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "more than once")
	})

	t.Run("two oci+fetch:// sources under one parent are allowed with modelcar default", func(t *testing.T) {
		podSpec := corev1.PodSpec{Containers: []corev1.Container{{Name: constants.InferenceServiceContainerName}}}
		params := &StorageInitializerParams{
			Namespace: "default",
			StorageURIs: []v1beta1.StorageUri{
				{Uri: constants.OciFetchURIPrefix + "registry.io/org/a:v1", MountPath: "/mnt/models/a"},
				{Uri: constants.OciFetchURIPrefix + "registry.io/org/b:v1", MountPath: "/mnt/models/b"},
			},
			PodSpec:         &podSpec,
			Config:          cfg,
			IsvcAnnotations: map[string]string{},
		}
		require.NoError(t, CommonStorageInitialization(t.Context(), params))
	})
}

func TestModelVolumeSource(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	ctx := context.Background()

	storageClassName := "fast-nvme"

	baseConfig := &kserveTypes.StorageInitializerConfig{
		CpuRequest:    StorageInitializerDefaultCPURequest,
		CpuLimit:      StorageInitializerDefaultCPULimit,
		MemoryRequest: StorageInitializerDefaultMemoryRequest,
		MemoryLimit:   StorageInitializerDefaultMemoryLimit,
	}

	makePodSpec := func() *corev1.PodSpec {
		return &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.InferenceServiceContainerName},
			},
		}
	}

	// Use a PVC URI so credential injection is skipped — we only care about the
	// VolumeSource selection logic tested here.
	pvcURI := "pvc://my-pvc/models"

	t.Run("nil ModelVolumeSource uses emptyDir for non-PVC shared volume", func(t *testing.T) {
		cfg := *baseConfig
		cfg.ModelVolumeSource = nil
		podSpec := makePodSpec()
		err := CommonStorageInitialization(ctx, &StorageInitializerParams{
			Namespace:         "default",
			StorageURIs:       []v1beta1.StorageUri{{Uri: pvcURI, MountPath: constants.DefaultModelLocalMountPath}},
			IsReadOnly:        true,
			PodSpec:           podSpec,
			CredentialBuilder: &credentials.CredentialBuilder{},
			Config:            &cfg,
			IsvcAnnotations:   map[string]string{},
			IsLegacyURI:       true,
		})
		g.Expect(err).ToNot(gomega.HaveOccurred())
		var modelVol *corev1.Volume
		for i := range podSpec.Volumes {
			if podSpec.Volumes[i].Name == constants.PvcSourceMountName {
				modelVol = &podSpec.Volumes[i]
				break
			}
		}
		g.Expect(modelVol).ToNot(gomega.BeNil(), "PVC volume must be present")
		g.Expect(modelVol.PersistentVolumeClaim).ToNot(gomega.BeNil())
		g.Expect(modelVol.PersistentVolumeClaim.ClaimName).To(gomega.Equal("my-pvc"))
	})

	t.Run("ephemeral VolumeClaimTemplate from ModelVolumeSource wired through injector", func(t *testing.T) {
		cfg := *baseConfig
		cfg.ModelVolumeSource = &corev1.VolumeSource{
			Ephemeral: &corev1.EphemeralVolumeSource{
				VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
						StorageClassName: &storageClassName,
					},
				},
			},
		}
		podSpec := makePodSpec()
		s3URI := "s3://my-bucket/model"
		params := &StorageInitializerParams{
			Namespace:         "default",
			StorageURIs:       []v1beta1.StorageUri{{Uri: s3URI, MountPath: constants.DefaultModelLocalMountPath}},
			IsReadOnly:        true,
			PodSpec:           podSpec,
			CredentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
			Client:            c,
			Config:            &cfg,
			IsvcAnnotations:   map[string]string{},
			IsLegacyURI:       false,
		}
		err := CommonStorageInitialization(ctx, params)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		volumeName := utils.GetVolumeNameFromPath(constants.DefaultModelLocalMountPath)
		var modelVol *corev1.Volume
		for i := range podSpec.Volumes {
			if podSpec.Volumes[i].Name == volumeName {
				modelVol = &podSpec.Volumes[i]
				break
			}
		}
		g.Expect(modelVol).ToNot(gomega.BeNil(), "model staging volume must exist")
		g.Expect(modelVol.Ephemeral).ToNot(gomega.BeNil(), "volume must be ephemeral")
		g.Expect(modelVol.EmptyDir).To(gomega.BeNil())
		g.Expect(modelVol.Ephemeral.VolumeClaimTemplate.Spec.StorageClassName).To(
			gomega.HaveValue(gomega.Equal("fast-nvme")),
		)
	})

	t.Run("per-service volume named kserve-provision-location is preserved", func(t *testing.T) {
		cfg := *baseConfig
		cfg.ModelVolumeSource = &corev1.VolumeSource{
			Ephemeral: &corev1.EphemeralVolumeSource{
				VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					},
				},
			},
		}
		userSC := "user-storage-class"
		podSpec := makePodSpec()
		podSpec.Volumes = []corev1.Volume{
			{
				Name: constants.StorageInitializerVolumeName,
				VolumeSource: corev1.VolumeSource{
					Ephemeral: &corev1.EphemeralVolumeSource{
						VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
							Spec: corev1.PersistentVolumeClaimSpec{
								StorageClassName: &userSC,
							},
						},
					},
				},
			},
		}
		params := &StorageInitializerParams{
			Namespace:         "default",
			StorageURIs:       []v1beta1.StorageUri{{Uri: "s3://bucket/model", MountPath: constants.DefaultModelLocalMountPath}},
			IsReadOnly:        true,
			PodSpec:           podSpec,
			CredentialBuilder: credentials.NewCredentialBuilder(c, clientset, &corev1.ConfigMap{Data: map[string]string{}}),
			Client:            c,
			Config:            &cfg,
			IsvcAnnotations:   map[string]string{},
			IsLegacyURI:       true,
		}
		err := CommonStorageInitialization(ctx, params)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		var modelVol *corev1.Volume
		for i := range podSpec.Volumes {
			if podSpec.Volumes[i].Name == constants.StorageInitializerVolumeName {
				modelVol = &podSpec.Volumes[i]
				break
			}
		}
		g.Expect(modelVol).ToNot(gomega.BeNil())
		g.Expect(modelVol.Ephemeral.VolumeClaimTemplate.Spec.StorageClassName).To(
			gomega.HaveValue(gomega.Equal("user-storage-class")),
			"user-defined per-service volume must not be overwritten by ModelVolumeSource",
		)
	})

	t.Run("pvc:// storageUri ignores ModelVolumeSource", func(t *testing.T) {
		cfg := *baseConfig
		cfg.ModelVolumeSource = &corev1.VolumeSource{
			Ephemeral: &corev1.EphemeralVolumeSource{
				VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					},
				},
			},
		}
		podSpec := makePodSpec()
		err := CommonStorageInitialization(ctx, &StorageInitializerParams{
			Namespace:         "default",
			StorageURIs:       []v1beta1.StorageUri{{Uri: pvcURI, MountPath: constants.DefaultModelLocalMountPath}},
			IsReadOnly:        true,
			PodSpec:           podSpec,
			CredentialBuilder: &credentials.CredentialBuilder{},
			Config:            &cfg,
			IsvcAnnotations:   map[string]string{},
			IsLegacyURI:       true,
		})
		g.Expect(err).ToNot(gomega.HaveOccurred())
		var modelVol *corev1.Volume
		for i := range podSpec.Volumes {
			if podSpec.Volumes[i].Name == constants.PvcSourceMountName {
				modelVol = &podSpec.Volumes[i]
				break
			}
		}
		g.Expect(modelVol).ToNot(gomega.BeNil(), "PVC volume must be present")
		g.Expect(modelVol.PersistentVolumeClaim).ToNot(gomega.BeNil(), "must be a PVC volume, not ephemeral")
		g.Expect(modelVol.PersistentVolumeClaim.ClaimName).To(gomega.Equal("my-pvc"))
		g.Expect(modelVol.Ephemeral).To(gomega.BeNil(), "ModelVolumeSource must not override pvc:// URI")
	})
}
