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
	"cmp"

	corev1 "k8s.io/api/core/v1"

	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

/*
For a quick reference about AWS ENV variables:
AWS Cli: https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-envvars.html
Boto: https://boto3.amazonaws.com/v1/documentation/api/latest/guide/configuration.html#using-environment-variables
*/
const (
	AWSAccessKeyId         = "AWS_ACCESS_KEY_ID"
	AWSSecretAccessKey     = "AWS_SECRET_ACCESS_KEY" // #nosec G101
	AWSSessionToken        = "AWS_SESSION_TOKEN"     // #nosec G101
	AWSAccessKeyIdName     = "awsAccessKeyID"
	AWSSecretAccessKeyName = "awsSecretAccessKey"
	AWSSessionTokenName    = "awsSessionToken"
	AWSEndpointUrl         = "AWS_ENDPOINT_URL"
	AWSRegion              = "AWS_DEFAULT_REGION"
	S3Endpoint             = "S3_ENDPOINT"
	S3UseHttps             = "S3_USE_HTTPS"
	S3VerifySSL            = "S3_VERIFY_SSL"
	S3UseVirtualBucket     = "S3_USER_VIRTUAL_BUCKET"
	S3UseAccelerate        = "S3_USE_ACCELERATE"
	AWSAnonymousCredential = "awsAnonymousCredential"
	AWSCABundle            = "AWS_CA_BUNDLE"
	AWSCABundleConfigMap   = "AWS_CA_BUNDLE_CONFIGMAP"
)

type S3Config struct {
	S3AccessKeyIDName        string `json:"s3AccessKeyIDName,omitempty"`
	S3SecretAccessKeyName    string `json:"s3SecretAccessKeyName,omitempty"`
	S3SessionTokenName       string `json:"s3SessionTokenName,omitempty"`
	S3Endpoint               string `json:"s3Endpoint,omitempty"`
	S3UseHttps               string `json:"s3UseHttps,omitempty"`
	S3Region                 string `json:"s3Region,omitempty"`
	S3VerifySSL              string `json:"s3VerifySSL,omitempty"`
	S3UseVirtualBucket       string `json:"s3UseVirtualBucket,omitempty"`
	S3UseAccelerate          string `json:"s3UseAccelerate,omitempty"`
	S3UseAnonymousCredential string `json:"s3UseAnonymousCredential,omitempty"`
	S3CABundleConfigMap      string `json:"s3CABundleConfigMap,omitempty"`
	S3CABundle               string `json:"s3CABundle,omitempty"`
}

var (
	InferenceServiceS3SecretEndpointAnnotation    = constants.KServeAPIGroupName + "/" + "s3-endpoint"
	InferenceServiceS3SecretRegionAnnotation      = constants.KServeAPIGroupName + "/" + "s3-region"
	InferenceServiceS3SecretSSLAnnotation         = constants.KServeAPIGroupName + "/" + "s3-verifyssl"
	InferenceServiceS3SecretHttpsAnnotation       = constants.KServeAPIGroupName + "/" + "s3-usehttps"
	InferenceServiceS3UseVirtualBucketAnnotation  = constants.KServeAPIGroupName + "/" + "s3-usevirtualbucket"
	InferenceServiceS3UseAccelerateAnnotation     = constants.KServeAPIGroupName + "/" + "s3-useaccelerate"
	InferenceServiceS3UseAnonymousCredential      = constants.KServeAPIGroupName + "/" + "s3-useanoncredential"
	InferenceServiceS3CABundleConfigMapAnnotation = constants.KServeAPIGroupName + "/" + "s3-cabundle-configmap"
	InferenceServiceS3CABundleAnnotation          = constants.KServeAPIGroupName + "/" + "s3-cabundle"
)

func BuildSecretEnvs(secret *corev1.Secret, s3Config *S3Config) []corev1.EnvVar {
	return MergeSecretEnvs(nil, secret, s3Config)
}

// MergeSecretEnvs keeps existing credentials and lets Secret settings override service account settings.
func MergeSecretEnvs(envs []corev1.EnvVar, secret *corev1.Secret, cfg *S3Config) []corev1.EnvVar {
	idKey := cmp.Or(cfg.S3AccessKeyIDName, AWSAccessKeyIdName)
	secretKey := cmp.Or(cfg.S3SecretAccessKeyName, AWSSecretAccessKeyName)
	tokenKey := cmp.Or(cfg.S3SessionTokenName, AWSSessionToken)
	// Older ConfigMaps omit the token name. Accept the legacy camel-case naming convention too.
	if _, ok := secret.Data[tokenKey]; !ok && cfg.S3SessionTokenName == "" {
		tokenKey = AWSSessionTokenName
	}

	// A preset key can select a later Secret in the service account. Keep the pair and its STS token together.
	if acceptsSecretKey(envs, AWSAccessKeyId, secret.Name, idKey) &&
		acceptsSecretKey(envs, AWSSecretAccessKey, secret.Name, secretKey) {
		envs = utils.AppendEnvVarIfNotExists(envs,
			secretEnv(AWSAccessKeyId, secret.Name, idKey),
			secretEnv(AWSSecretAccessKey, secret.Name, secretKey),
		)
		_, hasID := secret.Data[idKey]
		_, hasSecretKey := secret.Data[secretKey]
		if _, hasToken := secret.Data[tokenKey]; hasToken && hasID && hasSecretKey {
			envs = utils.AppendEnvVarIfNotExists(envs, secretEnv(AWSSessionToken, secret.Name, tokenKey))
		}
	}
	return utils.MergeEnvs(envs, BuildS3EnvVars(secret.Annotations, &secret.Data, cfg))
}

func secretEnv(name, secretName, key string) corev1.EnvVar {
	return corev1.EnvVar{
		Name: name,
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
				Key:                  key,
			},
		},
	}
}

func acceptsSecretKey(envs []corev1.EnvVar, name, secretName, key string) bool {
	for _, env := range envs {
		if env.Name != name {
			continue
		}
		if env.ValueFrom == nil || env.ValueFrom.SecretKeyRef == nil {
			return false
		}
		ref := env.ValueFrom.SecretKeyRef
		if ref.Name != secretName || ref.Key != key {
			return false
		}
	}
	return true
}
