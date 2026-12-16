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
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func TestSchedulerFlowControlState(t *testing.T) {
	const (
		on      = v1alpha2.FlowControlEnabled
		off     = v1alpha2.FlowControlDisabled
		unknown = v1alpha2.FlowControlUnknown
		gateOn  = "featureGates: [flowControl]\n"
		file    = "/etc/epp/config.yaml"
	)
	tests := []struct {
		name    string
		command []string
		args    []string
		want    v1alpha2.FlowControlState
	}{
		{"no config flag", nil, nil, off},
		{"config gate on", nil, []string{"--config-text", gateOn}, on},
		{"config gate off", nil, []string{"--config-text", "featureGates: [flowControl=false]"}, off},
		{"config without the gate", nil, []string{"--config-text", "featureGates: [haPopulateNonLeaderDatastore]"}, off},
		{"config as JSON", nil, []string{"--config-text", `{"featureGates":["flowControl"]}`}, on},
		{"config in = form", nil, []string{"--config-text=" + gateOn}, on},
		{"last config text wins", nil, []string{"--config-text", gateOn, "--config-text", "plugins: []"}, off},
		{"config does not parse", nil, []string{"--config-text", "featureGates: flowControl: ["}, unknown},
		{"config holds a variable", nil, []string{"--config-text", "featureGates: [$(GATES)]"}, unknown},
		{"config file", nil, []string{"--config-file", file}, unknown},
		{"config file, flag decides", nil, []string{"--config-file", file, "--feature-gates=flowControl"}, on},
		{"flag on", nil, []string{"--feature-gates", "flowControl"}, on},
		{"flag over config", nil, []string{"--config-text", gateOn, "--feature-gates=flowControl=false"}, off},
		{"flag in command over config in args", []string{"/app/epp", "--feature-gates=flowControl=false"}, []string{"--config-text", gateOn}, off},
		{"csv list", nil, []string{"--feature-gates=haPopulateNonLeaderDatastore=false,flowControl"}, on},
		{"quoted csv", nil, []string{`--feature-gates="flowControl=true"`}, on},
		{"unparseable csv", nil, []string{"--config-text", gateOn, `--feature-gates="flowControl`}, unknown},
		{"repeated flags, last wins", nil, []string{"--feature-gates=flowControl", "--feature-gates=flowControl=false"}, off},
		{"value case and spaces", nil, []string{"--feature-gates=flowControl= tRuE"}, on},
		{"invalid value", nil, []string{"--feature-gates=flowControl=yes"}, unknown},
		{"invalid value before a valid one", nil, []string{"--feature-gates=flowControl=yes,flowControl"}, unknown},
		{"invalid value in config", nil, []string{"--config-text", "featureGates: [flowControl=maybe]", "--feature-gates=flowControl"}, unknown},
		{"flag holds a variable", nil, []string{"--config-text", gateOn, "--feature-gates=$(EPP_GATES)"}, unknown},
		{"later flag decides after a variable", nil, []string{"--feature-gates=$(EPP_GATES)", "--feature-gates=flowControl"}, on},
		{"later entry decides after a variable", nil, []string{"--feature-gates=$(EPP_GATES),flowControl"}, on},
		{"empty flag value", nil, []string{"--config-text", gateOn, "--feature-gates="}, on},
		{"flag as the last token", nil, []string{"--config-text", gateOn, "--feature-gates"}, on},
		{"after the end of flags", nil, []string{"--", "--feature-gates=flowControl"}, off},
		{"shell script", []string{"/bin/sh", "-c"}, []string{"exec /app/epp --feature-gates=flowControl"}, unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			containers := []corev1.Container{
				{Name: "tokenizer", Args: []string{"--feature-gates=flowControl"}},
				{Name: "main", Command: tt.command, Args: tt.args},
			}
			if got := schedulerFlowControlState(containers); got != tt.want {
				t.Errorf("schedulerFlowControlState(command %q, args %q) = %q, want %q", tt.command, tt.args, got, tt.want)
			}
		})
	}

	t.Run("no main container", func(t *testing.T) {
		containers := []corev1.Container{{Name: "epp", Args: []string{"--feature-gates=flowControl"}}}
		if got := schedulerFlowControlState(containers); got != unknown {
			t.Errorf("schedulerFlowControlState() = %q, want %q", got, unknown)
		}
	})
}
