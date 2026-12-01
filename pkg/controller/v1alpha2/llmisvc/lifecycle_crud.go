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

package llmisvc

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// clientWithRecorder combines the client and event recorder interfaces
// This allows CRUD operations to both modify resources and emit events
type clientWithRecorder interface {
	client.Client
	record.EventRecorder
}

// Create creates a new Kubernetes resource and emits an event on the owner
// This provides a standardized way to create owned resources with proper event logging
func Create[O client.Object, T client.Object](ctx context.Context, c clientWithRecorder, owner O, expected T) error {
	if err := c.Create(ctx, expected); err != nil {
		return fmt.Errorf("failed to create %s %s/%s: %w", logLineForObject(expected), expected.GetNamespace(), expected.GetName(), err)
	}

	if !reflect.ValueOf(owner).IsNil() {
		c.Eventf(owner, corev1.EventTypeNormal, "Created", "Created %s %s/%s", logLineForObject(expected), expected.GetNamespace(), expected.GetName())
	}

	return nil
}

// ignoreMissing reports whether a read error only means the object is not there:
// plain NotFound, an API the cluster does not serve (NoMatch), or a strict-cache
// rejection that discovery confirms belongs to an uninstalled optional API.
// Optional APIs (e.g. LeaderWorkerSet, HTTPRoute) only get an informer when their
// CRD is present at startup, so with ReaderFailOnMissingInformer their cached
// reads fail with ErrResourceNotCached before discovery runs. A missing informer
// for an installed API is not ignored, so cache-policy regressions still surface.
func ignoreMissing(c client.Client, err error) bool {
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return true
	}
	var notCached *cache.ErrResourceNotCached
	if !errors.As(err, &notCached) {
		return false
	}
	_, mappingErr := c.RESTMapper().RESTMapping(notCached.GVK.GroupKind(), notCached.GVK.Version)
	return meta.IsNoMatchError(mappingErr)
}

// Delete safely deletes a Kubernetes resource with ownership validation
// It ensures only the owner can delete the resource and handles garbage collection properly
func Delete[O client.Object, T client.Object](ctx context.Context, c clientWithRecorder, owner O, expected T) error {
	typeLogLine := logLineForObject(expected)
	hasOwner := !reflect.ValueOf(owner).IsNil()

	existing := expected.DeepCopyObject().(T)
	if err := c.Get(ctx, client.ObjectKeyFromObject(expected), existing); err != nil {
		if ignoreMissing(c, err) {
			return nil
		}
		return fmt.Errorf("failed to get %s %s/%s: %w", typeLogLine, expected.GetNamespace(), expected.GetName(), err)
	}

	if !existing.GetDeletionTimestamp().IsZero() {
		return nil
	}

	// Use namespace presence as a proxy for "is namespaced" to avoid the extra
	// Scheme/RESTMapper lookups that apiutil.IsObjectNamespaced requires.
	// Cluster-scoped resources (e.g. ClusterRoleBinding) always have an empty namespace.
	if hasOwner && existing.GetNamespace() != "" {
		if !metav1.IsControlledBy(existing, owner) {
			return fmt.Errorf("cannot delete %s %s/%s: not owned by %s %s/%s",
				typeLogLine, existing.GetNamespace(), existing.GetName(),
				logLineForObject(owner), owner.GetNamespace(), owner.GetName())
		}
		if !owner.GetDeletionTimestamp().IsZero() {
			return nil // GC will handle
		}
	}

	if err := c.Delete(ctx, existing); err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return nil // already deleted
		}
		return fmt.Errorf("failed to delete %s %s/%s: %w", typeLogLine, expected.GetNamespace(), expected.GetName(), err)
	}

	if hasOwner {
		c.Eventf(owner, corev1.EventTypeNormal, "Deleted", "Deleted %s %s/%s", typeLogLine, expected.GetNamespace(), expected.GetName())
	}
	return nil
}

// Reconcile ensures a resource exists and matches the expected state
// It creates the resource if it doesn't exist, or updates it if it differs from expected state
func Reconcile[O client.Object, T client.Object](ctx context.Context, c clientWithRecorder, owner O, empty, expected T, isEqual SemanticEqual[T], opts ...UpdateOption[T]) error {
	typeLogLine := logLineForObject(expected)

	// Try to fetch the current state of the resource
	curr := empty.DeepCopyObject().(T)
	if err := c.Get(ctx, client.ObjectKeyFromObject(expected), curr); err != nil {
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("failed to get %s %s/%s: %w", typeLogLine, expected.GetNamespace(), expected.GetName(), err)
		}
		// Resource doesn't exist, create it
		return Create(ctx, c, owner, expected)
	}
	// Resource exists, update it if necessary
	return Update(ctx, c, owner, curr, expected, isEqual, opts...)
}

// Update modifies an existing Kubernetes resource to match the expected state
// It validates ownership and only updates if the resource has actually changed
func Update[O client.Object, T client.Object](ctx context.Context, c clientWithRecorder, owner O, curr, expected T, isEqual SemanticEqual[T], opts ...UpdateOption[T]) error {
	changed, err := PrepareUpdate(ctx, c, owner, curr, expected, isEqual, opts...)
	if err != nil || !changed {
		return err
	}
	log.FromContext(ctx).V(2).Info("Updating "+logLineForObject(expected),
		"expected", expected,
		"curr", curr,
	)
	return CommitUpdate(ctx, c, owner, expected)
}

// PrepareUpdate is the first half of Update: it checks ownership, dry-runs
// expected against the API server so it carries the server defaults, and
// reports whether it differs from curr. expected is left ready for
// CommitUpdate. Callers that update several objects together use it to
// validate all of them, with one dry-run each, before writing any.
func PrepareUpdate[O client.Object, T client.Object](ctx context.Context, c clientWithRecorder, owner O, curr, expected T, isEqual SemanticEqual[T], opts ...UpdateOption[T]) (bool, error) {
	options := &updateOptions[T]{}
	for _, opt := range opts {
		opt(options)
	}

	typeLogLine := logLineForObject(expected)
	isOwnerNil := reflect.ValueOf(owner).IsNil()

	ownerLogLine := ""
	if !isOwnerNil {
		ownerLogLine = logLineForObject(owner)
	}

	if isNamespaced, err := apiutil.IsObjectNamespaced(expected, c.Scheme(), c.RESTMapper()); err != nil {
		return false, fmt.Errorf("failed to resolve if resource is namespaced %s: %w", typeLogLine, err)
	} else if isNamespaced && !isOwnerNil {
		if !metav1.IsControlledBy(curr, owner) {
			return false, fmt.Errorf("failed to update %s %s/%s: it is not controlled by %s %s/%s",
				typeLogLine,
				curr.GetNamespace(), curr.GetName(),
				ownerLogLine,
				owner.GetNamespace(), owner.GetName(),
			)
		}
	}

	expectedGiven := expected.DeepCopyObject().(T)

	expected.SetResourceVersion(curr.GetResourceVersion())

	// Apply before dry-run mutations (e.g., carry over immutable fields from curr)
	for _, fn := range options.beforeDryRunFns {
		if err := fn(expected, curr); err != nil {
			return false, err
		}
	}

	if err := c.Update(ctx, expected, client.DryRunAll); err != nil {
		return false, fmt.Errorf("failed to get defaults for %s %s/%s: %w", typeLogLine, expected.GetNamespace(), expected.GetName(), err)
	}

	// Apply after dry-run mutations (e.g., preserve fields from curr)
	for _, fn := range options.afterDryRunFns {
		fn(expected, expectedGiven, curr)
	}

	return !isEqual(expected, curr), nil
}

// CommitUpdate writes an object PrepareUpdate reported as changed and emits
// an event on the owner.
func CommitUpdate[O client.Object, T client.Object](ctx context.Context, c clientWithRecorder, owner O, expected T) error {
	typeLogLine := logLineForObject(expected)
	if err := c.Update(ctx, expected); err != nil {
		return fmt.Errorf("failed to update %s %s/%s: %w", typeLogLine, expected.GetNamespace(), expected.GetName(), err)
	}

	if !reflect.ValueOf(owner).IsNil() {
		c.Eventf(owner, corev1.EventTypeNormal, "Updated", "Updated %s %s/%s", typeLogLine, expected.GetNamespace(), expected.GetName())
	}

	return nil
}

// logLineForObject returns a human-readable type name for logging
// We use reflection since GetObjectKind() is often empty in practice
func logLineForObject(obj client.Object) string {
	// Note: don't use `obj.GetObjectKind()` as it's always empty.
	return strings.Replace(reflect.TypeOf(obj).String(), "*", "", 1)
}

// SemanticEqual is a function type for comparing two objects to determine if they are equivalent
// This allows custom comparison logic beyond simple equality checks
type SemanticEqual[T client.Object] func(expected T, curr T) bool

// UpdateOption is a functional option for the Update and Reconcile functions
type UpdateOption[T client.Object] func(*updateOptions[T])

// AfterDryRunFunc is a callback function type for AfterDryRun options.
// It receives:
//   - expected: the object after dry-run (with server defaults applied) - modify this to take effect
//   - expectedGiven: the object as the caller built it, copied before any BeforeDryRun
//     callback and before the dry-run - use this to check what was originally set
//   - curr: the current state of the resource in the cluster
type AfterDryRunFunc[T client.Object] func(expected, expectedGiven, curr T)

// BeforeDryRunFunc is a callback function type for BeforeDryRun options.
// It receives:
//   - expected: the object about to be sent as a dry-run Update - modify this to take effect
//   - curr: the current state of the resource in the cluster
//
// Returning an error aborts the update, so a callback can reject a write it can tell
// the API server will not accept.
type BeforeDryRunFunc[T client.Object] func(expected, curr T) error

type updateOptions[T client.Object] struct {
	beforeDryRunFns []BeforeDryRunFunc[T]
	afterDryRunFns  []AfterDryRunFunc[T]
}

// BeforeDryRun configures Update to call the provided function before the dry-run
// Update is issued.
//
// Multiple BeforeDryRun options can be provided and they will be applied in order.
//
// Use this for fields the API server validates on the dry-run request itself, such as
// immutable fields. AfterDryRun callbacks run once that request has returned.
func BeforeDryRun[T client.Object](fn BeforeDryRunFunc[T]) UpdateOption[T] {
	return func(o *updateOptions[T]) {
		o.beforeDryRunFns = append(o.beforeDryRunFns, fn)
	}
}

// AfterDryRun configures Update to call the provided function after the dry-run
// populates server-side defaults but before comparing expected with curr.
//
// Multiple AfterDryRun options can be provided and they will be applied in order.
//
// This allows preserving fields from curr that shouldn't be overwritten
// (e.g., Replicas when the owner doesn't set it and HPA manages scaling).
func AfterDryRun[T client.Object](fn AfterDryRunFunc[T]) UpdateOption[T] {
	return func(o *updateOptions[T]) {
		o.afterDryRunFns = append(o.afterDryRunFns, fn)
	}
}

// GetOption is a functional option for the Get function
type GetOption[T client.Object] func(*getOptions[T])

type getOptions[T client.Object] struct {
	fallback func(ctx context.Context, namespace, name string) (T, error)
}

// WithGetFallback configures Get to fall back to the API server if the resource
// is not found in the cache. This is useful when the cache only includes resources
// with specific labels, but you need to fetch resources without those labels.
func WithGetFallback[T client.Object](getter func(ctx context.Context, namespace, name string) (T, error)) GetOption[T] {
	return func(o *getOptions[T]) {
		o.fallback = getter
	}
}

func WithGetFallbackAPIServerConfigMap(c kubernetes.Interface) GetOption[*corev1.ConfigMap] {
	return WithGetFallback[*corev1.ConfigMap](func(ctx context.Context, namespace, name string) (*corev1.ConfigMap, error) {
		return c.CoreV1().ConfigMaps(namespace).Get(ctx, name, metav1.GetOptions{})
	})
}

// Get retrieves a Kubernetes resource by namespace and name.
// It first tries the cached client, and optionally falls back to a direct API server
// call if the resource is not found and WithGetFallback option is provided.
// Returns the object (either from cache or fallback) and any error.
func Get[T client.Object](ctx context.Context, c client.Client, key client.ObjectKey, obj T, opts ...GetOption[T]) (T, error) {
	options := &getOptions[T]{}
	for _, opt := range opts {
		opt(options)
	}

	typeLogLine := logLineForObject(obj)

	if err := c.Get(ctx, key, obj); err != nil {
		if !apierrors.IsNotFound(err) || options.fallback == nil {
			return obj, fmt.Errorf("failed to get %s %s/%s from cached client: %w", typeLogLine, key.Namespace, key.Name, err)
		}
		// Resource not in cache - try fallback.
		r, err := options.fallback(ctx, key.Namespace, key.Name)
		if err != nil {
			return obj, fmt.Errorf("failed to get %s %s/%s from API Server: %w", typeLogLine, key.Namespace, key.Name, err)
		}
		return r, nil
	}
	return obj, nil
}
