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
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

func TestApplyGeneratedPreciseSchedulerConfigStandard(t *testing.T) {
	cfg := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{Name: ptr.To("org/model")},
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				TokenizerPool: &v1alpha2.TokenizerPoolSpec{
					TokenizationTimeout: &metav1.Duration{Duration: 7 * time.Second},
				},
				Config: &v1alpha2.SchedulerConfigSpec{Inline: &runtime.RawExtension{Raw: []byte(`
apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
plugins:
- type: approx-prefix-cache-producer
- type: inflight-load-producer
- type: prefix-cache-affinity-filter
- type: token-load-scorer
schedulingProfiles:
- name: default
  plugins:
  - pluginRef: prefix-cache-affinity-filter
  - pluginRef: token-load-scorer
`)}},
			}},
		},
	}

	require.NoError(t, applyGeneratedPreciseSchedulerConfig(cfg, true))

	epp := map[string]interface{}{}
	require.NoError(t, yaml.Unmarshal(cfg.Spec.Router.Scheduler.Config.Inline.Raw, &epp))
	plugins := epp["plugins"].([]interface{})

	tokenProducer := findPlugin(t, plugins, tokenProducerPlugin)
	params := tokenProducer["parameters"].(map[string]interface{})
	assert.Equal(t, "vllm", params["backend"])
	assert.Equal(t, tokenizerModelName, params["modelName"])
	vllm := params["vllm"].(map[string]interface{})
	assert.Equal(t, "https://svc-tokenizer.ns.svc.cluster.local:8000", vllm["url"])
	assert.Equal(t, "7s", vllm["timeout"])
	assert.Equal(t, "7s", vllm["mmTimeout"])
	assert.Equal(t, tokenizerCACertPath, vllm["caCertPath"])

	precise := findPlugin(t, plugins, precisePrefixCacheProducerPlugin)
	preciseParams := precise["parameters"].(map[string]interface{})
	tokenProcessor := preciseParams["tokenProcessorConfig"].(map[string]interface{})
	// No role pins a block size, so the EPP keeps its own default and learns the
	// engines' geometry from their KV events.
	assert.NotContains(t, tokenProcessor, "blockSizeTokens")
	assert.Equal(t, v1alpha2.DefaultPreciseRoutingHashSeed, tokenProcessor["hashSeed"])
	kvEvents := preciseParams["kvEventsConfig"].(map[string]interface{})
	assert.Equal(t, true, kvEvents["discoverPods"])
	assert.Equal(t, float64(kvEventsSocketPort), kvEvents["podDiscoveryConfig"].(map[string]interface{})["socketPort"])

	scorer := findPlugin(t, plugins, prefixCacheScorerPlugin)
	assert.Equal(t, precisePrefixCacheProducerPlugin,
		scorer["parameters"].(map[string]interface{})["prefixMatchInfoProducerName"])
	assert.NotNil(t, findPlugin(t, plugins, "approx-prefix-cache-producer"), "approximate fallback must remain")

	profiles := epp["schedulingProfiles"].([]interface{})
	refs := profiles[0].(map[string]interface{})["plugins"].([]interface{})
	assert.True(t, hasPluginRef(refs, prefixCacheScorerPlugin))
}

func TestApplyGeneratedPreciseSchedulerConfigDisaggregated(t *testing.T) {
	cfg := &v1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
				Config: &v1alpha2.SchedulerConfigSpec{Inline: &runtime.RawExtension{Raw: []byte(`
apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
plugins:
- type: prefill-filter
- type: decode-filter
- type: approx-prefix-cache-producer
schedulingProfiles:
- name: prefill
  plugins:
  - pluginRef: prefill-filter
- name: decode
  plugins:
  - pluginRef: decode-filter
`)}},
			}},
		},
	}

	require.NoError(t, applyGeneratedPreciseSchedulerConfig(cfg, false))
	epp := map[string]interface{}{}
	require.NoError(t, yaml.Unmarshal(cfg.Spec.Router.Scheduler.Config.Inline.Raw, &epp))
	plugins := epp["plugins"].([]interface{})
	assert.NotNil(t, findPlugin(t, plugins, precisePrefixCacheProducerPlugin))
	assert.Equal(t, "http://svc-tokenizer.ns.svc.cluster.local:8000",
		findPlugin(t, plugins, tokenProducerPlugin)["parameters"].(map[string]interface{})["vllm"].(map[string]interface{})["url"])

	for _, raw := range epp["schedulingProfiles"].([]interface{}) {
		profile := raw.(map[string]interface{})
		assert.True(t, hasPluginRef(profile["plugins"].([]interface{}), prefixCacheScorerPlugin), profile["name"])
	}
}

func TestApplyPreciseMatchingParameters(t *testing.T) {
	spec := v1alpha2.LLMInferenceServiceSpec{
		Model: v1alpha2.LLMModelSpec{Name: ptr.To("org/model")},
		Template: &corev1.PodSpec{Containers: []corev1.Container{{
			Name: "main",
			Args: []string{"--trust-remote-code", "--tokenizer-mode=auto"},
		}}},
		Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
			TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
			Tokenizer: &v1alpha2.TokenizerSpec{Template: &corev1.PodSpec{
				Containers: []corev1.Container{{
					Name: "main",
					Env:  []corev1.EnvVar{{Name: preciseConfigVersionEnvVar, Value: "1"}},
				}},
			}},
		}},
	}

	applyPreciseMatchingParameters(&spec, "org/model")

	main := spec.Template.Containers[0]
	// The engines keep their own cache geometry: pinning it would suppress
	// vLLM's per-backend block-size negotiation for no routing gain.
	assert.NotContains(t, main.Args, "--block-size")
	assert.NotContains(t, main.Args, "--prefix-caching-hash-algo")
	assert.Contains(t, main.Args, "--kv-events-config")
	assert.Contains(t, main.Args, "$(KV_EVENTS_CONFIG)")
	assert.Contains(t, envToMap(main.Env), "PYTHONHASHSEED")
	assert.Contains(t, envToMap(main.Env), "KV_EVENTS_CONFIG")

	tokenizer := spec.Router.Scheduler.Tokenizer.Template.Containers[0]
	assert.Contains(t, tokenizer.Args, "--trust-remote-code")
	assert.Contains(t, tokenizer.Args, "--tokenizer-mode")
	assert.Contains(t, tokenizer.Args, "auto")
	assert.Contains(t, envToMap(tokenizer.Env), "PYTHONHASHSEED")
}

func TestApplyPreciseMatchingParametersSkipsConflicts(t *testing.T) {
	spec := v1alpha2.LLMInferenceServiceSpec{
		Template: &corev1.PodSpec{Containers: []corev1.Container{{
			Name: "main",
			Args: []string{"--block-size=64"},
		}}},
		Prefill: &v1alpha2.WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{
			Name: "main",
			Args: []string{"--block-size=128"},
		}}}},
		Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
			TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
			Tokenizer: &v1alpha2.TokenizerSpec{Template: &corev1.PodSpec{
				Containers: []corev1.Container{{Name: "main"}},
			}},
		}},
	}

	applyPreciseMatchingParameters(&spec, "org/model")
	assert.NotContains(t, envToMap(spec.Template.Containers[0].Env), "PYTHONHASHSEED")
	assert.Empty(t, spec.Router.Scheduler.Tokenizer.Template.Containers[0].Args)
}

func findPlugin(t *testing.T, plugins []interface{}, pluginType string) map[string]interface{} {
	t.Helper()
	for _, raw := range plugins {
		plugin, ok := raw.(map[string]interface{})
		if ok && plugin["type"] == pluginType {
			return plugin
		}
	}
	t.Fatalf("plugin %q not found in %v", pluginType, plugins)
	return nil
}

func hasPluginRef(refs []interface{}, name string) bool {
	for _, raw := range refs {
		if ref, ok := raw.(map[string]interface{}); ok && ref["pluginRef"] == name {
			return true
		}
	}
	return false
}

func TestExpectedTokenizerDeploymentPoolOverrides(t *testing.T) {
	r := disaggTestReconciler(t)
	require.NoError(t, r.Create(t.Context(), roleTestInferenceServiceConfigMap()))
	svc := disaggTestService(t)
	svc.Spec.Router = &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
		TokenizerPool: &v1alpha2.TokenizerPoolSpec{
			Replicas: ptr.To[int32](3),
			Resources: &corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m")},
			},
		},
		Tokenizer: &v1alpha2.TokenizerSpec{Template: &corev1.PodSpec{
			Containers: []corev1.Container{{Name: "main"}},
		}},
	}}

	d, err := r.expectedTokenizerDeployment(t.Context(), svc)
	require.NoError(t, err)
	assert.Equal(t, int32(3), *d.Spec.Replicas)
	container := d.Spec.Template.Spec.Containers[0]
	assert.Equal(t, resource.MustParse("250m"), container.Resources.Requests[corev1.ResourceCPU])
	assert.Equal(t, "1", envToMap(container.Env)["HF_HUB_OFFLINE"])
	assert.Equal(t, "1", envToMap(container.Env)["TRANSFORMERS_OFFLINE"])

	// The pool downloads render assets only, never model weights.
	init := utils.GetInitContainerWithName(&d.Spec.Template.Spec, constants.StorageInitializerContainerName)
	require.NotNil(t, init)
	patterns, ok := utils.GetEnvVarValue(init.Env, storageAllowPatternsEnvVar)
	require.True(t, ok)
	var parsed []string
	require.NoError(t, json.Unmarshal([]byte(patterns), &parsed))
	assert.NotContains(t, parsed, "*.safetensors")
	assert.Contains(t, parsed, "*.json")
	assert.Contains(t, parsed, "*.jinja")
}

func TestPreciseNetworkPolicies(t *testing.T) {
	svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"}}
	r := &LLMISVCReconciler{}

	pool := r.expectedPrecisePoolNetworkPolicy(svc)
	assert.Equal(t, TokenizerLabels(svc), pool.Spec.PodSelector.MatchLabels)
	require.Len(t, pool.Spec.Ingress, 1)
	assert.Equal(t, SchedulerLabels(svc), pool.Spec.Ingress[0].From[0].PodSelector.MatchLabels)
	assert.Equal(t, int32(tokenizerServicePort), pool.Spec.Ingress[0].Ports[0].Port.IntVal)

	model := r.expectedPreciseModelServerNetworkPolicy(svc)
	assert.Equal(t, constants.KServeComponentWorkload, model.Spec.PodSelector.MatchLabels[constants.KServeComponentLabelKey])
	require.Len(t, model.Spec.Ingress, 2)
	assert.Equal(t, int32(kvEventsSocketPort), model.Spec.Ingress[1].Ports[0].Port.IntVal)
	assert.Equal(t, SchedulerLabels(svc), model.Spec.Ingress[1].From[0].PodSelector.MatchLabels)
}

func TestUpdatePreciseRoutingStatus(t *testing.T) {
	r := &LLMISVCReconciler{EventRecorder: record.NewFakeRecorder(10)}
	svc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Template: &corev1.PodSpec{Containers: []corev1.Container{{
				Name: "main", Args: []string{"--block-size=64"},
			}}},
			Prefill: &v1alpha2.WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{
				Name: "main", Args: []string{"--block-size=128"},
			}}}},
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
			}},
		},
	}

	r.updatePreciseRoutingStatus(svc)
	mode := svc.Status.GetCondition(v1alpha2.PreciseRoutingMode)
	require.NotNil(t, mode)
	// No EndpointPickerConfig has been generated for this bare spec, so the
	// pool is reconciled while the scheduler still routes approximately.
	assert.Equal(t, v1alpha2.PreciseRoutingModeNotConfiguredReason, mode.Reason)
	params := svc.Status.GetCondition(v1alpha2.PreciseRoutingParametersValid)
	require.NotNil(t, params)
	assert.Equal(t, corev1.ConditionFalse, params.Status)

	svc.Spec.Router.Scheduler.TokenizerPool = nil
	r.updatePreciseRoutingStatus(svc)
	mode = svc.Status.GetCondition(v1alpha2.PreciseRoutingMode)
	require.NotNil(t, mode)
	assert.Equal(t, "OptedOut", mode.Reason)
	assert.Nil(t, svc.Status.GetCondition(v1alpha2.PreciseRoutingParametersValid))
}

func TestCombineBaseRefsConfigGeneratesPreciseConfig(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	const namespace = "test-ns"
	modelURL, err := apis.ParseURL("hf://org/model")
	require.NoError(t, err)

	objects := make([]client.Object, 0, 4)
	for _, name := range []string{
		"config-llm-template.yaml",
		"config-llm-scheduler.yaml",
		"config-llm-scheduler-eppconfig-default.yaml",
		"config-llm-tokenizer.yaml",
	} {
		cfg := loadPresetConfig(t, name)
		cfg.Namespace = namespace
		objects = append(objects, cfg)
	}

	llmSvc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: namespace},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{URI: *modelURL, Name: ptr.To("org/model")},
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				TokenizerPool: &v1alpha2.TokenizerPoolSpec{
					TokenizationTimeout: &metav1.Duration{Duration: 6 * time.Second},
				},
			}},
		},
	}

	reconciler := &LLMISVCReconciler{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(),
	}
	combined, err := reconciler.combineBaseRefsConfig(t.Context(), llmSvc, &Config{EnableTLS: true})
	require.NoError(t, err)

	require.NotNil(t, combined.Config.Spec.Router.Scheduler.Config)
	epp := map[string]interface{}{}
	require.NoError(t, yaml.Unmarshal(combined.Config.Spec.Router.Scheduler.Config.Inline.Raw, &epp))
	plugins := epp["plugins"].([]interface{})
	assert.NotNil(t, findPlugin(t, plugins, tokenProducerPlugin))
	assert.NotNil(t, findPlugin(t, plugins, precisePrefixCacheProducerPlugin))
	assert.NotNil(t, findPlugin(t, plugins, "approx-prefix-cache-producer"))

	tokenizer := utils.GetContainerWithName(combined.Config.Spec.Router.Scheduler.Tokenizer.Template, tokenizerDeploymentContainerName)
	require.NotNil(t, tokenizer)
	assert.NotContains(t, tokenizer.Args, "--block-size", "the pool holds no KV cache")
	assert.Contains(t, strings.Join(tokenizer.Command, "\n"), "--served-model-name")

	workload := utils.GetContainerWithName(combined.Config.Spec.Template, "main")
	require.NotNil(t, workload)
	assert.Contains(t, workload.Args, "--kv-events-config")
	assert.Equal(t, "42", envToMap(workload.Env)["PYTHONHASHSEED"])
}

// The EPP reads the CA from a path the preset mounts. Nothing links the Go
// constant to the YAML, so assert they agree.
func TestTokenizerCACertPathMatchesPresetMount(t *testing.T) {
	preset, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "config", "llmisvcconfig", "config-llm-scheduler.yaml"))
	require.NoError(t, err)

	mountDir := path.Dir(tokenizerCACertPath)
	assert.Contains(t, string(preset), "mountPath: "+mountDir,
		"the scheduler preset must mount the TLS secret where tokenizerCACertPath expects the CA")
}

// A pool pod that has not reported yet must not be called ready: a user gating
// on the condition would see ready before a single asset was downloaded.
func TestTokenizerAssetsPendingBeforePodsExist(t *testing.T) {
	modelURI, err := apis.ParseURL("hf://org/model")
	require.NoError(t, err)
	svc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{URI: *modelURI, Name: ptr.To("org/model")},
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
			}},
		},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	r := &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).Build()}

	r.updateTokenizerAssetsStatus(t.Context(), svc)

	cond := svc.Status.GetCondition(v1alpha2.TokenizerAssetsReady)
	require.NotNil(t, cond)
	assert.Equal(t, corev1.ConditionFalse, cond.Status)
	assert.Equal(t, v1alpha2.TokenizerAssetsPendingReason, cond.Reason)
}

// The model servers get their first NetworkPolicy here, so every protocol they
// served before must still be listed or it silently stops working.
func TestModelServerPolicyPreservesAllProtocols(t *testing.T) {
	svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"}}
	r := &LLMISVCReconciler{}

	policy := r.expectedPreciseModelServerNetworkPolicy(svc)
	require.Len(t, policy.Spec.Ingress, 2)

	seen := map[corev1.Protocol]int{}
	for _, port := range policy.Spec.Ingress[0].Ports {
		require.NotNil(t, port.Protocol)
		seen[*port.Protocol]++
	}
	for _, protocol := range []corev1.Protocol{corev1.ProtocolTCP, corev1.ProtocolUDP, corev1.ProtocolSCTP} {
		assert.Equal(t, 2, seen[protocol], "%s must keep the ranges on both sides of the KV-event port", protocol)
	}
}

// A pool preset that does not declare the injection contract keeps its argv:
// the flags only work if the command forwards "$@", which an older or custom
// preset need not do. Mirrors supportsComponentTracing's handshake.
func TestPoolFlagsNeedDeclaredCapability(t *testing.T) {
	newSpec := func(env []corev1.EnvVar) v1alpha2.LLMInferenceServiceSpec {
		return v1alpha2.LLMInferenceServiceSpec{
			Model: v1alpha2.LLMModelSpec{Name: ptr.To("org/model")},
			Template: &corev1.PodSpec{Containers: []corev1.Container{{
				Name: "main",
				Args: []string{"--trust-remote-code", "--tokenizer-mode=auto"},
			}}},
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
				Tokenizer: &v1alpha2.TokenizerSpec{Template: &corev1.PodSpec{
					Containers: []corev1.Container{{Name: tokenizerDeploymentContainerName, Env: env}},
				}},
			}},
		}
	}

	undeclared := newSpec(nil)
	applyPreciseMatchingParameters(&undeclared, "org/model")
	pool := undeclared.Router.Scheduler.Tokenizer.Template.Containers[0]
	assert.Empty(t, pool.Args, "a preset that does not declare the contract must keep its argv")
	assert.Contains(t, envToMap(pool.Env), pythonHashSeedEnvVar, "the seed is env, not argv, so it still applies")

	declared := newSpec([]corev1.EnvVar{{Name: preciseConfigVersionEnvVar, Value: "1"}})
	applyPreciseMatchingParameters(&declared, "org/model")
	pool = declared.Router.Scheduler.Tokenizer.Template.Containers[0]
	assert.Contains(t, pool.Args, "--trust-remote-code")
	assert.Contains(t, pool.Args, "--served-model-name")
}
