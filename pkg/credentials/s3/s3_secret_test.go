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

package s3

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestS3Secret(t *testing.T) {
	scenarios := map[string]struct {
		config   S3Config
		secret   *corev1.Secret
		expected []corev1.EnvVar
	}{
		"S3SecretAnnotationEnvs": {
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
					Annotations: map[string]string{ //nolint:gosec // G101: fake test credential
						InferenceServiceS3SecretEndpointAnnotation: "s3.aws.com",
					},
				},
			},
			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSAccessKeyIdName,
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSSecretAccessKeyName,
						},
					},
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "https://s3.aws.com",
				},
			},
		},

		"S3SecretDataEnvs": {
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
				},
				Data: map[string][]byte{
					S3Endpoint: []byte("s3.aws.com"),
				},
			},
			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSAccessKeyIdName,
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSSecretAccessKeyName,
						},
					},
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "https://s3.aws.com",
				},
			},
		},

		"S3SecretAnnotationHttpsOverrideEnvs": {
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
					Annotations: map[string]string{ //nolint:gosec // G101: fake test credential
						InferenceServiceS3SecretEndpointAnnotation: "s3.aws.com",
						InferenceServiceS3SecretHttpsAnnotation:    "0",
						InferenceServiceS3SecretSSLAnnotation:      "0",
					},
				},
			},

			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSAccessKeyIdName,
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSSecretAccessKeyName,
						},
					},
				},
				{
					Name:  S3UseHttps,
					Value: "0",
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "http://s3.aws.com",
				},
				{
					Name:  S3VerifySSL,
					Value: "0",
				},
			},
		},

		"S3SecretDataHttpsOverrideEnvs": {
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
				},
				Data: map[string][]byte{
					S3Endpoint:  []byte("s3.aws.com"),
					S3UseHttps:  []byte("0"),
					S3VerifySSL: []byte("0"),
				},
			},

			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSAccessKeyIdName,
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSSecretAccessKeyName,
						},
					},
				},
				{
					Name:  S3UseHttps,
					Value: "0",
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "http://s3.aws.com",
				},
				{
					Name:  S3VerifySSL,
					Value: "0",
				},
			},
		},

		"S3SecretAnnotationEndpointWithProtocol": {
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
					Annotations: map[string]string{ //nolint:gosec // G101: fake test credential
						InferenceServiceS3SecretEndpointAnnotation: "https://s3.aws.com",
						InferenceServiceS3SecretHttpsAnnotation:    "0",
						InferenceServiceS3SecretSSLAnnotation:      "1",
					},
				},
			},

			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSAccessKeyIdName,
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSSecretAccessKeyName,
						},
					},
				},
				{
					Name:  S3UseHttps,
					Value: "1",
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "https://s3.aws.com",
				},
				{
					Name:  S3VerifySSL,
					Value: "1",
				},
			},
		},

		"S3SecretDataEndpointWithProtocol": {
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
				},
				Data: map[string][]byte{
					S3Endpoint:  []byte("http://s3.aws.com"),
					S3UseHttps:  []byte("1"),
					S3VerifySSL: []byte("0"),
				},
			},

			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSAccessKeyIdName,
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSSecretAccessKeyName,
						},
					},
				},
				{
					Name:  S3UseHttps,
					Value: "0",
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "http://s3.aws.com",
				},
				{
					Name:  S3VerifySSL,
					Value: "0",
				},
			},
		},

		"S3SecretAnnotationEnvsWithAnonymousCredentials": {
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
					Annotations: map[string]string{ //nolint:gosec // G101: fake test credential
						InferenceServiceS3SecretEndpointAnnotation: "s3.aws.com",
						InferenceServiceS3UseAnonymousCredential:   "true",
					},
				},
			},
			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSAccessKeyIdName,
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSSecretAccessKeyName,
						},
					},
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "https://s3.aws.com",
				},
				{
					Name:  AWSAnonymousCredential,
					Value: "true",
				},
			},
		},

		"S3SecretDataEnvsWithAnonymousCredentials": {
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
				},
				Data: map[string][]byte{
					S3Endpoint:             []byte("s3.aws.com"),
					AWSAnonymousCredential: []byte("true"),
				},
			},
			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSAccessKeyIdName,
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: AWSSecretAccessKeyName,
						},
					},
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "https://s3.aws.com",
				},
				{
					Name:  AWSAnonymousCredential,
					Value: "true",
				},
			},
		},

		"S3Config": {
			config: S3Config{
				S3AccessKeyIDName:     "test-keyId",
				S3SecretAccessKeyName: "test-access-key",
				S3UseHttps:            "0",
				S3Endpoint:            "s3.aws.com",
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
				},
			},
			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: "test-keyId",
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: "test-access-key",
						},
					},
				},
				{
					Name:  S3UseHttps,
					Value: "0",
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "http://s3.aws.com",
				},
			},
		},

		"S3ConfigWithProtocol": {
			config: S3Config{
				S3AccessKeyIDName:     "test-keyId",
				S3SecretAccessKeyName: "test-access-key",
				S3UseHttps:            "1",
				S3Endpoint:            "http://s3.aws.com",
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: "s3-secret",
				},
			},
			expected: []corev1.EnvVar{
				{
					Name: AWSAccessKeyId,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: "test-keyId",
						},
					},
				},
				{
					Name: AWSSecretAccessKey,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "s3-secret",
							},
							Key: "test-access-key",
						},
					},
				},
				{
					Name:  S3UseHttps,
					Value: "0",
				},
				{
					Name:  S3Endpoint,
					Value: "s3.aws.com",
				},
				{
					Name:  AWSEndpointUrl,
					Value: "http://s3.aws.com",
				},
			},
		},
	}

	for name, scenario := range scenarios {
		envs := BuildSecretEnvs(scenario.secret, &scenario.config)

		if diff := cmp.Diff(scenario.expected, envs); diff != "" {
			t.Errorf("Test %q unexpected result (-want +got): %v", name, diff)
		}
	}
}

func TestS3SessionToken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		config  S3Config
		keys    []string
		wantKey string
	}{
		{
			name:    "legacy key names",
			keys:    []string{AWSAccessKeyIdName, AWSSecretAccessKeyName, AWSSessionTokenName},
			wantKey: "awsSessionToken",
		},
		{
			name: "standard AWS keys with an existing ConfigMap",
			config: S3Config{
				S3AccessKeyIDName:     AWSAccessKeyId,
				S3SecretAccessKeyName: AWSSecretAccessKey,
			},
			keys:    []string{AWSAccessKeyId, AWSSecretAccessKey, AWSSessionToken},
			wantKey: "AWS_SESSION_TOKEN",
		},
		{
			name:    "configured names take precedence",
			config:  S3Config{S3AccessKeyIDName: "id", S3SecretAccessKeyName: "key", S3SessionTokenName: "sts"},
			keys:    []string{"id", "key", "sts", AWSSessionToken},
			wantKey: "sts",
		},
		{
			name:   "missing configured token does not fall back to other keys",
			config: S3Config{S3SessionTokenName: "sts"},
			keys:   []string{AWSAccessKeyIdName, AWSSecretAccessKeyName, AWSSessionToken, AWSSessionTokenName},
		},
		{name: "static credentials", keys: []string{AWSAccessKeyIdName, AWSSecretAccessKeyName}},
		{name: "missing access key ID", keys: []string{AWSSecretAccessKeyName, AWSSessionTokenName}},
		{name: "missing secret access key", keys: []string{AWSAccessKeyIdName, AWSSessionTokenName}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "s3-secret"},
				Data:       map[string][]byte{},
			}
			for _, key := range tc.keys {
				secret.Data[key] = []byte("test-value")
			}

			var got, want []corev1.EnvVar
			for _, env := range BuildSecretEnvs(secret, &tc.config) {
				if env.Name == "AWS_SESSION_TOKEN" {
					got = append(got, env)
				}
			}
			if tc.wantKey != "" {
				want = []corev1.EnvVar{{
					Name: "AWS_SESSION_TOKEN",
					ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: secret.Name},
						Key:                  tc.wantKey,
					}},
				}}
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("unexpected session token (-want +got): %s", diff)
			}
		})
	}
}
