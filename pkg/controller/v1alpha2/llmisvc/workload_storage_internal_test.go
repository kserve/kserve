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
	"strings"
	"testing"

	apis "knative.dev/pkg/apis"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"

	"k8s.io/client-go/tools/record"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/credentials"
	kserveTypes "github.com/kserve/kserve/pkg/types"
	"github.com/kserve/kserve/pkg/utils"
	"github.com/kserve/kserve/pkg/validation"
)

// mergeStorageInitForTest wraps utils.MergeContainerWithPatch with the same
// Name/Args/Command restoration that the production code applies.
func mergeStorageInitForTest(ctrl *corev1.Container, user corev1.Container) (*corev1.Container, error) {
	merged, err := utils.MergeContainerWithPatch(*ctrl, user)
	if err != nil {
		return nil, err
	}
	merged.Name = ctrl.Name
	merged.Args = ctrl.Args
	merged.Command = ctrl.Command
	return &merged, nil
}

func TestExtractAndStripStorageInitializer(t *testing.T) {
	t.Parallel()

	t.Run("extracts and strips when present", func(t *testing.T) {
		t.Parallel()
		si := corev1.Container{
			Name:  constants.StorageInitializerContainerName,
			Image: "custom-storage:v1",
			Env:   []corev1.EnvVar{{Name: "CUSTOM_VAR", Value: "value"}},
		}
		other := corev1.Container{Name: "sidecar", Image: "sidecar:v1"}
		podSpec := &corev1.PodSpec{
			InitContainers: []corev1.Container{other, si},
		}

		extracted := extractAndStripStorageInitializer(podSpec)

		if extracted == nil {
			t.Fatal("expected extracted container, got nil")
		}
		if extracted.Name != constants.StorageInitializerContainerName {
			t.Fatalf("extracted name = %q, want %q", extracted.Name, constants.StorageInitializerContainerName)
		}
		if extracted.Image != "custom-storage:v1" {
			t.Fatalf("extracted image = %q, want %q", extracted.Image, "custom-storage:v1")
		}
		if len(podSpec.InitContainers) != 1 {
			t.Fatalf("remaining initContainers = %d, want 1", len(podSpec.InitContainers))
		}
		if podSpec.InitContainers[0].Name != "sidecar" {
			t.Fatalf("remaining container = %q, want %q", podSpec.InitContainers[0].Name, "sidecar")
		}
	})

	t.Run("returns nil when absent", func(t *testing.T) {
		t.Parallel()
		other := corev1.Container{Name: "sidecar", Image: "sidecar:v1"}
		podSpec := &corev1.PodSpec{
			InitContainers: []corev1.Container{other},
		}

		extracted := extractAndStripStorageInitializer(podSpec)

		if extracted != nil {
			t.Fatalf("expected nil, got %+v", extracted)
		}
		if len(podSpec.InitContainers) != 1 {
			t.Fatalf("initContainers = %d, want 1", len(podSpec.InitContainers))
		}
	})

	t.Run("returns nil for nil podSpec", func(t *testing.T) {
		t.Parallel()
		extracted := extractAndStripStorageInitializer(nil)
		if extracted != nil {
			t.Fatalf("expected nil, got %+v", extracted)
		}
	})
}

func TestMergeStorageInitializerContainer(t *testing.T) {
	t.Parallel()

	defaultContainer := func() *corev1.Container {
		return &corev1.Container{
			Name:  constants.StorageInitializerContainerName,
			Image: "kserve/storage-initializer:latest",
			Args:  []string{"hf://model", "/mnt/models"},
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("1"),
					corev1.ResourceMemory: resource.MustParse("1Gi"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("100m"),
					corev1.ResourceMemory: resource.MustParse("256Mi"),
				},
			},
		}
	}

	t.Run("user overrides resources", func(t *testing.T) {
		t.Parallel()
		ctrl := defaultContainer()
		user := corev1.Container{
			Name: constants.StorageInitializerContainerName,
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("4"),
					corev1.ResourceMemory: resource.MustParse("8Gi"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
		}

		merged, err := mergeStorageInitForTest(ctrl, user)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if !merged.Resources.Limits.Cpu().Equal(resource.MustParse("4")) {
			t.Errorf("CPU limit = %s, want 4", merged.Resources.Limits.Cpu())
		}
		if !merged.Resources.Limits.Memory().Equal(resource.MustParse("8Gi")) {
			t.Errorf("memory limit = %s, want 8Gi", merged.Resources.Limits.Memory())
		}
		if !merged.Resources.Requests.Cpu().Equal(resource.MustParse("2")) {
			t.Errorf("CPU request = %s, want 2", merged.Resources.Requests.Cpu())
		}
		if merged.Name != constants.StorageInitializerContainerName {
			t.Errorf("name = %q, want %q", merged.Name, constants.StorageInitializerContainerName)
		}
		if diff := cmp.Diff(ctrl.Args, merged.Args); diff != "" {
			t.Errorf("args mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("user overrides image", func(t *testing.T) {
		t.Parallel()
		ctrl := defaultContainer()
		user := corev1.Container{
			Name:  constants.StorageInitializerContainerName,
			Image: "my-registry/custom-storage:v2",
		}

		merged, err := mergeStorageInitForTest(ctrl, user)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if merged.Image != "my-registry/custom-storage:v2" {
			t.Errorf("image = %q, want %q", merged.Image, "my-registry/custom-storage:v2")
		}
	})

	t.Run("user adds env vars", func(t *testing.T) {
		t.Parallel()
		ctrl := defaultContainer()
		ctrl.Env = []corev1.EnvVar{{Name: "DEFAULT_VAR", Value: "default"}}
		user := corev1.Container{
			Name: constants.StorageInitializerContainerName,
			Env:  []corev1.EnvVar{{Name: "CUSTOM_VAR", Value: "custom"}},
		}

		merged, err := mergeStorageInitForTest(ctrl, user)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		envMap := make(map[string]string)
		for _, e := range merged.Env {
			envMap[e.Name] = e.Value
		}
		if envMap["DEFAULT_VAR"] != "default" {
			t.Errorf("DEFAULT_VAR = %q, want %q", envMap["DEFAULT_VAR"], "default")
		}
		if envMap["CUSTOM_VAR"] != "custom" {
			t.Errorf("CUSTOM_VAR = %q, want %q", envMap["CUSTOM_VAR"], "custom")
		}
	})

	t.Run("user adds volume mounts", func(t *testing.T) {
		t.Parallel()
		ctrl := defaultContainer()
		ctrl.VolumeMounts = []corev1.VolumeMount{
			{Name: "model-vol", MountPath: "/mnt/models"},
		}
		user := corev1.Container{
			Name: constants.StorageInitializerContainerName,
			VolumeMounts: []corev1.VolumeMount{
				{Name: "custom-certs", MountPath: "/etc/certs"},
			},
		}

		merged, err := mergeStorageInitForTest(ctrl, user)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		mountMap := make(map[string]string)
		for _, m := range merged.VolumeMounts {
			mountMap[m.Name] = m.MountPath
		}
		if mountMap["model-vol"] != "/mnt/models" {
			t.Errorf("model-vol mount missing or wrong path")
		}
		if mountMap["custom-certs"] != "/etc/certs" {
			t.Errorf("custom-certs mount missing or wrong path")
		}
	})

	t.Run("user overrides existing env var", func(t *testing.T) {
		t.Parallel()
		ctrl := defaultContainer()
		ctrl.Env = []corev1.EnvVar{{Name: "SHARED_VAR", Value: "default"}}
		user := corev1.Container{
			Name: constants.StorageInitializerContainerName,
			Env:  []corev1.EnvVar{{Name: "SHARED_VAR", Value: "overridden"}},
		}

		merged, err := mergeStorageInitForTest(ctrl, user)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var found bool
		for _, e := range merged.Env {
			if e.Name == "SHARED_VAR" {
				found = true
				if e.Value != "overridden" {
					t.Errorf("SHARED_VAR = %q, want %q", e.Value, "overridden")
				}
			}
		}
		if !found {
			t.Error("SHARED_VAR not found in merged env")
		}
	})

	t.Run("controller args preserved even if user sets them", func(t *testing.T) {
		t.Parallel()
		ctrl := defaultContainer()
		user := corev1.Container{
			Name: constants.StorageInitializerContainerName,
			Args: []string{"should-be-ignored", "/wrong/path"},
		}

		merged, err := mergeStorageInitForTest(ctrl, user)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if diff := cmp.Diff([]string{"hf://model", "/mnt/models"}, merged.Args); diff != "" {
			t.Errorf("args should be controller's, not user's (-want +got):\n%s", diff)
		}
	})

	t.Run("controller name preserved even if user sets different name", func(t *testing.T) {
		t.Parallel()
		ctrl := defaultContainer()
		user := corev1.Container{
			Name:  "different-name",
			Image: "custom:v1",
		}

		merged, err := mergeStorageInitForTest(ctrl, user)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if merged.Name != constants.StorageInitializerContainerName {
			t.Errorf("name = %q, want %q", merged.Name, constants.StorageInitializerContainerName)
		}
	})

	t.Run("user passes HF_XET and TOKIO env vars to tune storage-initializer", func(t *testing.T) {
		t.Parallel()
		ctrl := defaultContainer()
		ctrl.Env = []corev1.EnvVar{{Name: "DEFAULT_VAR", Value: "default"}}
		user := corev1.Container{
			Name: constants.StorageInitializerContainerName,
			Env: []corev1.EnvVar{
				{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"},
				{Name: "TOKIO_WORKER_THREADS", Value: "1"},
			},
		}

		merged, err := mergeStorageInitForTest(ctrl, user)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		envMap := make(map[string]string)
		for _, e := range merged.Env {
			envMap[e.Name] = e.Value
		}
		if envMap["DEFAULT_VAR"] != "default" {
			t.Errorf("DEFAULT_VAR = %q, want %q", envMap["DEFAULT_VAR"], "default")
		}
		if envMap["HF_XET_HIGH_PERFORMANCE"] != "0" {
			t.Errorf("HF_XET_HIGH_PERFORMANCE = %q, want %q", envMap["HF_XET_HIGH_PERFORMANCE"], "0")
		}
		if envMap["TOKIO_WORKER_THREADS"] != "1" {
			t.Errorf("TOKIO_WORKER_THREADS = %q, want %q", envMap["TOKIO_WORKER_THREADS"], "1")
		}
		if merged.Name != constants.StorageInitializerContainerName {
			t.Errorf("name = %q, want %q", merged.Name, constants.StorageInitializerContainerName)
		}
		if diff := cmp.Diff(ctrl.Args, merged.Args); diff != "" {
			t.Errorf("args mismatch (-want +got):\n%s", diff)
		}
	})
}

func newBaseModelCacheScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	return scheme
}

func baseModelCacheLLMSvc(labels map[string]string, annotations map[string]string) *v1alpha2.LLMInferenceService {
	return &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "test-llm",
			Namespace:   "default",
			Labels:      labels,
			Annotations: annotations,
		},
	}
}

func TestResolveBaseModelCachePVC(t *testing.T) {
	t.Parallel()

	sharedRef := "shared-pvc"
	sharedReady := &v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-cache", Namespace: "default", Generation: 1},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: "hf://org/model",
			PVCRef:         &sharedRef,
		},
	}
	sharedReady.Status.MarkReady(1)

	sharedNotReady := sharedReady.DeepCopy()
	sharedNotReady.Name = "shared-not-ready"
	sharedNotReady.Status.MarkNotReady(v1alpha1.ReasonImportRunning, "Import Job is running", 1)

	// A Ready cache whose import record attests a different (recreated) claim:
	// the Ready condition is stale until the cache reconciler catches up, so a
	// CacheRequired workload must still fail closed rather than mount the
	// empty replacement claim. The cache still references "shared-pvc", which a
	// previous import recorded under a different UID, while the live claim carries
	// a fresh one — the mismatch is what the gate must catch.
	sharedReadyRecreated := sharedReady.DeepCopy()
	sharedReadyRecreated.Name = "shared-ready-recreated"
	sharedReadyRecreated.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "pvc-uid-old"}
	recreatedPVC := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: *sharedReady.Spec.PVCRef, Namespace: "default", UID: "pvc-uid-recreated"},
	}

	// A not-Ready cache whose import record attests the claim that currently
	// backs the cache (same UID): an already-bound CacheRequired workload keeps
	// serving from it while node agents catch up.
	importedPVCRef := "imported-pvc"
	importedPVC := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "imported-pvc", Namespace: "default", UID: "pvc-uid-1"},
	}
	sharedNotReadyImported := sharedReady.DeepCopy()
	sharedNotReadyImported.Name = "shared-not-ready-imported"
	sharedNotReadyImported.Spec = v1alpha1.LocalModelNamespaceCacheSpec{
		SourceModelUri: "hf://org/model",
		PVCRef:         &importedPVCRef,
	}
	sharedNotReadyImported.Status.MarkNotReady(v1alpha1.ReasonReimportBlocked, "node agents behind", 1)
	sharedNotReadyImported.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "pvc-uid-1"}

	// The claim was recreated (different UID): the record attests the old claim,
	// so the current claim holds no usable copy and a CacheRequired workload
	// must wait for the re-import.
	sharedNotReadyReimported := sharedNotReadyImported.DeepCopy()
	sharedNotReadyReimported.Name = "shared-not-ready-reimported"
	sharedNotReadyReimported.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "pvc-uid-old"}

	// A Ready cache whose import record attests the live claim: the normal
	// steady state, admitted without degradation.
	sharedReadyImported := sharedNotReadyImported.DeepCopy()
	sharedReadyImported.Name = "shared-ready-imported"
	sharedReadyImported.Status = v1alpha1.LocalModelCacheStatus{}
	sharedReadyImported.Status.MarkReady(1)
	sharedReadyImported.Status.SharedPVCImport = &v1alpha1.SharedPVCImportStatus{PVCUID: "pvc-uid-1"}

	nodeLocalNS := &v1alpha1.LocalModelNamespaceCache{
		ObjectMeta: metav1.ObjectMeta{Name: "node-cache", Namespace: "default"},
		Spec: v1alpha1.LocalModelNamespaceCacheSpec{
			SourceModelUri: "hf://org/model",
			NodeGroups:     []string{"gpu1"},
		},
	}

	clusterCache := &v1alpha1.LocalModelCache{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster-cache"},
		Spec: v1alpha1.LocalModelCacheSpec{
			SourceModelUri: "hf://org/model",
			NodeGroups:     []string{"gpu1"},
		},
	}

	scenarios := map[string]struct {
		labels            map[string]string
		annotations       map[string]string
		cacheRequired     bool
		currClaim         string
		objects           []client.Object
		expectedSource    string
		expectedPVC       string
		expectedDegraded  bool
		expectedErr       string
		errIsNotReady     bool
		errIsStaleBinding bool
	}{
		"shared-PVC cache ready resolves the claim": {
			labels: map[string]string{
				constants.LocalModelLabel:          "shared-ready-imported",
				constants.LocalModelNamespaceLabel: "default",
			},
			cacheRequired:  true,
			objects:        []client.Object{sharedReadyImported, importedPVC},
			expectedSource: "hf://org/model",
			expectedPVC:    "imported-pvc",
		},
		"recreated claim not attested by the import record fails closed even while Ready": {
			labels: map[string]string{
				constants.LocalModelLabel:          "shared-ready-recreated",
				constants.LocalModelNamespaceLabel: "default",
			},
			cacheRequired: true,
			objects:       []client.Object{sharedReadyRecreated, recreatedPVC},
			expectedErr:   "does not attest the current claim",
			errIsNotReady: true,
		},
		"shared-PVC cache not ready fails closed for CacheRequired workloads": {
			labels: map[string]string{
				constants.LocalModelLabel:          "shared-not-ready",
				constants.LocalModelNamespaceLabel: "default",
			},
			cacheRequired: true,
			objects:       []client.Object{sharedNotReady},
			expectedErr:   "not ready",
			errIsNotReady: true,
		},
		"shared-PVC cache not ready is not gated for the default policy": {
			labels: map[string]string{
				constants.LocalModelLabel:          "shared-not-ready",
				constants.LocalModelNamespaceLabel: "default",
			},
			objects:        []client.Object{sharedNotReady},
			expectedSource: "hf://org/model",
			expectedPVC:    "shared-pvc",
		},
		"CacheRequired workload keeps serving from the claim its import record attests": {
			labels: map[string]string{
				constants.LocalModelLabel:          "shared-not-ready-imported",
				constants.LocalModelNamespaceLabel: "default",
			},
			cacheRequired:    true,
			currClaim:        "imported-pvc",
			objects:          []client.Object{sharedNotReadyImported, importedPVC},
			expectedSource:   "hf://org/model",
			expectedPVC:      "imported-pvc",
			expectedDegraded: true,
		},
		"CacheRequired workload binding while the cache is degraded waits instead": {
			labels: map[string]string{
				constants.LocalModelLabel:          "shared-not-ready-imported",
				constants.LocalModelNamespaceLabel: "default",
			},
			cacheRequired: true,
			// The role's currently-deployed PodSpec mounts nothing: the
			// workload has never served from the degraded cache, so it waits
			// for a completed import instead of serving an unknown copy.
			objects:       []client.Object{sharedNotReadyImported, importedPVC},
			expectedErr:   v1alpha1.ReasonReimportBlocked,
			errIsNotReady: true,
		},
		"recreated claim not attested by the import record fails closed": {
			labels: map[string]string{
				constants.LocalModelLabel:          "shared-not-ready-reimported",
				constants.LocalModelNamespaceLabel: "default",
			},
			cacheRequired: true,
			objects:       []client.Object{sharedNotReadyReimported, importedPVC},
			expectedErr:   "not ready",
			errIsNotReady: true,
		},
		"missing claim recorded by the import record fails closed": {
			labels: map[string]string{
				constants.LocalModelLabel:          "shared-not-ready-imported",
				constants.LocalModelNamespaceLabel: "default",
			},
			cacheRequired: true,
			objects:       []client.Object{sharedNotReadyImported},
			expectedErr:   "not ready",
			errIsNotReady: true,
		},
		"missing shared-PVC cache fails closed for CacheRequired workloads": {
			labels: map[string]string{
				constants.LocalModelLabel:          "gone-cache",
				constants.LocalModelNamespaceLabel: "default",
			},
			cacheRequired: true,
			expectedErr:   "no longer exists",
			errIsNotReady: true,
		},
		"missing shared-PVC cache releases the stale binding under the default policy": {
			labels: map[string]string{
				constants.LocalModelLabel:          "gone-cache",
				constants.LocalModelNamespaceLabel: "default",
			},
			expectedErr:       "binding is stale",
			errIsNotReady:     false,
			errIsStaleBinding: true,
		},
		"missing cluster-scoped cache releases the stale binding under the default policy": {
			labels: map[string]string{
				constants.LocalModelLabel: "gone-cluster-cache",
			},
			expectedErr:       "binding is stale",
			errIsStaleBinding: true,
		},
		"namespace-scoped node-local cache derives the PVC from the node group": {
			labels: map[string]string{
				constants.LocalModelLabel:          "node-cache",
				constants.LocalModelNamespaceLabel: "default",
			},
			annotations: map[string]string{
				constants.NodeGroupAnnotationKey: "gpu1",
			},
			objects:        []client.Object{nodeLocalNS},
			expectedSource: "hf://org/model",
			expectedPVC:    "node-cache-gpu1",
		},
		"cluster-scoped cache derives the PVC from the node group": {
			labels: map[string]string{
				constants.LocalModelLabel: "cluster-cache",
			},
			objects:        []client.Object{clusterCache},
			expectedSource: "hf://org/model",
			expectedPVC:    "cluster-cache-gpu1",
		},
		"cluster-scoped cache with unmatched node group fails": {
			labels: map[string]string{
				constants.LocalModelLabel: "cluster-cache",
			},
			annotations: map[string]string{
				constants.NodeGroupAnnotationKey: "gpu2",
			},
			objects:     []client.Object{clusterCache},
			expectedErr: "no matching node group",
		},
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fake.NewClientBuilder().
				WithScheme(newBaseModelCacheScheme(t)).
				WithObjects(scenario.objects...).
				Build()

			annotations := scenario.annotations
			if scenario.cacheRequired {
				annotations = baseModelCacheAnnotationsWithPolicy(annotations, constants.LocalModelCachePolicyCacheRequired)
			}
			llmSvc := baseModelCacheLLMSvc(scenario.labels, annotations)
			curr := corev1.PodSpec{}
			if scenario.currClaim != "" {
				curr = podSpecMountingPVC(scenario.currClaim)
			}
			binding, err := resolveBaseModelCachePVC(t.Context(), c, llmSvc, scenario.cacheRequired, curr)

			if scenario.expectedErr != "" {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), scenario.expectedErr)
				if scenario.errIsNotReady {
					assert.ErrorIs(t, err, errLocalModelCacheNotReady)
				}
				if scenario.errIsStaleBinding {
					assert.ErrorIs(t, err, errLocalModelCacheStaleBinding)
				}
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, scenario.expectedSource, binding.sourceURI)
			assert.Equal(t, scenario.expectedPVC, binding.pvcName)
			if scenario.expectedDegraded {
				assert.NotEmpty(t, binding.degradedMsg, "binding served from a not-Ready cache must report degradation")
			} else {
				assert.Empty(t, binding.degradedMsg)
			}
		})
	}
}

func baseModelCacheAnnotationsWithPolicy(annotations map[string]string, policy string) map[string]string {
	out := make(map[string]string, len(annotations)+1)
	for k, v := range annotations {
		out[k] = v
	}
	out[constants.LocalModelCachePolicyAnnotationKey] = policy
	return out
}

func TestAddsDefaultHFEnv(t *testing.T) {
	t.Parallel()

	args := []string{"hf://facebook/opt-125m", constants.DefaultModelLocalMountPath}
	live := func(args []string, env ...corev1.EnvVar) *corev1.Container {
		return &corev1.Container{Name: constants.StorageInitializerContainerName, Args: args, Env: env}
	}

	userPerf := corev1.EnvVar{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"}

	tests := []struct {
		name    string
		current *corev1.Container
		desired []corev1.EnvVar
		want    bool
	}{
		{
			name:    "no live init container",
			current: nil,
			want:    true,
		},
		{
			name:    "live container downloads from s3",
			current: live([]string{"s3://models/opt-125m", constants.DefaultModelLocalMountPath}, corev1.EnvVar{Name: "AWS_ACCESS_KEY_ID", Value: "key"}),
			want:    true,
		},
		{
			name:    "live container downloads a different hf repo",
			current: live([]string{"hf://facebook/opt-350m", constants.DefaultModelLocalMountPath}),
			want:    true,
		},
		{
			name:    "live container downloads the model without adapters",
			current: live([]string{"hf://facebook/opt-125m", constants.DefaultModelLocalMountPath, "s3://bucket/lora", "/mnt/models/lora/a"}),
			want:    true,
		},
		{
			name:    "live container downloads the same model with a default HF env var",
			current: live(args, corev1.EnvVar{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"}),
			want:    true,
		},
		{
			name:    "live container downloads the same model without HF env",
			current: live(args, corev1.EnvVar{Name: "TOKIO_WORKER_THREADS", Value: "1"}),
			want:    false,
		},
		{
			name:    "live container downloads the same model with only HF_TOKEN",
			current: live(args, corev1.EnvVar{Name: "HF_TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{Key: "HF_TOKEN"}}}),
			want:    false,
		},
		{
			name:    "live container downloads the same model with a user HF_ var",
			current: live(args, corev1.EnvVar{Name: "HF_HUB_OFFLINE", Value: "1"}),
			want:    false,
		},
		{
			name:    "live container carries only the default HF env var the user sets",
			current: live(args, userPerf),
			desired: []corev1.EnvVar{userPerf},
			want:    false,
		},
		{
			name:    "live container carries the defaults and the user sets one of them",
			current: live(args, defaultHFEnv[0], userPerf, defaultHFEnv[2]),
			desired: []corev1.EnvVar{userPerf},
			want:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			desired := live(args, tt.desired...)
			require.Equal(t, tt.want, addsDefaultHFEnv(tt.current, desired))
		})
	}
}

// hfEnv returns the HF_ environment variables on the container.
func hfEnv(c *corev1.Container) []corev1.EnvVar {
	var vars []corev1.EnvVar
	for _, e := range c.Env {
		if strings.HasPrefix(e.Name, "HF_") {
			vars = append(vars, e)
		}
	}
	return vars
}

var defaultHFEnv = []corev1.EnvVar{
	{Name: "HF_HUB_ENABLE_HF_TRANSFER", Value: "1"},
	{Name: "HF_XET_HIGH_PERFORMANCE", Value: "1"},
	{Name: "HF_XET_NUM_CONCURRENT_RANGE_GETS", Value: "8"},
}

func TestAttachHfModelArtifactDefaultEnv(t *testing.T) {
	t.Parallel()

	tokenSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "hf-token", Namespace: "default"},
		Data:       map[string][]byte{"HF_TOKEN": []byte("token")},
	}
	tokenEnv := corev1.EnvVar{Name: "HF_TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: tokenSecret.Name},
		Key:                  "HF_TOKEN",
	}}}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "default"}}
	saWithToken := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "gated", Namespace: "default"},
		Secrets:    []corev1.ObjectReference{{Name: tokenSecret.Name}},
	}
	r := &LLMISVCReconciler{Client: selectorTestClient(t), Clientset: k8sfake.NewSimpleClientset(tokenSecret)}
	llmSvc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "opt-125m", Namespace: "default"}}
	storageConfig := &kserveTypes.StorageInitializerConfig{Image: "kserve/storage-initializer:test", CpuRequest: "100m", CpuLimit: "1", MemoryRequest: "200Mi", MemoryLimit: "1Gi"}
	credentialConfig := &credentials.CredentialConfig{}
	modelUri := "hf://facebook/opt-125m"

	liveInit := func(args []string, env ...corev1.EnvVar) corev1.PodSpec {
		return corev1.PodSpec{InitContainers: []corev1.Container{{
			Name:  constants.StorageInitializerContainerName,
			Image: storageConfig.Image,
			Args:  args,
			Env:   env,
		}}}
	}

	userPerf := corev1.EnvVar{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"}

	tests := []struct {
		name     string
		sa       *corev1.ServiceAccount
		curr     corev1.PodSpec
		override []corev1.EnvVar
		want     []corev1.EnvVar
	}{
		{
			name: "new service",
			sa:   sa,
			curr: corev1.PodSpec{},
			want: defaultHFEnv,
		},
		{
			name: "model uri changed from s3 to hf",
			sa:   sa,
			curr: liveInit([]string{"s3://models/facebook/opt-125m", constants.DefaultModelLocalMountPath}, corev1.EnvVar{Name: "AWS_ACCESS_KEY_ID", Value: "key"}),
			want: defaultHFEnv,
		},
		{
			name: "hf repo changed",
			sa:   sa,
			curr: liveInit([]string{"hf://facebook/opt-350m", constants.DefaultModelLocalMountPath}),
			want: defaultHFEnv,
		},
		{
			name: "same hf uri on a pod without HF_ env",
			sa:   sa,
			curr: liveInit([]string{modelUri, constants.DefaultModelLocalMountPath}),
			want: nil,
		},
		{
			name: "same hf uri on a pod with only HF_TOKEN",
			sa:   saWithToken,
			curr: liveInit([]string{modelUri, constants.DefaultModelLocalMountPath}, tokenEnv),
			want: []corev1.EnvVar{tokenEnv},
		},
		{
			name:     "same hf uri on a pod without HF_ env, user sets a default HF env var",
			sa:       sa,
			curr:     liveInit([]string{modelUri, constants.DefaultModelLocalMountPath}),
			override: []corev1.EnvVar{userPerf},
			want:     []corev1.EnvVar{userPerf},
		},
		{
			name:     "same hf uri on a pod carrying only the user's default HF env var",
			sa:       sa,
			curr:     liveInit([]string{modelUri, constants.DefaultModelLocalMountPath}, userPerf),
			override: []corev1.EnvVar{userPerf},
			want:     []corev1.EnvVar{userPerf},
		},
		{
			name:     "same hf uri on a pod with the defaults, user sets one of them",
			sa:       sa,
			curr:     liveInit([]string{modelUri, constants.DefaultModelLocalMountPath}, defaultHFEnv...),
			override: []corev1.EnvVar{userPerf},
			want:     []corev1.EnvVar{userPerf, defaultHFEnv[0], defaultHFEnv[2]},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			podSpec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}
			if tt.override != nil {
				podSpec.InitContainers = []corev1.Container{{Name: constants.StorageInitializerContainerName, Env: tt.override}}
			}
			require.NoError(t, r.attachHubModelArtifact(t.Context(), tt.sa, llmSvc, modelUri, tt.curr, podSpec, storageConfig, credentialConfig, "main", constants.DefaultModelLocalMountPath))

			initContainer := utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName)
			require.NotNil(t, initContainer)
			require.Equal(t, tt.want, hfEnv(initContainer))
		})
	}
}

func TestAttachMultiStorageDownloadsDefaultEnv(t *testing.T) {
	t.Parallel()

	tokenSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "hf-token", Namespace: "default"},
		Data:       map[string][]byte{"HF_TOKEN": []byte("token")},
	}
	tokenEnv := corev1.EnvVar{Name: "HF_TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: tokenSecret.Name},
		Key:                  "HF_TOKEN",
	}}}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "default"}}
	saWithToken := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "gated", Namespace: "default"},
		Secrets:    []corev1.ObjectReference{{Name: tokenSecret.Name}},
	}
	userPerf := corev1.EnvVar{Name: "HF_XET_HIGH_PERFORMANCE", Value: "0"}
	r := &LLMISVCReconciler{Client: selectorTestClient(t), Clientset: k8sfake.NewSimpleClientset(tokenSecret)}
	llmSvc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "opt-125m", Namespace: "default"}}
	storageConfig := &kserveTypes.StorageInitializerConfig{Image: "kserve/storage-initializer:test", CpuRequest: "100m", CpuLimit: "1", MemoryRequest: "200Mi", MemoryLimit: "1Gi"}
	credentialConfig := &credentials.CredentialConfig{}
	pairs := []storageDownloadPair{
		{uri: "hf://facebook/opt-125m", path: constants.DefaultModelLocalMountPath},
		{uri: "s3://bucket/lora", path: "/mnt/models/lora/a"},
	}

	sameArgs := []string{"hf://facebook/opt-125m", constants.DefaultModelLocalMountPath, "s3://bucket/lora", "/mnt/models/lora/a"}
	liveInit := func(args []string, env ...corev1.EnvVar) corev1.PodSpec {
		return corev1.PodSpec{InitContainers: []corev1.Container{{
			Name:  constants.StorageInitializerContainerName,
			Image: storageConfig.Image,
			Args:  args,
			Env:   env,
		}}}
	}

	tests := []struct {
		name     string
		sa       *corev1.ServiceAccount
		curr     corev1.PodSpec
		override []corev1.EnvVar
		want     []corev1.EnvVar
	}{
		{
			name: "adapter added to a pod without HF_ env",
			sa:   sa,
			curr: liveInit([]string{"hf://facebook/opt-125m", constants.DefaultModelLocalMountPath}),
			want: defaultHFEnv,
		},
		{
			name: "model uri changed from s3 to hf",
			sa:   sa,
			curr: liveInit([]string{"s3://models/facebook/opt-125m", constants.DefaultModelLocalMountPath, "s3://bucket/lora", "/mnt/models/lora/a"}),
			want: defaultHFEnv,
		},
		{
			name: "same downloads on a pod without HF_ env",
			sa:   sa,
			curr: liveInit(sameArgs),
			want: nil,
		},
		{
			name: "same downloads on a pod with only HF_TOKEN",
			sa:   saWithToken,
			curr: liveInit(sameArgs, tokenEnv),
			want: []corev1.EnvVar{tokenEnv},
		},
		{
			name:     "same downloads on a pod carrying only the user's default HF env var",
			sa:       sa,
			curr:     liveInit(sameArgs, userPerf),
			override: []corev1.EnvVar{userPerf},
			want:     []corev1.EnvVar{userPerf},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			podSpec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}
			if tt.override != nil {
				podSpec.InitContainers = []corev1.Container{{Name: constants.StorageInitializerContainerName, Env: tt.override}}
			}
			require.NoError(t, r.attachMultiStorageDownloads(t.Context(), tt.sa, llmSvc, tt.curr, podSpec, storageConfig, credentialConfig, "main", pairs, false))

			initContainer := utils.GetInitContainerWithName(podSpec, constants.StorageInitializerContainerName)
			require.NotNil(t, initContainer)
			require.Equal(t, tt.want, hfEnv(initContainer))
		})
	}
}

// Rejected at admission (validateModelExpress), but an object stored while the
// webhook was unavailable must not silently bypass the policy in the
// reconciler: a native-ModelExpress workload with CacheRequired fails closed
// instead of letting ModelExpress download the model onto the node.
func TestAttachModelArtifactsFailsClosedForCacheRequiredWithNativeModelExpress(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "test"}}
	r := &LLMISVCReconciler{
		Client:        fake.NewClientBuilder().WithScheme(scheme).WithObjects(sa).Build(),
		EventRecorder: record.NewFakeRecorder(10),
	}
	uri, err := apis.ParseURL("s3://bucket/llama")
	require.NoError(t, err)
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test", Namespace: "test",
			Annotations: map[string]string{
				constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired,
			},
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{Model: v1alpha2.LLMModelSpec{URI: *uri}},
	}
	cfg := &Config{
		StorageConfig: &kserveTypes.StorageInitializerConfig{
			Image:         "storage-initializer:test",
			CpuRequest:    "100m",
			CpuLimit:      "1",
			MemoryRequest: "100Mi",
			MemoryLimit:   "1Gi",
		},
		CredentialConfig: &credentials.CredentialConfig{},
		ModelExpress:     &modelExpressConfig{Mode: validation.ModelExpressModeNative},
	}
	pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: mainContainerName}}}

	err = r.attachModelArtifacts(t.Context(), sa, llmSvc, corev1.PodSpec{}, pod, cfg, mainContainerName, "/mnt/models", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, errLocalModelCacheNotReady)
	assert.Contains(t, err.Error(), constants.ModelExpressModeAnnotationKey)
}

func TestMixedOCILoRAStagingMounts(t *testing.T) {
	for _, base := range []string{"hf://org/base", "s3://bucket/base", "oci://registry.example.com/base:v1", "oci+csi://registry.example.com/base:v1"} {
		t.Run(base, func(t *testing.T) {
			ref := "registry.example.com/finance@sha256:" + strings.Repeat("a", 64)
			spec := loRASpec(t, "download", "hf://org/download", "finance", "oci+native://"+ref)
			u, err := apis.ParseURL(base)
			require.NoError(t, err)
			spec.Model.URI = *u
			svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "mixed", Namespace: "default"}, Spec: spec}
			adapters, err := enumerateLoRAAdapters(spec)
			require.NoError(t, err)
			config := &Config{
				ResolvedLoRAAdapters: adapters,
				CredentialConfig:     &credentials.CredentialConfig{},
				StorageConfig: &kserveTypes.StorageInitializerConfig{
					Image:      "kserve/storage-initializer:test",
					CpuRequest: "100m", CpuLimit: "1", MemoryRequest: "200Mi", MemoryLimit: "1Gi",
					OciModelMode: kserveTypes.OciModelModeModelcar,
					ModelVolumeSource: &corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "stage"},
					},
				},
			}
			r := &LLMISVCReconciler{Client: selectorTestClient(t), Clientset: k8sfake.NewSimpleClientset()}
			sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "default"}}
			pod := mainPodSpec()
			require.NoError(t, r.attachModelArtifacts(t.Context(), sa, svc, corev1.PodSpec{}, pod, config, "main", constants.DefaultModelLocalMountPath, true))
			if strings.HasPrefix(base, constants.OciCsiURIPrefix) {
				require.Len(t, pod.Volumes, 3)
				require.NotNil(t, pod.Volumes[0].CSI)
				require.NotNil(t, pod.Volumes[1].PersistentVolumeClaim)
				require.NotNil(t, pod.Volumes[2].Image)
				assert.Equal(t, ref, pod.Volumes[2].Image.Reference)
				require.ElementsMatch(t, []corev1.VolumeMount{
					{Name: pod.Volumes[0].Name, MountPath: "/mnt/models", ReadOnly: true},
					{Name: pod.Volumes[1].Name, MountPath: "/mnt/lora/download", ReadOnly: true},
					{Name: pod.Volumes[2].Name, MountPath: "/mnt/lora/finance", SubPath: "models", ReadOnly: true},
				}, pod.Containers[0].VolumeMounts)
				return
			}
			if strings.HasPrefix(base, constants.OciURIPrefix) {
				// The modelcar owns the default emptyDir. The download needs its own staging PVC.
				require.Len(t, pod.Volumes, 3)
				require.NotNil(t, pod.Volumes[0].EmptyDir)
				require.NotNil(t, pod.Volumes[1].PersistentVolumeClaim)
				require.NotNil(t, pod.Volumes[2].Image)
				require.NotEqual(t, pod.Volumes[0].Name, pod.Volumes[1].Name)
				require.Contains(t, pod.Containers[0].VolumeMounts, corev1.VolumeMount{
					Name: pod.Volumes[1].Name, MountPath: "/mnt/lora/download", ReadOnly: true,
				})
				return
			}
			require.Len(t, pod.Volumes, 2)
			require.NotNil(t, pod.Volumes[0].PersistentVolumeClaim)
			require.Equal(t, "stage", pod.Volumes[0].PersistentVolumeClaim.ClaimName)
			require.NotNil(t, pod.Volumes[1].Image)
			require.Equal(t, ref, pod.Volumes[1].Image.Reference)
			require.Len(t, pod.InitContainers, 1)
			require.Equal(t, []string{base, "/mnt/models", "hf://org/download", "/mnt/lora/download"}, pod.InitContainers[0].Args)
			require.Contains(t, pod.InitContainers[0].VolumeMounts, corev1.VolumeMount{Name: constants.StorageInitializerVolumeName, MountPath: "/mnt"})
			require.ElementsMatch(t, []corev1.VolumeMount{
				{Name: constants.StorageInitializerVolumeName, MountPath: "/mnt/models", SubPath: "models", ReadOnly: true},
				{Name: constants.StorageInitializerVolumeName, MountPath: "/mnt/lora/download", SubPath: "lora/download", ReadOnly: true},
				{Name: pod.Volumes[1].Name, MountPath: "/mnt/lora/finance", SubPath: "models", ReadOnly: true},
			}, pod.Containers[0].VolumeMounts)
		})
	}
}
