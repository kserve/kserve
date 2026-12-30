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
	"context"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

// AnnotationDisableModelServerTLS turns TLS to the model pods off for one service
// where the cluster-wide toggle is on. Read from spec.annotations, so a preset can
// carry it. The scheduler's own endpoint and the tokenizer keep following the toggle.
const AnnotationDisableModelServerTLS = constants.DisableModelServerTLSAnnotationKey

// modelServerTLSEnabled reports whether the model pods of a service serve TLS:
// the cluster-wide toggle is on and the service has not turned it off.
func modelServerTLSEnabled(annotations map[string]string, cfg *Config) bool {
	if cfg == nil || !cfg.EnableTLS {
		return false
	}
	return !modelServerTLSTurnedOff(annotations)
}

// modelServerTLSTurnedOff reports whether the service asks for no TLS to its model pods.
func modelServerTLSTurnedOff(annotations map[string]string) bool {
	return strings.EqualFold(strings.TrimSpace(annotations[AnnotationDisableModelServerTLS]), constants.DisableModelServerTLSTrue)
}

// renderConfig renders the merged config. The presets read one TLS value for both
// hops, so for a service with TLS to its model pods off spec.router.scheduler (the
// scheduler and the tokenizer) keeps the cluster-wide value and the rest gets none.
func renderConfig(llmSvc *v1alpha2.LLMInferenceService, llmSvcCfg *v1alpha2.LLMInferenceServiceConfig, reconcilerConfig *Config) (*v1alpha2.LLMInferenceServiceConfig, error) {
	if reconcilerConfig == nil || !reconcilerConfig.EnableTLS ||
		modelServerTLSEnabled(llmSvcCfg.Spec.Annotations, reconcilerConfig) {
		return ReplaceVariables(llmSvc, llmSvcCfg, reconcilerConfig)
	}

	withoutTLS := *reconcilerConfig
	withoutTLS.EnableTLS = false
	rendered, err := ReplaceVariables(llmSvc, llmSvcCfg, &withoutTLS)
	if err != nil || rendered.Spec.Router == nil || rendered.Spec.Router.Scheduler == nil {
		return rendered, err
	}

	withClusterTLS, err := ReplaceVariables(llmSvc, llmSvcCfg, reconcilerConfig)
	if err != nil {
		return withClusterTLS, err
	}
	rendered.Spec.Router.Scheduler = withClusterTLS.Spec.Router.Scheduler
	dropSchedulerMetricsScheme(rendered.Spec.Router.Scheduler)
	return rendered, nil
}

// dropSchedulerMetricsScheme removes --model-server-metrics-scheme, which the
// scheduler preset renders from the cluster-wide TLS value, so the scheduler
// scrapes the model pods with its default scheme, http.
func dropSchedulerMetricsScheme(scheduler *v1alpha2.SchedulerSpec) {
	if scheduler == nil || scheduler.Template == nil {
		return
	}
	c := utils.GetContainerWithName(scheduler.Template, mainContainerName)
	if c == nil {
		return
	}
	names := map[string]bool{modelServerMetricsSchemeFlag: true}
	if filtered, extracted := filterArgs(c.Command, names); len(extracted) > 0 {
		c.Command = filtered
	}
	if filtered, extracted := filterArgs(c.Args, names); len(extracted) > 0 {
		c.Args = filtered
	}
}

// withoutMetricsDataSourceHTTPS removes an https scheme from every metrics-data-source
// plugin, so the scheduler scrapes the model pods with its default scheme, http.
func withoutMetricsDataSourceHTTPS(_ context.Context, u *unstructured.Unstructured) error {
	val, _, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	if err != nil {
		return err
	}
	plugins, _ := val.([]interface{})
	for _, plugin := range plugins {
		pluginMap, ok := plugin.(map[string]interface{})
		if !ok || pluginMap["type"] != metricsDataSourcePlugin {
			continue
		}
		params, _ := pluginMap["parameters"].(map[string]interface{})
		if scheme, _ := params["scheme"].(string); strings.EqualFold(scheme, "https") {
			delete(params, "scheme")
		}
	}
	return nil
}
