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

// Package integration defines the contract between the kserve-integrations manager and the
// integrations it hosts, and the registry the manager selects enabled integrations from.
package integration

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
)

// Integration connects KServe workloads, such as InferenceServices and LLMInferenceServices, to an
// external system through controllers and webhooks that run in the shared kserve-integrations
// manager.
type Integration interface {
	// Name identifies the integration in the --integrations flag.
	Name() string
	// AddToScheme registers the API types the integration reads or writes, other than the
	// KServe and client-go types the manager registers for every integration.
	AddToScheme(scheme *runtime.Scheme) error
	// SetupWithManager registers the integration's field indexes, controllers and webhooks.
	SetupWithManager(ctx context.Context, mgr ctrl.Manager) error
}

// Registry holds the integrations compiled into the manager, keyed by name.
type Registry struct {
	integrations map[string]Integration
}

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{integrations: map[string]Integration{}}
}

// Register adds i to the registry. It fails when i has an empty name or its name is taken.
func (r *Registry) Register(i Integration) error {
	name := i.Name()
	if name == "" {
		return errors.New("integration name is empty")
	}
	if _, ok := r.integrations[name]; ok {
		return fmt.Errorf("integration %q is already registered", name)
	}
	r.integrations[name] = i
	return nil
}

// Names returns the registered integration names in sorted order.
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.integrations))
	for name := range r.integrations {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Select returns the integrations with the given names, in the given order and without
// duplicates. It fails when a name is not registered.
func (r *Registry) Select(names []string) ([]Integration, error) {
	selected := make([]Integration, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		i, ok := r.integrations[name]
		if !ok {
			return nil, fmt.Errorf("unknown integration %q; registered integrations: %v", name, r.Names())
		}
		seen[name] = true
		selected = append(selected, i)
	}
	return selected, nil
}
