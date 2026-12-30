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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	igwapi "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	pkgtesting "github.com/kserve/kserve/pkg/testing"
)

func TestEPPGOMEMLIMITLeavesHeadroom(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "main",
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("16Gi"),
				},
			},
		}},
	}

	router := &v1alpha2.RouterSpec{
		Scheduler: &v1alpha2.SchedulerSpec{Template: podSpec},
	}
	assert.Equal(t, "15461882266", eppGOMEMLIMIT(router))
}

func managedPoolService() *v1alpha2.LLMInferenceService {
	return &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "test-llm", Namespace: "test-ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Pool: &v1alpha2.InferencePoolSpec{
						Spec: &igwapi.InferencePoolSpec{},
					},
				},
			},
		},
	}
}

func TestManagedInferencePoolMissingEndpointPickerRef(t *testing.T) {
	withNilRef := managedPoolService()
	if !managedInferencePoolMissingEndpointPickerRef(withNilRef) {
		t.Fatal("expected a managed pool without EndpointPickerRef to be invalid")
	}

	withRef := withNilRef.DeepCopy()
	withRef.Spec.Router.Scheduler.Pool.Spec.EndpointPickerRef = &igwapi.EndpointPickerRef{
		Kind: "Service",
		Name: "test-epp",
		Port: &igwapi.Port{Number: 9002},
	}
	if managedInferencePoolMissingEndpointPickerRef(withRef) {
		t.Fatal("expected a managed pool with EndpointPickerRef to be valid")
	}

	withExternalRef := withNilRef.DeepCopy()
	withExternalRef.Spec.Router.Scheduler.Pool.Spec = nil
	withExternalRef.Spec.Router.Scheduler.Pool.Ref = &corev1.LocalObjectReference{Name: "external-pool"}
	if managedInferencePoolMissingEndpointPickerRef(withExternalRef) {
		t.Fatal("expected an external InferencePool ref to be allowed")
	}
}

func TestReconcileRouter_ManagedPoolWithoutEndpointPickerRefIsTerminal(t *testing.T) {
	llmSvc := managedPoolService()
	reconciler := &LLMISVCReconciler{}

	err := reconciler.reconcileRouter(t.Context(), llmSvc, &Config{})
	require.ErrorIs(t, err, reconcile.TerminalError(nil))

	condition := llmSvc.Status.GetCondition(v1alpha2.InferencePoolReady)
	require.NotNil(t, condition)
	assert.True(t, condition.IsFalse())
	assert.Equal(t, "EndpointPickerRefMissing", condition.Reason)
	assert.Contains(t, condition.Message,
		"spec.router.scheduler.pool.spec.endpointPickerRef is required")
}

func TestSchedulerMetricsServiceProtocol(t *testing.T) {
	tests := []struct {
		name    string
		command []string
		args    []string
		want    string
	}{
		{name: "plaintext default", command: []string{"/app/epp"}, want: "http"},
		{name: "gRPC TLS alone", command: []string{"/app/epp", "--secure-serving=true", "--cert-path=/tls"}, want: "http"},
		{name: "metrics TLS flag", command: []string{"/app/epp", "--metrics-cert-dir=/tls"}, want: "https"},
		{name: "separate metrics TLS argument", command: []string{"/app/epp"}, args: []string{"--metrics-cert-dir", "/tls"}, want: "https"},
		{name: "args override command", command: []string{"/app/epp", "--metrics-cert-dir=/tls"}, args: []string{"--metrics-cert-dir="}, want: "http"},
		{name: "empty directory", command: []string{"/app/epp", "--metrics-cert-dir", ""}, want: "http"},
		{name: "gRPC disabled with metrics TLS", command: []string{"/app/epp", "--secure-serving=false"}, args: []string{"--metrics-cert-dir=/tls"}, want: "https"},
		{name: "positional argument is not a flag", command: []string{"/app/epp", "--"}, args: []string{"--metrics-cert-dir=/tls"}, want: "http"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := &v1alpha2.LLMInferenceService{
				ObjectMeta: metav1.ObjectMeta{Name: "model", Namespace: "models"},
				Spec: v1alpha2.LLMInferenceServiceSpec{Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{Template: &corev1.PodSpec{
						Containers: []corev1.Container{{
							Name: "main", Command: tt.command, Args: tt.args,
							Ports: []corev1.ContainerPort{{Name: "metrics", ContainerPort: 9090}, {Name: "grpc", ContainerPort: 9002}},
						}},
					}},
				}},
			}
			before := model.DeepCopy()
			service := (&LLMISVCReconciler{}).expectedSchedulerService(t.Context(), model)
			found := false
			for _, port := range service.Spec.Ports {
				if port.Name == "metrics" {
					found = true
					assert.Equal(t, tt.want, ptr.Deref(port.AppProtocol, ""))
				} else {
					assert.Nil(t, port.AppProtocol)
				}
			}
			assert.True(t, found, "scheduler Service has no metrics port")
			assert.Equal(t, before, model)
		})
	}
}

func TestSchedulerMetricsProtocolMissingTemplate(t *testing.T) {
	for _, router := range []*v1alpha2.RouterSpec{nil, {}, {Scheduler: &v1alpha2.SchedulerSpec{}}} {
		model := &v1alpha2.LLMInferenceService{Spec: v1alpha2.LLMInferenceServiceSpec{Router: router}}
		service := (&LLMISVCReconciler{}).expectedSchedulerService(t.Context(), model)
		assert.Empty(t, service.Spec.Ports)
		if router != nil && router.Scheduler != nil {
			assert.False(t, schedulerMetricsTLSEnabled(router.Scheduler.Template))
		} else {
			assert.False(t, schedulerMetricsTLSEnabled(nil))
		}
	}
}

// loadSchedulerPresetInline reads a scheduler preset from config/llmisvcconfig and
// returns its resolved EPPConfig inline as a parsed map.
func loadSchedulerPresetInline(g *WithT, filename string) (*v1alpha2.LLMInferenceServiceConfig, map[string]interface{}) {
	path := filepath.Join(pkgtesting.ProjectRoot(), "config", "llmisvcconfig", filename)
	data, err := os.ReadFile(filepath.Clean(path))
	g.Expect(err).NotTo(HaveOccurred())

	cfg := &v1alpha2.LLMInferenceServiceConfig{}
	g.Expect(yaml.Unmarshal(data, cfg)).To(Succeed())
	g.Expect(cfg.Spec.Router).NotTo(BeNil())
	g.Expect(cfg.Spec.Router.Scheduler).NotTo(BeNil())
	g.Expect(cfg.Spec.Router.Scheduler.Config).NotTo(BeNil())
	g.Expect(cfg.Spec.Router.Scheduler.Config.Inline).NotTo(BeNil())

	obj := map[string]interface{}{}
	g.Expect(yaml.Unmarshal(cfg.Spec.Router.Scheduler.Config.Inline.Raw, &obj)).To(Succeed())
	return cfg, obj
}

// TestInjectLoRAAffinityScorerDefault asserts the LoRA affinity scorer is injected
// into the single-profile default preset: added to the top-level plugins
// list and referenced (weight 4) in the default profile. The baseline has no picker,
// so the scorer is appended at the end of the profile.
func TestInjectLoRAAffinityScorerDefault(t *testing.T) {
	g := NewGomegaWithT(t)

	// Before injection the preset must not reference the scorer.
	_, before := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default.yaml")
	g.Expect(pluginTypeSet(before)).NotTo(HaveKey(loraAffinityScorerPlugin))

	cfg, _ := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default.yaml")
	g.Expect(injectLoRAAffinityScorer(cfg)).To(Succeed())

	after := map[string]interface{}{}
	g.Expect(yaml.Unmarshal(cfg.Spec.Router.Scheduler.Config.Inline.Raw, &after)).To(Succeed())

	g.Expect(pluginTypeSet(after)).To(HaveKey(loraAffinityScorerPlugin))

	refs, found := profilePluginRefs(after, "default")
	g.Expect(found).To(BeTrue())
	g.Expect(refs).To(Equal([]pluginRefWeight{
		{Ref: "prefix-cache-affinity-filter"},
		{Ref: "token-load-scorer"},
		{Ref: loraAffinityScorerPlugin, Weight: 4},
	}))
}

// TestInjectLoRAAffinityScorerPD asserts the scorer is injected into both P/D
// profiles. The picker aggregates all scorers regardless of list position, so
// the scorer ref is appended at the end of each profile.
func TestInjectLoRAAffinityScorerPD(t *testing.T) {
	g := NewGomegaWithT(t)

	cfg, _ := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default-pd.yaml")
	g.Expect(injectLoRAAffinityScorer(cfg)).To(Succeed())

	after := map[string]interface{}{}
	g.Expect(yaml.Unmarshal(cfg.Spec.Router.Scheduler.Config.Inline.Raw, &after)).To(Succeed())

	g.Expect(pluginTypeSet(after)).To(HaveKey(loraAffinityScorerPlugin))

	prefill, found := profilePluginRefs(after, "prefill")
	g.Expect(found).To(BeTrue())
	g.Expect(prefill).To(Equal([]pluginRefWeight{
		{Ref: "prefill-filter"},
		{Ref: "prefix-cache-affinity-filter"},
		{Ref: "token-load-scorer"},
		{Ref: "max-score-picker"},
		{Ref: loraAffinityScorerPlugin, Weight: 4},
	}))

	decode, found := profilePluginRefs(after, "decode")
	g.Expect(found).To(BeTrue())
	g.Expect(decode).To(Equal([]pluginRefWeight{
		{Ref: "decode-filter"},
		{Ref: "active-request-scorer"},
		{Ref: "max-score-picker"},
		{Ref: loraAffinityScorerPlugin, Weight: 4},
	}))
}

// TestInjectLoRAAffinityScorerIdempotent asserts a second injection is a no-op so
// repeated reconciliations don't accumulate duplicate scorer references.
func TestInjectLoRAAffinityScorerIdempotent(t *testing.T) {
	g := NewGomegaWithT(t)

	cfg, _ := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default.yaml")
	g.Expect(injectLoRAAffinityScorer(cfg)).To(Succeed())
	once := cfg.Spec.Router.Scheduler.Config.Inline.Raw

	g.Expect(injectLoRAAffinityScorer(cfg)).To(Succeed())
	g.Expect(cfg.Spec.Router.Scheduler.Config.Inline.Raw).To(Equal(once))
}

// TestInjectLoRAResidencyScorerDefault asserts the residency scorer is
// injected into the single-profile default preset: added to the top-level
// plugins list with the required baseModels parameter, and referenced
// (weight 4) in the default profile. The affinity scorer must not leak in
// alongside it.
func TestInjectLoRAResidencyScorerDefault(t *testing.T) {
	g := NewGomegaWithT(t)

	// Before injection the preset must not reference the scorer.
	_, before := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default.yaml")
	g.Expect(pluginTypeSet(before)).NotTo(HaveKey(loraResidencyScorerPlugin))

	cfg, _ := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default.yaml")
	g.Expect(injectLoRAResidencyScorer(cfg, "test-base-model")).To(Succeed())

	after := map[string]interface{}{}
	g.Expect(yaml.Unmarshal(cfg.Spec.Router.Scheduler.Config.Inline.Raw, &after)).To(Succeed())

	g.Expect(pluginTypeSet(after)).To(HaveKey(loraResidencyScorerPlugin))
	g.Expect(pluginTypeSet(after)).NotTo(HaveKey(loraAffinityScorerPlugin))

	// The plugin definition must carry the baseModels parameter: the
	// residency scorer cannot distinguish a base-model request from a cold
	// adapter without it and refuses to start.
	var baseModels []interface{}
	for _, p := range after["plugins"].([]interface{}) {
		if pm, ok := p.(map[string]interface{}); ok && pm["type"] == loraResidencyScorerPlugin {
			params, _ := pm["parameters"].(map[string]interface{})
			baseModels, _ = params["baseModels"].([]interface{})
		}
	}
	g.Expect(baseModels).To(Equal([]interface{}{"test-base-model"}))

	refs, found := profilePluginRefs(after, "default")
	g.Expect(found).To(BeTrue())
	g.Expect(refs).To(Equal([]pluginRefWeight{
		{Ref: "prefix-cache-affinity-filter"},
		{Ref: "token-load-scorer"},
		{Ref: loraResidencyScorerPlugin, Weight: 4},
	}))
}

// TestInjectLoRAResidencyScorerPD asserts the residency scorer is injected
// into both P/D profiles, appended at the end of each.
func TestInjectLoRAResidencyScorerPD(t *testing.T) {
	g := NewGomegaWithT(t)

	cfg, _ := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default-pd.yaml")
	g.Expect(injectLoRAResidencyScorer(cfg, "test-base-model")).To(Succeed())

	after := map[string]interface{}{}
	g.Expect(yaml.Unmarshal(cfg.Spec.Router.Scheduler.Config.Inline.Raw, &after)).To(Succeed())

	g.Expect(pluginTypeSet(after)).To(HaveKey(loraResidencyScorerPlugin))

	prefill, found := profilePluginRefs(after, "prefill")
	g.Expect(found).To(BeTrue())
	g.Expect(prefill).To(Equal([]pluginRefWeight{
		{Ref: "prefill-filter"},
		{Ref: "prefix-cache-affinity-filter"},
		{Ref: "token-load-scorer"},
		{Ref: "max-score-picker"},
		{Ref: loraResidencyScorerPlugin, Weight: 4},
	}))

	decode, found := profilePluginRefs(after, "decode")
	g.Expect(found).To(BeTrue())
	g.Expect(decode).To(Equal([]pluginRefWeight{
		{Ref: "decode-filter"},
		{Ref: "active-request-scorer"},
		{Ref: "max-score-picker"},
		{Ref: loraResidencyScorerPlugin, Weight: 4},
	}))
}

// TestInjectLoRAResidencyScorerIdempotent asserts a second injection is a
// no-op so repeated reconciliations don't accumulate duplicate plugin
// references.
func TestInjectLoRAResidencyScorerIdempotent(t *testing.T) {
	g := NewGomegaWithT(t)

	cfg, _ := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default.yaml")
	g.Expect(injectLoRAResidencyScorer(cfg, "test-base-model")).To(Succeed())
	once := cfg.Spec.Router.Scheduler.Config.Inline.Raw

	g.Expect(injectLoRAResidencyScorer(cfg, "test-base-model")).To(Succeed())
	g.Expect(cfg.Spec.Router.Scheduler.Config.Inline.Raw).To(Equal(once))
}

// TestRouterVersionSupportsPlugin asserts the version gate opens only for
// llm-d-router versions at or above the plugin minimum, and stays closed when
// the annotation is absent, empty, or unparseable.
func TestRouterVersionSupportsPlugin(t *testing.T) {
	g := NewGomegaWithT(t)

	for _, tc := range []struct {
		version string
		want    bool
	}{
		{"1.0.0", false},
		{"1.1.0", false},
		{"1.2.0", true},
		{"1.3.1", true},
		{"2.0.0", true},
		{"", false},
		{"garbage", false},
	} {
		cfg := &v1alpha2.LLMInferenceServiceConfig{
			Spec: v1alpha2.LLMInferenceServiceSpec{
				Router: &v1alpha2.RouterSpec{
					Scheduler: &v1alpha2.SchedulerSpec{
						Annotations: map[string]string{"app.kubernetes.io/version": tc.version},
					},
				},
			},
		}
		g.Expect(routerVersionSupportsPlugin(t.Context(), cfg, loraResidencyScorerMinVersion)).
			To(Equal(tc.want), "for declared llm-d-router version %q", tc.version)
	}

	// Absent annotation and absent router/scheduler also stay closed.
	noAnnotation := &v1alpha2.LLMInferenceServiceConfig{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{}},
		},
	}
	g.Expect(routerVersionSupportsPlugin(t.Context(), noAnnotation, loraResidencyScorerMinVersion)).To(BeFalse())
	g.Expect(routerVersionSupportsPlugin(t.Context(), &v1alpha2.LLMInferenceServiceConfig{}, loraResidencyScorerMinVersion)).To(BeFalse())
}

// TestPreserveSchedulerConfig covers the config resolution priorities:
//  1. Inline config wins.
//  2. Template carries its own config flag - return nil.
//  3. Current deployment has a config flag - preserve it.
//  4. No config anywhere - fall back to schedulerConfigText().
func TestPreserveSchedulerConfig(t *testing.T) {
	emptyCurr := &appsv1.Deployment{}

	defaultSvc := &v1alpha2.LLMInferenceService{}
	inlineSvc := &v1alpha2.LLMInferenceService{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Config: &v1alpha2.SchedulerConfigSpec{
						Inline: &runtime.RawExtension{Raw: []byte("updated-inline-config")},
					},
				},
			},
		},
	}

	tests := []struct {
		name          string
		llmSvc        *v1alpha2.LLMInferenceService
		curr          *appsv1.Deployment
		expected      []string
		wantGenerated bool
	}{
		{
			name:          "no config anywhere - fallback generated",
			llmSvc:        defaultSvc,
			curr:          emptyCurr,
			wantGenerated: true,
		},
		{
			name:   "current deployment with --config-text - preserves it",
			llmSvc: defaultSvc,
			curr: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{"--config-text", "existing-config-yaml"},
								},
							},
						},
					},
				},
			},
			expected: []string{"--config-text", "existing-config-yaml"},
		},
		{
			name:   "current deployment with -config-text - preserves it",
			llmSvc: defaultSvc,
			curr: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{"-config-text", "old-config"},
								},
							},
						},
					},
				},
			},
			expected: []string{"-config-text", "old-config"},
		},
		{
			name:   "current deployment with --config-file - fallback generated",
			llmSvc: defaultSvc,
			curr: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{"--config-file", "/etc/scheduler/config.yaml"},
								},
							},
						},
					},
				},
			},
			wantGenerated: true,
		},
		{
			name:   "current deployment with --config-file=<path> and --config-text - preserves the text",
			llmSvc: defaultSvc,
			curr: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{"--config-file=/etc/scheduler/config.yaml", "--config-text", "existing-config-yaml"},
								},
							},
						},
					},
				},
			},
			expected: []string{"--config-text", "existing-config-yaml"},
		},
		{
			name:   "current deployment with non-main container - ignored",
			llmSvc: defaultSvc,
			curr: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "sidecar",
									Args: []string{"--config-text", "sidecar-config"},
								},
							},
						},
					},
				},
			},
			wantGenerated: true,
		},
		{
			name:   "inline config overrides existing deployment config",
			llmSvc: inlineSvc,
			curr: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{"--config-text", "stale-config"},
								},
							},
						},
					},
				},
			},
			expected: []string{"--config-text", "updated-inline-config"},
		},
		{
			name:     "inline config used when no existing deployment",
			llmSvc:   inlineSvc,
			curr:     emptyCurr,
			expected: []string{"--config-text", "updated-inline-config"},
		},
		{
			name: "template already has --config-text - returns nil to avoid duplication",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Template: &corev1.PodSpec{
								Containers: []corev1.Container{
									{
										Name: "main",
										Args: []string{"--config-text", "template-config", "--poolName", "test"},
									},
								},
							},
						},
					},
				},
			},
			curr:     emptyCurr,
			expected: nil,
		},
		{
			name: "inline config overrides template config args",
			llmSvc: &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Config: &v1alpha2.SchedulerConfigSpec{
								Inline: &runtime.RawExtension{Raw: []byte("inline-override")},
							},
							Template: &corev1.PodSpec{
								Containers: []corev1.Container{
									{
										Name: "main",
										Args: []string{"--config-text", "template-config"},
									},
								},
							},
						},
					},
				},
			},
			curr:     emptyCurr,
			expected: []string{"--config-text", "inline-override"},
		},
		{
			name:   "config flag as last arg without value - generates fresh config",
			llmSvc: defaultSvc,
			curr: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "main",
									Args: []string{"--config-text"},
								},
							},
						},
					},
				},
			},
			wantGenerated: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			result := preserveSchedulerConfig(tt.llmSvc, tt.curr)
			switch {
			case tt.expected != nil:
				g.Expect(result).To(Equal(tt.expected))
			case tt.wantGenerated:
				g.Expect(result).To(HaveLen(2))
				g.Expect(result[0]).To(Equal("--config-text"))
				g.Expect(result[1]).NotTo(BeEmpty())
			default:
				g.Expect(result).To(BeNil())
			}
		})
	}
}

func TestConfigFlagFromContainers(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "file path after an equals sign", args: []string{"--v=4", "--config-file=/etc/epp/config.yaml"}, want: []string{"--config-file", "/etc/epp/config.yaml"}},
		{name: "empty file path after an equals sign", args: []string{"--config-file="}},
		{name: "config text after an equals sign", args: []string{"--config-text=plugins: []"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			g.Expect(configFlagFromContainers([]corev1.Container{{Name: "main", Args: tt.args}})).To(Equal(tt.want))
		})
	}
}

// TestSchedulerDefaultPreset asserts the single-profile preset shipped in
// config/llmisvcconfig contains the expected plugins:
// approx-prefix-cache-producer, inflight-load-producer, prefix-cache-affinity-filter,
// token-load-scorer with a single default profile.
func TestSchedulerDefaultPreset(t *testing.T) {
	g := NewGomegaWithT(t)

	_, cfg := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default.yaml")

	g.Expect(pluginTypeSet(cfg)).To(SatisfyAll(
		HaveKey("approx-prefix-cache-producer"),
		HaveKey("inflight-load-producer"),
		HaveKey("prefix-cache-affinity-filter"),
		HaveKey("token-load-scorer"),
	))

	profiles := cfg["schedulingProfiles"].([]interface{})
	g.Expect(profiles).To(HaveLen(1))

	refs, found := profilePluginRefs(cfg, "default")
	g.Expect(found).To(BeTrue())
	g.Expect(refs).To(Equal([]pluginRefWeight{
		{Ref: "prefix-cache-affinity-filter"},
		{Ref: "token-load-scorer"},
	}))
}

// TestSchedulerConfigTextOmni asserts the legacy fallback config (routers too
// old for presets) is load-only for omni services: the text prefix-cache chain
// has no TokenizedRequest for audio/image inputs, so prefix-cache-scorer must
// not appear, while non-omni services keep the default chain.
func TestSchedulerConfigTextOmni(t *testing.T) {
	g := NewGomegaWithT(t)

	omniSvc := &v1alpha2.LLMInferenceService{}
	omniSvc.Spec.Runtime = ptr.To(OmniServingRuntimeName)
	omniText := schedulerConfigText(omniSvc)
	g.Expect(omniText).To(ContainSubstring("queue-scorer"))
	g.Expect(omniText).To(ContainSubstring("max-score-picker"))
	g.Expect(omniText).NotTo(ContainSubstring("prefix-cache-scorer"))
	g.Expect(omniText).NotTo(ContainSubstring("kv-cache-utilization-scorer"))

	plainSvc := &v1alpha2.LLMInferenceService{}
	plainText := schedulerConfigText(plainSvc)
	g.Expect(plainText).To(ContainSubstring("prefix-cache-scorer"))
}

func TestFilterArgs(t *testing.T) {
	tests := []struct {
		name              string
		args              []string
		names             map[string]bool
		expectedFiltered  []string
		expectedExtracted map[string]string
	}{
		{
			name:              "no matching args",
			args:              []string{"--poolName", "test-pool", "--grpc-port", "9002"},
			names:             map[string]bool{"kv-cache-usage-percentage-metric": true},
			expectedFiltered:  []string{"--poolName", "test-pool", "--grpc-port", "9002"},
			expectedExtracted: map[string]string{},
		},
		{
			name:              "remove flag with separate value",
			args:              []string{"--poolName", "test-pool", "--kv-cache-usage-percentage-metric", "vllm:kv_cache_usage_perc", "--grpc-port", "9002"},
			names:             map[string]bool{"kv-cache-usage-percentage-metric": true},
			expectedFiltered:  []string{"--poolName", "test-pool", "--grpc-port", "9002"},
			expectedExtracted: map[string]string{"kv-cache-usage-percentage-metric": "vllm:kv_cache_usage_perc"},
		},
		{
			name:              "remove flag with equals value",
			args:              []string{"--poolName", "test-pool", "--kv-cache-usage-percentage-metric=vllm:kv_cache_usage_perc", "--grpc-port", "9002"},
			names:             map[string]bool{"kv-cache-usage-percentage-metric": true},
			expectedFiltered:  []string{"--poolName", "test-pool", "--grpc-port", "9002"},
			expectedExtracted: map[string]string{"kv-cache-usage-percentage-metric": "vllm:kv_cache_usage_perc"},
		},
		{
			name: "remove multiple flags",
			args: []string{
				"--poolName", "test-pool",
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--total-running-requests-metric", "vllm:num_requests_running",
				"--grpc-port", "9002",
			},
			names: map[string]bool{
				"total-queued-requests-metric":  true,
				"total-running-requests-metric": true,
			},
			expectedFiltered: []string{"--poolName", "test-pool", "--grpc-port", "9002"},
			expectedExtracted: map[string]string{
				"total-queued-requests-metric":  "vllm:num_requests_waiting",
				"total-running-requests-metric": "vllm:num_requests_running",
			},
		},
		{
			name:              "flag at end with no value",
			args:              []string{"--poolName", "test-pool", "--lora-info-metric"},
			names:             map[string]bool{"lora-info-metric": true},
			expectedFiltered:  []string{"--poolName", "test-pool"},
			expectedExtracted: map[string]string{"lora-info-metric": ""},
		},
		{
			name:              "flag followed by another flag",
			args:              []string{"--lora-info-metric", "--grpc-port", "9002"},
			names:             map[string]bool{"lora-info-metric": true},
			expectedFiltered:  []string{"--grpc-port", "9002"},
			expectedExtracted: map[string]string{"lora-info-metric": ""},
		},
		{
			name:              "empty args",
			args:              []string{},
			names:             map[string]bool{"kv-cache-usage-percentage-metric": true},
			expectedFiltered:  nil,
			expectedExtracted: map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			filtered, extracted := filterArgs(tt.args, tt.names)
			g.Expect(filtered).To(Equal(tt.expectedFiltered))
			g.Expect(extracted).To(Equal(tt.expectedExtracted))
		})
	}
}

// pluginRefWeight is an ordered (pluginRef, weight) pair from a scheduling
// profile. Weight is 0 when the profile entry omits it; no preset entry sets an
// explicit weight, so the only non-zero weight is 4, added by LoRA injection.
// (EPP itself treats an omitted weight as 1 at scheduling time, but this helper
// records the absence as 0.)
type pluginRefWeight struct {
	Ref    string
	Weight int
}

// pluginTypeSet returns the set of top-level plugin "type" values in a parsed
// EndpointPickerConfig.
func pluginTypeSet(cfg map[string]interface{}) map[string]struct{} {
	out := map[string]struct{}{}
	for _, p := range cfg["plugins"].([]interface{}) {
		out[p.(map[string]interface{})["type"].(string)] = struct{}{}
	}
	return out
}

// profilePluginRefs returns the ordered pluginRef/weight pairs for the named
// scheduling profile. Numbers are decoded as float64 by sigs.k8s.io/yaml.
// found is false when no profile with that name exists.
func profilePluginRefs(cfg map[string]interface{}, name string) (refs []pluginRefWeight, found bool) {
	for _, p := range cfg["schedulingProfiles"].([]interface{}) {
		pm := p.(map[string]interface{})
		if pm["name"] != name {
			continue
		}
		for _, r := range pm["plugins"].([]interface{}) {
			rm := r.(map[string]interface{})
			rw := pluginRefWeight{Ref: rm["pluginRef"].(string)}
			if w, ok := rm["weight"]; ok {
				rw.Weight = int(w.(float64))
			}
			refs = append(refs, rw)
		}
		return refs, true
	}
	return nil, false
}

// TestSchedulerPDDisaggPreset asserts the default prefill/decode (P/D) preset
// shipped in config/llmisvcconfig matches the llm-d pd-disaggregation guide:
// always-disagg-pd-decider for P/D routing, prefix-cache-affinity-filter +
// token-load-scorer for prefill, active-request-scorer for decode.
func TestSchedulerPDDisaggPreset(t *testing.T) {
	g := NewGomegaWithT(t)

	_, cfg := loadSchedulerPresetInline(g, "config-llm-scheduler-eppconfig-default-pd.yaml")

	g.Expect(pluginTypeSet(cfg)).To(SatisfyAll(
		HaveKey("always-disagg-pd-decider"),
		HaveKey("disagg-profile-handler"),
		HaveKey("approx-prefix-cache-producer"),
		HaveKey("inflight-load-producer"),
		HaveKey("prefix-cache-affinity-filter"),
		HaveKey("token-load-scorer"),
		HaveKey("active-request-scorer"),
		HaveKey("prefill-filter"),
		HaveKey("decode-filter"),
		HaveKey("max-score-picker"),
	))

	prefill, found := profilePluginRefs(cfg, "prefill")
	g.Expect(found).To(BeTrue(), "prefill profile should exist")
	g.Expect(prefill).To(Equal([]pluginRefWeight{
		{Ref: "prefill-filter"},
		{Ref: "prefix-cache-affinity-filter"},
		{Ref: "token-load-scorer"},
		{Ref: "max-score-picker"},
	}))

	decode, found := profilePluginRefs(cfg, "decode")
	g.Expect(found).To(BeTrue(), "decode profile should exist")
	g.Expect(decode).To(Equal([]pluginRefWeight{
		{Ref: "decode-filter"},
		{Ref: "active-request-scorer"},
		{Ref: "max-score-picker"},
	}))
}

func TestWithRenamePlugin(t *testing.T) {
	tests := []struct {
		name       string
		configYAML string
		oldType    string
		newType    string
		validate   func(g Gomega, obj map[string]interface{})
	}{
		{
			name: "renames matching plugin type",
			configYAML: `
plugins:
- type: prefill-header-handler
- type: queue-scorer
`,
			oldType: "prefill-header-handler",
			newType: "disagg-headers-handler",
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("disagg-headers-handler"))
				g.Expect(plugins[1].(map[string]interface{})["type"]).To(Equal("queue-scorer"))
			},
		},
		{
			name: "no match - no change",
			configYAML: `
plugins:
- type: queue-scorer
`,
			oldType: "prefill-header-handler",
			newType: "disagg-headers-handler",
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("queue-scorer"))
			},
		},
		{
			name: "already renamed - idempotent",
			configYAML: `
plugins:
- type: disagg-headers-handler
`,
			oldType: "prefill-header-handler",
			newType: "disagg-headers-handler",
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("disagg-headers-handler"))
			},
		},
		{
			name: "renames pluginRef in schedulingProfiles",
			configYAML: `
plugins:
- type: prefill-header-handler
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: prefill-header-handler
  - pluginRef: queue-scorer
`,
			oldType: "prefill-header-handler",
			newType: "disagg-headers-handler",
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("disagg-headers-handler"))

				profiles := obj["schedulingProfiles"].([]interface{})
				profilePlugins := profiles[0].(map[string]interface{})["plugins"].([]interface{})
				g.Expect(profilePlugins[0].(map[string]interface{})["pluginRef"]).To(Equal("disagg-headers-handler"))
				g.Expect(profilePlugins[1].(map[string]interface{})["pluginRef"]).To(Equal("queue-scorer"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			var obj map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(tt.configYAML), &obj)).To(Succeed())
			u := unstructured.Unstructured{Object: obj}
			fn := WithRenamePlugin(tt.oldType, tt.newType)
			g.Expect(fn(context.Background(), &u)).To(Succeed())
			tt.validate(g, u.Object)
		})
	}
}

func TestWithRemovePlugin(t *testing.T) {
	tests := []struct {
		name       string
		configYAML string
		pluginType string
		validate   func(g Gomega, obj map[string]interface{})
	}{
		{
			name: "removes matching plugin",
			configYAML: `
plugins:
- type: disagg-headers-handler
- type: queue-scorer
`,
			pluginType: "disagg-headers-handler",
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("queue-scorer"))
			},
		},
		{
			name: "no match - no change",
			configYAML: `
plugins:
- type: queue-scorer
`,
			pluginType: "disagg-headers-handler",
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("queue-scorer"))
			},
		},
		{
			name: "removes plugin and matching pluginRef from schedulingProfiles",
			configYAML: `
plugins:
- type: prefill-header-handler
- type: queue-scorer
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: prefill-header-handler
  - pluginRef: queue-scorer
`,
			pluginType: "prefill-header-handler",
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("queue-scorer"))

				profiles := obj["schedulingProfiles"].([]interface{})
				profilePlugins := profiles[0].(map[string]interface{})["plugins"].([]interface{})
				g.Expect(profilePlugins).To(HaveLen(1))
				g.Expect(profilePlugins[0].(map[string]interface{})["pluginRef"]).To(Equal("queue-scorer"))
			},
		},
		{
			name: "removes aliased pluginRef when plugin has a name",
			configYAML: `
plugins:
- type: disagg-headers-handler
  name: headers
- type: queue-scorer
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: headers
  - pluginRef: queue-scorer
`,
			pluginType: "disagg-headers-handler",
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("queue-scorer"))

				profiles := obj["schedulingProfiles"].([]interface{})
				profilePlugins := profiles[0].(map[string]interface{})["plugins"].([]interface{})
				g.Expect(profilePlugins).To(HaveLen(1))
				g.Expect(profilePlugins[0].(map[string]interface{})["pluginRef"]).To(Equal("queue-scorer"))
			},
		},
		{
			name: "no plugins field - still removes pluginRef from profiles",
			configYAML: `
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: disagg-headers-handler
`,
			pluginType: "disagg-headers-handler",
			validate: func(g Gomega, obj map[string]interface{}) {
				profiles := obj["schedulingProfiles"].([]interface{})
				profilePlugins := profiles[0].(map[string]interface{})["plugins"].([]interface{})
				g.Expect(profilePlugins).To(BeEmpty())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			var obj map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(tt.configYAML), &obj)).To(Succeed())
			u := unstructured.Unstructured{Object: obj}
			fn := WithRemovePlugin(tt.pluginType)
			g.Expect(fn(t.Context(), &u)).To(Succeed())
			tt.validate(g, u.Object)
		})
	}
}

// validateDeciderOrder checks the GIE loader ordering invariant: every plugin
// referenced in a handler's "deciders" map must appear earlier in the plugins
// list. The GIE loader registers plugins in list order, so a handler that
// references a decider declared later will fail with "plugin not found".
func validateDeciderOrder(g Gomega, obj map[string]interface{}) {
	val, ok := obj["plugins"]
	if !ok {
		return
	}
	plugins, ok := val.([]interface{})
	if !ok {
		return
	}

	typeIndex := map[string]int{}
	for i, p := range plugins {
		pm, ok := p.(map[string]interface{})
		if !ok {
			continue
		}
		if t, ok := pm["type"].(string); ok {
			typeIndex[t] = i
		}
	}

	for i, p := range plugins {
		pm, ok := p.(map[string]interface{})
		if !ok {
			continue
		}
		pluginType, _ := pm["type"].(string)
		params, ok := pm["parameters"].(map[string]interface{})
		if !ok {
			continue
		}
		deciders, ok := params["deciders"].(map[string]interface{})
		if !ok {
			continue
		}
		for role, ref := range deciders {
			refName, ok := ref.(string)
			if !ok {
				continue
			}
			refIdx, exists := typeIndex[refName]
			if !exists {
				// Decider not in the plugins list — may be externally
				// declared (e.g. Path A where the user manages it).
				continue
			}
			g.Expect(refIdx).To(BeNumerically("<", i),
				fmt.Sprintf("%s at index %d references decider %q (role %s) at index %d — decider must appear before handler",
					pluginType, i, refName, role, refIdx))
		}
	}
}

// validateDeciderOrderFromYAML is a convenience wrapper that unmarshals a
// config-text YAML string and then runs validateDeciderOrder on the result.
func validateDeciderOrderFromYAML(g Gomega, configText string) {
	var obj map[string]interface{}
	g.Expect(yaml.Unmarshal([]byte(configText), &obj)).To(Succeed())
	validateDeciderOrder(g, obj)
}

func TestWithMigrateDisaggProfileParams(t *testing.T) {
	tests := []struct {
		name       string
		configYAML string
		validate   func(g Gomega, obj map[string]interface{})
	}{
		{
			name: "migrates deciderPluginName to deciders map",
			configYAML: `
plugins:
- type: disagg-profile-handler
  parameters:
    deciderPluginName: always-disagg-pd-decider
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				params := plugins[0].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("deciderPluginName"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "always-disagg-pd-decider"))
			},
		},
		{
			name: "already has deciders map - idempotent",
			configYAML: `
plugins:
- type: disagg-profile-handler
  parameters:
    deciders:
      prefill: always-disagg-pd-decider
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				params := plugins[0].(map[string]interface{})["parameters"].(map[string]interface{})
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "always-disagg-pd-decider"))
			},
		},
		{
			name: "no matching plugin - no-op",
			configYAML: `
plugins:
- type: queue-scorer
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("queue-scorer"))
			},
		},
		{
			name: "works with old pd-profile-handler type name",
			configYAML: `
plugins:
- type: pd-profile-handler
  parameters:
    deciderPluginName: always-disagg-pd-decider
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				params := plugins[0].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("deciderPluginName"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "always-disagg-pd-decider"))
			},
		},
		{
			name: "migrates threshold 0 to always-disagg-pd-decider",
			configYAML: `
plugins:
- type: pd-profile-handler
  parameters:
    threshold: 0
- type: prefill-filter
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(3))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("always-disagg-pd-decider"))
				params := plugins[1].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "always-disagg-pd-decider"))
			},
		},
		{
			name: "migrates threshold 0 when decider plugin already exists",
			configYAML: `
plugins:
- type: always-disagg-pd-decider
- type: pd-profile-handler
  parameters:
    threshold: 0
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(2))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("always-disagg-pd-decider"))
				params := plugins[1].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "always-disagg-pd-decider"))
			},
		},
		{
			name: "strips threshold when deciderPluginName also present",
			configYAML: `
plugins:
- type: pd-profile-handler
  parameters:
    deciderPluginName: prefix-based-pd-decider
    threshold: 0
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				params := plugins[0].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("deciderPluginName"))
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "prefix-based-pd-decider"))
			},
		},
		{
			name: "migrates non-zero threshold 100 to prefix-based-pd-decider",
			configYAML: `
plugins:
- type: pd-profile-handler
  parameters:
    threshold: 100
- type: prefill-filter
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(3))
				deciderPlugin := plugins[0].(map[string]interface{})
				g.Expect(deciderPlugin["type"]).To(Equal("prefix-based-pd-decider"))
				deciderParams := deciderPlugin["parameters"].(map[string]interface{})
				g.Expect(deciderParams["nonCachedTokens"]).To(Equal(int64(25)))
				params := plugins[1].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "prefix-based-pd-decider"))
			},
		},
		{
			name: "migrates non-zero threshold 5 to prefix-based-pd-decider with ceil",
			configYAML: `
plugins:
- type: pd-profile-handler
  parameters:
    threshold: 5
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				deciderPlugin := plugins[0].(map[string]interface{})
				g.Expect(deciderPlugin["type"]).To(Equal("prefix-based-pd-decider"))
				deciderParams := deciderPlugin["parameters"].(map[string]interface{})
				g.Expect(deciderParams["nonCachedTokens"]).To(Equal(int64(2)))
				params := plugins[1].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "prefix-based-pd-decider"))
			},
		},
		{
			name: "migrates non-zero threshold 1 to prefix-based-pd-decider minimum 1 token",
			configYAML: `
plugins:
- type: pd-profile-handler
  parameters:
    threshold: 1
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				deciderPlugin := plugins[0].(map[string]interface{})
				g.Expect(deciderPlugin["type"]).To(Equal("prefix-based-pd-decider"))
				deciderParams := deciderPlugin["parameters"].(map[string]interface{})
				g.Expect(deciderParams["nonCachedTokens"]).To(Equal(int64(1)))
				params := plugins[1].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "prefix-based-pd-decider"))
			},
		},
		{
			name: "non-zero threshold idempotent when prefix-based-pd-decider already exists",
			configYAML: `
plugins:
- type: prefix-based-pd-decider
  parameters:
    nonCachedTokens: 50
- type: pd-profile-handler
  parameters:
    threshold: 100
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(2))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("prefix-based-pd-decider"))
				params := plugins[1].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "prefix-based-pd-decider"))
			},
		},
		{
			name: "decider inserted before handler not after - load order matters",
			configYAML: `
plugins:
- type: queue-scorer
- type: pd-profile-handler
  parameters:
    threshold: 100
- type: prefill-filter
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(4))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("queue-scorer"))
				deciderPlugin := plugins[1].(map[string]interface{})
				g.Expect(deciderPlugin["type"]).To(Equal("prefix-based-pd-decider"))
				handlerPlugin := plugins[2].(map[string]interface{})
				g.Expect(handlerPlugin["type"]).To(Equal("pd-profile-handler"))
				g.Expect(plugins[3].(map[string]interface{})["type"]).To(Equal("prefill-filter"))
			},
		},
		{
			name: "always-disagg decider inserted before handler not after",
			configYAML: `
plugins:
- type: queue-scorer
- type: pd-profile-handler
  parameters:
    threshold: 0
- type: prefill-filter
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(4))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("queue-scorer"))
				g.Expect(plugins[1].(map[string]interface{})["type"]).To(Equal("always-disagg-pd-decider"))
				handlerPlugin := plugins[2].(map[string]interface{})
				g.Expect(handlerPlugin["type"]).To(Equal("pd-profile-handler"))
				g.Expect(plugins[3].(map[string]interface{})["type"]).To(Equal("prefill-filter"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			var obj map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(tt.configYAML), &obj)).To(Succeed())
			u := unstructured.Unstructured{Object: obj}
			g.Expect(WithMigrateDisaggProfileParams(context.Background(), &u)).To(Succeed())
			tt.validate(g, u.Object)
			validateDeciderOrder(g, u.Object)
		})
	}
}

func TestThresholdToNonCachedTokens(t *testing.T) {
	tests := []struct {
		name     string
		val      interface{}
		expected int64
	}{
		{name: "int64 100", val: int64(100), expected: 25},
		{name: "int64 5", val: int64(5), expected: 2},
		{name: "int64 1", val: int64(1), expected: 1},
		{name: "int64 3", val: int64(3), expected: 1},
		{name: "float64 100.0", val: float64(100.0), expected: 25},
		{name: "float64 0.5", val: float64(0.5), expected: 1},
		{name: "float64 7.0", val: float64(7.0), expected: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			g.Expect(thresholdToNonCachedTokens(tt.val)).To(Equal(tt.expected))
		})
	}
}

func TestWithMigrateDisaggProfileHandlerThreshold(t *testing.T) {
	tests := []struct {
		name       string
		configYAML string
		validate   func(g Gomega, obj map[string]interface{})
	}{
		{
			name: "migrates non-zero threshold with rename and prefix-based-pd-decider",
			configYAML: `
plugins:
- type: pd-profile-handler
  parameters:
    threshold: 0.5
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(2))
				deciderPlugin := plugins[0].(map[string]interface{})
				g.Expect(deciderPlugin["type"]).To(Equal("prefix-based-pd-decider"))
				deciderParams := deciderPlugin["parameters"].(map[string]interface{})
				g.Expect(deciderParams["nonCachedTokens"]).To(Equal(int64(1)))
				pluginMap := plugins[1].(map[string]interface{})
				g.Expect(pluginMap["type"]).To(Equal("disagg-profile-handler"))
				params := pluginMap["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "prefix-based-pd-decider"))
			},
		},
		{
			name: "handles threshold 0 without deciderPluginName",
			configYAML: `
plugins:
- type: pd-profile-handler
  parameters:
    threshold: 0
- type: prefill-filter
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(3))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("always-disagg-pd-decider"))
				pluginMap := plugins[1].(map[string]interface{})
				g.Expect(pluginMap["type"]).To(Equal("disagg-profile-handler"))
				params := pluginMap["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "always-disagg-pd-decider"))
			},
		},
		{
			name: "handles threshold 0 when decider plugin already present",
			configYAML: `
plugins:
- type: always-disagg-pd-decider
- type: pd-profile-handler
  parameters:
    threshold: 0
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(2))
				g.Expect(plugins[0].(map[string]interface{})["type"]).To(Equal("always-disagg-pd-decider"))
				pluginMap := plugins[1].(map[string]interface{})
				g.Expect(pluginMap["type"]).To(Equal("disagg-profile-handler"))
				params := pluginMap["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "always-disagg-pd-decider"))
			},
		},
		{
			name: "migrates non-zero threshold with deciderPluginName - uses specified decider",
			configYAML: `
plugins:
- type: pd-profile-handler
  parameters:
    deciderPluginName: prefix-based-pd-decider
    threshold: 0.5
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				pluginMap := plugins[0].(map[string]interface{})
				g.Expect(pluginMap["type"]).To(Equal("disagg-profile-handler"))
				params := pluginMap["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("deciderPluginName"))
				g.Expect(params).NotTo(HaveKey("threshold"))
				deciders := params["deciders"].(map[string]interface{})
				g.Expect(deciders).To(HaveKeyWithValue("prefill", "prefix-based-pd-decider"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			var obj map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(tt.configYAML), &obj)).To(Succeed())
			u := unstructured.Unstructured{Object: obj}
			g.Expect(withMigrateDisaggProfileHandler(context.Background(), &u)).To(Succeed())
			tt.validate(g, u.Object)
			validateDeciderOrder(g, u.Object)
		})
	}
}

func TestWithRemoveHashBlockSize(t *testing.T) {
	tests := []struct {
		name       string
		configYAML string
		validate   func(g Gomega, obj map[string]interface{})
	}{
		{
			name: "removes hashBlockSize",
			configYAML: `
plugins:
- type: prefix-cache-scorer
  parameters:
    hashBlockSize: 64
    blockSizeTokens: 16
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				params := plugins[0].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).NotTo(HaveKey("hashBlockSize"))
				g.Expect(params).To(HaveKey("blockSizeTokens"))
			},
		},
		{
			name: "no hashBlockSize - no-op",
			configYAML: `
plugins:
- type: prefix-cache-scorer
  parameters:
    blockSizeTokens: 16
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				params := plugins[0].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).To(HaveKey("blockSizeTokens"))
			},
		},
		{
			name: "removes from multiple plugins",
			configYAML: `
plugins:
- type: prefix-cache-scorer
  parameters:
    hashBlockSize: 64
- type: precise-prefix-cache-scorer
  parameters:
    hashBlockSize: 32
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				for _, p := range plugins {
					params := p.(map[string]interface{})["parameters"].(map[string]interface{})
					g.Expect(params).NotTo(HaveKey("hashBlockSize"))
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			var obj map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(tt.configYAML), &obj)).To(Succeed())
			u := unstructured.Unstructured{Object: obj}
			g.Expect(WithRemoveHashBlockSize(context.Background(), &u)).To(Succeed())
			tt.validate(g, u.Object)
		})
	}
}

func TestWithRemovePrefixCacheScorerParametersV09(t *testing.T) {
	tests := []struct {
		name       string
		configYAML string
		validate   func(g Gomega, obj map[string]interface{})
	}{
		{
			name: "removes all parameters except prefixMatchInfoProducerName",
			configYAML: `
plugins:
- type: prefix-cache-scorer
  parameters:
    blockSizeTokens: 16
    hashBlockSize: 64
    prefixMatchInfoProducerName: my-producer
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				params := plugins[0].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(params).To(HaveKey("prefixMatchInfoProducerName"))
				g.Expect(params).NotTo(HaveKey("blockSizeTokens"))
				g.Expect(params).NotTo(HaveKey("hashBlockSize"))
			},
		},
		{
			name: "removes parameters entirely when no prefixMatchInfoProducerName",
			configYAML: `
plugins:
- type: prefix-cache-scorer
  parameters:
    blockSizeTokens: 16
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins[0].(map[string]interface{})).NotTo(HaveKey("parameters"))
			},
		},
		{
			name: "no parameters - no-op",
			configYAML: `
plugins:
- type: prefix-cache-scorer
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins[0].(map[string]interface{})).NotTo(HaveKey("parameters"))
			},
		},
		{
			name: "does not affect other plugins",
			configYAML: `
plugins:
- type: prefix-cache-scorer
  parameters:
    blockSizeTokens: 16
- type: queue-scorer
  parameters:
    someParam: value
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins[0].(map[string]interface{})).NotTo(HaveKey("parameters"))
				queueParams := plugins[1].(map[string]interface{})["parameters"].(map[string]interface{})
				g.Expect(queueParams).To(HaveKeyWithValue("someParam", "value"))
			},
		},
		{
			name: "no plugins - no-op",
			configYAML: `
schedulingProfiles:
- name: default
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				g.Expect(obj).NotTo(HaveKey("plugins"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			var obj map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(tt.configYAML), &obj)).To(Succeed())
			u := unstructured.Unstructured{Object: obj}
			g.Expect(withRemovePrefixCacheScorerParametersV09(context.Background(), &u)).To(Succeed())
			tt.validate(g, u.Object)
		})
	}
}

func TestWithCoreMetricsExtractorPlugin(t *testing.T) {
	tests := []struct {
		name       string
		configYAML string
		extracted  map[string]string
		validate   func(g Gomega, obj map[string]interface{})
	}{
		{
			name: "injects plugin with extracted values",
			configYAML: `
plugins:
- type: queue-scorer
`,
			extracted: map[string]string{
				"total-queued-requests-metric":     "vllm:num_requests_waiting",
				"total-running-requests-metric":    "vllm:num_requests_running",
				"kv-cache-usage-percentage-metric": "vllm:kv_cache_usage_perc",
				"lora-info-metric":                 "vllm:lora_requests_info",
				"cache-info-metric":                "vllm:cache_config_info",
			},
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(2))
				pluginMap := plugins[1].(map[string]interface{})
				g.Expect(pluginMap["type"]).To(Equal(coreMetricsExtractorPlugin))
				params := pluginMap["parameters"].(map[string]interface{})
				g.Expect(params["defaultEngine"]).To(Equal("vllm"))
				engineConfigs := params["engineConfigs"].([]interface{})
				engine := engineConfigs[0].(map[string]interface{})
				g.Expect(engine["queuedRequestsSpec"]).To(Equal("vllm:num_requests_waiting"))
				g.Expect(engine["runningRequestsSpec"]).To(Equal("vllm:num_requests_running"))
				g.Expect(engine["kvUsageSpec"]).To(Equal("vllm:kv_cache_usage_perc"))
			},
		},
		{
			name: "skips when plugin already exists",
			configYAML: `
plugins:
- type: model-server-protocol-metrics
  parameters:
    defaultEngine: vllm
`,
			extracted: map[string]string{
				"kv-cache-usage-percentage-metric": "vllm:kv_cache_usage_perc",
			},
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
			},
		},
		{
			name: "skips when renamed plugin already exists",
			configYAML: `
plugins:
- type: core-metrics-extractor
  parameters:
    defaultEngine: vllm
`,
			extracted: map[string]string{
				"kv-cache-usage-percentage-metric": "vllm:kv_cache_usage_perc",
			},
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
			},
		},
		{
			name: "skips when no values extracted",
			configYAML: `
plugins:
- type: queue-scorer
`,
			extracted: map[string]string{},
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			var obj map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(tt.configYAML), &obj)).To(Succeed())
			u := unstructured.Unstructured{Object: obj}
			fn := withCoreMetricsExtractorPlugin(tt.extracted)
			g.Expect(fn(context.Background(), &u)).To(Succeed())
			tt.validate(g, u.Object)
		})
	}
}

func TestSchedulerTransform(t *testing.T) {
	oldConfigYAML := `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: prefill-header-handler
- type: pd-profile-handler
  parameters:
    deciderPluginName: always-disagg-pd-decider
- type: prefix-cache-scorer
  parameters:
    hashBlockSize: 64
    blockSizeTokens: 16
`

	tests := []struct {
		name           string
		version        string
		validateConfig func(g Gomega, configText string)
	}{
		{
			name:    "applies all migrations for v0.7.0",
			version: "0.7.0",
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).To(ContainSubstring("disagg-headers-handler"))
				g.Expect(configText).NotTo(ContainSubstring("prefill-header-handler"))
				g.Expect(configText).To(ContainSubstring("disagg-profile-handler"))
				g.Expect(configText).NotTo(ContainSubstring("pd-profile-handler"))
				g.Expect(configText).To(ContainSubstring("prefill: always-disagg-pd-decider"))
				g.Expect(configText).NotTo(ContainSubstring("deciderPluginName"))
				g.Expect(configText).NotTo(ContainSubstring("hashBlockSize"))
				g.Expect(configText).To(ContainSubstring("blockSizeTokens"))
			},
		},
		{
			name:    "skips all migrations for v0.6.0",
			version: "0.6.0",
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).To(ContainSubstring("prefill-header-handler"))
				g.Expect(configText).NotTo(ContainSubstring("disagg-headers-handler"))
				g.Expect(configText).To(ContainSubstring("pd-profile-handler"))
				g.Expect(configText).NotTo(ContainSubstring("disagg-profile-handler"))
				g.Expect(configText).To(ContainSubstring("deciderPluginName"))
				g.Expect(configText).To(ContainSubstring("hashBlockSize"))
			},
		},
		{
			name:    "skips all migrations when no version annotation",
			version: "",
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).To(ContainSubstring("prefill-header-handler"))
				g.Expect(configText).To(ContainSubstring("pd-profile-handler"))
				g.Expect(configText).To(ContainSubstring("deciderPluginName"))
				g.Expect(configText).To(ContainSubstring("hashBlockSize"))
			},
		},
		{
			name:    "v0.11.0 strips all legacy disagg plugin names",
			version: "0.11.0",
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).NotTo(ContainSubstring("prefill-header-handler"))
				g.Expect(configText).NotTo(ContainSubstring("disagg-headers-handler"))
				g.Expect(configText).NotTo(ContainSubstring("pd-profile-handler"))
				g.Expect(configText).To(ContainSubstring("disagg-profile-handler"))
				g.Expect(configText).NotTo(ContainSubstring("hashBlockSize"))
				g.Expect(configText).To(ContainSubstring("prefix-cache-scorer"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"app.kubernetes.io/version": tt.version,
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: []string{"--config-text", oldConfigYAML}},
							},
						},
					},
				},
			}

			g.Expect(schedulerTransform(context.Background(), d, &v1alpha2.LLMInferenceService{}, false)).To(Succeed())

			configText := d.Spec.Template.Spec.Containers[0].Args[1]
			tt.validateConfig(g, configText)
		})
	}
}

// TestSchedulerTransformDecomposesPrecisePrefixCacheFromTemplateArgs verifies
// the >=0.9.0 decompose migration applies when the scheduler config is
// supplied via spec.router.scheduler.template.containers[].args (a literal
// "--config-text <yaml>" pair) instead of spec.router.scheduler.config.inline.
func TestSchedulerTransformDecomposesPrecisePrefixCacheFromTemplateArgs(t *testing.T) {
	legacyConfigYAML := `apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
- parameters:
    indexerConfig:
      kvBlockIndexConfig:
        enableMetrics: true
      tokenProcessorConfig:
        blockSize: 64
        hashSeed: "42"
      tokenizersPoolConfig:
        hf:
          tokenizersCacheDir: /mnt/tokenizers
    kvEventsConfig:
      topicFilter: kv
      discoverPods: true
      podDiscoveryConfig:
        socketPort: 5557
  type: precise-prefix-cache-scorer
- type: load-aware-scorer
- type: max-score-picker
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: precise-prefix-cache-scorer
    weight: 2.0
  - pluginRef: load-aware-scorer
    weight: 1.0
  - pluginRef: max-score-picker
`

	g := NewGomegaWithT(t)

	mainContainer := corev1.Container{
		Name: "main",
		Args: []string{
			"--v=4",
			"--secure-serving",
			"--config-text",
			legacyConfigYAML,
		},
	}

	// The Deployment being reconciled: its pod template spec is a verbatim
	// copy of llmSvc.Spec.Router.Scheduler.Template, exactly as
	// expectedSchedulerDeployment builds it.
	d := &appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						"app.kubernetes.io/version": "1.1.0",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{mainContainer},
				},
			},
		},
	}

	// The LLMInferenceService carries the config only via
	// spec.router.scheduler.template.containers[].args; spec.router.scheduler.config
	// is intentionally left unset.
	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "llmisvc-precise-prefix-scorer",
			Namespace: "llmd-singlenode-precise-prefix-cache",
		},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Template: &corev1.PodSpec{
						Containers: []corev1.Container{mainContainer},
					},
				},
			},
		},
	}

	g.Expect(hasPrecisePrefixCachePlugin(llmSvc.Spec)).To(BeTrue(),
		"plugin detection must see the legacy plugin declared in template args, not just config.inline")
	g.Expect(isTokenizerEnabled(llmSvc.Spec)).To(BeTrue())

	g.Expect(schedulerTransform(context.Background(), d, llmSvc, false)).To(Succeed())

	configText := d.Spec.Template.Spec.Containers[0].Args[3]

	// The legacy monolithic plugin must be fully decomposed.
	g.Expect(configText).NotTo(ContainSubstring(precisePrefixCacheScorerPlugin))
	g.Expect(configText).To(ContainSubstring(tokenProducerPlugin))
	g.Expect(configText).To(ContainSubstring(precisePrefixCacheProducerPlugin))
	g.Expect(configText).To(ContainSubstring(prefixCacheScorerPlugin))
	g.Expect(configText).To(ContainSubstring("prefixMatchInfoProducerName"))

	// apiVersion must be migrated to the current llm-d.ai group.
	g.Expect(configText).To(ContainSubstring("apiVersion: llm-d.ai/v1alpha1"))
	g.Expect(configText).NotTo(ContainSubstring("inference.networking.x-k8s.io/v1alpha1"))

	// tokenProcessorConfig must be promoted to the producer's top-level
	// parameters, not left nested inside indexerConfig.
	u := unstructured.Unstructured{}
	g.Expect(yaml.Unmarshal([]byte(configText), &u)).To(Succeed())
	val, found, err := unstructured.NestedFieldNoCopy(u.Object, "plugins")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	plugins := val.([]interface{})

	var producerPlugin map[string]interface{}
	for _, p := range plugins {
		pm := p.(map[string]interface{})
		if pm["type"] == precisePrefixCacheProducerPlugin {
			producerPlugin = pm
		}
	}
	g.Expect(producerPlugin).NotTo(BeNil(), "expected a precise-prefix-cache-producer plugin in the decomposed pipeline")

	params, _ := producerPlugin["parameters"].(map[string]interface{})
	g.Expect(params).To(HaveKey("tokenProcessorConfig"), "tokenProcessorConfig must be promoted to top-level parameters")
	kvEventsConfig, ok := params["kvEventsConfig"].(map[string]interface{})
	g.Expect(ok).To(BeTrue(), "expected kvEventsConfig on the decomposed producer")
	g.Expect(kvEventsConfig).NotTo(HaveKey("zmqEndpoint"), "router v1.1.0 rejects a non-loopback EPP bind")
	g.Expect(kvEventsConfig).To(HaveKeyWithValue("discoverPods", true), "the producer must discover engine sockets")
	podDiscoveryConfig, ok := kvEventsConfig["podDiscoveryConfig"].(map[string]interface{})
	g.Expect(ok).To(BeTrue(), "expected podDiscoveryConfig on the decomposed producer")
	g.Expect(podDiscoveryConfig).To(HaveKeyWithValue("socketPort", int64(5557)))

	if indexerConfig, ok := params["indexerConfig"].(map[string]interface{}); ok {
		g.Expect(indexerConfig).NotTo(HaveKey("tokenProcessorConfig"), "tokenProcessorConfig must no longer be nested inside indexerConfig")
		g.Expect(indexerConfig).NotTo(HaveKey("tokenizersPoolConfig"), "tokenizersPoolConfig is replaced by the standalone token-producer")
	}
}

func TestSchedulerTransformRejectsUnsafeKVEventsZMQEndpoint(t *testing.T) {
	configTemplate := `apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
plugins:
- type: precise-prefix-cache-producer
  parameters:
    kvEventsConfig:
      zmqEndpoint: %s
      %s
`

	tests := []struct {
		name        string
		version     string
		endpoint    string
		allow       string
		wantErr     bool
		errContains string
	}{
		{
			name:        "rejects a non-loopback endpoint for v1.1.0",
			version:     "1.1.0",
			endpoint:    "tcp://*:5557",
			wantErr:     true,
			errContains: "the workload publisher must change with it",
		},
		{
			name:     "allows an explicit unsafe publisher opt-in",
			version:  "1.1.0",
			endpoint: "tcp://*:5557",
			allow:    "allowUntrustedPublishers: true",
		},
		{
			name:     "allows a loopback endpoint",
			version:  "1.1.0",
			endpoint: "tcp://127.0.0.1:5557",
		},
		{
			name:     "allows any loopback IP",
			version:  "1.1.0",
			endpoint: "tcp://127.0.0.2:5557",
		},
		{
			name:     "keeps the old endpoint for v1.0.0",
			version:  "1.0.0",
			endpoint: "tcp://*:5557",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := fmt.Sprintf(configTemplate, tt.endpoint, tt.allow)
			d := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "test-scheduler", Namespace: "test-ns"},
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{"app.kubernetes.io/version": tt.version},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{{Name: "main", Args: []string{"--config-text", config}}},
						},
					},
				},
			}

			err := schedulerTransform(t.Context(), d, &v1alpha2.LLMInferenceService{}, false)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
				assert.Equal(t, config, d.Spec.Template.Spec.Containers[0].Args[1],
					"the controller must not rewrite only the scheduler side")

				llmSvc := &v1alpha2.LLMInferenceService{}
				r := &LLMISVCReconciler{EventRecorder: record.NewFakeRecorder(1)}
				terminalErr := r.schedulerReconcileError(llmSvc, fmt.Errorf("wrapped: %w", err))
				require.ErrorIs(t, terminalErr, reconcile.TerminalError(nil))
				condition := llmSvc.Status.GetCondition(v1alpha2.SchedulerWorkloadReady)
				require.NotNil(t, condition)
				assert.True(t, condition.IsFalse())
				assert.Equal(t, "UnsafeKVEventsZMQEndpoint", condition.Reason)
				select {
				case event := <-r.EventRecorder.(*record.FakeRecorder).Events:
					assert.Contains(t, event, "UnsafeKVEventsZMQEndpoint")
				default:
					t.Fatal("expected an UnsafeKVEventsZMQEndpoint event")
				}
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestSchedulerTransformMaxRequestBodySizeFlag(t *testing.T) {
	sidecar := corev1.Container{Name: "sidecar", Args: []string{"--max-request-body-size=1"}}
	presetCommand := []string{"/app/epp", "--pool-name", "p", "--max-request-body-size=0"}
	strippedCommand := []string{"/app/epp", "--pool-name", "p"}

	tests := []struct {
		name    string
		version string
		main    corev1.Container
		want    corev1.Container
	}{
		{
			name:    "drops the flag below v1.1.0",
			version: "1.0.0",
			main:    corev1.Container{Name: "main", Command: presetCommand},
			want:    corev1.Container{Name: "main", Command: strippedCommand},
		},
		{
			name:    "drops the flag and its value from args",
			version: "1.0.0",
			main:    corev1.Container{Name: "main", Command: []string{"/app/epp"}, Args: []string{"--max-request-body-size", "64Mi", "--zap-encoder", "json"}},
			want:    corev1.Container{Name: "main", Command: []string{"/app/epp"}, Args: []string{"--zap-encoder", "json"}},
		},
		{
			name:    "drops the flag below the versions that get migrations",
			version: "0.6.0",
			main:    corev1.Container{Name: "main", Command: presetCommand},
			want:    corev1.Container{Name: "main", Command: strippedCommand},
		},
		{
			name:    "drops the flag without a version annotation",
			version: "",
			main:    corev1.Container{Name: "main", Command: presetCommand},
			want:    corev1.Container{Name: "main", Command: strippedCommand},
		},
		{
			name:    "keeps the flag from v1.1.0",
			version: "1.1.0",
			main:    corev1.Container{Name: "main", Command: presetCommand},
			want:    corev1.Container{Name: "main", Command: presetCommand},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{"app.kubernetes.io/version": tt.version},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{*tt.main.DeepCopy(), *sidecar.DeepCopy()},
						},
					},
				},
			}

			require.NoError(t, schedulerTransform(t.Context(), d, &v1alpha2.LLMInferenceService{}, false))
			assert.Equal(t, []corev1.Container{tt.want, sidecar}, d.Spec.Template.Spec.Containers)
		})
	}
}

// TestSchedulerTransformMigratesLLMDAPIVersion verifies the version-gated
// (>=0.9.0) EndpointPickerConfig apiVersion rewrite in isolation:
//   - 0.9.0: inference.networking.x-k8s.io/v1alpha1 -> llm-d.ai/v1alpha1
//   - 0.8.0: old apiVersion preserved (the pre-0.9.0 binary still accepts it)
//   - 0.9.0 + new apiVersion: left unchanged (idempotent)
func TestSchedulerTransformMigratesLLMDAPIVersion(t *testing.T) {
	oldAPIVersionConfig := `apiVersion: inference.networking.x-k8s.io/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
`

	tests := []struct {
		name           string
		version        string
		configYAML     string
		validateConfig func(g Gomega, configText string)
	}{
		{
			name:       "migrates apiVersion for v0.9.0",
			version:    "0.9.0",
			configYAML: oldAPIVersionConfig,
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).To(ContainSubstring("apiVersion: llm-d.ai/v1alpha1"))
				g.Expect(configText).NotTo(ContainSubstring("inference.networking.x-k8s.io/v1alpha1"))
			},
		},
		{
			name:       "preserves old apiVersion for v0.8.0",
			version:    "0.8.0",
			configYAML: oldAPIVersionConfig,
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).To(ContainSubstring("apiVersion: inference.networking.x-k8s.io/v1alpha1"))
				g.Expect(configText).NotTo(ContainSubstring("llm-d.ai/v1alpha1"))
			},
		},
		{
			name:    "leaves new apiVersion unchanged for v0.9.0",
			version: "0.9.0",
			configYAML: `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: single-profile-handler
`,
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).To(ContainSubstring("apiVersion: llm-d.ai/v1alpha1"))
				g.Expect(configText).NotTo(ContainSubstring("inference.networking.x-k8s.io/v1alpha1"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"app.kubernetes.io/version": tt.version,
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: []string{"--config-text", tt.configYAML}},
							},
						},
					},
				},
			}

			g.Expect(schedulerTransform(context.Background(), d, &v1alpha2.LLMInferenceService{}, false)).To(Succeed())

			configText := d.Spec.Template.Spec.Containers[0].Args[1]
			tt.validateConfig(g, configText)
		})
	}
}

func TestSchedulerTransformThreshold(t *testing.T) {
	tests := []struct {
		name           string
		configYAML     string
		version        string
		validateConfig func(g Gomega, configText string)
	}{
		{
			name: "migrates non-zero threshold in full transform",
			configYAML: `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: prefill-header-handler
- type: pd-profile-handler
  parameters:
    threshold: 0.5
- type: prefix-cache-scorer
  parameters:
    hashBlockSize: 64
    blockSizeTokens: 16
`,
			version: "0.7.0",
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).To(ContainSubstring("disagg-headers-handler"))
				g.Expect(configText).NotTo(ContainSubstring("prefill-header-handler"))
				g.Expect(configText).To(ContainSubstring("disagg-profile-handler"))
				g.Expect(configText).NotTo(ContainSubstring("pd-profile-handler"))
				g.Expect(configText).To(ContainSubstring("prefix-based-pd-decider"))
				g.Expect(configText).To(ContainSubstring("nonCachedTokens"))
				g.Expect(configText).NotTo(ContainSubstring("threshold"))
				g.Expect(configText).NotTo(ContainSubstring("hashBlockSize"))
				g.Expect(configText).To(ContainSubstring("blockSizeTokens"))
			},
		},
		{
			name: "migrates non-zero threshold with deciderPluginName in full transform",
			configYAML: `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: prefill-header-handler
- type: pd-profile-handler
  parameters:
    deciderPluginName: prefix-based-pd-decider
    threshold: 0.5
- type: prefix-cache-scorer
  parameters:
    hashBlockSize: 64
`,
			version: "0.7.0",
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).To(ContainSubstring("disagg-headers-handler"))
				g.Expect(configText).NotTo(ContainSubstring("prefill-header-handler"))
				g.Expect(configText).To(ContainSubstring("disagg-profile-handler"))
				g.Expect(configText).NotTo(ContainSubstring("pd-profile-handler"))
				g.Expect(configText).NotTo(ContainSubstring("deciderPluginName"))
				g.Expect(configText).NotTo(ContainSubstring("threshold"))
				g.Expect(configText).To(ContainSubstring("prefill: prefix-based-pd-decider"))
				g.Expect(configText).NotTo(ContainSubstring("hashBlockSize"))
			},
		},
		{
			name: "migrates threshold 0 in full transform",
			configYAML: `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: prefill-header-handler
- type: pd-profile-handler
  parameters:
    threshold: 0
- type: prefix-cache-scorer
  parameters:
    hashBlockSize: 64
    blockSizeTokens: 16
`,
			version: "0.7.0",
			validateConfig: func(g Gomega, configText string) {
				g.Expect(configText).To(ContainSubstring("disagg-headers-handler"))
				g.Expect(configText).NotTo(ContainSubstring("prefill-header-handler"))
				g.Expect(configText).To(ContainSubstring("disagg-profile-handler"))
				g.Expect(configText).NotTo(ContainSubstring("pd-profile-handler"))
				g.Expect(configText).To(ContainSubstring("prefill: always-disagg-pd-decider"))
				g.Expect(configText).NotTo(ContainSubstring("threshold"))
				g.Expect(configText).To(ContainSubstring("always-disagg-pd-decider"))
				g.Expect(configText).NotTo(ContainSubstring("hashBlockSize"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"app.kubernetes.io/version": tt.version,
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: []string{"--config-text", tt.configYAML}},
							},
						},
					},
				},
			}

			g.Expect(schedulerTransform(context.Background(), d, &v1alpha2.LLMInferenceService{}, false)).To(Succeed())

			configText := d.Spec.Template.Spec.Containers[0].Args[1]
			tt.validateConfig(g, configText)
			validateDeciderOrderFromYAML(g, configText)
		})
	}
}

func TestFullMigrationPipeline(t *testing.T) {
	// Config with all deprecated v0.6 features, on the current llm-d.ai apiVersion.
	oldConfigYAML := `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: prefill-header-handler
- type: prefill-filter
- type: decode-filter
- type: queue-scorer
- type: prefix-cache-scorer
  parameters:
    hashBlockSize: 64
    blockSizeTokens: 16
    indexerConfig:
      tokenProcessorConfig:
        batchSize: 1024
- type: max-score-picker
- type: always-disagg-pd-decider
- type: pd-profile-handler
  parameters:
    deciderPluginName: always-disagg-pd-decider
schedulingProfiles:
- name: prefill
  plugins:
  - pluginRef: prefill-filter
  - pluginRef: queue-scorer
  - pluginRef: max-score-picker
- name: decode
  plugins:
  - pluginRef: decode-filter
  - pluginRef: prefix-cache-scorer
  - pluginRef: queue-scorer
  - pluginRef: max-score-picker
`

	tests := []struct {
		name           string
		version        string
		extraArgs      []string
		validateConfig func(g Gomega, configText string)
		validateArgs   func(g Gomega, args []string)
	}{
		{
			name:    "full migration of old v0.6 config to v0.7",
			version: "0.7.0",
			extraArgs: []string{
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--total-running-requests-metric", "vllm:num_requests_running",
				"--kv-cache-usage-percentage-metric", "vllm:kv_cache_usage_perc",
				"--grpc-port", "9002",
			},
			validateConfig: func(g Gomega, configText string) {
				// Plugin renames applied
				g.Expect(configText).To(ContainSubstring("disagg-headers-handler"))
				g.Expect(configText).NotTo(ContainSubstring("prefill-header-handler"))
				g.Expect(configText).To(ContainSubstring("disagg-profile-handler"))
				g.Expect(configText).NotTo(ContainSubstring("pd-profile-handler"))

				// Parameter restructuring applied
				g.Expect(configText).To(ContainSubstring("prefill: always-disagg-pd-decider"))
				g.Expect(configText).NotTo(ContainSubstring("deciderPluginName"))

				// Deprecated field removed
				g.Expect(configText).NotTo(ContainSubstring("hashBlockSize"))

				// Pre-existing migrations applied
				g.Expect(configText).To(ContainSubstring("blockSizeTokens"))

				// CLI flag values moved to model-server-protocol-metrics plugin
				g.Expect(configText).To(ContainSubstring("model-server-protocol-metrics"))
				g.Expect(configText).To(ContainSubstring("vllm:num_requests_waiting"))
				g.Expect(configText).To(ContainSubstring("vllm:num_requests_running"))
				g.Expect(configText).To(ContainSubstring("vllm:kv_cache_usage_perc"))

				// Unchanged plugins preserved
				g.Expect(configText).To(ContainSubstring("prefill-filter"))
				g.Expect(configText).To(ContainSubstring("decode-filter"))
				g.Expect(configText).To(ContainSubstring("queue-scorer"))
				g.Expect(configText).To(ContainSubstring("max-score-picker"))
			},
			validateArgs: func(g Gomega, args []string) {
				// Metric flags removed
				for _, a := range args {
					g.Expect(a).NotTo(ContainSubstring("total-queued-requests-metric"))
					g.Expect(a).NotTo(ContainSubstring("total-running-requests-metric"))
					g.Expect(a).NotTo(ContainSubstring("kv-cache-usage-percentage-metric"))
				}
				// Non-metric flags preserved
				g.Expect(args).To(ContainElement("--grpc-port"))
				g.Expect(args).To(ContainElement("9002"))
			},
		},
		{
			name:    "v0.8.0 renames model-server-protocol-metrics to core-metrics-extractor",
			version: "0.8.0",
			extraArgs: []string{
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--total-running-requests-metric", "vllm:num_requests_running",
				"--kv-cache-usage-percentage-metric", "vllm:kv_cache_usage_perc",
				"--grpc-port", "9002",
			},
			validateConfig: func(g Gomega, configText string) {
				// v0.8.0 plugin name used
				g.Expect(configText).To(ContainSubstring("core-metrics-extractor"))
				g.Expect(configText).NotTo(ContainSubstring("model-server-protocol-metrics"))

				// Metric values present
				g.Expect(configText).To(ContainSubstring("vllm:num_requests_waiting"))
				g.Expect(configText).To(ContainSubstring("vllm:num_requests_running"))
				g.Expect(configText).To(ContainSubstring("vllm:kv_cache_usage_perc"))

				// v0.7 renames also applied
				g.Expect(configText).To(ContainSubstring("disagg-headers-handler"))
				g.Expect(configText).NotTo(ContainSubstring("prefill-header-handler"))
			},
			validateArgs: func(g Gomega, args []string) {
				for _, a := range args {
					g.Expect(a).NotTo(ContainSubstring("total-queued-requests-metric"))
					g.Expect(a).NotTo(ContainSubstring("total-running-requests-metric"))
					g.Expect(a).NotTo(ContainSubstring("kv-cache-usage-percentage-metric"))
				}
				g.Expect(args).To(ContainElement("--grpc-port"))
				g.Expect(args).To(ContainElement("9002"))
			},
		},
		{
			name:    "old config left untouched for v0.6.0",
			version: "0.6.0",
			extraArgs: []string{
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
			},
			validateConfig: func(g Gomega, configText string) {
				// v0.7 renames NOT applied
				g.Expect(configText).To(ContainSubstring("prefill-header-handler"))
				g.Expect(configText).To(ContainSubstring("pd-profile-handler"))
				g.Expect(configText).To(ContainSubstring("deciderPluginName"))
				g.Expect(configText).To(ContainSubstring("hashBlockSize"))

				// No model-server-protocol-metrics injected
				g.Expect(configText).NotTo(ContainSubstring("model-server-protocol-metrics"))

				// Pre-existing migrations still applied (unconditional)
				g.Expect(configText).To(ContainSubstring("blockSizeTokens"))
			},
			validateArgs: func(g Gomega, args []string) {
				// CLI flags preserved for v0.6 binary
				g.Expect(args).To(ContainElement("--total-queued-requests-metric"))
				g.Expect(args).To(ContainElement("vllm:num_requests_waiting"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			args := append([]string{"--config-text", oldConfigYAML}, tt.extraArgs...)
			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"app.kubernetes.io/version": tt.version,
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: args},
							},
						},
					},
				},
			}

			ctx := context.Background()

			// Stage 1: unconditional pre-v0.7 migrations
			g.Expect(mutateSchedulerConfig(ctx, d,
				WithMigrateTokenProcessorConfig,
				WithMigrateBlockSizeToBlockSizeTokens,
			)).To(Succeed())

			// Stage 2: version-gated v0.7 migrations (single pass)
			g.Expect(schedulerTransform(ctx, d, &v1alpha2.LLMInferenceService{}, false)).To(Succeed())

			resultArgs := d.Spec.Template.Spec.Containers[0].Args
			for i, a := range resultArgs {
				if a == "--config-text" && i+1 < len(resultArgs) {
					tt.validateConfig(g, resultArgs[i+1])
					validateDeciderOrderFromYAML(g, resultArgs[i+1])
				}
			}
			tt.validateArgs(g, resultArgs)
		})
	}
}

func TestFullMigrationPipelineNonZeroThreshold(t *testing.T) {
	oldConfigYAML := `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: prefill-header-handler
- type: prefill-filter
- type: decode-filter
- type: queue-scorer
- type: prefix-cache-scorer
  parameters:
    hashBlockSize: 64
    blockSizeTokens: 16
- type: max-score-picker
- type: pd-profile-handler
  parameters:
    threshold: 100
schedulingProfiles:
- name: prefill
  plugins:
  - pluginRef: prefill-filter
  - pluginRef: queue-scorer
  - pluginRef: max-score-picker
- name: decode
  plugins:
  - pluginRef: decode-filter
  - pluginRef: prefix-cache-scorer
  - pluginRef: queue-scorer
  - pluginRef: max-score-picker
`
	g := NewGomegaWithT(t)

	d := &appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						"app.kubernetes.io/version": "0.7.0",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "main", Args: []string{"--config-text", oldConfigYAML}},
					},
				},
			},
		},
	}

	ctx := context.Background()
	g.Expect(schedulerTransform(ctx, d, &v1alpha2.LLMInferenceService{}, false)).To(Succeed())

	configText := d.Spec.Template.Spec.Containers[0].Args[1]

	// Plugin renames applied
	g.Expect(configText).To(ContainSubstring("disagg-headers-handler"))
	g.Expect(configText).NotTo(ContainSubstring("prefill-header-handler"))
	g.Expect(configText).To(ContainSubstring("disagg-profile-handler"))
	g.Expect(configText).NotTo(ContainSubstring("pd-profile-handler"))

	// Non-zero threshold migrated to prefix-based-pd-decider
	g.Expect(configText).NotTo(ContainSubstring("threshold"))
	g.Expect(configText).To(ContainSubstring("prefix-based-pd-decider"))
	g.Expect(configText).To(ContainSubstring("nonCachedTokens"))
	g.Expect(configText).To(ContainSubstring("prefill: prefix-based-pd-decider"))

	// Deprecated field removed
	g.Expect(configText).NotTo(ContainSubstring("hashBlockSize"))
	g.Expect(configText).To(ContainSubstring("blockSizeTokens"))

	// Unchanged plugins preserved
	g.Expect(configText).To(ContainSubstring("prefill-filter"))
	g.Expect(configText).To(ContainSubstring("decode-filter"))
	g.Expect(configText).To(ContainSubstring("queue-scorer"))
	g.Expect(configText).To(ContainSubstring("max-score-picker"))

	// Decider ordering invariant
	validateDeciderOrderFromYAML(g, configText)
}

func TestExtractDeprecatedMetricFlags(t *testing.T) {
	tests := []struct {
		name              string
		args              []string
		expectedFiltered  []string
		expectedExtracted map[string]string
	}{
		{
			name: "extracts all metric flags",
			args: []string{
				"--config-text", "someyaml",
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--kv-cache-usage-percentage-metric", "vllm:kv_cache_usage_perc",
				"--grpc-port", "9002",
			},
			expectedFiltered: []string{"--config-text", "someyaml", "--grpc-port", "9002"},
			expectedExtracted: map[string]string{
				"total-queued-requests-metric":     "vllm:num_requests_waiting",
				"kv-cache-usage-percentage-metric": "vllm:kv_cache_usage_perc",
			},
		},
		{
			name:              "no metric flags - returns nil",
			args:              []string{"--config-text", "someyaml", "--grpc-port", "9002"},
			expectedFiltered:  []string{"--config-text", "someyaml", "--grpc-port", "9002"},
			expectedExtracted: nil,
		},
		{
			name: "extracts all five deprecated flags",
			args: []string{
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--total-running-requests-metric", "vllm:num_requests_running",
				"--kv-cache-usage-percentage-metric", "vllm:kv_cache_usage_perc",
				"--lora-info-metric", "vllm:lora_requests_info",
				"--cache-info-metric", "vllm:cache_config_info",
			},
			expectedFiltered: nil,
			expectedExtracted: map[string]string{
				"total-queued-requests-metric":     "vllm:num_requests_waiting",
				"total-running-requests-metric":    "vllm:num_requests_running",
				"kv-cache-usage-percentage-metric": "vllm:kv_cache_usage_perc",
				"lora-info-metric":                 "vllm:lora_requests_info",
				"cache-info-metric":                "vllm:cache_config_info",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: tt.args},
							},
						},
					},
				},
			}
			extracted := extractDeprecatedMetricFlags(d)
			g.Expect(d.Spec.Template.Spec.Containers[0].Args).To(Equal(tt.expectedFiltered))
			g.Expect(extracted).To(Equal(tt.expectedExtracted))
		})
	}
}

func TestSchedulerTransformGatesMetricFlagExtraction(t *testing.T) {
	configYAML := `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: queue-scorer
`

	tests := []struct {
		name           string
		args           []string
		expectErr      bool
		errSubstring   string
		validateArgs   func(g Gomega, args []string)
		validateConfig func(g Gomega, args []string)
	}{
		{
			name: "config-file with deprecated flags returns error",
			args: []string{
				"--config-file", "/etc/scheduler/config.yaml",
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--kv-cache-usage-percentage-metric", "vllm:kv_cache_usage_perc",
			},
			expectErr:    true,
			errSubstring: "no inline --config-text",
		},
		{
			name: "no config flag with deprecated flags returns error",
			args: []string{
				"--grpc-port", "9002",
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
			},
			expectErr:    true,
			errSubstring: "no inline --config-text",
		},
		{
			name: "config-file without deprecated flags succeeds",
			args: []string{
				"--config-file", "/etc/scheduler/config.yaml",
				"--grpc-port", "9002",
			},
			expectErr: false,
			validateArgs: func(g Gomega, args []string) {
				g.Expect(args).To(ContainElement("--config-file"))
				g.Expect(args).To(ContainElement("/etc/scheduler/config.yaml"))
				g.Expect(args).To(ContainElement("--grpc-port"))
			},
		},
		{
			name: "configText camelCase with deprecated flags succeeds",
			args: []string{
				"--configText", configYAML,
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--kv-cache-usage-percentage-metric", "vllm:kv_cache_usage_perc",
				"--grpc-port", "9002",
			},
			expectErr: false,
			validateArgs: func(g Gomega, args []string) {
				for _, a := range args {
					g.Expect(a).NotTo(ContainSubstring("total-queued-requests-metric"))
					g.Expect(a).NotTo(ContainSubstring("kv-cache-usage-percentage-metric"))
				}
				g.Expect(args).To(ContainElement("--grpc-port"))
			},
			validateConfig: func(g Gomega, args []string) {
				for i, a := range args {
					if a == "--configText" && i+1 < len(args) {
						g.Expect(args[i+1]).To(ContainSubstring("model-server-protocol-metrics"))
						g.Expect(args[i+1]).To(ContainSubstring("vllm:num_requests_waiting"))
						g.Expect(args[i+1]).To(ContainSubstring("vllm:kv_cache_usage_perc"))
						return
					}
				}
				g.Expect(true).To(BeFalse(), "expected --configText arg not found")
			},
		},
		{
			name: "config-text with deprecated flags succeeds (existing behavior)",
			args: []string{
				"--config-text", configYAML,
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--grpc-port", "9002",
			},
			expectErr: false,
			validateArgs: func(g Gomega, args []string) {
				for _, a := range args {
					g.Expect(a).NotTo(ContainSubstring("total-queued-requests-metric"))
				}
				g.Expect(args).To(ContainElement("--grpc-port"))
			},
			validateConfig: func(g Gomega, args []string) {
				for i, a := range args {
					if a == "--config-text" && i+1 < len(args) {
						g.Expect(args[i+1]).To(ContainSubstring("model-server-protocol-metrics"))
						g.Expect(args[i+1]).To(ContainSubstring("vllm:num_requests_waiting"))
						return
					}
				}
				g.Expect(true).To(BeFalse(), "expected --config-text arg not found")
			},
		},
		{
			name: "single-dash -config-text with deprecated flags succeeds",
			args: []string{
				"-config-text", configYAML,
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--grpc-port", "9002",
			},
			expectErr: false,
			validateArgs: func(g Gomega, args []string) {
				for _, a := range args {
					g.Expect(a).NotTo(ContainSubstring("total-queued-requests-metric"))
				}
				g.Expect(args).To(ContainElement("--grpc-port"))
			},
			validateConfig: func(g Gomega, args []string) {
				for i, a := range args {
					if a == "-config-text" && i+1 < len(args) {
						g.Expect(args[i+1]).To(ContainSubstring("model-server-protocol-metrics"))
						g.Expect(args[i+1]).To(ContainSubstring("vllm:num_requests_waiting"))
						return
					}
				}
				g.Expect(true).To(BeFalse(), "expected -config-text arg not found")
			},
		},
		{
			name: "single-dash -configText with deprecated flags succeeds",
			args: []string{
				"-configText", configYAML,
				"--total-queued-requests-metric", "vllm:num_requests_waiting",
				"--grpc-port", "9002",
			},
			expectErr: false,
			validateArgs: func(g Gomega, args []string) {
				for _, a := range args {
					g.Expect(a).NotTo(ContainSubstring("total-queued-requests-metric"))
				}
				g.Expect(args).To(ContainElement("--grpc-port"))
			},
			validateConfig: func(g Gomega, args []string) {
				for i, a := range args {
					if a == "-configText" && i+1 < len(args) {
						g.Expect(args[i+1]).To(ContainSubstring("model-server-protocol-metrics"))
						g.Expect(args[i+1]).To(ContainSubstring("vllm:num_requests_waiting"))
						return
					}
				}
				g.Expect(true).To(BeFalse(), "expected -configText arg not found")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			d := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-scheduler",
					Namespace: "test-ns",
				},
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"app.kubernetes.io/version": "0.7.0",
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: tt.args},
							},
						},
					},
				},
			}

			err := schedulerTransform(context.Background(), d, &v1alpha2.LLMInferenceService{}, false)
			if tt.expectErr {
				g.Expect(err).To(HaveOccurred())
				g.Expect(err.Error()).To(ContainSubstring(tt.errSubstring))
				return
			}
			g.Expect(err).NotTo(HaveOccurred())

			resultArgs := d.Spec.Template.Spec.Containers[0].Args
			if tt.validateArgs != nil {
				tt.validateArgs(g, resultArgs)
			}
			if tt.validateConfig != nil {
				tt.validateConfig(g, resultArgs)
			}
		})
	}
}

func TestMetricsDataSourceParameters(t *testing.T) {
	tests := []struct {
		name         string
		extracted    map[string]string
		expectErr    bool
		errSubstring string
		expected     map[string]interface{}
	}{
		{
			name: "converts scheme, path, port and insecureSkipVerify",
			extracted: map[string]string{
				modelServerMetricsSchemeFlag:             "https",
				modelServerMetricsPathFlag:               "/custom/metrics",
				modelServerMetricsPortFlag:               "8002",
				modelServerMetricsInsecureSkipVerifyFlag: "false",
			},
			expected: map[string]interface{}{
				"scheme":             "https",
				"path":               "/custom/metrics",
				"port":               int64(8002),
				"insecureSkipVerify": false,
			},
		},
		{
			name:      "bare insecureSkipVerify flag means true",
			extracted: map[string]string{modelServerMetricsInsecureSkipVerifyFlag: ""},
			expected:  map[string]interface{}{"insecureSkipVerify": true},
		},
		{
			name: "empty scheme, path and port values are dropped",
			extracted: map[string]string{
				modelServerMetricsSchemeFlag: "",
				modelServerMetricsPathFlag:   "",
				modelServerMetricsPortFlag:   "",
			},
			expected: map[string]interface{}{},
		},
		{
			name:      "no flags returns empty parameters",
			extracted: map[string]string{},
			expected:  map[string]interface{}{},
		},
		{
			name:         "invalid insecureSkipVerify value returns error",
			extracted:    map[string]string{modelServerMetricsInsecureSkipVerifyFlag: "notabool"},
			expectErr:    true,
			errSubstring: "invalid value",
		},
		{
			name:         "non-numeric port returns error",
			extracted:    map[string]string{modelServerMetricsPortFlag: "metrics"},
			expectErr:    true,
			errSubstring: "invalid value",
		},
		{
			name:         "port above the valid range returns error",
			extracted:    map[string]string{modelServerMetricsPortFlag: "65536"},
			expectErr:    true,
			errSubstring: "invalid value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			parameters, err := metricsDataSourceParameters(tt.extracted)
			if tt.expectErr {
				g.Expect(err).To(HaveOccurred())
				g.Expect(err.Error()).To(ContainSubstring(tt.errSubstring))
				return
			}
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(parameters).To(Equal(tt.expected))
		})
	}
}

func TestWithMetricsDataSourceParams(t *testing.T) {
	tests := []struct {
		name        string
		configYAML  string
		parameters  map[string]interface{}
		followFlags bool
		validate    func(g Gomega, obj map[string]interface{})
	}{
		{
			name: "injects plugin with the given parameters",
			configYAML: `
plugins:
- type: queue-scorer
`,
			parameters: map[string]interface{}{
				"scheme":             "https",
				"path":               "/custom/metrics",
				"insecureSkipVerify": false,
			},
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(2))
				pluginMap := plugins[1].(map[string]interface{})
				g.Expect(pluginMap["type"]).To(Equal(metricsDataSourcePlugin))
				params := pluginMap["parameters"].(map[string]interface{})
				g.Expect(params).To(HaveKeyWithValue("scheme", "https"))
				g.Expect(params).To(HaveKeyWithValue("path", "/custom/metrics"))
				g.Expect(params).To(HaveKeyWithValue("insecureSkipVerify", false))
			},
		},
		{
			name: "skips when metrics-data-source already exists",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    scheme: http
`,
			parameters: map[string]interface{}{"scheme": "https"},
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
				pluginMap := plugins[0].(map[string]interface{})
				params := pluginMap["parameters"].(map[string]interface{})
				g.Expect(params["scheme"]).To(Equal("http"))
			},
		},
		{
			name: "fills the parameters a declared plugin leaves out",
			configYAML: `
plugins:
- type: metrics-data-source
`,
			parameters: map[string]interface{}{
				"scheme": "https", "path": "/custom/metrics", "port": int64(8002), "insecureSkipVerify": false,
			},
			validate: func(g Gomega, obj map[string]interface{}) {
				plugins := obj["plugins"].([]interface{})
				g.Expect(plugins).To(HaveLen(1))
				pluginMap := plugins[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{
					"scheme": "https", "path": "/custom/metrics", "port": int64(8002), "insecureSkipVerify": false,
				}))
			},
		},
		{
			name: "keeps the parameters a declared plugin sets",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    scheme: http
    insecureSkipVerify: true
    port: 8003
`,
			parameters: map[string]interface{}{"scheme": "https", "insecureSkipVerify": false, "port": int64(8002)},
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{
					"scheme": "http", "insecureSkipVerify": true, "port": float64(8003),
				}))
			},
		},
		{
			// llm-d-router v0.9.0 has no port parameter, so this config was written
			// for v0.10.0+, where leaving out the scheme means http.
			name: "leaves a plugin that sets its own port as it is",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    port: 9400
`,
			parameters: map[string]interface{}{"scheme": "https", "path": "/custom/metrics", "insecureSkipVerify": false},
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{"port": float64(9400)}))
			},
		},
		{
			name: "fills a plugin whose port follows the flag",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    port: 8002
`,
			parameters:  map[string]interface{}{"scheme": "https", "port": int64(8002)},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{"scheme": "https", "port": int64(8002)}))
			},
		},
		{
			name: "replaces the port and what was set for it when it follows the flag",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    scheme: https
    port: 8002
`,
			parameters:  map[string]interface{}{"port": int64(8003)},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{"port": int64(8003)}))
			},
		},
		{
			name: "removes the port and what was set for it when it follows the flag and none is set",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    scheme: https
    port: 8002
`,
			parameters:  map[string]interface{}{},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(BeEmpty())
			},
		},
		{
			name: "replaces the values that follow the flags",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    scheme: http
    path: /old/metrics
`,
			parameters:  map[string]interface{}{"scheme": "https"},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{"scheme": "https"}))
			},
		},
		{
			name: "without flags removes their values and keeps the other parameters",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    scheme: https
    path: /custom/metrics
    insecureSkipVerify: false
    clientCertPath: /etc/tls/tls.crt
`,
			parameters:  map[string]interface{}{},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{"clientCertPath": "/etc/tls/tls.crt"}))
			},
		},
		{
			// llm-d-router skips verification by default and then ignores the CA.
			name: "keeps certificate verification on next to a caCertPath",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    scheme: https
    insecureSkipVerify: false
    caCertPath: /etc/ca/ca.crt
`,
			parameters:  map[string]interface{}{"scheme": "https"},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{
					"scheme": "https", "insecureSkipVerify": false, "caCertPath": "/etc/ca/ca.crt",
				}))
			},
		},
		{
			name: "lets the flag turn certificate verification off next to a caCertPath",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    scheme: https
    insecureSkipVerify: false
    caCertPath: /etc/ca/ca.crt
`,
			parameters:  map[string]interface{}{"scheme": "https", "insecureSkipVerify": true},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{
					"scheme": "https", "insecureSkipVerify": true, "caCertPath": "/etc/ca/ca.crt",
				}))
			},
		},
		{
			name: "a plugin whose port changes loses the rest",
			configYAML: `
plugins:
- type: metrics-data-source
  parameters:
    scheme: https
    port: 8002
    insecureSkipVerify: false
    caCertPath: /etc/ca/ca.crt
`,
			parameters:  map[string]interface{}{"scheme": "https", "port": int64(8003)},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				pluginMap := obj["plugins"].([]interface{})[0].(map[string]interface{})
				g.Expect(pluginMap["parameters"]).To(Equal(map[string]interface{}{"scheme": "https", "port": int64(8003)}))
			},
		},
		{
			name: "leaves a bare plugin as it is without parameters",
			configYAML: `
plugins:
- type: metrics-data-source
`,
			parameters:  map[string]interface{}{},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				g.Expect(obj["plugins"].([]interface{})[0]).To(Equal(map[string]interface{}{"type": "metrics-data-source"}))
			},
		},
		{
			name: "injects nothing without parameters",
			configYAML: `
plugins:
- type: queue-scorer
`,
			parameters:  map[string]interface{}{},
			followFlags: true,
			validate: func(g Gomega, obj map[string]interface{}) {
				g.Expect(obj["plugins"].([]interface{})).To(HaveLen(1))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			var obj map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(tt.configYAML), &obj)).To(Succeed())
			u := unstructured.Unstructured{Object: obj}
			fn := withMetricsDataSourceParams(tt.parameters, tt.followFlags)
			g.Expect(fn(context.Background(), &u)).To(Succeed())
			tt.validate(g, u.Object)
		})
	}
}

func TestExtractModelServerMetricsFlags(t *testing.T) {
	tests := []struct {
		name            string
		command         []string
		args            []string
		expectedCommand []string
		expectedArgs    []string
		expectedParams  map[string]string
	}{
		{
			name:            "extracts scheme, path and insecureSkipVerify from command",
			command:         []string{"/app/epp", "--model-server-metrics-scheme=https", "--model-server-metrics-path=/custom/metrics", "--model-server-metrics-https-insecure-skip-verify=false", "--grpc-port=9002"},
			expectedCommand: []string{"/app/epp", "--grpc-port=9002"},
			expectedParams: map[string]string{
				modelServerMetricsSchemeFlag:             "https",
				modelServerMetricsPathFlag:               "/custom/metrics",
				modelServerMetricsInsecureSkipVerifyFlag: "false",
			},
		},
		{
			name:            "extracts from args with equals form",
			command:         []string{"/app/epp"},
			args:            []string{"--model-server-metrics-scheme=https", "--grpc-port=9002"},
			expectedCommand: []string{"/app/epp"},
			expectedArgs:    []string{"--grpc-port=9002"},
			expectedParams:  map[string]string{modelServerMetricsSchemeFlag: "https"},
		},
		{
			name:            "extracts port in both flag forms",
			command:         []string{"/app/epp", "--model-server-metrics-port", "8001", "--grpc-port=9002"},
			args:            []string{"--model-server-metrics-port=8002"},
			expectedCommand: []string{"/app/epp", "--grpc-port=9002"},
			expectedParams:  map[string]string{modelServerMetricsPortFlag: "8002"},
		},
		{
			name:            "no flag returns empty params",
			command:         []string{"/app/epp", "--grpc-port=9002"},
			expectedCommand: []string{"/app/epp", "--grpc-port=9002"},
			expectedParams:  map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Command: tt.command, Args: tt.args},
							},
						},
					},
				},
			}
			params := extractModelServerMetricsFlags(d)
			g.Expect(params).To(Equal(tt.expectedParams))
			if tt.expectedCommand != nil {
				g.Expect(d.Spec.Template.Spec.Containers[0].Command).To(Equal(tt.expectedCommand))
			}
			if tt.expectedArgs != nil {
				g.Expect(d.Spec.Template.Spec.Containers[0].Args).To(Equal(tt.expectedArgs))
			}
		})
	}
}

func TestExpectedSchedulerDeploymentWarnsDroppedMetricsScheme(t *testing.T) {
	file := []string{"--config-file", "/etc/epp/config.yaml"}
	tests := []struct {
		name   string
		args   []string
		stored []string // command of the stored scheduler, which runs on the file
		want   bool
	}{
		{name: "no scheduler yet", args: file, want: true},
		{name: "scheduler still has the flag", args: file, stored: []string{"/app/epp", "--secure-serving=true", "--model-server-metrics-scheme=https"}, want: true},
		{name: "TLS was off", args: file, stored: []string{"/app/epp"}, want: true},
		{name: "scheduler already runs without the flag", args: file, stored: []string{"/app/epp", "--secure-serving=true"}},
		{name: "inline config", args: []string{"--config-text", "{apiVersion: llm-d.ai/v1alpha1, kind: EndpointPickerConfig}"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// given
			g := NewGomegaWithT(t)
			svc := roleTestSingleNodeSvc()
			svc.Spec.Router = &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				Annotations: map[string]string{"app.kubernetes.io/version": "0.10.0"},
				Template: &corev1.PodSpec{Containers: []corev1.Container{{
					Name:    "main",
					Command: []string{"/app/epp", "--secure-serving=true", "--model-server-metrics-scheme=https"},
					Args:    tt.args,
				}}},
			}}
			cfg := roleTestInferenceServiceConfigMap()
			cfg.Data["ingress"] = `{"ingressGateway": "knative-serving/knative-ingress-gateway", "enableLLMInferenceServiceTLS": true}`
			objs := []client.Object{cfg}
			if tt.stored != nil {
				objs = append(objs, &appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: schedulerDeploymentName(svc), Namespace: svc.Namespace},
					Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "main", Command: tt.stored, Args: file}},
					}}},
				})
			}
			recorder := record.NewFakeRecorder(10)
			r := &LLMISVCReconciler{Client: roleTestClient(t, objs...), EventRecorder: recorder}

			// when
			_, err := r.expectedSchedulerDeployment(t.Context(), svc)

			// then
			g.Expect(err).NotTo(HaveOccurred())
			if tt.want {
				g.Expect(recorder.Events).To(Receive(ContainSubstring("MetricsSchemeNotApplied")))
			}
			g.Expect(recorder.Events).To(BeEmpty())
		})
	}
}

func TestDroppedMetricsPortReason(t *testing.T) {
	inline := []string{"--config-text", "apiVersion: llm-d.ai/v1alpha1\nkind: EndpointPickerConfig\n"}
	file := []string{"--config-file", "/etc/scheduler/config.yaml"}
	tests := []struct {
		name        string
		version     string
		command     []string
		args        []string
		targetPorts []igwapi.Port
		want        string // substring of the reason; empty means no warning
	}{
		{name: "port moved into the inline config", version: "0.10.0", command: []string{"/app/epp", "--model-server-metrics-port=8002"}, args: inline, targetPorts: []igwapi.Port{{Number: 8000}}},
		{name: "no flag", version: "0.10.0", command: []string{"/app/epp"}, args: file, targetPorts: []igwapi.Port{{Number: 8000}}},
		{name: "port equal to the target port", version: "0.10.0", command: []string{"/app/epp", "--model-server-metrics-port=8000"}, args: file, targetPorts: []igwapi.Port{{Number: 8000}}},
		{name: "port 0", version: "0.10.0", command: []string{"/app/epp", "--model-server-metrics-port=0"}, args: file, targetPorts: []igwapi.Port{{Number: 8000}}},
		{name: "several target ports", version: "0.10.0", command: []string{"/app/epp", "--model-server-metrics-port=8002"}, args: file, targetPorts: []igwapi.Port{{Number: 8000}, {Number: 8001}}},
		{name: "flag still read below 0.10.0", version: "0.9.0", command: []string{"/app/epp", "--model-server-metrics-port=8002"}, args: file, targetPorts: []igwapi.Port{{Number: 8000}}},
		{name: "config-file", version: "0.10.0", command: []string{"/app/epp", "--model-server-metrics-port=8002"}, args: file, targetPorts: []igwapi.Port{{Number: 8000}}, want: "scheme https when TLS is on"},
		{name: "flag on args with a config-file", version: "1.1.0", command: []string{"/app/epp"}, args: append([]string{"--model-server-metrics-port", "8002"}, file...), targetPorts: []igwapi.Port{{Number: 8000}}, want: "--config-text"},
		{name: "config-text the controller cannot parse", version: "0.10.0", command: []string{"/app/epp", "--model-server-metrics-port=8002"}, args: []string{"--config-text", "$(EPP_CONFIG)"}, targetPorts: []igwapi.Port{{Number: 8000}}, want: "--config-text"},
		{name: "unexpanded reference", version: "0.10.0", command: []string{"/app/epp", "--model-server-metrics-port=$(METRICS_PORT)"}, args: inline, targetPorts: []igwapi.Port{{Number: 8000}}, want: "not a port number"},
		{name: "out of range", version: "0.10.0", command: []string{"/app/epp", "--model-server-metrics-port=70000"}, args: inline, targetPorts: []igwapi.Port{{Number: 8000}}, want: "not a valid port"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"app.kubernetes.io/version": tt.version}},
						Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Command: tt.command, Args: tt.args}}},
					},
				},
			}
			llmSvc := &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{Spec: &igwapi.InferencePoolSpec{TargetPorts: tt.targetPorts}},
						},
					},
				},
			}
			before := d.DeepCopy()

			reason := droppedMetricsPortReason(d, llmSvc)

			if tt.want == "" {
				g.Expect(reason).To(BeEmpty())
			} else {
				g.Expect(reason).To(ContainSubstring(tt.want))
			}
			g.Expect(d).To(Equal(before), "the deployment must not be modified")
		})
	}
}

func TestSchedulerTransformMigratesModelServerMetricsFlags(t *testing.T) {
	configYAML := `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: queue-scorer
`
	configWithSchemeYAML := configYAML + `- type: metrics-data-source
  parameters:
    scheme: https
`
	configWithPortYAML := configYAML + `- type: metrics-data-source
  parameters:
    scheme: https
    port: 8003
`
	configWithHTTPPortYAML := configYAML + `- type: metrics-data-source
  parameters:
    scheme: http
    port: 8003
`
	configWithBarePluginYAML := configYAML + `- type: metrics-data-source
`
	configWithOnlyPortYAML := configYAML + `- type: metrics-data-source
  parameters:
    port: 9400
`

	tests := []struct {
		name           string
		version        string
		command        []string
		args           []string
		targetPorts    []igwapi.Port // InferencePool target ports
		specConfig     bool          // the service declares the scheduler config itself
		templateConfig bool          // the service declares args on its scheduler template
		tlsOff         bool          // LLMInferenceService TLS is off
		expectErr      bool
		errSubstring   string
		flag           string                 // the deprecated flag literal to check on Command/Args
		expectFlag     bool                   // whether flag still survives on Command
		expectParams   map[string]interface{} // nil => no metrics-data-source plugin
	}{
		{
			name:         "0.9.0 leaves flag and config untouched",
			version:      "0.9.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:         []string{"--config-text", configYAML},
			flag:         "--model-server-metrics-scheme=https",
			expectFlag:   true,
			expectParams: nil,
		},
		{
			name:         "0.10.0 strips scheme from command and injects plugin",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:         []string{"--config-text", configYAML},
			flag:         "--model-server-metrics-scheme=https",
			expectParams: map[string]interface{}{"scheme": "https"},
		},
		{
			name:         "0.10.0 strips scheme from args and injects plugin",
			version:      "0.10.0",
			command:      []string{"/app/epp"},
			args:         []string{"--model-server-metrics-scheme=https", "--config-text", configYAML},
			flag:         "--model-server-metrics-scheme=https",
			expectParams: map[string]interface{}{"scheme": "https"},
		},
		{
			name:         "0.10.0 strips path and injects plugin",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-path=/custom/metrics"},
			args:         []string{"--config-text", configYAML},
			flag:         "--model-server-metrics-path=/custom/metrics",
			expectParams: map[string]interface{}{"path": "/custom/metrics"},
		},
		{
			name:         "0.10.0 strips insecureSkipVerify and injects plugin",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-https-insecure-skip-verify=false"},
			args:         []string{"--config-text", configYAML},
			flag:         "--model-server-metrics-https-insecure-skip-verify=false",
			expectParams: map[string]interface{}{"insecureSkipVerify": false},
		},
		{
			name:         "0.9.0 leaves port flag untouched",
			version:      "0.9.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8002",
			expectFlag:   true,
			expectParams: nil,
		},
		{
			name:         "0.10.0 strips port and injects plugin",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8002",
			expectParams: map[string]interface{}{"port": float64(8002)},
		},
		{
			// the preset sets the scheme on Command, a service sets the port on Args.
			name:         "1.0.0 combines scheme from command with port from args",
			version:      "1.0.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:         []string{"--model-server-metrics-port=8002", "--config-text", configYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8002",
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(8002)},
		},
		{
			name:         "1.1.0 strips port and injects plugin",
			version:      "1.1.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8002",
			expectParams: map[string]interface{}{"port": float64(8002)},
		},
		{
			// the config carried forward from a Deployment whose port was
			// dropped by an earlier controller version.
			name:         "0.10.0 adds port to a carried-forward plugin without one",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configWithSchemeYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8002",
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(8002)},
		},
		{
			name:         "0.10.0 adds port to a plugin the service declares without one",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configWithSchemeYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			specConfig:   true,
			flag:         "--model-server-metrics-port=8002",
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(8002)},
		},
		{
			name:         "0.10.0 keeps the port of a plugin the service declares",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configWithPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			specConfig:   true,
			flag:         "--model-server-metrics-port=8002",
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(8003)},
		},
		{
			name:         "0.10.0 keeps the port the service declares when the flag is gone",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:         []string{"--config-text", configWithPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			specConfig:   true,
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(8003)},
		},
		{
			name:           "0.10.0 keeps the port the service declares on its scheduler template",
			version:        "0.10.0",
			command:        []string{"/app/epp"},
			args:           []string{"--config-text", configWithPortYAML},
			targetPorts:    []igwapi.Port{{Number: 8000}},
			templateConfig: true,
			expectParams:   map[string]interface{}{"scheme": "https", "port": float64(8003)},
		},
		{
			name:         "0.10.0 replaces a carried-forward port and its scheme",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configWithHTTPPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8002",
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(8002)},
		},
		{
			name:         "0.10.0 makes the scheme of a carried-forward port that equals the flag follow its flag",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https", "--model-server-metrics-port=8003"},
			args:         []string{"--config-text", configWithHTTPPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8003",
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(8003)},
		},
		{
			// cluster-wide TLS turned off: the preset no longer renders the scheme flag.
			name:         "0.10.0 removes the scheme of a carried-forward port when the scheme flag is gone",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8003"},
			args:         []string{"--config-text", configWithPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8003",
			expectParams: map[string]interface{}{"port": float64(8003)},
		},
		{
			name:         "0.10.0 removes a carried-forward scheme when the flag is gone",
			version:      "0.10.0",
			command:      []string{"/app/epp"},
			args:         []string{"--config-text", configWithSchemeYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			expectParams: map[string]interface{}{},
		},
		{
			name:         "0.10.0 keeps the scheme the service declares when the flag is gone",
			version:      "0.10.0",
			command:      []string{"/app/epp"},
			args:         []string{"--config-text", configWithSchemeYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			specConfig:   true,
			expectParams: map[string]interface{}{"scheme": "https"},
		},
		{
			name:         "0.10.0 removes a carried-forward port when the flag equals the target port",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8000"},
			args:         []string{"--config-text", configWithPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8000",
			expectParams: map[string]interface{}{},
		},
		{
			name:         "0.10.0 removes a carried-forward port and its scheme when the flag is gone",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:         []string{"--config-text", configWithHTTPPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			expectParams: map[string]interface{}{"scheme": "https"},
		},
		{
			name:         "0.10.0 strips port equal to the target port without injecting a plugin",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8000"},
			args:         []string{"--config-text", configYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8000",
			expectParams: nil,
		},
		{
			name:         "0.10.0 strips port 0 without injecting a plugin",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=0"},
			args:         []string{"--config-text", configYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=0",
			expectParams: nil,
		},
		{
			// llm-d-router v0.9.0 ignored the flag on these pools; the plugin
			// parameter would point every rank at the same port.
			name:         "0.10.0 strips port on a pool with several target ports",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}, {Number: 8001}},
			flag:         "--model-server-metrics-port=8002",
			expectParams: nil,
		},
		{
			name:         "0.10.0 drops a port outside the valid range",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=70000"},
			args:         []string{"--config-text", configYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=70000",
			expectParams: nil,
		},
		{
			// Kubernetes expands the reference when the container starts.
			name:         "0.10.0 drops a port it cannot read",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=$(METRICS_PORT)"},
			args:         []string{"--config-text", configYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=$(METRICS_PORT)",
			expectParams: nil,
		},
		{
			name:         "0.10.0 fills the scheme and port into a bare plugin the service declares",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configWithBarePluginYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			specConfig:   true,
			flag:         "--model-server-metrics-port=8002",
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(8002)},
		},
		{
			name:         "0.10.0 leaves a plugin with its own port as the service declares it",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:         []string{"--config-text", configWithOnlyPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			specConfig:   true,
			flag:         "--model-server-metrics-scheme=https",
			expectParams: map[string]interface{}{"port": float64(9400)},
		},
		{
			// TLS turned on after the port was migrated: the scheme flag appears.
			name:         "0.10.0 fills the scheme into a carried-forward plugin that has the port",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https", "--model-server-metrics-port=9400"},
			args:         []string{"--config-text", configWithOnlyPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=9400",
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(9400)},
		},
		{
			// llm-d-router v0.9.0 rejects the parameter and still reads the flag.
			name:         "0.9.0 removes a carried-forward port and keeps the flag",
			version:      "0.9.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8002"},
			args:         []string{"--config-text", configWithPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8002",
			expectFlag:   true,
			expectParams: map[string]interface{}{},
		},
		{
			// up to llm-d-router v0.9.0 a parameter in the plugin overrides its flag.
			name:         "0.9.0 removes a carried-forward scheme when the flag is gone",
			version:      "0.9.0",
			command:      []string{"/app/epp"},
			args:         []string{"--config-text", configWithSchemeYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			expectParams: map[string]interface{}{},
		},
		{
			name:           "0.9.0 keeps the port the service declares on its scheduler template",
			version:        "0.9.0",
			command:        []string{"/app/epp"},
			args:           []string{"--config-text", configWithPortYAML},
			targetPorts:    []igwapi.Port{{Number: 8000}},
			templateConfig: true,
			expectParams:   map[string]interface{}{"scheme": "https", "port": float64(8003)},
		},
		{
			name:         "0.9.0 keeps the port the service declares",
			version:      "0.9.0",
			command:      []string{"/app/epp"},
			args:         []string{"--config-text", configWithPortYAML},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			specConfig:   true,
			expectParams: map[string]interface{}{"scheme": "https", "port": float64(8003)},
		},
		{
			name:         "0.10.0 without flag leaves config untouched",
			version:      "0.10.0",
			command:      []string{"/app/epp"},
			args:         []string{"--config-text", configYAML},
			expectParams: nil,
		},
		{
			name:       "0.9.0 leaves the TLS scheme untouched for a config-file",
			version:    "0.9.0",
			command:    []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:       []string{"--config-file", "/etc/scheduler/config.yaml"},
			flag:       "--model-server-metrics-scheme=https",
			expectFlag: true,
		},
		{
			name:    "0.10.0 drops the TLS scheme for a non-writable config-file",
			version: "0.10.0",
			command: []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:    []string{"--config-file", "/etc/scheduler/config.yaml"},
			flag:    "--model-server-metrics-scheme=https",
		},
		{
			name:    "0.10.0 drops a user-set TLS scheme for a non-writable config-file",
			version: "0.10.0",
			command: []string{"/app/epp"},
			args:    []string{"--model-server-metrics-scheme=https", "--config-file", "/etc/scheduler/config.yaml"},
			flag:    "--model-server-metrics-scheme=https",
		},
		{
			name:         "0.10.0 non-writable config-file with TLS off returns error",
			version:      "0.10.0",
			tlsOff:       true,
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:         []string{"--config-file", "/etc/scheduler/config.yaml"},
			expectErr:    true,
			errSubstring: "sets deprecated --model-server-metrics-scheme but has no inline --config-text",
		},
		{
			// a user value on Args overrides the preset one on Command
			name:         "0.10.0 non-writable config-file with a user http scheme returns error",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:         []string{"--model-server-metrics-scheme=http", "--config-file", "/etc/scheduler/config.yaml"},
			expectErr:    true,
			errSubstring: "sets deprecated --model-server-metrics-scheme but has no inline --config-text",
		},
		{
			// multiple flags on a non-writable config: the error must list the
			// actual flags that were set, in a deterministic (sorted) order.
			name:    "0.10.0 non-writable config-file lists the set flags sorted",
			version: "0.10.0",
			tlsOff:  true,
			command: []string{
				"/app/epp",
				"--model-server-metrics-scheme=https",
				"--model-server-metrics-path=/metrics",
				"--model-server-metrics-https-insecure-skip-verify=true",
			},
			args:      []string{"--config-file", "/etc/scheduler/config.yaml"},
			expectErr: true,
			errSubstring: "--model-server-metrics-https-insecure-skip-verify, " +
				"--model-server-metrics-path, --model-server-metrics-scheme",
		},
		{
			name:        "0.10.0 drops the TLS scheme and a port it cannot move into a config-file",
			version:     "0.10.0",
			command:     []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args:        []string{"--model-server-metrics-port=8002", "--config-file", "/etc/scheduler/config.yaml"},
			targetPorts: []igwapi.Port{{Number: 8000}},
			flag:        "--model-server-metrics-scheme=https",
		},
		{
			name:    "0.10.0 non-writable config-file drops only the TLS scheme",
			version: "0.10.0",
			command: []string{"/app/epp", "--model-server-metrics-scheme=https"},
			args: []string{
				"--model-server-metrics-path=/metrics",
				"--model-server-metrics-https-insecure-skip-verify=false",
				"--config-file", "/etc/scheduler/config.yaml",
			},
			expectErr: true,
			errSubstring: "sets deprecated --model-server-metrics-https-insecure-skip-verify, " +
				"--model-server-metrics-path but has no inline",
		},
		{
			// an invalid boolean fails the reconcile up front (with a writable
			// config-text), before any config mutation happens.
			name:         "0.10.0 invalid insecureSkipVerify value returns error",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-https-insecure-skip-verify=notabool"},
			args:         []string{"--config-text", configYAML},
			expectErr:    true,
			errSubstring: "invalid value",
		},
		{
			name:         "0.10.0 drops a port it cannot move into a config-file",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8002"},
			args:         []string{"--config-file", "/etc/scheduler/config.yaml"},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8002",
			expectFlag:   false,
			expectParams: nil,
		},
		{
			// the target port is what the router scrapes anyway, so there is
			// nothing to move: a non-writable config-file must not block its removal.
			name:         "0.10.0 strips port equal to the target port even with non-writable config-file",
			version:      "0.10.0",
			command:      []string{"/app/epp", "--model-server-metrics-port=8000"},
			args:         []string{"--config-file", "/etc/scheduler/config.yaml"},
			targetPorts:  []igwapi.Port{{Number: 8000}},
			flag:         "--model-server-metrics-port=8000",
			expectFlag:   false,
			expectParams: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			d := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "test-scheduler", Namespace: "test-ns"},
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{"app.kubernetes.io/version": tt.version},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:    "main",
									Command: tt.command,
									Args:    tt.args,
								},
							},
						},
					},
				},
			}

			llmSvc := &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Pool: &v1alpha2.InferencePoolSpec{
								Spec: &igwapi.InferencePoolSpec{TargetPorts: tt.targetPorts},
							},
						},
					},
				},
			}

			if tt.specConfig {
				llmSvc.Spec.Router.Scheduler.Config = &v1alpha2.SchedulerConfigSpec{
					Inline: &runtime.RawExtension{Raw: []byte(configYAML)},
				}
			}
			if tt.templateConfig {
				llmSvc.Spec.Router.Scheduler.Template = &corev1.PodSpec{
					Containers: []corev1.Container{{Name: "main", Args: slices.Clone(tt.args)}},
				}
			}

			err := schedulerTransform(t.Context(), d, llmSvc, !tt.tlsOff)
			if tt.expectErr {
				g.Expect(err).To(HaveOccurred())
				g.Expect(err.Error()).To(ContainSubstring(tt.errSubstring))
				return
			}
			g.Expect(err).NotTo(HaveOccurred())

			command := d.Spec.Template.Spec.Containers[0].Command
			args := d.Spec.Template.Spec.Containers[0].Args
			if tt.flag != "" {
				g.Expect(slices.Contains(command, tt.flag)).To(Equal(tt.expectFlag))
				// The flag must never survive on Args, regardless of where it started.
				g.Expect(slices.Contains(args, tt.flag)).To(BeFalse())
			}

			configText := ""
			for i, a := range args {
				if a == "--config-text" && i+1 < len(args) {
					configText = args[i+1]
				}
			}
			var cfg map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(configText), &cfg)).To(Succeed())
			plugins, _ := cfg["plugins"].([]interface{})

			var metricsPlugin map[string]interface{}
			for _, p := range plugins {
				if pm, ok := p.(map[string]interface{}); ok && pm["type"] == "metrics-data-source" {
					metricsPlugin = pm
					break
				}
			}

			if tt.expectParams != nil {
				g.Expect(metricsPlugin).NotTo(BeNil(), "expected a metrics-data-source plugin to be injected")
				g.Expect(metricsPlugin["parameters"]).To(Equal(tt.expectParams))
			} else {
				g.Expect(metricsPlugin).To(BeNil(), "did not expect a metrics-data-source plugin")
			}
		})
	}
}

// Below llm-d-router v1.0.0 a service without its own scheduler config keeps
// the config of the current Deployment, so the port written by one reconcile
// is what the next one starts from.
func TestSchedulerTransformMetricsPortFollowsFlagAcrossReconciles(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Pool: &v1alpha2.InferencePoolSpec{
						Spec: &igwapi.InferencePoolSpec{TargetPorts: []igwapi.Port{{Number: 8000}}},
					},
				},
			},
		},
	}
	// reconcile renders the scheduler the way expectedSchedulerDeployment does
	// and returns it with the parameters of its metrics-data-source plugin.
	reconcile := func(g Gomega, version string, curr *appsv1.Deployment, flags ...string) (*appsv1.Deployment, interface{}) {
		d := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{"app.kubernetes.io/version": version},
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:    "main",
								Command: append([]string{"/app/epp"}, flags...),
								Args:    preserveSchedulerConfig(llmSvc, curr),
							},
						},
					},
				},
			},
		}
		g.Expect(schedulerTransform(context.Background(), d, llmSvc, true)).To(Succeed())

		args := d.Spec.Template.Spec.Containers[0].Args
		var cfg map[string]interface{}
		g.Expect(yaml.Unmarshal([]byte(args[len(args)-1]), &cfg)).To(Succeed())
		plugins, _ := cfg["plugins"].([]interface{})
		for _, p := range plugins {
			if pm, ok := p.(map[string]interface{}); ok && pm["type"] == metricsDataSourcePlugin {
				return d, pm["parameters"]
			}
		}
		return d, nil
	}

	for _, version := range []string{"0.10.0", "0.11.0"} {
		t.Run(version, func(t *testing.T) {
			g := NewGomegaWithT(t)

			first, params := reconcile(g, version, &appsv1.Deployment{}, "--model-server-metrics-port=8002")
			g.Expect(params).To(Equal(map[string]interface{}{"port": float64(8002)}))

			second, params := reconcile(g, version, first, "--model-server-metrics-port=8002")
			g.Expect(params).To(Equal(map[string]interface{}{"port": float64(8002)}), "unchanged flag")
			g.Expect(second.Spec.Template).To(Equal(first.Spec.Template), "second reconcile rolls the scheduler")

			_, params = reconcile(g, version, first, "--model-server-metrics-port=8003")
			g.Expect(params).To(Equal(map[string]interface{}{"port": float64(8003)}), "changed flag")

			_, params = reconcile(g, version, first, "--model-server-metrics-port=8000")
			g.Expect(params).To(BeEmpty(), "flag set to the target port")

			_, params = reconcile(g, version, first)
			g.Expect(params).To(BeEmpty(), "flag removed")

			tls, params := reconcile(g, version, &appsv1.Deployment{}, "--model-server-metrics-scheme=https")
			g.Expect(params).To(Equal(map[string]interface{}{"scheme": "https"}))
			next, _ := reconcile(g, version, tls, "--model-server-metrics-scheme=https")
			g.Expect(next.Spec.Template).To(Equal(tls.Spec.Template), "scheduler without the port flag rolls")
		})
	}
}

// The scheduler preset renders --model-server-metrics-scheme=https only while
// the cluster-wide TLS toggle is on. Below llm-d-router v1.0.0 the config is
// carried forward from the Deployment, so the scheme written while TLS was on
// has to go once the flag does.
func TestSchedulerTransformMetricsSchemeFollowsFlagAcrossReconciles(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{
				Scheduler: &v1alpha2.SchedulerSpec{
					Pool: &v1alpha2.InferencePoolSpec{
						Spec: &igwapi.InferencePoolSpec{TargetPorts: []igwapi.Port{{Number: 8000}}},
					},
				},
			},
		},
	}
	reconcile := func(g Gomega, version string, curr *appsv1.Deployment, flags ...string) (*appsv1.Deployment, interface{}) {
		d := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{"app.kubernetes.io/version": version},
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:    "main",
								Command: append([]string{"/app/epp"}, flags...),
								Args:    preserveSchedulerConfig(llmSvc, curr),
							},
						},
					},
				},
			},
		}
		g.Expect(schedulerTransform(context.Background(), d, llmSvc, true)).To(Succeed())

		args := d.Spec.Template.Spec.Containers[0].Args
		var cfg map[string]interface{}
		g.Expect(yaml.Unmarshal([]byte(args[len(args)-1]), &cfg)).To(Succeed())
		plugins, _ := cfg["plugins"].([]interface{})
		for _, p := range plugins {
			if pm, ok := p.(map[string]interface{}); ok && pm["type"] == metricsDataSourcePlugin {
				return d, pm["parameters"]
			}
		}
		return d, nil
	}

	const (
		scheme     = "--model-server-metrics-scheme=https"
		path       = "--model-server-metrics-path=/custom/metrics"
		skipVerify = "--model-server-metrics-https-insecure-skip-verify=false"
	)
	for _, version := range []string{"0.10.0", "0.11.0"} {
		t.Run(version, func(t *testing.T) {
			g := NewGomegaWithT(t)

			tlsOn, params := reconcile(g, version, &appsv1.Deployment{}, scheme, path, skipVerify)
			g.Expect(params).To(Equal(map[string]interface{}{
				"scheme": "https", "path": "/custom/metrics", "insecureSkipVerify": false,
			}))

			tlsOff, params := reconcile(g, version, tlsOn)
			g.Expect(params).To(BeEmpty(), "TLS turned off: no flag is left")

			_, params = reconcile(g, version, tlsOff, scheme)
			g.Expect(params).To(Equal(map[string]interface{}{"scheme": "https"}), "TLS turned on again")

			_, params = reconcile(g, version, tlsOn, scheme, "--model-server-metrics-path=/metrics")
			g.Expect(params).To(Equal(map[string]interface{}{"scheme": "https", "path": "/metrics"}), "path changed, skip-verify removed")

			downgraded, params := reconcile(g, "0.9.0", tlsOn, scheme, path, skipVerify)
			g.Expect(params).To(BeEmpty(), "back on 0.9.0 the flags are read again")
			g.Expect(downgraded.Spec.Template.Spec.Containers[0].Command).To(ContainElements(scheme, path, skipVerify))
		})
	}
}

func TestMigrateProducerParams(t *testing.T) {
	tests := []struct {
		name     string
		plugin   map[string]interface{}
		validate func(g Gomega, result map[string]interface{})
	}{
		{
			name: "promotes tokenProcessorConfig from indexerConfig to top level",
			plugin: map[string]interface{}{
				"type": "precise-prefix-cache-scorer",
				"parameters": map[string]interface{}{
					"indexerConfig": map[string]interface{}{
						"tokenProcessorConfig": map[string]interface{}{
							"blockSize": 64,
							"hashSeed":  "42",
						},
						"kvBlockIndexConfig": map[string]interface{}{
							"enableMetrics": true,
						},
					},
					"kvEventsConfig": map[string]interface{}{
						"discoverPods": true,
					},
				},
			},
			validate: func(g Gomega, result map[string]interface{}) {
				g.Expect(result).To(HaveKey("tokenProcessorConfig"))
				tpc := result["tokenProcessorConfig"].(map[string]interface{})
				g.Expect(tpc["blockSize"]).To(Equal(64))
				g.Expect(tpc["hashSeed"]).To(Equal("42"))

				ic := result["indexerConfig"].(map[string]interface{})
				g.Expect(ic).NotTo(HaveKey("tokenProcessorConfig"))
				g.Expect(ic).To(HaveKey("kvBlockIndexConfig"))

				g.Expect(result).To(HaveKey("kvEventsConfig"))
			},
		},
		{
			name: "top-level tokenProcessorConfig takes priority over nested",
			plugin: map[string]interface{}{
				"type": "precise-prefix-cache-scorer",
				"parameters": map[string]interface{}{
					"tokenProcessorConfig": map[string]interface{}{
						"blockSize": 128,
						"hashSeed":  "99",
					},
					"indexerConfig": map[string]interface{}{
						"tokenProcessorConfig": map[string]interface{}{
							"blockSize": 64,
							"hashSeed":  "42",
						},
					},
				},
			},
			validate: func(g Gomega, result map[string]interface{}) {
				tpc := result["tokenProcessorConfig"].(map[string]interface{})
				g.Expect(tpc["blockSize"]).To(Equal(128))
				g.Expect(tpc["hashSeed"]).To(Equal("99"))

				g.Expect(result).NotTo(HaveKey("indexerConfig"),
					"indexerConfig should be removed when only tokenProcessorConfig remained")
			},
		},
		{
			name: "strips tokenizersPoolConfig from indexerConfig",
			plugin: map[string]interface{}{
				"type": "precise-prefix-cache-scorer",
				"parameters": map[string]interface{}{
					"indexerConfig": map[string]interface{}{
						"tokenizersPoolConfig": map[string]interface{}{
							"modelName": "test-model",
						},
						"kvBlockScorerConfig": map[string]interface{}{
							"legacy": true,
						},
						"kvBlockIndexConfig": map[string]interface{}{
							"enableMetrics": true,
						},
					},
				},
			},
			validate: func(g Gomega, result map[string]interface{}) {
				ic := result["indexerConfig"].(map[string]interface{})
				g.Expect(ic).NotTo(HaveKey("tokenizersPoolConfig"))
				g.Expect(ic).To(HaveKey("kvBlockScorerConfig"),
					"the version-gated scheduler transform must decide whether to remove kvBlockScorerConfig")
				g.Expect(ic).To(HaveKey("kvBlockIndexConfig"))
			},
		},
		{
			name:   "returns nil for empty parameters",
			plugin: map[string]interface{}{"type": "precise-prefix-cache-scorer"},
			validate: func(g Gomega, result map[string]interface{}) {
				g.Expect(result).To(BeNil())
			},
		},
		{
			name: "no nested tokenProcessorConfig - no promotion",
			plugin: map[string]interface{}{
				"type": "precise-prefix-cache-scorer",
				"parameters": map[string]interface{}{
					"tokenProcessorConfig": map[string]interface{}{
						"blockSize": 128,
					},
					"indexerConfig": map[string]interface{}{
						"kvBlockIndexConfig": map[string]interface{}{
							"enableMetrics": true,
						},
					},
				},
			},
			validate: func(g Gomega, result map[string]interface{}) {
				tpc := result["tokenProcessorConfig"].(map[string]interface{})
				g.Expect(tpc["blockSize"]).To(Equal(128))

				ic := result["indexerConfig"].(map[string]interface{})
				g.Expect(ic).To(HaveKey("kvBlockIndexConfig"))
				g.Expect(ic).NotTo(HaveKey("tokenProcessorConfig"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			result := migrateProducerParams(tt.plugin)
			tt.validate(g, result)
		})
	}
}

func TestWithMigrateRemovedConfigFieldsV011(t *testing.T) {
	tests := []struct {
		name       string
		migrate    func(context.Context, *unstructured.Unstructured) error
		configYAML string
		validate   func(g Gomega, obj map[string]interface{})
	}{
		{
			name:    "moves saturationDetector under flowControl",
			migrate: withMigrateSaturationDetector,
			configYAML: `
saturationDetector:
  pluginRef: max-saturation-detector
plugins:
- type: queue-scorer
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				g.Expect(obj).NotTo(HaveKey("saturationDetector"))
				sd, found, err := unstructured.NestedMap(obj, "flowControl", "saturationDetector")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(found).To(BeTrue())
				g.Expect(sd).To(HaveKeyWithValue("pluginRef", "max-saturation-detector"))
			},
		},
		{
			name:    "keeps existing flowControl.saturationDetector and drops the legacy field",
			migrate: withMigrateSaturationDetector,
			configYAML: `
saturationDetector:
  pluginRef: legacy
flowControl:
  saturationDetector:
    pluginRef: current
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				g.Expect(obj).NotTo(HaveKey("saturationDetector"))
				sd, _, _ := unstructured.NestedMap(obj, "flowControl", "saturationDetector")
				g.Expect(sd).To(HaveKeyWithValue("pluginRef", "current"))
			},
		},
		{
			name:    "preserves sibling flowControl fields",
			migrate: withMigrateSaturationDetector,
			configYAML: `
saturationDetector:
  pluginRef: max-saturation-detector
flowControl:
  defaultRequestTTL: 60s
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				ttl, _, _ := unstructured.NestedString(obj, "flowControl", "defaultRequestTTL")
				g.Expect(ttl).To(Equal("60s"))
				sd, _, _ := unstructured.NestedMap(obj, "flowControl", "saturationDetector")
				g.Expect(sd).To(HaveKeyWithValue("pluginRef", "max-saturation-detector"))
			},
		},
		{
			name:    "no saturationDetector - no-op",
			migrate: withMigrateSaturationDetector,
			configYAML: `
plugins:
- type: queue-scorer
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				g.Expect(obj).NotTo(HaveKey("flowControl"))
			},
		},
		{
			name:    "moves parser into requestHandler.parsers list",
			migrate: withMigrateParser,
			configYAML: `
parser:
  pluginRef: openai-parser
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				g.Expect(obj).NotTo(HaveKey("parser"))
				parsers, found, err := unstructured.NestedSlice(obj, "requestHandler", "parsers")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(found).To(BeTrue())
				g.Expect(parsers).To(HaveLen(1))
				g.Expect(parsers[0]).To(HaveKeyWithValue("pluginRef", "openai-parser"))
			},
		},
		{
			name:    "keeps existing requestHandler.parsers and drops the legacy field",
			migrate: withMigrateParser,
			configYAML: `
parser:
  pluginRef: legacy-parser
requestHandler:
  parsers:
  - pluginRef: vllmhttp-parser
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				g.Expect(obj).NotTo(HaveKey("parser"))
				parsers, _, _ := unstructured.NestedSlice(obj, "requestHandler", "parsers")
				g.Expect(parsers).To(HaveLen(1))
				g.Expect(parsers[0]).To(HaveKeyWithValue("pluginRef", "vllmhttp-parser"))
			},
		},
		{
			name:    "moves dataLayer.peerDiscovery under dataLayer.discovery.peers",
			migrate: withMigratePeerDiscovery,
			configYAML: `
dataLayer:
  peerDiscovery:
    pluginRef: peer-plugin
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				dl, _, _ := unstructured.NestedMap(obj, "dataLayer")
				g.Expect(dl).NotTo(HaveKey("peerDiscovery"))
				peers, found, err := unstructured.NestedMap(obj, "dataLayer", "discovery", "peers")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(found).To(BeTrue())
				g.Expect(peers).To(HaveKeyWithValue("pluginRef", "peer-plugin"))
			},
		},
		{
			name:    "preserves dataLayer.discovery.endpoints alongside migrated peers",
			migrate: withMigratePeerDiscovery,
			configYAML: `
dataLayer:
  peerDiscovery:
    pluginRef: peer-plugin
  discovery:
    endpoints:
      pluginRef: file-discovery
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				endpoints, _, _ := unstructured.NestedMap(obj, "dataLayer", "discovery", "endpoints")
				g.Expect(endpoints).To(HaveKeyWithValue("pluginRef", "file-discovery"))
				peers, _, _ := unstructured.NestedMap(obj, "dataLayer", "discovery", "peers")
				g.Expect(peers).To(HaveKeyWithValue("pluginRef", "peer-plugin"))
			},
		},
		{
			name:    "no dataLayer - no-op",
			migrate: withMigratePeerDiscovery,
			configYAML: `
plugins:
- type: queue-scorer
`,
			validate: func(g Gomega, obj map[string]interface{}) {
				g.Expect(obj).NotTo(HaveKey("dataLayer"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			var obj map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(tt.configYAML), &obj)).To(Succeed())
			u := unstructured.Unstructured{Object: obj}
			g.Expect(tt.migrate(context.Background(), &u)).To(Succeed())
			tt.validate(g, u.Object)
		})
	}
}

func TestSchedulerTransformMigratesRemovedConfigFieldsV011(t *testing.T) {
	legacyConfig := `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
parser:
  pluginRef: openai-parser
saturationDetector:
  pluginRef: max-saturation-detector
dataLayer:
  peerDiscovery:
    pluginRef: peer-plugin
plugins:
- type: single-profile-handler
`

	tests := []struct {
		name           string
		version        string
		validateConfig func(g Gomega, configText string)
	}{
		{
			name:    "relocates all three fields for v0.11.0",
			version: "0.11.0",
			validateConfig: func(g Gomega, configText string) {
				var cfg map[string]interface{}
				g.Expect(yaml.Unmarshal([]byte(configText), &cfg)).To(Succeed())

				g.Expect(cfg).NotTo(HaveKey("parser"))
				g.Expect(cfg).NotTo(HaveKey("saturationDetector"))
				dl, _, _ := unstructured.NestedMap(cfg, "dataLayer")
				g.Expect(dl).NotTo(HaveKey("peerDiscovery"))

				parsers, _, _ := unstructured.NestedSlice(cfg, "requestHandler", "parsers")
				g.Expect(parsers).To(HaveLen(1))
				g.Expect(parsers[0]).To(HaveKeyWithValue("pluginRef", "openai-parser"))

				sd, _, _ := unstructured.NestedMap(cfg, "flowControl", "saturationDetector")
				g.Expect(sd).To(HaveKeyWithValue("pluginRef", "max-saturation-detector"))

				peers, _, _ := unstructured.NestedMap(cfg, "dataLayer", "discovery", "peers")
				g.Expect(peers).To(HaveKeyWithValue("pluginRef", "peer-plugin"))
			},
		},
		{
			name:    "leaves the fields in place for v0.10.0",
			version: "0.10.0",
			validateConfig: func(g Gomega, configText string) {
				var cfg map[string]interface{}
				g.Expect(yaml.Unmarshal([]byte(configText), &cfg)).To(Succeed())

				g.Expect(cfg).To(HaveKey("parser"))
				g.Expect(cfg).To(HaveKey("saturationDetector"))
				g.Expect(cfg).NotTo(HaveKey("requestHandler"))
				g.Expect(cfg).NotTo(HaveKey("flowControl"))
				dl, _, _ := unstructured.NestedMap(cfg, "dataLayer")
				g.Expect(dl).To(HaveKey("peerDiscovery"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"app.kubernetes.io/version": tt.version,
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: []string{"--config-text", legacyConfig}},
							},
						},
					},
				},
			}

			g.Expect(schedulerTransform(context.Background(), d, &v1alpha2.LLMInferenceService{}, false)).To(Succeed())

			tt.validateConfig(g, d.Spec.Template.Spec.Containers[0].Args[1])
		})
	}
}

func TestSchedulerTransformRejectsRemovedDataParallelProfileHandler(t *testing.T) {
	configYAML := `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: data-parallel-profile-handler
  parameters:
    primaryPort: 8000
`

	tests := []struct {
		name    string
		version string
		args    []string
		wantErr bool
		errText string
	}{
		{
			name:    "rejects the removed plugin for v1.0.0",
			version: "1.0.0",
			args:    []string{"--config-text", configYAML},
			wantErr: true,
			errText: "not behavior-equivalent",
		},
		{
			name:    "allows manually maintained config-file for v1.0.0",
			version: "1.0.0",
			args:    []string{"--config-file", "/etc/scheduler/config.yaml"},
		},
		{
			name:    "allows manually maintained config-file equals syntax for v1.0.0",
			version: "1.0.0",
			args:    []string{"--config-file=/etc/scheduler/config.yaml"},
		},
		{
			name:    "keeps the deprecated plugin for v0.11.0",
			version: "0.11.0",
			args:    []string{"--config-text", configYAML},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			d := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "test-scheduler", Namespace: "test-ns"},
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{"app.kubernetes.io/version": tt.version},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{{Name: "main", Args: tt.args}},
						},
					},
				},
			}

			err := schedulerTransform(context.Background(), d, &v1alpha2.LLMInferenceService{}, false)
			if tt.wantErr {
				g.Expect(err).To(HaveOccurred())
				var unsupported *unsupportedSchedulerPluginError
				g.Expect(errors.As(err, &unsupported)).To(BeTrue())
				if tt.errText != "" {
					g.Expect(err).To(MatchError(ContainSubstring(tt.errText)))
				}
				return
			}
			g.Expect(err).NotTo(HaveOccurred())
		})
	}
}

func TestSchedulerReconcileErrorUnsupportedPluginIsTerminal(t *testing.T) {
	llmSvc := &v1alpha2.LLMInferenceService{}
	r := &LLMISVCReconciler{EventRecorder: record.NewFakeRecorder(1)}
	cause := &unsupportedSchedulerPluginError{errors.New("unsupported scheduler plugin")}

	err := r.schedulerReconcileError(llmSvc, fmt.Errorf("wrapped: %w", error(cause)))

	require.ErrorIs(t, err, reconcile.TerminalError(nil))
	condition := llmSvc.Status.GetCondition(v1alpha2.SchedulerWorkloadReady)
	require.NotNil(t, condition)
	assert.True(t, condition.IsFalse())
	assert.Equal(t, "UnsupportedSchedulerPlugin", condition.Reason)
	select {
	case event := <-r.EventRecorder.(*record.FakeRecorder).Events:
		assert.Contains(t, event, "UnsupportedSchedulerPlugin")
	default:
		t.Fatal("expected an UnsupportedSchedulerPlugin event")
	}
}

func TestSchedulerTransformRemovesKVBlockScorerConfigFromProducer(t *testing.T) {
	configTemplate := `apiVersion: %s
kind: EndpointPickerConfig
plugins:
- type: token-producer
- type: precise-prefix-cache-producer
  parameters:
    indexerConfig:
      %s:
        legacy: true
      kvBlockIndexConfig:
        enableMetrics: true
- type: prefix-cache-scorer
`

	tests := []struct {
		name       string
		version    string
		apiVersion string
		fieldName  string
		removed    bool
	}{
		{name: "removes the field for v1.0.0", version: "1.0.0", apiVersion: "llm-d.ai/v1", fieldName: "kvBlockScorerConfig", removed: true},
		{name: "removes legacy field casing for v1.0.0", version: "1.0.0", apiVersion: "llm-d.ai/v1", fieldName: "KVBlockScorerConfig", removed: true},
		{name: "leaves the field in place for v0.11.0", version: "0.11.0", apiVersion: "llm-d.ai/v1alpha1", fieldName: "kvBlockScorerConfig", removed: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"app.kubernetes.io/version": tt.version,
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "main", Args: []string{"--config-text", fmt.Sprintf(configTemplate, tt.apiVersion, tt.fieldName)}},
							},
						},
					},
				},
			}

			g.Expect(schedulerTransform(context.Background(), d, &v1alpha2.LLMInferenceService{}, false)).To(Succeed())

			var cfg map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(d.Spec.Template.Spec.Containers[0].Args[1]), &cfg)).To(Succeed())
			plugins, _, err := unstructured.NestedSlice(cfg, "plugins")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(plugins).To(HaveLen(3))

			producer, ok := plugins[1].(map[string]interface{})
			g.Expect(ok).To(BeTrue())
			indexerConfig, _, err := unstructured.NestedMap(producer, "parameters", "indexerConfig")
			g.Expect(err).NotTo(HaveOccurred())
			if tt.removed {
				g.Expect(indexerConfig).NotTo(HaveKey(tt.fieldName))
			} else {
				g.Expect(indexerConfig).To(HaveKey(tt.fieldName))
			}
			g.Expect(indexerConfig).To(HaveKey("kvBlockIndexConfig"))
		})
	}
}

func TestSchedulerTransformRemovesKVBlockScorerConfigFromLaterProducer(t *testing.T) {
	configYAML := `apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
plugins:
- type: precise-prefix-cache-producer
- type: precise-prefix-cache-producer
  parameters:
    indexerConfig:
      KVBlockScorerConfig:
        legacy: true
      kvBlockIndexConfig:
        enableMetrics: true
`

	d := &appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{"app.kubernetes.io/version": "1.0.0"},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "main", Args: []string{"--config-text", configYAML}}},
				},
			},
		},
	}

	g := NewGomegaWithT(t)
	g.Expect(schedulerTransform(context.Background(), d, &v1alpha2.LLMInferenceService{}, false)).To(Succeed())

	var cfg map[string]interface{}
	g.Expect(yaml.Unmarshal([]byte(d.Spec.Template.Spec.Containers[0].Args[1]), &cfg)).To(Succeed())
	plugins, _, err := unstructured.NestedSlice(cfg, "plugins")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(plugins).To(HaveLen(2))

	laterProducer, ok := plugins[1].(map[string]interface{})
	g.Expect(ok).To(BeTrue())
	indexerConfig, _, err := unstructured.NestedMap(laterProducer, "parameters", "indexerConfig")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(indexerConfig).NotTo(HaveKey("KVBlockScorerConfig"))
	g.Expect(indexerConfig).To(HaveKey("kvBlockIndexConfig"))
}

func TestSchedulerTransformPreservesKVBlockScorerConfigDuringScorerDecomposition(t *testing.T) {
	configYAML := `apiVersion: llm-d.ai/v1alpha1
kind: EndpointPickerConfig
plugins:
- type: precise-prefix-cache-scorer
  parameters:
    indexerConfig:
      kvBlockScorerConfig:
        legacy: true
      kvBlockIndexConfig:
        enableMetrics: true
`

	tests := []struct {
		name    string
		version string
		removed bool
	}{
		{name: "removes the field for v1.0.0 after decomposition", version: "1.0.0", removed: true},
		{name: "keeps the field for v0.11.0 after decomposition", version: "0.11.0", removed: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			mainContainer := corev1.Container{
				Name: "main",
				Args: []string{"--config-text", configYAML},
			}
			d := &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"app.kubernetes.io/version": tt.version,
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{mainContainer},
						},
					},
				},
			}
			llmSvc := &v1alpha2.LLMInferenceService{
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Router: &v1alpha2.RouterSpec{
						Scheduler: &v1alpha2.SchedulerSpec{
							Template: &corev1.PodSpec{
								Containers: []corev1.Container{mainContainer},
							},
						},
					},
				},
			}
			g.Expect(isTokenizerEnabled(llmSvc.Spec)).To(BeTrue(),
				"the legacy precise-prefix-cache-scorer must trigger decomposition")

			g.Expect(schedulerTransform(context.Background(), d, llmSvc, false)).To(Succeed())

			var cfg map[string]interface{}
			g.Expect(yaml.Unmarshal([]byte(d.Spec.Template.Spec.Containers[0].Args[1]), &cfg)).To(Succeed())
			plugins, _, err := unstructured.NestedSlice(cfg, "plugins")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(plugins).To(HaveLen(3))

			producer, ok := plugins[1].(map[string]interface{})
			g.Expect(ok).To(BeTrue())
			g.Expect(producer["type"]).To(Equal(precisePrefixCacheProducerPlugin))
			indexerConfig, _, err := unstructured.NestedMap(producer, "parameters", "indexerConfig")
			g.Expect(err).NotTo(HaveOccurred())
			if tt.removed {
				g.Expect(indexerConfig).NotTo(HaveKey("kvBlockScorerConfig"))
			} else {
				g.Expect(indexerConfig).To(HaveKey("kvBlockScorerConfig"))
			}
			g.Expect(indexerConfig).To(HaveKey("kvBlockIndexConfig"))
		})
	}
}

const (
	legacyGroup = constants.InferencePoolV1Alpha2APIGroupName
	gaGroup     = constants.InferencePoolV1APIGroupName
)

func TestRewriteLegacyPoolGroup(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		want        []string
		wantChanged bool
	}{
		{
			name:        "double dash with equals",
			args:        []string{"--pool-group=" + legacyGroup},
			want:        []string{"--pool-group=" + gaGroup},
			wantChanged: true,
		},
		{
			name:        "single dash with equals",
			args:        []string{"-pool-group=" + legacyGroup},
			want:        []string{"-pool-group=" + gaGroup},
			wantChanged: true,
		},
		{
			name:        "double dash with separate value",
			args:        []string{"--pool-name", "pool", "--pool-group", legacyGroup, "--zap-encoder", "json"},
			want:        []string{"--pool-name", "pool", "--pool-group", gaGroup, "--zap-encoder", "json"},
			wantChanged: true,
		},
		{
			name:        "single dash with separate value",
			args:        []string{"-pool-group", legacyGroup},
			want:        []string{"-pool-group", gaGroup},
			wantChanged: true,
		},
		{
			name: "GA group is left unchanged",
			args: []string{"--pool-group=" + gaGroup, "--pool-group", gaGroup},
			want: []string{"--pool-group=" + gaGroup, "--pool-group", gaGroup},
		},
		{
			name: "flag absent",
			args: []string{"--pool-name", "pool", "--inference-pool=ns/pool"},
			want: []string{"--pool-name", "pool", "--inference-pool=ns/pool"},
		},
		{
			name: "legacy group as value of another flag is left unchanged",
			args: []string{"--pool-group-extra=" + legacyGroup, "--other", legacyGroup},
			want: []string{"--pool-group-extra=" + legacyGroup, "--other", legacyGroup},
		},
		{
			name: "flag without value at end of args",
			args: []string{"--pool-group"},
			want: []string{"--pool-group"},
		},
		{
			name: "nil args",
			args: nil,
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := rewriteLegacyPoolGroup(tt.args)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantChanged, changed)
		})
	}
}

func TestRewriteLegacyPoolGroupDoesNotMutateInput(t *testing.T) {
	args := []string{"--pool-group=" + legacyGroup}

	got, changed := rewriteLegacyPoolGroup(args)

	assert.True(t, changed)
	assert.Equal(t, []string{"--pool-group=" + gaGroup}, got)
	assert.Equal(t, []string{"--pool-group=" + legacyGroup}, args)
}

func eppPodSpec(args ...string) *corev1.PodSpec {
	return &corev1.PodSpec{
		Containers: []corev1.Container{
			{Name: "main", Command: []string{"/app/epp"}, Args: args},
		},
	}
}

func sidecarPodSpec(command ...string) *corev1.PodSpec {
	return &corev1.PodSpec{
		InitContainers: []corev1.Container{
			{Name: constants.LLMISVCRoutingSidecarContainerName, Command: command},
		},
		Containers: []corev1.Container{
			{Name: "main", Args: []string{"--pool-group=" + legacyGroup}},
		},
	}
}

func pdSpec(version string) *v1alpha2.LLMInferenceServiceSpec {
	annotations := map[string]string{}
	if version != "" {
		annotations["app.kubernetes.io/version"] = version
	}
	return &v1alpha2.LLMInferenceServiceSpec{
		WorkloadSpec: v1alpha2.WorkloadSpec{
			Template: sidecarPodSpec("/app/pd-sidecar", "--enable-ssrf-protection=true", "--pool-group="+legacyGroup),
			Worker:   sidecarPodSpec("/app/pd-sidecar", "--pool-group", legacyGroup),
		},
		Router: &v1alpha2.RouterSpec{
			Scheduler: &v1alpha2.SchedulerSpec{
				Annotations: annotations,
				Template:    eppPodSpec("--pool-name", "pool", "--pool-group", legacyGroup),
			},
		},
	}
}

func TestMigrateLegacyPoolGroup(t *testing.T) {
	t.Run("rewrites scheduler and routing sidecars at the gated version", func(t *testing.T) {
		spec := pdSpec("0.11.0")

		migrated := migrateLegacyPoolGroup(spec)

		assert.Equal(t, []string{"router.scheduler.template", "template", "worker"}, migrated)
		assert.Equal(t, []string{"--pool-name", "pool", "--pool-group", gaGroup}, spec.Router.Scheduler.Template.Containers[0].Args)
		assert.Equal(t, []string{"/app/pd-sidecar", "--enable-ssrf-protection=true", "--pool-group=" + gaGroup}, spec.Template.InitContainers[0].Command)
		assert.Equal(t, []string{"/app/pd-sidecar", "--pool-group", gaGroup}, spec.Worker.InitContainers[0].Command)
	})

	t.Run("leaves non-sidecar workload containers unchanged", func(t *testing.T) {
		spec := pdSpec("0.11.0")

		migrateLegacyPoolGroup(spec)

		assert.Equal(t, []string{"--pool-group=" + legacyGroup}, spec.Template.Containers[0].Args)
	})

	t.Run("rewrites newer versions", func(t *testing.T) {
		spec := pdSpec("1.0.0")

		assert.Len(t, migrateLegacyPoolGroup(spec), 3)
	})

	t.Run("is idempotent", func(t *testing.T) {
		spec := pdSpec("0.11.0")
		migrateLegacyPoolGroup(spec)
		want := spec.DeepCopy()

		migrated := migrateLegacyPoolGroup(spec)

		assert.Empty(t, migrated)
		assert.Equal(t, want, spec)
	})

	t.Run("does not mutate the original pod specs", func(t *testing.T) {
		spec := pdSpec("0.11.0")
		schedulerTemplate := spec.Router.Scheduler.Template
		workloadTemplate := spec.Template

		migrateLegacyPoolGroup(spec)

		assert.Equal(t, []string{"--pool-name", "pool", "--pool-group", legacyGroup}, schedulerTemplate.Containers[0].Args)
		assert.Equal(t, []string{"/app/pd-sidecar", "--enable-ssrf-protection=true", "--pool-group=" + legacyGroup}, workloadTemplate.InitContainers[0].Command)
	})

	for _, version := range []string{"0.10.0", "0.7.0", "", "not-a-version"} {
		t.Run("skips scheduler version "+version, func(t *testing.T) {
			spec := pdSpec(version)
			want := spec.DeepCopy()

			migrated := migrateLegacyPoolGroup(spec)

			assert.Empty(t, migrated)
			assert.Equal(t, want, spec)
		})
	}

	t.Run("skips when there is no scheduler", func(t *testing.T) {
		spec := pdSpec("0.11.0")
		spec.Router = nil
		want := spec.DeepCopy()

		migrated := migrateLegacyPoolGroup(spec)

		assert.Empty(t, migrated)
		assert.Equal(t, want, spec)
	})

	t.Run("rewrites flag split between command and args", func(t *testing.T) {
		spec := pdSpec("0.11.0")
		spec.Router.Scheduler.Template = &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "main", Command: []string{"/app/epp", "--pool-group"}, Args: []string{legacyGroup, "--pool-name", "pool"}},
			},
		}

		migrated := migrateLegacyPoolGroup(spec)

		assert.Contains(t, migrated, "router.scheduler.template")
		assert.Equal(t, []string{"/app/epp", "--pool-group"}, spec.Router.Scheduler.Template.Containers[0].Command)
		assert.Equal(t, []string{gaGroup, "--pool-name", "pool"}, spec.Router.Scheduler.Template.Containers[0].Args)
	})

	t.Run("leaves the untouched side of command and args as-is", func(t *testing.T) {
		spec := pdSpec("0.11.0")

		migrateLegacyPoolGroup(spec)

		assert.Nil(t, spec.Template.InitContainers[0].Args)
		assert.Equal(t, []string{"/app/epp"}, spec.Router.Scheduler.Template.Containers[0].Command)
	})

	t.Run("rewrites routing sidecar declared as a regular container", func(t *testing.T) {
		spec := pdSpec("0.11.0")
		spec.Worker = nil
		spec.Template = &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: constants.LLMISVCRoutingSidecarContainerName, Args: []string{"--pool-group=" + legacyGroup}},
			},
		}

		migrated := migrateLegacyPoolGroup(spec)

		assert.Equal(t, []string{"router.scheduler.template", "template"}, migrated)
		assert.Equal(t, []string{"--pool-group=" + gaGroup}, spec.Template.Containers[0].Args)
	})
}
