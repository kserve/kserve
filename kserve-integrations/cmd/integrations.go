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

package main

import (
	"strings"

	"github.com/kserve/kserve/kserve-integrations/pkg/integration"
)

// newRegistry returns the registry of the integrations compiled into this binary.
func newRegistry() (*integration.Registry, error) {
	r := integration.NewRegistry()
	for _, i := range []integration.Integration{
		// Integrations are listed here.
	} {
		if err := r.Register(i); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// splitNames splits a comma-separated list of integration names, dropping blanks.
func splitNames(s string) []string {
	names := []string{}
	for _, name := range strings.Split(s, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}
