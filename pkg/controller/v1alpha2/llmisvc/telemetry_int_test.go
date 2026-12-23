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
	"maps"
	"path/filepath"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	disaggregatedsetv1 "sigs.k8s.io/lws/api/disaggregatedset/v1"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/kubeutil"
	kservescheme "github.com/kserve/kserve/pkg/scheme"
	pkgtest "github.com/kserve/kserve/pkg/testing"
)

func TestInfoMetricsManagerCache(t *testing.T) {
	pkgtest.SetupTestLogger()
	for _, withLWS := range []bool{false, true} {
		name := "without optional APIs"
		crds := []string{filepath.Join(pkgtest.ProjectRoot(), "config", "crd", "full", "llmisvc", "serving.kserve.io_llminferenceservices.yaml")}
		if withLWS {
			name = "with optional APIs"
			crdDir := filepath.Join(pkgtest.ProjectRoot(), "test", "crds")
			crds = append(crds, filepath.Join(crdDir, "leaderworkerset.x-k8s.io_leaderworkersets.yaml"),
				filepath.Join(crdDir, "disaggregatedset.x-k8s.io_disaggregatedsets.yaml"))
		}
		t.Run(name, func(t *testing.T) {
			kubeutil.ResetAPIResourceDiscoveryCacheForTest()
			t.Cleanup(kubeutil.ResetAPIResourceDiscoveryCacheForTest)
			env := pkgtest.Configure(pkgtest.WithCRDs(crds...),
				pkgtest.WithScheme(clientgoscheme.AddToScheme, kservescheme.AddLLMISVCAPIs)).BuildEnvironment()
			// This isolated API server does not need a routable advertised address.
			env.ControlPlane.GetAPIServer().Configure().
				Set("advertise-address", "127.0.0.1").
				Set("endpoint-reconciler-type", "none")
			cfg, err := env.Start()
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, env.Stop()) })

			if !withLWS {
				apiDiscovery, err := discovery.NewDiscoveryClientForConfig(cfg)
				require.NoError(t, err)
				for _, groupVersion := range []string{lwsapi.GroupVersion.String(), disaggregatedsetv1.GroupVersion.String()} {
					_, err := apiDiscovery.ServerResourcesForGroupVersion(groupVersion)
					require.True(t, apierrors.IsNotFound(err), "expected %s to be absent from discovery, got %v", groupVersion, err)
				}
			}

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			opts, err := NewClientOptions(cfg)
			require.NoError(t, err)
			mgr, err := ctrl.NewManager(cfg, ctrl.Options{
				Scheme: env.Scheme, Cache: NewCacheOptions(opts), Client: opts,
				Metrics: metricsserver.Options{BindAddress: "0"},
			})
			require.NoError(t, err)
			require.NoError(t, SetupInfoMetricsCache(ctx, mgr, opts))
			collector, err := NewManagerInfoMetricsCollector(mgr, opts)
			require.NoError(t, err)

			// envtest has no workload controllers; create their owner references explicitly.
			apiClient, err := client.New(cfg, client.Options{Scheme: env.Scheme})
			require.NoError(t, err)
			svc := cpuLLMInferenceService("model", "default")
			require.NoError(t, apiClient.Create(ctx, svc))
			meta := func(name string, owner *metav1.OwnerReference) metav1.ObjectMeta {
				return metav1.ObjectMeta{
					Name: name, Namespace: svc.Namespace, Labels: maps.Clone(ChildResourcesLabelSelector.MatchLabels),
					OwnerReferences: []metav1.OwnerReference{*owner},
				}
			}
			svcRef := metav1.NewControllerRef(svc, v1alpha2.LLMInferenceServiceGVK)
			template := corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": svc.Name}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "example.com/model:latest"}}},
			}
			selector := &metav1.LabelSelector{MatchLabels: template.Labels}
			deploy := &appsv1.Deployment{
				ObjectMeta: meta("deployment", svcRef),
				Spec:       appsv1.DeploymentSpec{Selector: selector, Template: template},
			}
			require.NoError(t, apiClient.Create(ctx, deploy))
			rs := &appsv1.ReplicaSet{
				ObjectMeta: meta("rs", metav1.NewControllerRef(deploy, appsv1.SchemeGroupVersion.WithKind("Deployment"))),
				Spec:       appsv1.ReplicaSetSpec{Selector: selector, Template: template},
			}
			require.NoError(t, apiClient.Create(ctx, rs))
			owner := metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))

			var unlabeled []client.Object
			var foreignLWS *lwsapi.LeaderWorkerSet
			if withLWS {
				lwsSpec := lwsapi.LeaderWorkerSetSpec{
					LeaderWorkerTemplate: lwsapi.LeaderWorkerTemplate{WorkerTemplate: template},
					StartupPolicy:        lwsapi.LeaderCreatedStartupPolicy,
					RolloutStrategy:      lwsapi.RolloutStrategy{Type: lwsapi.RollingUpdateStrategyType},
				}
				ds := &disaggregatedsetv1.DisaggregatedSet{ObjectMeta: meta("set", svcRef), Spec: disaggregatedsetv1.DisaggregatedSetSpec{
					Roles: []disaggregatedsetv1.DisaggregatedRoleSpec{{Name: "decode", LeaderWorkerSetTemplateSpec: lwsapi.LeaderWorkerSetTemplateSpec{Spec: lwsSpec}}},
				}}
				require.NoError(t, apiClient.Create(ctx, ds))
				lws := &lwsapi.LeaderWorkerSet{ObjectMeta: meta("lws", metav1.NewControllerRef(ds, disaggregatedsetv1.GroupVersion.WithKind("DisaggregatedSet"))), Spec: lwsSpec}
				require.NoError(t, apiClient.Create(ctx, lws))
				foreignLWS = &lwsapi.LeaderWorkerSet{
					ObjectMeta: metav1.ObjectMeta{Name: mainLWSName(svc), Namespace: svc.Namespace},
					Spec:       lwsSpec,
				}
				sts := &appsv1.StatefulSet{
					ObjectMeta: meta("sts", metav1.NewControllerRef(lws, lwsapi.GroupVersion.WithKind("LeaderWorkerSet"))),
					Spec:       appsv1.StatefulSetSpec{ServiceName: "lws", Selector: selector, Template: template},
				}
				require.NoError(t, apiClient.Create(ctx, sts))
				owner = metav1.NewControllerRef(sts, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))
				unlabeled = append(unlabeled,
					&disaggregatedsetv1.DisaggregatedSet{ObjectMeta: metav1.ObjectMeta{Name: "other-set", Namespace: svc.Namespace}, Spec: ds.Spec},
					&lwsapi.LeaderWorkerSet{ObjectMeta: metav1.ObjectMeta{Name: "other-lws", Namespace: svc.Namespace}, Spec: lws.Spec},
					foreignLWS,
				)
			}

			pod := &corev1.Pod{ObjectMeta: meta("owned", owner), Spec: template.Spec}
			require.NoError(t, apiClient.Create(ctx, pod))
			if !withLWS {
				missingLWS := &lwsapi.LeaderWorkerSet{ObjectMeta: metav1.ObjectMeta{
					Name: "missing-lws", Namespace: svc.Namespace, UID: "missing-lws-uid",
				}}
				optionalOwnerPod := &corev1.Pod{
					ObjectMeta: meta("optional-owner", metav1.NewControllerRef(missingLWS, lwsapi.GroupVersion.WithKind("LeaderWorkerSet"))),
					Spec:       template.Spec,
				}
				require.NoError(t, apiClient.Create(ctx, optionalOwnerPod))
			}
			unlabeled = append(unlabeled, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "other-pod", Namespace: svc.Namespace}, Spec: template.Spec})
			for _, obj := range unlabeled {
				require.NoError(t, apiClient.Create(ctx, obj))
			}
			if withLWS {
				require.NoError(t, apiClient.Get(ctx, client.ObjectKeyFromObject(foreignLWS), foreignLWS))
			}

			registry := prometheus.NewPedanticRegistry()
			require.NoError(t, registry.Register(collector))
			families, err := registry.Gather()
			require.NoError(t, err)
			assertPodInventoryHealth(t, families, 0)
			ownerAvailable := 0.0
			if withLWS {
				ownerAvailable = 1
			}
			assertOwnerAvailable(t, families, ownerAvailable)
			for _, family := range families {
				assert.NotContains(t, []string{"kserve_llminferenceservice_info", "kserve_llminferenceservice_pod_info"}, family.GetName())
			}

			managerErr := make(chan error, 1)
			go func() { managerErr <- mgr.Start(ctx) }()
			t.Cleanup(func() {
				cancel()
				assert.NoError(t, <-managerErr)
			})
			require.True(t, mgr.GetCache().WaitForCacheSync(ctx))
			r := &LLMISVCReconciler{
				Client:                  mgr.GetClient(),
				APIReader:               mgr.GetAPIReader(),
				directReadFallbackKinds: cachedMetricsOwnerKinds(opts),
			}
			for _, obj := range unlabeled {
				key := client.ObjectKeyFromObject(obj)
				require.True(t, apierrors.IsNotFound(mgr.GetCache().Get(ctx, key, obj)), "unlabeled %T must not enter the cache", obj)
				if _, isPod := obj.(*corev1.Pod); !isPod {
					require.NoError(t, r.Get(ctx, key, obj), "reconciliation can still check an unlabeled %T by name", obj)
				}
			}

			if withLWS {
				svc.Spec.Worker = svc.Spec.Template.DeepCopy()
				expectedLWS := &lwsapi.LeaderWorkerSet{
					ObjectMeta: metav1.ObjectMeta{
						Name:      mainLWSName(svc),
						Namespace: svc.Namespace,
						OwnerReferences: []metav1.OwnerReference{
							*metav1.NewControllerRef(svc, v1alpha2.LLMInferenceServiceGVK),
						},
					},
					Spec: foreignLWS.Spec,
				}
				err := Reconcile(ctx, r, svc, &lwsapi.LeaderWorkerSet{}, expectedLWS, semanticLWSIsEqual)
				require.Error(t, err)
				assert.Contains(t, err.Error(), "it is not controlled by")
				persistedForeign := &lwsapi.LeaderWorkerSet{}
				require.NoError(t, apiClient.Get(ctx, client.ObjectKey{Name: mainLWSName(svc), Namespace: svc.Namespace}, persistedForeign))
				require.Equal(t, foreignLWS.UID, persistedForeign.UID)
				require.Equal(t, foreignLWS.Spec, persistedForeign.Spec)
			}

			require.Eventually(t, func() bool {
				synced, err := registry.Gather()
				if err != nil {
					return false
				}
				return findPodInventoryHealth(t, synced) == 1
			}, 10*time.Second, 100*time.Millisecond, "inventory health should become ready after cache sync")
			families, err = registry.Gather()
			require.NoError(t, err)
			assertPodInventoryHealth(t, families, 1)
			assertOwnerAvailable(t, families, ownerAvailable)
			for _, family := range families {
				if family.GetName() == "kserve_llminferenceservice_pod_info" {
					require.Len(t, family.GetMetric(), 1)
					labels := metricLabels(t, family.GetMetric()[0])
					assert.Equal(t, string(pod.UID), labels["pod_uid"])
					assert.Equal(t, string(svc.UID), labels["llmisvc_uid"])
					return
				}
			}
			t.Fatal("pod info metric family not found")
		})
	}
}

func assertOwnerAvailable(t *testing.T, families []*dto.MetricFamily, want float64) {
	t.Helper()
	for _, family := range families {
		if family.GetName() != "kserve_llminferenceservice_pod_inventory_owner_available" {
			continue
		}
		require.Len(t, family.GetMetric(), 2)
		owners := map[string]float64{}
		for _, metric := range family.GetMetric() {
			labels := metricLabels(t, metric)
			reason := "available"
			if want == 0 {
				reason = "api_unavailable"
			}
			assert.Equal(t, reason, labels["reason"])
			owners[labels["owner_kind"]] = metric.GetGauge().GetValue()
		}
		assert.Equal(t, map[string]float64{
			"LeaderWorkerSet":  want,
			"DisaggregatedSet": want,
		}, owners)
		return
	}
	t.Fatal("owner availability metric family not found")
}

func assertPodInventoryHealth(t *testing.T, families []*dto.MetricFamily, want float64) {
	t.Helper()
	for _, family := range families {
		if family.GetName() != "kserve_llminferenceservice_pod_inventory_up" {
			continue
		}
		require.Len(t, family.GetMetric(), 1)
		assert.Empty(t, family.GetMetric()[0].GetLabel())
		assert.Equal(t, want, family.GetMetric()[0].GetGauge().GetValue())
		return
	}
	t.Fatal("pod inventory health metric family not found")
}

func findPodInventoryHealth(t *testing.T, families []*dto.MetricFamily) float64 {
	t.Helper()
	for _, family := range families {
		if family.GetName() != "kserve_llminferenceservice_pod_inventory_up" {
			continue
		}
		require.Len(t, family.GetMetric(), 1)
		return family.GetMetric()[0].GetGauge().GetValue()
	}
	return -1
}
