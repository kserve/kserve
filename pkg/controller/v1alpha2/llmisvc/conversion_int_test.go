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

package llmisvc_test

import (
	"context"
	"maps"
	"path/filepath"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"knative.dev/pkg/apis"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/conversion"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	. "github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc/fixture"
	. "github.com/kserve/kserve/pkg/testing"
)

// previousReleaseConverter converts like the types do. While enabled, a v1alpha1 read shows a pool without a
// picker as an empty pool, as it did before v1alpha1 had an optional extensionRef.
type previousReleaseConverter struct {
	enabled atomic.Bool
}

func (c *previousReleaseConverter) ConvertObject(_ context.Context, src, dst runtime.Object) error {
	hub, ok := src.(conversion.Hub)
	if !ok {
		return src.(conversion.Convertible).ConvertTo(dst.(conversion.Hub))
	}
	if err := dst.(conversion.Convertible).ConvertFrom(hub); err != nil {
		return err
	}
	if c.enabled.Load() {
		dst.(*v1alpha1.LLMInferenceService).Spec.Router.Scheduler.Pool.Spec = nil
	}
	return nil
}

type warningRecorder []string

func (r *warningRecorder) HandleWarningHeader(_ int, _ string, text string) {
	*r = append(*r, text)
}

var _ = Describe("LLMInferenceService through v1alpha1", Ordered, ContinueOnFailure, func() {
	var (
		webhooksOnly    *Client
		previousRelease = &previousReleaseConverter{}

		gateway = gwapiv1.ObjectReference{Group: "gateway.networking.k8s.io", Kind: "Gateway", Namespace: new(gwapiv1.Namespace("gateways")), Name: "public"}
		route   = gwapiv1.ObjectReference{Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Namespace: new(gwapiv1.Namespace("models")), Name: "opt-route"}
		pool    = gwapiv1.ObjectReference{Group: "inference.networking.k8s.io", Kind: "InferencePool", Namespace: new(gwapiv1.Namespace("models")), Name: "opt-pool"}
		epp     = gwapiv1.ObjectReference{Kind: "Service", Namespace: new(gwapiv1.Namespace("models")), Name: "opt-epp"}
		want    = v1alpha2.RouterStatus{
			Gateways: []v1alpha2.ObservedGateway{{
				ObjectReference: gateway,
				Listeners:       []gwapiv1.SectionName{"https"},
				HTTPRoutes:      []gwapiv1.ObjectReference{route},
			}},
			Scheduler: &v1alpha2.ObservedSchedulerStatus{
				InferencePool: &pool, Service: &epp,
				Features: &v1alpha2.SchedulerFeatures{FlowControl: v1alpha2.FlowControlEnabled},
			},
			Group: &v1alpha2.GroupStatus{Name: "canary", Members: []v1alpha2.GroupMemberStatus{{Name: "opt", Weight: 100}}},
		}
		workloads = &v1alpha2.WorkloadStatus{Primary: &v1alpha2.ObservedWorkloadStatus{
			TypedLocalObjectReference: corev1.TypedLocalObjectReference{Kind: "Deployment", Name: "opt"},
			ReadyReplicas:             new(int32(1)),
		}}
		applied = []v1alpha2.AppliedConfigRef{
			{Name: "base", Namespace: "models", Source: v1alpha2.AppliedConfigSourceUserRef},
		}
	)

	// A running controller writes a lost status back before a spec can look.
	BeforeAll(func(ctx SpecContext) {
		webhooksOnly = NewEnvTest(WithWebhookManifests(
			filepath.Join(ProjectRoot(), "config", "webhook", "llmisvc", "manifests.yaml"))).
			WithWebhooks(func(cfg *rest.Config, mgr ctrl.Manager) error {
				if err := mgr.GetConverterRegistry().RegisterConverter(v1alpha1.LLMInferenceServiceGVK.GroupKind(), previousRelease); err != nil {
					return err
				}
				return SetupWebhooks(cfg, mgr)
			}).
			Start(context.Background())
		RequiredResources(ctx, webhooksOnly.Client, constants.KServeNamespace)
	})

	stored := func(ctx context.Context, key client.ObjectKey) *v1alpha2.LLMInferenceService {
		GinkgoHelper()
		llmSvc := &v1alpha2.LLMInferenceService{}
		Expect(webhooksOnly.Get(ctx, key, llmSvc)).To(Succeed())
		return llmSvc
	}

	// readV1Alpha1 stores a service with the expected status and reads it through v1alpha1.
	readV1Alpha1 := func(ctx context.Context) *v1alpha1.LLMInferenceService {
		GinkgoHelper()
		llmSvc := LLMInferenceService("opt",
			InNamespace[*v1alpha2.LLMInferenceService](NewTestNamespace(ctx, webhooksOnly).Name),
			WithModelURI("hf://facebook/opt-125m"),
			WithManagedRoute(),
			WithManagedGateway(),
			WithManagedScheduler(),
		)
		key := client.ObjectKeyFromObject(llmSvc)
		Eventually(func() error {
			return webhooksOnly.Create(ctx, llmSvc)
		}).WithContext(ctx).Should(Succeed())
		llmSvc.Status.Router = want.DeepCopy()
		llmSvc.Status.Workloads = workloads.DeepCopy()
		llmSvc.Status.AppliedConfigRefs = applied
		Expect(webhooksOnly.Status().Update(ctx, llmSvc)).To(Succeed())
		Expect(stored(ctx, key).Status.Router).To(HaveValue(Equal(want)), "setup: the stored object has the router status")

		old := &v1alpha1.LLMInferenceService{}
		Expect(webhooksOnly.Get(ctx, key, old)).To(Succeed())
		return old
	}

	It("should show the router status in a read", func(ctx SpecContext) {
		Expect(readV1Alpha1(ctx).Status.Router).To(HaveValue(Equal(v1alpha1.RouterStatus{
			Gateways: []v1alpha1.ObservedGateway{{
				ObjectReference: gateway,
				Listeners:       []gwapiv1.SectionName{"https"},
				HTTPRoutes:      []gwapiv1.ObjectReference{route},
			}},
			Scheduler: &v1alpha1.ObservedSchedulerStatus{
				InferencePool: &pool, Service: &epp,
				Features: &v1alpha1.SchedulerFeatures{FlowControl: v1alpha1.FlowControlEnabled},
			},
			Group: &v1alpha1.GroupStatus{Name: "canary", Members: []v1alpha1.GroupMemberStatus{{Name: "opt", Weight: 100}}},
		})))
	})

	It("should keep the stored status on an update", func(ctx SpecContext) {
		old := readV1Alpha1(ctx)
		old.Labels = map[string]string{"updated-through": "v1alpha1"}
		Expect(webhooksOnly.Update(ctx, old)).To(Succeed())

		after := stored(ctx, client.ObjectKeyFromObject(old))
		Expect(after.Labels).To(HaveKeyWithValue("updated-through", "v1alpha1"))
		Expect(after.Status.Router).To(HaveValue(Equal(want)))
		Expect(after.Status.Workloads).To(Equal(workloads))
		Expect(after.Status.AppliedConfigRefs).To(Equal(applied))
	})

	It("should keep the stored status on a status write", func(ctx SpecContext) {
		old := readV1Alpha1(ctx)
		old.Status.URL = apis.HTTPS("written-through.v1alpha1")
		Expect(webhooksOnly.Status().Update(ctx, old)).To(Succeed())

		after := stored(ctx, client.ObjectKeyFromObject(old))
		Expect(after.Status.URL).To(Equal(apis.HTTPS("written-through.v1alpha1")))
		Expect(after.Status.Router).To(HaveValue(Equal(want)))
		Expect(after.Status.Workloads).To(Equal(workloads))
		Expect(after.Status.AppliedConfigRefs).To(Equal(applied))
	})

	It("should keep config references on a v1alpha1 label edit", func(ctx SpecContext) {
		ns := NewTestNamespace(ctx, webhooksOnly)
		config := LLMInferenceServiceConfig("base", InNamespace[*v1alpha2.LLMInferenceServiceConfig](ns.Name))
		Eventually(func() error {
			return webhooksOnly.Create(ctx, config)
		}).WithContext(ctx).Should(Succeed())
		refs := []v1alpha2.UntypedObjectReference{{Name: "opt", Namespace: gwapiv1.Namespace(ns.Name)}}
		config.Status.ReferencedBy = refs
		Expect(webhooksOnly.Status().Update(ctx, config)).To(Succeed())

		key := client.ObjectKeyFromObject(config)
		old := &v1alpha1.LLMInferenceServiceConfig{}
		Expect(webhooksOnly.Get(ctx, key, old)).To(Succeed())
		Expect(old.Status.ReferencedBy).To(ConsistOf(v1alpha1.UntypedObjectReference(refs[0])))
		old.Labels = map[string]string{"updated-through": "v1alpha1"}
		Expect(webhooksOnly.Update(ctx, old)).To(Succeed())

		after := &v1alpha2.LLMInferenceServiceConfig{}
		Expect(webhooksOnly.Get(ctx, key, after)).To(Succeed())
		Expect(after.Labels).To(HaveKeyWithValue("updated-through", "v1alpha1"))
		Expect(after.Status.ReferencedBy).To(Equal(refs))
	})

	// No picker, a second port and h2c. The last two have no v1alpha1 field.
	inlinePool := func() *v1alpha2.RouterSpec {
		return &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{Pool: &v1alpha2.InferencePoolSpec{Spec: &igwapi.InferencePoolSpec{
			Selector:    igwapi.LabelSelector{MatchLabels: map[igwapi.LabelKey]igwapi.LabelValue{"app": "opt"}},
			TargetPorts: []igwapi.Port{{Number: 8000}, {Number: 8001}},
			AppProtocol: igwapi.AppProtocolH2C,
		}}}}
	}
	// manifest is a service as a client keeps it in Git, with the pool spec in the fields of that version.
	manifest := func(version string, key client.ObjectKey, revision string, pool map[string]any) *unstructured.Unstructured {
		spec := map[string]any{"model": map[string]any{"uri": "hf://facebook/opt-125m"}}
		if pool != nil {
			spec["router"] = map[string]any{"scheduler": map[string]any{"pool": map[string]any{"spec": pool}}}
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": schema.GroupVersion{Group: v1alpha1.SchemeGroupVersion.Group, Version: version}.String(),
			"kind":       "LLMInferenceService",
			"metadata":   map[string]any{"name": key.Name, "namespace": key.Namespace, "labels": map[string]any{"revision": revision}},
			"spec":       spec,
		}}
	}
	apply := func(ctx context.Context, obj *unstructured.Unstructured) error {
		return webhooksOnly.Apply(ctx, client.ApplyConfigurationFromUnstructured(obj), client.FieldOwner("gitops"), client.ForceOwnership)
	}
	poolV1Alpha1 := map[string]any{"selector": map[string]any{"app": "opt"}, "targetPortNumber": int64(8000)}
	extensionRef := map[string]any{"name": "my-epp", "portNumber": int64(9002), "failureMode": "FailClose"}
	extensionRefRequired := MatchError(And(
		ContainSubstring("spec.router.scheduler.pool.spec.extensionRef: Required value"),
		ContainSubstring("Use serving.kserve.io/v1alpha2"),
	))
	selectorRequired := MatchError(ContainSubstring("spec.router.scheduler.pool.spec.selector: "))

	// readInlinePool stores a service with router through v1alpha2 and reads it through v1alpha1.
	readInlinePool := func(ctx context.Context, router *v1alpha2.RouterSpec) *v1alpha1.LLMInferenceService {
		GinkgoHelper()
		llmSvc := LLMInferenceService("opt",
			InNamespace[*v1alpha2.LLMInferenceService](NewTestNamespace(ctx, webhooksOnly).Name),
			WithModelURI("hf://facebook/opt-125m"),
		)
		llmSvc.Spec.Router = router
		Eventually(func() error {
			return webhooksOnly.Create(ctx, llmSvc)
		}).WithContext(ctx).Should(Succeed())
		old := &v1alpha1.LLMInferenceService{}
		Expect(webhooksOnly.Get(ctx, client.ObjectKeyFromObject(llmSvc), old)).To(Succeed())
		return old
	}

	DescribeTable("should keep the pool spec",
		func(ctx SpecContext, write func(ctx context.Context, old *v1alpha1.LLMInferenceService) error) {
			old := readInlinePool(ctx, inlinePool())
			Expect(write(ctx, old)).To(Succeed())

			after := stored(ctx, client.ObjectKeyFromObject(old))
			Expect(after.Labels).To(HaveKeyWithValue("revision", "2"))
			Expect(after.Annotations).To(BeEmpty())
			Expect(after.Spec.Router).To(Equal(inlinePool()))
		},
		Entry("on a label patch", func(ctx context.Context, old *v1alpha1.LLMInferenceService) error {
			before := old.DeepCopy()
			metav1.SetMetaDataLabel(&old.ObjectMeta, "revision", "2")
			return webhooksOnly.Patch(ctx, old, client.MergeFrom(before))
		}),
		Entry("on an update", func(ctx context.Context, old *v1alpha1.LLMInferenceService) error {
			metav1.SetMetaDataLabel(&old.ObjectMeta, "revision", "2")
			return webhooksOnly.Update(ctx, old)
		}),
		Entry("on repeated server-side applies", func(ctx context.Context, old *v1alpha1.LLMInferenceService) error {
			key := client.ObjectKeyFromObject(old)
			if err := apply(ctx, manifest("v1alpha1", key, "1", poolV1Alpha1)); err != nil {
				return err
			}
			return apply(ctx, manifest("v1alpha1", key, "2", poolV1Alpha1))
		}),
	)

	It("should accept a selector and port edit of a pool spec without a picker", func(ctx SpecContext) {
		old := readInlinePool(ctx, inlinePool())
		before := old.DeepCopy()
		old.Spec.Router.Scheduler.Pool.Spec.Selector["app"] = "opt-2"
		old.Spec.Router.Scheduler.Pool.Spec.TargetPortNumber = 9000
		Expect(webhooksOnly.Patch(ctx, old, client.MergeFrom(before))).To(Succeed())

		want := inlinePool()
		want.Scheduler.Pool.Spec.Selector.MatchLabels["app"] = "opt-2"
		want.Scheduler.Pool.Spec.TargetPorts = []igwapi.Port{{Number: 9000}}
		Expect(stored(ctx, client.ObjectKeyFromObject(old)).Spec.Router).To(Equal(want))
	})

	DescribeTable("should reject a new pool spec",
		func(ctx SpecContext, kind, missing string, rejected OmegaMatcher) {
			pool := map[string]any{"extensionRef": extensionRef}
			maps.Copy(pool, poolV1Alpha1)
			delete(pool, missing)
			obj := manifest("v1alpha1", client.ObjectKey{Name: "opt", Namespace: NewTestNamespace(ctx, webhooksOnly).Name}, "1", pool)
			obj.SetKind(kind)
			Eventually(func() error {
				return webhooksOnly.Create(ctx, obj.DeepCopy())
			}).WithContext(ctx).Should(rejected)
		},
		Entry("of a service without an extensionRef", "LLMInferenceService", "extensionRef", extensionRefRequired),
		Entry("of a config without an extensionRef", "LLMInferenceServiceConfig", "extensionRef", extensionRefRequired),
		Entry("of a service without a selector", "LLMInferenceService", "selector", selectorRequired),
	)

	It("should reject a pool spec without an extensionRef that is added later", func(ctx SpecContext) {
		key := client.ObjectKeyFromObject(readInlinePool(ctx, nil))
		Expect(apply(ctx, manifest("v1alpha1", key, "1", poolV1Alpha1))).To(extensionRefRequired)
		Expect(stored(ctx, key).Spec.Router).To(BeNil())
	})

	// The API server passes the webhooks an old object from its watch cache, converted when it was cached.
	// After an upgrade that is the conversion of the previous release until the object changes.
	It("should not lose a pool spec that the previous release showed as an empty pool", func(ctx SpecContext) {
		DeferCleanup(func() { previousRelease.enabled.Store(false) })
		previousRelease.enabled.Store(true)
		old := readInlinePool(ctx, inlinePool())
		key := client.ObjectKeyFromObject(old)
		Eventually(func(g Gomega) {
			cached := &v1alpha1.LLMInferenceServiceList{}
			g.Expect(webhooksOnly.List(ctx, cached, client.InNamespace(key.Namespace),
				&client.ListOptions{Raw: &metav1.ListOptions{ResourceVersion: "0"}})).To(Succeed())
			g.Expect(cached.Items).To(HaveExactElements(
				HaveField("Spec.Router.Scheduler.Pool", HaveValue(Equal(v1alpha1.InferencePoolSpec{})))))
		}).WithContext(ctx).Should(Succeed())
		previousRelease.enabled.Store(false)

		Expect(webhooksOnly.Get(ctx, key, old)).To(Succeed())
		metav1.SetMetaDataLabel(&old.ObjectMeta, "revision", "2")
		Expect(webhooksOnly.Update(ctx, old)).To(extensionRefRequired, "an update")
		Expect(webhooksOnly.Patch(ctx, old, client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":{"router":{"scheduler":{"pool":{"spec":{"targetPortNumber":9000}}}}}}`)))).To(selectorRequired, "a patch of the port")
		Expect(apply(ctx, manifest("v1alpha1", key, "2", poolV1Alpha1))).To(extensionRefRequired, "a server-side apply")
		Expect(stored(ctx, key).Spec.Router).To(Equal(inlinePool()))
	})

	// What earlier releases stored for a v1alpha1 pool spec without an extensionRef.
	ignoredPool := func() *v1alpha2.RouterSpec {
		return &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{Pool: &v1alpha2.InferencePoolSpec{}}}
	}

	serverSideApply := func(ctx context.Context, c client.Client, svc *unstructured.Unstructured) error {
		return c.Apply(ctx, client.ApplyConfigurationFromUnstructured(svc), client.FieldOwner("gitops"))
	}
	DescribeTable("should keep ignoring a pool spec that was ignored before",
		func(ctx SpecContext, ref *corev1.LocalObjectReference, write func(ctx context.Context, c client.Client, svc *unstructured.Unstructured) error) {
			router := ignoredPool()
			router.Scheduler.Pool.Ref = ref
			key := client.ObjectKeyFromObject(readInlinePool(ctx, router.DeepCopy()))
			svc := manifest("v1alpha1", key, "1", poolV1Alpha1)
			if ref != nil {
				Expect(unstructured.SetNestedField(svc.Object, ref.Name, "spec", "router", "scheduler", "pool", "ref", "name")).To(Succeed())
			}
			warnings := &warningRecorder{}
			cfg := rest.CopyConfig(webhooksOnly.Config)
			cfg.WarningHandler = warnings
			c, err := client.New(cfg, client.Options{Scheme: webhooksOnly.Client.Scheme()})
			Expect(err).NotTo(HaveOccurred())

			// The first write stores the label and the field owner. The API server sorts managedFields by time,
			// so the second one can still reorder them.
			Eventually(func(g Gomega) {
				before, after := &v1alpha2.LLMInferenceService{}, &v1alpha2.LLMInferenceService{}
				g.Expect(c.Get(ctx, key, before)).To(Succeed())
				*warnings = nil
				g.Expect(write(ctx, c, svc.DeepCopy())).To(Succeed())
				g.Expect(*warnings).To(HaveExactElements(ContainSubstring("spec.router.scheduler.pool.spec is ignored")))
				g.Expect(c.Get(ctx, key, after)).To(Succeed())
				g.Expect(after.Spec.Router).To(Equal(router))
				g.Expect(after).To(Equal(before))
			}).WithContext(ctx).Should(Succeed())
		},
		Entry("on a client-side apply", nil, func(ctx context.Context, c client.Client, svc *unstructured.Unstructured) error {
			body, err := svc.MarshalJSON()
			if err != nil {
				return err
			}
			return c.Patch(ctx, svc, client.RawPatch(types.MergePatchType, body))
		}),
		Entry("on an update", nil, func(ctx context.Context, c client.Client, svc *unstructured.Unstructured) error {
			current := svc.DeepCopy()
			if err := c.Get(ctx, client.ObjectKeyFromObject(svc), current); err != nil {
				return err
			}
			svc.SetResourceVersion(current.GetResourceVersion())
			return c.Update(ctx, svc)
		}),
		Entry("on a server-side apply", nil, serverSideApply),
		Entry("next to a pool reference", &corev1.LocalObjectReference{Name: "opt-pool"}, serverSideApply),
	)

	It("should leave the child resources alone until an ignored pool spec gets an extensionRef", func(ctx SpecContext) {
		testNs := NewTestNamespace(ctx, envTest)
		llmSvc := LLMInferenceService("opt", InNamespace[*v1alpha2.LLMInferenceService](testNs.Name), WithModelURI("hf://facebook/opt-125m"))
		llmSvc.Spec.Router = ignoredPool()
		key := client.ObjectKeyFromObject(llmSvc)
		Expect(envTest.Create(ctx, llmSvc)).To(Succeed())

		generations := func(g Gomega) map[string]int64 {
			pools, deployments := &igwapi.InferencePoolList{}, &appsv1.DeploymentList{}
			g.Expect(envTest.List(ctx, pools, client.InNamespace(testNs.Name))).To(Succeed())
			g.Expect(envTest.List(ctx, deployments, client.InNamespace(testNs.Name))).To(Succeed())
			found := map[string]int64{}
			for _, pool := range pools.Items {
				found["InferencePool "+pool.Name] = pool.Generation
			}
			for _, deployment := range deployments.Items {
				found["Deployment "+deployment.Name] = deployment.Generation
			}
			return found
		}
		Eventually(generations).WithContext(ctx).Should(HaveLen(3), "the pool, the workload and the scheduler")
		waitForReconcilesToSettle(ctx)
		children, events := generations(Default), serviceEvents(ctx, envTest.Client, llmSvc)

		applyTo := func(pool map[string]any) error {
			return envTest.Apply(ctx, client.ApplyConfigurationFromUnstructured(manifest("v1alpha1", key, "1", pool)), client.FieldOwner("gitops"))
		}
		Expect(applyTo(poolV1Alpha1)).To(Succeed())
		Expect(applyTo(poolV1Alpha1)).To(Succeed())
		Consistently(func(g Gomega) {
			g.Expect(generations(g)).To(Equal(children))
			g.Expect(serviceEvents(ctx, envTest.Client, llmSvc)).To(Equal(events))
		}).WithContext(ctx).WithTimeout(time.Second).Should(Succeed())

		withExtensionRef := map[string]any{"extensionRef": extensionRef}
		maps.Copy(withExtensionRef, poolV1Alpha1)
		Expect(applyTo(withExtensionRef)).To(Succeed())
		Eventually(func(g Gomega) {
			created := &igwapi.InferencePool{}
			g.Expect(envTest.Get(ctx, client.ObjectKey{Name: "opt-inference-pool", Namespace: testNs.Name}, created)).To(Succeed())
			g.Expect(created.Spec.Selector.MatchLabels).To(HaveKeyWithValue(igwapi.LabelKey("app"), igwapi.LabelValue("opt")))
			g.Expect(created.Spec.EndpointPickerRef).To(HaveValue(HaveField("Name", igwapi.ObjectName("my-epp"))))
		}).WithContext(ctx).Should(Succeed())
		testNs.DeleteAndWait(ctx, llmSvc)
	})

	It("should drop the protocol a v1alpha2 server-side apply stops sending", func(ctx SpecContext) {
		key := client.ObjectKey{Name: "opt", Namespace: NewTestNamespace(ctx, webhooksOnly).Name}
		pool := map[string]any{
			"selector":    map[string]any{"matchLabels": map[string]any{"app": "opt"}},
			"targetPorts": []any{map[string]any{"number": int64(8000)}, map[string]any{"number": int64(8001)}},
			"appProtocol": string(igwapi.AppProtocolH2C),
		}
		Eventually(func() error {
			return apply(ctx, manifest("v1alpha2", key, "1", pool))
		}).WithContext(ctx).Should(Succeed())
		old := &v1alpha1.LLMInferenceService{}
		Expect(webhooksOnly.Get(ctx, key, old)).To(Succeed())
		metav1.SetMetaDataAnnotation(&old.ObjectMeta, "updated-through", "v1alpha1")
		Expect(webhooksOnly.Update(ctx, old)).To(Succeed())

		delete(pool, "appProtocol")
		Expect(apply(ctx, manifest("v1alpha2", key, "2", pool))).To(Succeed())

		want := inlinePool()
		want.Scheduler.Pool.Spec.AppProtocol = igwapi.AppProtocolHTTP
		Expect(stored(ctx, key).Spec.Router).To(Equal(want))
	})

	// Server-side apply converts objects that hold only the fields of one owner, here a picker without a
	// name and a pool without ports.
	DescribeTable("should accept repeated server-side applies while another client owns the picker port",
		func(ctx SpecContext, creator string, pool map[string]any, version, portPatch string) {
			key := client.ObjectKey{Name: "opt", Namespace: NewTestNamespace(ctx, webhooksOnly).Name}
			Eventually(func() error {
				return webhooksOnly.Create(ctx, manifest(creator, key, "0", pool))
			}).WithContext(ctx).Should(Succeed())
			Expect(webhooksOnly.Patch(ctx, manifest(version, key, "0", nil), client.RawPatch(types.MergePatchType,
				[]byte(`{"spec":{"router":{"scheduler":{"pool":{"spec":`+portPatch+`}}}}}`)), client.FieldOwner("editor"))).To(Succeed())

			Expect(apply(ctx, manifest(version, key, "1", nil))).To(Succeed())
			Expect(apply(ctx, manifest(version, key, "2", nil))).To(Succeed())

			after := stored(ctx, key)
			Expect(after.Labels).To(HaveKeyWithValue("revision", "2"))
			Expect(after.Spec.Router.Scheduler.Pool.Spec).To(HaveValue(Equal(igwapi.InferencePoolSpec{
				Selector:    igwapi.LabelSelector{MatchLabels: map[igwapi.LabelKey]igwapi.LabelValue{"app": "opt"}},
				TargetPorts: []igwapi.Port{{Number: 8000}},
				AppProtocol: igwapi.AppProtocolHTTP,
				EndpointPickerRef: &igwapi.EndpointPickerRef{
					Group: new(igwapi.Group("")), Kind: "Service", Name: "my-epp", Port: &igwapi.Port{Number: 9102}, FailureMode: igwapi.EndpointPickerFailClose,
				},
			})))
		},
		Entry("through v1alpha1", "v1alpha2", map[string]any{
			"selector":          map[string]any{"matchLabels": map[string]any{"app": "opt"}},
			"targetPorts":       []any{map[string]any{"number": int64(8000)}},
			"endpointPickerRef": map[string]any{"name": "my-epp", "port": map[string]any{"number": int64(9002)}},
		}, "v1alpha1", `{"extensionRef":{"portNumber":9102}}`),
		Entry("through v1alpha2", "v1alpha1", map[string]any{
			"selector":         map[string]any{"app": "opt"},
			"targetPortNumber": int64(8000),
			"extensionRef":     extensionRef,
		}, "v1alpha2", `{"endpointPickerRef":{"port":{"number":9102}}}`),
	)

	// v1alpha2 requires a selector and a port. The controller can write the service only while it leaves the
	// stored pool as it is.
	DescribeTable("should reconcile and delete a service with an incomplete pool spec",
		func(ctx SpecContext, pool map[string]any, wantKept OmegaMatcher) {
			testNs := NewTestNamespace(ctx, envTest)
			key := client.ObjectKey{Name: "opt", Namespace: testNs.Name}
			svc := manifest("v1alpha1", key, "1", pool)
			Expect(envTest.Create(ctx, svc)).To(Succeed())

			Eventually(func(g Gomega) {
				created := &igwapi.InferencePool{}
				g.Expect(envTest.Get(ctx, client.ObjectKey{Name: "opt-inference-pool", Namespace: testNs.Name}, created)).To(Succeed())
				g.Expect(created.Spec).To(wantKept)
			}).WithContext(ctx).Should(Succeed())
			testNs.DeleteAndWait(ctx, svc)
		},
		Entry("without a selector", map[string]any{"selector": map[string]any{}, "targetPortNumber": int64(9000), "extensionRef": extensionRef},
			HaveField("TargetPorts", Equal([]igwapi.Port{{Number: 9000}}))),
		Entry("without a port", map[string]any{"selector": map[string]any{"app": "opt"}, "targetPortNumber": int64(0), "extensionRef": extensionRef},
			HaveField("Selector.MatchLabels", HaveKeyWithValue(igwapi.LabelKey("app"), igwapi.LabelValue("opt")))),
	)

	It("should keep the pool spec of a config on an update", func(ctx SpecContext) {
		config := LLMInferenceServiceConfig("base",
			InNamespace[*v1alpha2.LLMInferenceServiceConfig](NewTestNamespace(ctx, webhooksOnly).Name))
		config.Spec.Router = inlinePool()
		key := client.ObjectKeyFromObject(config)
		Eventually(func() error {
			return webhooksOnly.Create(ctx, config)
		}).WithContext(ctx).Should(Succeed())

		old := &v1alpha1.LLMInferenceServiceConfig{}
		Expect(webhooksOnly.Get(ctx, key, old)).To(Succeed())
		metav1.SetMetaDataLabel(&old.ObjectMeta, "updated-through", "v1alpha1")
		Expect(webhooksOnly.Update(ctx, old)).To(Succeed())

		after := &v1alpha2.LLMInferenceServiceConfig{}
		Expect(webhooksOnly.Get(ctx, key, after)).To(Succeed())
		Expect(after.Labels).To(HaveKeyWithValue("updated-through", "v1alpha1"))
		Expect(after.Spec.Router).To(Equal(inlinePool()))
	})
})
