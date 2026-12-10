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

// Package manageropts adjusts controller-runtime manager options on top of
// what a controller package builds. Distribution builds use it for API types
// upstream does not know about.
package manageropts

import (
	"errors"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Option changes manager options. Each option owns the fields it touches, so
// callers compose options without knowing where controller-runtime keeps them.
// An option that needs discovery closes over the rest config.
type Option func(*ctrl.Options) error

// Apply runs opts in order and stops at the first error.
func Apply(o *ctrl.Options, opts ...Option) error {
	for _, opt := range opts {
		if err := opt(o); err != nil {
			return err
		}
	}
	return nil
}

// WithSchemes registers additional API types in the manager scheme.
func WithSchemes(addToScheme ...func(*runtime.Scheme) error) Option {
	return func(o *ctrl.Options) error {
		// A nil scheme falls back to the client-go global one; never register there.
		if o.Scheme == nil {
			return errors.New("manager options have no scheme")
		}
		for _, add := range addToScheme {
			if err := add(o.Scheme); err != nil {
				return err
			}
		}
		return nil
	}
}

// WithDirectReads reads objs from the API server instead of the cache. Use it
// for types the process reads but never watches: with ReaderFailOnMissingInformer
// their cached reads fail instead of starting an informer.
func WithDirectReads(objs ...client.Object) Option {
	return func(o *ctrl.Options) error {
		if o.Client.Cache == nil {
			o.Client.Cache = &client.CacheOptions{}
		}
		o.Client.Cache.DisableFor = append(o.Client.Cache.DisableFor, objs...)
		return nil
	}
}
