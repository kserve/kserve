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

package fixture

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"

	"github.com/kserve/kserve/pkg/testing"

	"k8s.io/utils/ptr"

	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"
)

const (
	defaultGatewayClass = "istio"
)

func RequiredResources(ctx context.Context, c client.Client, ns string) {
	gomega.Expect(c.Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: ns,
		},
	})).To(gomega.Succeed())

	gomega.Expect(c.Create(ctx, InferenceServiceCfgMap(ns))).To(gomega.Succeed())

	for _, preset := range SharedConfigPresets(ns) {
		gomega.Expect(c.Create(ctx, preset)).To(gomega.Succeed())
	}

	gomega.Expect(c.Create(ctx, DefaultGateway(ns))).To(gomega.Succeed())
	gomega.Expect(c.Create(ctx, DefaultGatewayClass())).To(gomega.Succeed())
}

func DefaultGateway(ns string) *gwapiv1.Gateway {
	defaultGateway := Gateway(constants.GatewayName,
		InNamespace[*gwapiv1.Gateway](ns),
		WithClassName(defaultGatewayClass),
		WithInfrastructureLabels("serving.kserve.io/gateway", constants.GatewayName),
		WithListeners(gwapiv1.Listener{
			Name:     "http",
			Port:     80,
			Protocol: gwapiv1.HTTPProtocolType,
			AllowedRoutes: &gwapiv1.AllowedRoutes{
				Namespaces: &gwapiv1.RouteNamespaces{
					From: ptr.To(gwapiv1.NamespacesFromAll),
				},
			},
		}),
	)

	return defaultGateway
}

func DefaultGatewayClass() *gwapiv1.GatewayClass {
	return &gwapiv1.GatewayClass{
		ObjectMeta: metav1.ObjectMeta{
			Name: defaultGatewayClass,
		},
		Spec: gwapiv1.GatewayClassSpec{
			ControllerName: "istio.io/gateway-controller",
		},
	}
}

func InferenceServiceCfgMap(ns string) *corev1.ConfigMap {
	return InferenceServiceCfgMapWithUrlScheme(ns, "")
}

// SetIngressConfigKey sets one key in the ingress section of an
// inferenceservice-config ConfigMap; a nil value removes the key.
func SetIngressConfigKey(cm *corev1.ConfigMap, key string, value any) {
	var ingress map[string]any
	if err := json.Unmarshal([]byte(cm.Data["ingress"]), &ingress); err != nil {
		panic(err) // For test fixtures, panic is acceptable
	}
	if value == nil {
		delete(ingress, key)
	} else {
		ingress[key] = value
	}
	raw, err := json.Marshal(ingress)
	if err != nil {
		panic(err)
	}
	cm.Data["ingress"] = string(raw)
}

// PatchIngressConfigKey applies SetIngressConfigKey to the live
// inferenceservice-config ConfigMap.
func PatchIngressConfigKey(ctx context.Context, c client.Client, key string, value any) {
	ginkgo.GinkgoHelper()
	cm := &corev1.ConfigMap{}
	gomega.Expect(c.Get(ctx, types.NamespacedName{
		Name:      constants.InferenceServiceConfigMapName,
		Namespace: constants.KServeNamespace,
	}, cm)).To(gomega.Succeed())
	patch := client.MergeFrom(cm.DeepCopy())
	SetIngressConfigKey(cm, key, value)
	gomega.Expect(c.Patch(ctx, cm, patch)).To(gomega.Succeed())
}

// PatchLLMISVCFeatureGates sets the feature gates in the "llmisvc" key of the live
// inferenceservice-config ConfigMap; nil removes the key, turning every gate off.
func PatchLLMISVCFeatureGates(ctx context.Context, c client.Client, gates map[string]bool) {
	ginkgo.GinkgoHelper()
	cm := &corev1.ConfigMap{}
	gomega.Expect(c.Get(ctx, types.NamespacedName{
		Name:      constants.InferenceServiceConfigMapName,
		Namespace: constants.KServeNamespace,
	}, cm)).To(gomega.Succeed())
	patch := client.MergeFrom(cm.DeepCopy())
	if gates == nil {
		delete(cm.Data, "llmisvc")
	} else {
		raw, err := json.Marshal(map[string]any{"featureGates": gates})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		cm.Data["llmisvc"] = string(raw)
	}
	gomega.Expect(c.Patch(ctx, cm, patch)).To(gomega.Succeed())
}

func InferenceServiceCfgMapWithUrlScheme(ns, urlScheme string) *corev1.ConfigMap {
	urlSchemeConfig := ""
	if urlScheme != "" {
		urlSchemeConfig = `,"urlScheme": "` + urlScheme + `"`
	}
	configs := map[string]string{
		"ingress": `{
				"enableGatewayApi": true,
				"enableLLMInferenceServiceTLS": true,
				"kserveIngressGateway": "kserve/kserve-ingress-gateway",
				"ingressGateway": "knative-serving/knative-ingress-gateway",
				"localGateway": "knative-serving/knative-local-gateway",
				"localGatewayService": "knative-local-gateway.istio-system.svc.cluster.local",
				"additionalIngressDomains": ["additional.example.com"]` + urlSchemeConfig + `
			}`,
		"storageInitializer": `{
				"memoryRequest": "100Mi",
				"memoryLimit": "1Gi",
				"cpuRequest": "100m",
				"cpuLimit": "1",
				"cpuModelcar": "10m",
				"memoryModelcar": "15Mi",
				"enableModelcar": true
			}`,
		"credentials": `{
				"s3": {
					"s3AccessKeyIDName": "AWS_ACCESS_KEY_ID",
					"s3SecretAccessKeyName": "AWS_SECRET_ACCESS_KEY"
				}
			}`,
	} // #nosec G101
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      constants.InferenceServiceConfigMapName,
			Namespace: ns,
		},
		Data: configs,
	}

	return configMap
}

// SharedConfigPresets loads preset files shared as kustomize manifests that are stored in projects config.
// Every file prefixed with `config-` is treated as such
func SharedConfigPresets(ns string) []*v1alpha2.LLMInferenceServiceConfig {
	configDir := filepath.Join(testing.ProjectRoot(), "config", "llmisvcconfig")
	var configs []*v1alpha2.LLMInferenceServiceConfig
	root, err := os.OpenRoot(configDir)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	defer root.Close()
	err = filepath.Walk(configDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(info.Name(), ".yaml") || !strings.HasPrefix(info.Name(), "config-") {
			return nil
		}

		relPath, err := filepath.Rel(configDir, path)
		if err != nil {
			return err
		}
		data, err := root.ReadFile(relPath)
		if err != nil {
			return err
		}

		config := &v1alpha2.LLMInferenceServiceConfig{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns,
			},
		}
		if err := yaml.Unmarshal(data, config); err != nil {
			return err
		}

		configs = append(configs, config)

		return nil
	})
	gomega.Expect(err).NotTo(gomega.HaveOccurred())

	return configs
}
