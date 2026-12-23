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

package inferenceservice

import (
	"context"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/kubeutil"
)

// logger for the mutating webhook.
var mutatorLogger = logf.Log.WithName("inferenceservice-v1beta1-mutating-webhook")

// InferenceServiceDefaulter is responsible for setting default values on the InferenceService
// when created or updated.
type InferenceServiceDefaulter struct{}

// +kubebuilder:webhook:path=/mutate-inferenceservices,mutating=true,failurePolicy=fail,groups=serving.kserve.io,resources=inferenceservices,verbs=create;update,versions=v1beta1,name=inferenceservice.kserve-webhook-server.defaulter
var _ admission.Defaulter[*v1beta1.InferenceService] = &InferenceServiceDefaulter{}

func (d *InferenceServiceDefaulter) Default(ctx context.Context, isvc *v1beta1.InferenceService) error {
	mutatorLogger.Info("Defaulting InferenceService", "namespace", isvc.Namespace, "isvc", isvc.Spec.Predictor)
	cfg, err := config.GetConfig()
	if err != nil {
		mutatorLogger.Error(err, "unable to set up client config")
		return err
	}
	clientSet, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		mutatorLogger.Error(err, "unable to create clientSet")
		return err
	}
	configMap, err := kubeutil.GetInferenceServiceConfigMap(ctx, clientSet)
	if err != nil {
		mutatorLogger.Error(err, "unable to get configmap", "name", constants.InferenceServiceConfigMapName, "namespace", constants.KServeNamespace)
		return err
	}
	isvcConfig, err := v1beta1.NewInferenceServicesConfig(configMap)
	if err != nil {
		return err
	}
	deployConfig, err := v1beta1.NewDeployConfig(configMap)
	if err != nil {
		return err
	}
	localModelConfig, err := v1beta1.NewLocalModelConfig(configMap)
	if err != nil {
		return err
	}
	securityConfig, err := v1beta1.NewSecurityConfig(configMap)
	if err != nil {
		return err
	}

	_, localModelDisabledForIsvc := isvc.Annotations[constants.DisableLocalModelKey]
	var models *v1alpha1.LocalModelCacheList
	var nsModels *v1alpha1.LocalModelNamespaceCacheList
	if !localModelDisabledForIsvc && localModelConfig.Enabled {
		modelScheme := runtime.NewScheme()
		if err := v1alpha1.AddToScheme(modelScheme); err != nil {
			return err
		}
		var c client.Client
		if c, err = client.New(cfg, client.Options{Scheme: modelScheme}); err != nil {
			mutatorLogger.Error(err, "Failed to start client")
			return err
		}
		models = &v1alpha1.LocalModelCacheList{}
		if err := c.List(ctx, models); err != nil {
			mutatorLogger.Error(err, "Cannot List local models")
			return err
		}
		// List namespace-scoped LocalModelNamespaceCache in the ISVC's namespace
		nsModels = &v1alpha1.LocalModelNamespaceCacheList{}
		if err := c.List(ctx, nsModels, client.InNamespace(isvc.Namespace)); err != nil {
			mutatorLogger.Error(err, "Cannot List namespace-scoped local models", "namespace", isvc.Namespace)
			return err
		}
	}

	isvc.DefaultInferenceService(isvcConfig, deployConfig, securityConfig, models, nsModels)
	return nil
}
