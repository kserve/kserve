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

package v1alpha1

import (
	"strings"
	"testing"

	kedav1alpha1 "github.com/kedacore/keda/v2/apis/keda/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	igwapiv1alpha2 "github.com/kserve/kserve/pkg/apis/gie/v1alpha2pool"

	"github.com/kserve/kserve/pkg/constants"
)

// The v1alpha1 validator keeps its own checklist, so the shared annotation
// check must be wired here explicitly - the python SDK creates v1alpha1 objects.
func TestValidateCreateRejectsUnsupportedLoRARoutingStrategyAnnotation(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}
	for _, tt := range []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "valid value is admitted", value: " Regex "},
		{name: "typo is rejected", value: "regexp", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := newBaseLLMInferenceService()
			svc.Spec.Annotations = map[string]string{constants.LoRAModelRoutingStrategyAnnotationKey: tt.value}

			_, err := validator.ValidateCreate(t.Context(), svc)

			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, constants.LoRAModelRoutingStrategyAnnotationKey)
		})
	}
}

func TestValidateCreateRejectsUnsupportedRouteRuleNamingAnnotation(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}
	for _, tt := range []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "valid value is admitted", value: " Unique "},
		{name: "unsupported value is rejected", value: "suffixed", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := newBaseLLMInferenceService()
			svc.Spec.Annotations = map[string]string{constants.RouteRuleNamingAnnotationKey: tt.value}

			_, err := validator.ValidateCreate(t.Context(), svc)

			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, constants.RouteRuleNamingAnnotationKey)
		})
	}
}

func TestValidateKVCacheOffloading(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}
	valid := &LLMInferenceService{Spec: LLMInferenceServiceSpec{WorkloadSpec: WorkloadSpec{
		KVCacheOffloading: &KVCacheOffloadingSpec{
			CPU: resource.MustParse("10Gi"),
			Secondary: []SecondaryTierSpec{{FileSystem: &FileSystemTierSpec{
				EmptyDir: &EmptyDirTierSpec{Size: resource.MustParse("100Gi")},
			}}},
		},
	}}}
	_, err := validator.validate(t.Context(), nil, valid)
	assert.NoError(t, err)

	invalid := valid.DeepCopy()
	invalid.Spec.KVCacheOffloading.Secondary[0].FileSystem.PVC = &PVCTierSpec{}
	_, err = validator.validate(t.Context(), nil, invalid)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exactly one of emptyDir or pvc")
}

func newBaseLLMInferenceService() *LLMInferenceService {
	return &LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-llm-isvc",
			Namespace: "default",
		},
		Spec: LLMInferenceServiceSpec{
			Model: LLMModelSpec{
				URI: apis.URL{Scheme: "hf", Host: "meta-llama/Llama-2-7b"},
			},
		},
	}
}

func TestValidateUpdate_DeletionBypass(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}

	oldSvc := newBaseLLMInferenceService()
	newSvc := newBaseLLMInferenceService()
	newSvc.Spec.Worker = &corev1.PodSpec{}

	// Without DeletionTimestamp, this should be rejected (worker without parallelism)
	warnings, err := validator.ValidateUpdate(t.Context(), oldSvc, newSvc)
	assert.Empty(t, warnings)
	assert.Error(t, err)

	// With DeletionTimestamp set, the same object should be accepted
	deletingSvc := newSvc.DeepCopy()
	now := metav1.Now()
	deletingSvc.DeletionTimestamp = &now
	warnings, err = validator.ValidateUpdate(t.Context(), oldSvc, deletingSvc)
	assert.Empty(t, warnings)
	assert.NoError(t, err)
}

func TestValidateWVAConfiguration(t *testing.T) {
	makeWVAWorkload := func() WorkloadSpec {
		return WorkloadSpec{Scaling: &ScalingSpec{
			MinReplicas: ptr.To(int32(1)),
			MaxReplicas: 2,
			WVA: &WVASpec{
				VariantCost: "10.0",
				ActuatorSpec: ActuatorSpec{KEDA: &KEDAScalingSpec{
					PollingInterval:  ptr.To(int32(30)),
					IdleReplicaCount: ptr.To(int32(0)),
				}},
			},
		}}
	}

	type testCase struct {
		name    string
		old     *LLMInferenceService
		current *LLMInferenceService
		wantErr bool
	}
	tests := make([]testCase, 0, 8)
	tests = append(tests, []testCase{
		{
			name: "create with WVA is rejected",
			current: func() *LLMInferenceService {
				svc := newBaseLLMInferenceService()
				svc.Spec.WorkloadSpec = makeWVAWorkload()
				return svc
			}(),
			wantErr: true,
		},
		{
			name: "update adding WVA is rejected",
			old:  newBaseLLMInferenceService(),
			current: func() *LLMInferenceService {
				svc := newBaseLLMInferenceService()
				svc.Spec.WorkloadSpec = makeWVAWorkload()
				return svc
			}(),
			wantErr: true,
		},
		{
			name: "update retaining existing WVA is allowed",
			old: func() *LLMInferenceService {
				svc := newBaseLLMInferenceService()
				svc.Spec.WorkloadSpec = makeWVAWorkload()
				return svc
			}(),
			current: func() *LLMInferenceService {
				svc := newBaseLLMInferenceService()
				svc.Spec.WorkloadSpec = makeWVAWorkload()
				svc.Labels = map[string]string{"updated": "true"}
				svc.Spec.Scaling.MaxReplicas = 3
				return svc
			}(),
		},
		{
			name: "update removing existing WVA is allowed",
			old: func() *LLMInferenceService {
				svc := newBaseLLMInferenceService()
				svc.Spec.WorkloadSpec = makeWVAWorkload()
				return svc
			}(),
			current: newBaseLLMInferenceService(),
		},
	}...)

	for _, mutation := range []struct {
		name   string
		modify func(*WVASpec)
	}{
		{"variant cost", func(wva *WVASpec) { wva.VariantCost = "20.0" }},
		{"polling interval", func(wva *WVASpec) { wva.KEDA.PollingInterval = ptr.To(int32(60)) }},
		{"idle replica count", func(wva *WVASpec) { wva.KEDA.IdleReplicaCount = ptr.To(int32(1)) }},
		{"actuator", func(wva *WVASpec) {
			wva.KEDA = nil
			wva.HPA = &HPAScalingSpec{}
		}},
	} {
		old := newBaseLLMInferenceService()
		old.Spec.WorkloadSpec = makeWVAWorkload()
		current := old.DeepCopy()
		mutation.modify(current.Spec.Scaling.WVA)
		tests = append(tests, testCase{
			name:    "update changing " + mutation.name + " is rejected",
			old:     old,
			current: current,
			wantErr: true,
		})
	}

	for _, workload := range []string{"main", "prefill"} {
		t.Run(workload, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					old, current := tt.old.DeepCopy(), tt.current.DeepCopy()
					path := "spec.scaling.wva"
					if workload == "prefill" {
						path = "spec.prefill.scaling.wva"
						if old != nil {
							old.Spec.Prefill = &WorkloadSpec{Scaling: old.Spec.Scaling}
							old.Spec.Scaling = nil
						}
						current.Spec.Prefill = &WorkloadSpec{Scaling: current.Spec.Scaling}
						current.Spec.Scaling = nil
					}
					err := (&LLMInferenceServiceValidator{}).validateWVAConfig(old, current)
					if tt.wantErr {
						require.Len(t, err, 1)
						assert.Equal(t, path, err[0].Field)
						assert.Equal(t, field.ErrorTypeForbidden, err[0].Type)
						assert.ErrorContains(t, err[0], "WVA autoscaling is no longer supported")
						return
					}
					assert.Empty(t, err)
				})
			}
		})
	}
}

// The picker is optional in v1alpha2, so an object can lack the extensionRef without a v1alpha1 client
// having removed it.
func TestValidateInferencePoolExtensionRef(t *testing.T) {
	const (
		extensionRefRequired = "spec.router.scheduler.pool.spec.extensionRef: Required value: must be set in v1alpha1. " +
			"Use serving.kserve.io/v1alpha2 to let KServe set the endpoint picker, or pool: {} for the default pool"
		specUnused = "spec.router.scheduler.pool.spec: Forbidden: has no effect because pool.ref is set. Remove pool.spec and keep pool.ref"
	)
	pool := func(app string, port int32, picker igwapiv1alpha2.ObjectName) *RouterSpec {
		spec := &igwapiv1alpha2.InferencePoolSpec{
			Selector:         map[igwapiv1alpha2.LabelKey]igwapiv1alpha2.LabelValue{"app": igwapiv1alpha2.LabelValue(app)},
			TargetPortNumber: port,
		}
		if picker != "" {
			spec.ExtensionRef = igwapiv1alpha2.Extension{Name: picker, FailureMode: ptr.To(igwapiv1alpha2.FailClose)}
		}
		return &RouterSpec{Scheduler: &SchedulerSpec{Pool: &InferencePoolSpec{Spec: spec}}}
	}
	// The minimal CRDs have no schema that would reject this one.
	nameless := pool("opt", 8000, "")
	nameless.Scheduler.Pool.Spec.ExtensionRef.FailureMode = ptr.To(igwapiv1alpha2.FailOpen)
	poolRef := &RouterSpec{Scheduler: &SchedulerSpec{Pool: &InferencePoolSpec{Ref: &corev1.LocalObjectReference{Name: "opt-pool"}}}}
	refAndSpec := pool("opt", 8000, "")
	refAndSpec.Scheduler.Pool.Ref = poolRef.Scheduler.Pool.Ref
	emptyRefAndSpec := pool("opt", 8000, "")
	emptyRefAndSpec.Scheduler.Pool.Ref = &corev1.LocalObjectReference{}
	emptyPool := &RouterSpec{Scheduler: &SchedulerSpec{Pool: &InferencePoolSpec{}}}

	for _, tt := range []struct {
		name    string
		create  bool
		old     *RouterSpec
		current *RouterSpec
		wantErr string
	}{
		{name: "create with an extensionRef", create: true, current: pool("opt", 8000, "epp")},
		{name: "create without an extensionRef", create: true, current: pool("opt", 8000, ""), wantErr: extensionRefRequired},
		{name: "create with an extensionRef without a name", create: true, current: nameless, wantErr: extensionRefRequired},
		{name: "create with a pool reference", create: true, current: poolRef},
		{name: "create with a pool reference and a spec", create: true, current: refAndSpec, wantErr: specUnused},
		{name: "create with a pool reference without a name and a spec", create: true, current: emptyRefAndSpec, wantErr: extensionRefRequired},
		{name: "pool spec added to no router", current: pool("opt", 8000, ""), wantErr: extensionRefRequired},
		{name: "ignored pool spec that the defaulting webhook didn't remove", old: emptyPool, current: pool("opt", 8000, ""), wantErr: extensionRefRequired},
		{name: "pool reference replaced", old: poolRef, current: pool("opt", 8000, ""), wantErr: extensionRefRequired},
		{name: "extensionRef removed", old: pool("opt", 8000, "epp"), current: pool("opt", 8000, ""), wantErr: extensionRefRequired},
		{name: "extensionRef missing before", old: pool("opt", 8000, ""), current: pool("opt", 8000, "")},
		{name: "extensionRef missing before, selector and port edited", old: pool("opt", 8000, ""), current: pool("opt-2", 9000, "")},
		{name: "extensionRef added", old: pool("opt", 8000, ""), current: pool("opt", 8000, "epp")},
		{name: "pool spec removed", old: pool("opt", 8000, ""), current: emptyPool},
	} {
		t.Run(tt.name, func(t *testing.T) {
			errs := map[string]error{}
			service := newBaseLLMInferenceService()
			service.Spec.Router = tt.current
			config := &LLMInferenceServiceConfig{Spec: service.Spec}
			if tt.create {
				_, errs["service"] = (&LLMInferenceServiceValidator{}).ValidateCreate(t.Context(), service)
				_, errs["config"] = (&LLMInferenceServiceConfigValidator{}).ValidateCreate(t.Context(), config)
			} else {
				oldService := newBaseLLMInferenceService()
				oldService.Spec.Router = tt.old
				oldConfig := &LLMInferenceServiceConfig{Spec: oldService.Spec}
				_, errs["service"] = (&LLMInferenceServiceValidator{}).ValidateUpdate(t.Context(), oldService, service)
				_, errs["config"] = (&LLMInferenceServiceConfigValidator{}).ValidateUpdate(t.Context(), oldConfig, config)
			}
			for kind, err := range errs {
				if tt.wantErr == "" {
					assert.NoError(t, err, kind)
					continue
				}
				assert.ErrorContains(t, err, tt.wantErr, kind)
			}
		})
	}
}

func TestValidateTrafficFields_V1Alpha1(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}

	tests := []struct {
		name      string
		llmSvc    *LLMInferenceService
		wantErr   bool
		errFields []string
	}{
		{
			name: "valid: group + weight + http",
			llmSvc: &LLMInferenceService{
				Spec: LLMInferenceServiceSpec{
					Router: &RouterSpec{
						Route: &GatewayRoutesSpec{
							Group:  ptr.To("llama-70b"),
							Weight: ptr.To(int32(9)),
							HTTP:   &HTTPRouteSpec{Spec: &gwapiv1.HTTPRouteSpec{}},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "invalid: weight without group",
			llmSvc: &LLMInferenceService{
				Spec: LLMInferenceServiceSpec{
					Router: &RouterSpec{
						Route: &GatewayRoutesSpec{
							Weight: ptr.To(int32(9)),
							HTTP:   &HTTPRouteSpec{Spec: &gwapiv1.HTTPRouteSpec{}},
						},
					},
				},
			},
			wantErr:   true,
			errFields: []string{"spec.router.route.group"},
		},
		{
			name: "invalid: group without weight",
			llmSvc: &LLMInferenceService{
				Spec: LLMInferenceServiceSpec{
					Router: &RouterSpec{
						Route: &GatewayRoutesSpec{
							Group: ptr.To("llama-70b"),
							HTTP:  &HTTPRouteSpec{Spec: &gwapiv1.HTTPRouteSpec{}},
						},
					},
				},
			},
			wantErr:   true,
			errFields: []string{"spec.router.route.weight"},
		},
		{
			name: "invalid: group + weight with ingress",
			llmSvc: &LLMInferenceService{
				Spec: LLMInferenceServiceSpec{
					Router: &RouterSpec{
						Route: &GatewayRoutesSpec{
							Group:  ptr.To("llama-70b"),
							Weight: ptr.To(int32(9)),
							HTTP:   &HTTPRouteSpec{Spec: &gwapiv1.HTTPRouteSpec{}},
						},
						Ingress: &IngressSpec{},
					},
				},
			},
			wantErr:   true,
			errFields: []string{"spec.router.route.group"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := validator.validateTrafficFields(tt.llmSvc)
			if tt.wantErr {
				require.NotEmpty(t, errs, "expected validation errors")
				for _, expectedField := range tt.errFields {
					found := false
					for _, err := range errs {
						if err.Field == expectedField {
							found = true
							break
						}
					}
					assert.True(t, found, "expected error on field %s, got errors: %v", expectedField, errs)
				}
			} else {
				assert.Empty(t, errs)
			}
		})
	}
}

func TestValidateLoRAAdapters_V1Alpha1(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}

	makeAdapter := func(name, uri string) LLMModelSpec {
		return LLMModelSpec{URI: apis.URL{Scheme: "hf", Host: uri}, Name: ptr.To(name)}
	}

	makeSvc := func(modelName string, loraSpec *LoRASpec) *LLMInferenceService {
		svc := newBaseLLMInferenceService()
		svc.Spec.Model.Name = ptr.To(modelName)
		svc.Spec.Model.LoRA = loraSpec
		return svc
	}

	tests := []struct {
		name           string
		svc            *LLMInferenceService
		wantErrCount   int
		wantErrStrings []string
	}{
		{
			name:         "no lora",
			svc:          makeSvc("base", nil),
			wantErrCount: 0,
		},
		{
			name: "valid single adapter",
			svc: makeSvc("base", &LoRASpec{
				Adapters: []LLMModelSpec{makeAdapter("adapter-1", "adapter-1")},
			}),
			wantErrCount: 0,
		},
		{
			name: "adapter name missing",
			svc: makeSvc("base", &LoRASpec{
				Adapters: []LLMModelSpec{{URI: apis.URL{Scheme: "hf", Host: "adapter-1"}}},
			}),
			wantErrCount:   1,
			wantErrStrings: []string{"spec.model.lora.adapters[0].name"},
		},
		{
			name: "path traversal rejected",
			svc: makeSvc("base", &LoRASpec{
				Adapters: []LLMModelSpec{makeAdapter("..", "adapter-dotdot")},
			}),
			wantErrCount:   1,
			wantErrStrings: []string{"path traversal"},
		},
		{
			name: "duplicate adapter names",
			svc: makeSvc("base", &LoRASpec{
				Adapters: []LLMModelSpec{
					makeAdapter("dup", "adapter-1"),
					makeAdapter("dup", "adapter-2"),
				},
			}),
			wantErrCount:   1,
			wantErrStrings: []string{"duplicate"},
		},
		{
			name: "adapter name same as base model",
			svc: makeSvc("base-model", &LoRASpec{
				Adapters: []LLMModelSpec{makeAdapter("base-model", "adapter-1")},
			}),
			wantErrCount:   1,
			wantErrStrings: []string{"adapter name must differ from base model name"},
		},
		{
			name: "maxRank zero invalid",
			svc: makeSvc("base", &LoRASpec{
				MaxRank:  ptr.To(int32(0)),
				Adapters: []LLMModelSpec{makeAdapter("a", "a")},
			}),
			wantErrCount:   1,
			wantErrStrings: []string{"maxRank"},
		},
		{
			name: "all lora params valid",
			svc: makeSvc("base", &LoRASpec{
				MaxRank:        ptr.To(int32(128)),
				MaxAdapters:    ptr.To(int32(4)),
				MaxCpuAdapters: ptr.To(int32(8)),
				Adapters: []LLMModelSpec{
					makeAdapter("adapter-1", "adapter-1"),
					makeAdapter("adapter-2", "adapter-2"),
				},
			}),
			wantErrCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := validator.validateLoRAAdapters(tt.svc)
			assert.Len(t, errs, tt.wantErrCount, "expected %d errors, got %d: %v", tt.wantErrCount, len(errs), errs)
			for _, wantStr := range tt.wantErrStrings {
				found := false
				for _, e := range errs {
					if strings.Contains(e.Error(), wantStr) {
						found = true
						break
					}
				}
				assert.True(t, found, "expected error containing %q, got: %v", wantStr, errs)
			}
		})
	}
}

func TestValidateManagedDRAAnnotations_V1Alpha1(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}

	tests := []struct {
		name         string
		annotations  map[string]string
		wantErrCount int
		wantErrField string
	}{
		{
			name:         "no DRA annotations",
			annotations:  nil,
			wantErrCount: 0,
		},
		{
			name: "valid: device class only",
			annotations: map[string]string{
				constants.ManagedDRADeviceClassAnnotationKey: "gpu.nvidia.com",
			},
			wantErrCount: 0,
		},
		{
			name: "invalid: device count without device class",
			annotations: map[string]string{
				constants.ManagedDRADeviceCountAnnotationKey: "2",
			},
			wantErrCount: 1,
			wantErrField: constants.ManagedDRADeviceClassAnnotationKey,
		},
		{
			name: "invalid: empty device class",
			annotations: map[string]string{
				constants.ManagedDRADeviceClassAnnotationKey: "   ",
			},
			wantErrCount: 1,
			wantErrField: constants.ManagedDRADeviceClassAnnotationKey,
		},
		{
			name: "invalid: non-numeric device count",
			annotations: map[string]string{
				constants.ManagedDRADeviceClassAnnotationKey: "gpu.nvidia.com",
				constants.ManagedDRADeviceCountAnnotationKey: "abc",
			},
			wantErrCount: 1,
			wantErrField: constants.ManagedDRADeviceCountAnnotationKey,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newBaseLLMInferenceService()
			svc.Annotations = tt.annotations

			// Exercise the full validate() path to ensure DRA validation is wired in.
			_, err := validator.validate(t.Context(), nil, svc)
			if tt.wantErrCount == 0 {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrField)
			}
		})
	}
}

// The v1alpha1 validator keeps its own checklist, so the shared DisaggregatedSet
// annotation check must be wired here explicitly. The python SDK creates v1alpha1
// objects, so both versions have to reject the same inputs.
func TestValidateCreateDisaggregatedSetAnnotation(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}
	for _, tt := range []struct {
		name    string
		value   string
		scaling bool
		wantErr bool
	}{
		{name: "opted in is admitted", value: "true"},
		{name: "opted out is admitted", value: "false"},
		// Admission cannot read the feature gate, and presets merged after admission
		// can still add spec.scaling, so this combination is the reconciler's problem.
		{name: "opted in with scaling is admitted", value: "true", scaling: true},
		{name: "malformed value is rejected", value: "yes", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := newBaseLLMInferenceService()
			svc.Spec.Annotations = map[string]string{constants.LLMDisaggregatedSetAnnotationKey: tt.value}
			if tt.scaling {
				svc.Spec.Scaling = validDisaggScalingSpec()
				svc.Spec.Prefill = &WorkloadSpec{Scaling: validDisaggScalingSpec()}
			}

			_, err := validator.ValidateCreate(t.Context(), svc)

			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "spec.annotations["+constants.LLMDisaggregatedSetAnnotationKey+"]")
		})
	}
}

// validDisaggScalingSpec returns a ScalingSpec that satisfies the unrelated scaling
// validation rules, so these cases exercise the DisaggregatedSet check rather than
// tripping over an incomplete scaling block.
func validDisaggScalingSpec() *ScalingSpec {
	return &ScalingSpec{
		MinReplicas: ptr.To(int32(1)),
		MaxReplicas: 5,
		KEDA: &DirectKEDAScalingSpec{
			Triggers: []kedav1alpha1.ScaleTriggers{{
				Type:     "cpu",
				Metadata: map[string]string{"value": "80"},
			}},
		},
	}
}

func TestValidateCreateModelExpress_V1Alpha1(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}
	for _, tt := range []struct {
		name        string
		annotations map[string]string
		uri         apis.URL
		wantErr     string
	}{
		{name: "native hf is admitted", annotations: map[string]string{constants.ModelExpressModeAnnotationKey: "native"}, uri: apis.URL{Scheme: "hf", Host: "org", Path: "/model"}},
		{name: "native hf CacheRequired rejected", annotations: map[string]string{constants.ModelExpressModeAnnotationKey: "native", constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired}, uri: apis.URL{Scheme: "hf", Host: "org", Path: "/model"}, wantErr: constants.LocalModelCachePolicyAnnotationKey},
		{name: "layered hf CacheRequired admitted", annotations: map[string]string{constants.ModelExpressModeAnnotationKey: "layered", constants.LocalModelCachePolicyAnnotationKey: constants.LocalModelCachePolicyCacheRequired}, uri: apis.URL{Scheme: "hf", Host: "org", Path: "/model"}},
		{name: "native pvc is rejected", annotations: map[string]string{constants.ModelExpressModeAnnotationKey: "native"}, uri: apis.URL{Scheme: "pvc", Host: "models", Path: "/llama"}, wantErr: "spec.model.uri"},
		{name: "layered pvc is admitted", annotations: map[string]string{constants.ModelExpressModeAnnotationKey: "layered"}, uri: apis.URL{Scheme: "pvc", Host: "models", Path: "/llama"}},
		{name: "unknown mode is rejected", annotations: map[string]string{constants.ModelExpressModeAnnotationKey: "turbo"}, uri: apis.URL{Scheme: "hf", Host: "org", Path: "/model"}, wantErr: constants.ModelExpressModeAnnotationKey},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := newBaseLLMInferenceService()
			svc.Annotations = tt.annotations
			svc.Spec.Model.URI = tt.uri

			_, err := validator.ValidateCreate(t.Context(), svc)

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestValidateCreateConfidential_V1Alpha1(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}
	for _, tt := range []struct {
		name         string
		confidential *ConfidentialSpec
		uri          apis.URL
		wantErr      string
		wantWarning  string
	}{
		{name: "valid resourceId is admitted", confidential: &ConfidentialSpec{Enabled: true, ResourceId: ptr.To("kbs:///default/key/model-key")}, uri: apis.URL{Scheme: "hf", Host: "meta-llama/Llama-2-7b"}},
		{name: "malformed resourceId is rejected", confidential: &ConfidentialSpec{Enabled: true, ResourceId: ptr.To("invalid-id")}, uri: apis.URL{Scheme: "hf", Host: "meta-llama/Llama-2-7b"}, wantErr: "spec.model.confidential.resourceId"},
		{name: "OCI URI warns", confidential: &ConfidentialSpec{Enabled: true}, uri: apis.URL{Scheme: "oci", Host: "registry/model:latest"}, wantWarning: "OCI URIs"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := newBaseLLMInferenceService()
			svc.Spec.Model.URI = tt.uri
			svc.Spec.Model.Confidential = tt.confidential

			warnings, err := validator.ValidateCreate(t.Context(), svc)

			if tt.wantWarning != "" {
				require.Len(t, warnings, 1)
				assert.Contains(t, warnings[0], tt.wantWarning)
			} else {
				assert.Empty(t, warnings)
			}
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// The v1alpha1 validator keeps its own checklist, so the shared cache policy
// check must be wired here explicitly - the python SDK creates v1alpha1 objects.
func TestValidateCreateRejectsUnsupportedLocalModelCachePolicyAnnotation(t *testing.T) {
	validator := &LLMInferenceServiceValidator{}
	for _, tt := range []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "CacheRequired is admitted", value: "CacheRequired"},
		{name: "typo is rejected", value: "CacheRequire", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := newBaseLLMInferenceService()
			svc.Annotations = map[string]string{constants.LocalModelCachePolicyAnnotationKey: tt.value}

			_, err := validator.ValidateCreate(t.Context(), svc)

			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, constants.LocalModelCachePolicyAnnotationKey)
		})
	}
}
