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
	"encoding/csv"
	"path"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

// flowControlFeatureGate is the EPP gate that turns on flow control
// (llm-d-router pkg/epp/flowcontrol.FeatureGate).
const flowControlFeatureGate = "flowControl"

// shells run their -c script with flags the controller cannot read.
var shells = []string{"sh", "bash", "ash", "dash", "zsh"}

// schedulerFlowControlState reports the flowControl gate as the EPP resolves
// it from the "main" container: featureGates in the config, then every
// --feature-gates value, the last entry naming the gate deciding, and any
// invalid value failing start-up (llm-d-router v1.0.0
// pkg/epp/config/loader). The kubelet expands $(VAR) references, so a value
// holding one cannot be read here.
func schedulerFlowControlState(containers []corev1.Container) v1alpha2.FlowControlState {
	idx := slices.IndexFunc(containers, func(c corev1.Container) bool { return c.Name == "main" })
	if idx < 0 {
		return v1alpha2.FlowControlUnknown
	}
	main := containers[idx]
	if len(main.Command) > 0 && slices.Contains(shells, path.Base(main.Command[0])) {
		return v1alpha2.FlowControlUnknown
	}

	var configText, configFile string
	var gateFlags []string
	tokens := slices.Concat(main.Command, main.Args)
	for i := 0; i < len(tokens) && tokens[i] != "--"; i++ {
		name, value, inline := strings.Cut(tokens[i], "=")
		_, isConfig := schedulerConfigFlags[name]
		if !isConfig && name != "--feature-gates" {
			continue
		}
		if !inline {
			if i+1 == len(tokens) {
				break
			}
			i++
			value = tokens[i]
		}
		if _, isText := inlineConfigTextFlags[name]; isText {
			configText = value
		} else if isConfig {
			configFile = value
		} else {
			gateFlags = append(gateFlags, value)
		}
	}

	state := v1alpha2.FlowControlDisabled
	var cfg struct {
		FeatureGates []string `json:"featureGates"`
	}
	if configFile != "" || strings.Contains(configText, "$(") || yaml.Unmarshal([]byte(configText), &cfg) != nil {
		state = v1alpha2.FlowControlUnknown
		cfg.FeatureGates = nil
	}
	gates := cfg.FeatureGates
	for _, value := range gateFlags {
		entries, err := readGatesAsCSV(value)
		if err != nil {
			return v1alpha2.FlowControlUnknown
		}
		gates = append(gates, entries...)
	}

	for _, gate := range gates {
		parts := strings.Split(gate, "=")
		switch {
		case strings.Contains(gate, "$("):
			state = v1alpha2.FlowControlUnknown
		case parts[0] != flowControlFeatureGate:
		case len(parts) == 1:
			state = v1alpha2.FlowControlEnabled
		default:
			on, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(parts[1])))
			if err != nil {
				return v1alpha2.FlowControlUnknown
			}
			state = v1alpha2.FlowControlDisabled
			if on {
				state = v1alpha2.FlowControlEnabled
			}
		}
	}
	return state
}

// readGatesAsCSV splits a --feature-gates value as pflag's StringSlice does.
func readGatesAsCSV(value string) ([]string, error) {
	if value == "" {
		return nil, nil
	}
	return csv.NewReader(strings.NewReader(value)).Read()
}
