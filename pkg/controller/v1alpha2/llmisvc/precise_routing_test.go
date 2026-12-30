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
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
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
			Args: []string{"--served-model-name=a"},
		}}},
		Prefill: &v1alpha2.WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{
			Name: "main",
			Args: []string{"--served-model-name=b"},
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

	model, err := policyReconciler(t).expectedPreciseModelServerNetworkPolicy(t.Context(), svc)
	require.NoError(t, err)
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
				Name: "main", Args: []string{"--served-model-name=a"},
			}}},
			Prefill: &v1alpha2.WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{
				Name: "main", Args: []string{"--served-model-name=b"},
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

	policy, err := policyReconciler(t).expectedPreciseModelServerNetworkPolicy(t.Context(), svc)
	require.NoError(t, err)
	require.Len(t, policy.Spec.Ingress, 2)

	seen := map[corev1.Protocol]int{}
	for _, port := range policy.Spec.Ingress[0].Ports {
		require.NotNil(t, port.Protocol)
		seen[*port.Protocol]++
	}
	// ZMQ is TCP-only: TCP keeps the ranges either side of the KV-event port,
	// UDP and SCTP keep their whole range.
	assert.Equal(t, 2, seen[corev1.ProtocolTCP])
	assert.Equal(t, 1, seen[corev1.ProtocolUDP])
	assert.Equal(t, 1, seen[corev1.ProtocolSCTP])
}

// vLLM offsets each engine's KV-event port by its global data-parallel rank
// (vllm/distributed/kv_events.py offset_endpoint_port at v0.31.0), and the EPP
// dials the same offsets (llm-d-router SubscriberEndpoints at v1.1.0). Neither
// can be imported here: recheck both when bumping either pin.
func TestKVEventPortsFollowDataParallelRank(t *testing.T) {
	spec := v1alpha2.LLMInferenceServiceSpec{
		WorkloadSpec: v1alpha2.WorkloadSpec{
			Parallelism: &v1alpha2.ParallelismSpec{Data: ptr.To[int32](4), DataLocal: ptr.To[int32](2)},
			Template:    &corev1.PodSpec{Containers: []corev1.Container{{Name: mainContainerName}}},
		},
		Prefill: &v1alpha2.WorkloadSpec{
			Parallelism: &v1alpha2.ParallelismSpec{Data: ptr.To[int32](2)},
			Template: &corev1.PodSpec{Containers: []corev1.Container{{
				Name: mainContainerName,
				Args: []string{"--kv-events-config", `{"endpoint":"tcp://*:6000"}`},
			}}},
		},
	}

	// Global Data, not DataLocal: the pod hosting ranks 2-3 binds 5559-5560.
	assert.Equal(t, []kvEventsPortRange{{first: 5557, last: 5560}, {first: 6000, last: 6001}}, kvEventsPortRanges(spec))
}

func TestModelServerPolicyCoversDataParallelRanks(t *testing.T) {
	svc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{WorkloadSpec: v1alpha2.WorkloadSpec{
			Parallelism: &v1alpha2.ParallelismSpec{Data: ptr.To[int32](4)},
		}},
	}

	policy, err := policyReconciler(t).expectedPreciseModelServerNetworkPolicy(t.Context(), svc)
	require.NoError(t, err)
	require.Len(t, policy.Spec.Ingress, 2)

	epp := policy.Spec.Ingress[1].Ports
	require.Len(t, epp, 1)
	assert.Equal(t, int32(5557), epp[0].Port.IntVal)
	assert.Equal(t, ptr.To[int32](5560), epp[0].EndPort)

	for _, port := range policy.Spec.Ingress[0].Ports {
		if *port.Protocol != corev1.ProtocolTCP {
			continue
		}
		last := port.Port.IntVal
		if port.EndPort != nil {
			last = *port.EndPort
		}
		assert.False(t, port.Port.IntVal <= 5560 && last >= 5557,
			"any-source TCP range %d-%d overlaps the KV-event ports", port.Port.IntVal, last)
	}
}

// A namespace default-deny already isolates the model servers. Opening every
// other port to any source would then widen access past the user's policy, so
// only the EPP rule is kept.
func TestModelServerPolicyYieldsToExistingIsolation(t *testing.T) {
	svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns", UID: "uid"}}
	ingress := []netv1.PolicyType{netv1.PolicyTypeIngress}
	foreign := func(name string, selector metav1.LabelSelector, types []netv1.PolicyType) *netv1.NetworkPolicy {
		return &netv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
			Spec:       netv1.NetworkPolicySpec{PodSelector: selector, PolicyTypes: types},
		}
	}
	own := (&LLMISVCReconciler{}).preciseModelServerNetworkPolicyMeta(svc)
	own.Spec = netv1.NetworkPolicySpec{PolicyTypes: ingress}

	tests := []struct {
		name     string
		existing []client.Object
		rules    int
	}{
		{name: "no other policy", rules: 2},
		{name: "namespace default-deny", existing: []client.Object{foreign("deny-all", metav1.LabelSelector{}, ingress)}, rules: 1},
		{name: "unset policyTypes means ingress", existing: []client.Object{foreign("deny-all", metav1.LabelSelector{}, nil)}, rules: 1},
		{name: "egress-only policy", existing: []client.Object{foreign("egress", metav1.LabelSelector{}, []netv1.PolicyType{netv1.PolicyTypeEgress})}, rules: 2},
		{name: "policy for other pods", existing: []client.Object{foreign("other", metav1.LabelSelector{MatchLabels: map[string]string{"app": "other"}}, ingress)}, rules: 2},
		// Our own policy must not count, or creating it would remove rule 1 on
		// the next reconcile and restoring it on the one after.
		{name: "only our own policy", existing: []client.Object{own}, rules: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy, err := policyReconciler(t, tt.existing...).expectedPreciseModelServerNetworkPolicy(t.Context(), svc)
			require.NoError(t, err)
			require.Len(t, policy.Spec.Ingress, tt.rules)
			assert.NotEmpty(t, policy.Spec.Ingress[len(policy.Spec.Ingress)-1].From, "the EPP rule is always kept")
		})
	}
}

// DeepDerivative treats a shorter expected slice as equal, which would leave a
// dropped any-source rule in place forever.
func TestModelServerPolicyCanShrink(t *testing.T) {
	svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"}}
	open, err := policyReconciler(t).expectedPreciseModelServerNetworkPolicy(t.Context(), svc)
	require.NoError(t, err)

	isolated := open.DeepCopy()
	isolated.Spec.Ingress = isolated.Spec.Ingress[1:]

	assert.False(t, semanticNetworkPolicyIsEqual(isolated, open))
}

// Engines, EPP and policy must agree on the KV-event port. A user override on
// the engines moves all three.
func TestKVEventsPortsAgree(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		port int32
	}{
		{name: "injected", port: kvEventsSocketPort},
		{name: "user override", args: []string{"--kv-events-config", `{"endpoint":"tcp://*:6000"}`}, port: 6000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &v1alpha2.LLMInferenceServiceConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
				Spec: v1alpha2.LLMInferenceServiceSpec{
					Model: v1alpha2.LLMModelSpec{Name: ptr.To("org/model")},
					WorkloadSpec: v1alpha2.WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{
						Name: mainContainerName, Args: tt.args,
					}}}},
					Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
						TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
						Config: &v1alpha2.SchedulerConfigSpec{Inline: &runtime.RawExtension{Raw: []byte(
							"apiVersion: llm-d.ai/v1\nkind: EndpointPickerConfig\nplugins:\n- type: approx-prefix-cache-producer\n")}},
					}},
				},
			}
			applyPreciseMatchingParameters(&cfg.Spec, "org/model")
			require.NoError(t, applyGeneratedPreciseSchedulerConfig(cfg, true))

			engine, ok := v1alpha2.KVEventsPort(utils.GetContainerWithName(cfg.Spec.Template, mainContainerName))
			require.True(t, ok)
			assert.Equal(t, tt.port, engine)

			socketPort, ok := eppKVEventsSocketPort(cfg.Spec)
			require.True(t, ok)
			assert.Equal(t, tt.port, socketPort)

			svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"}, Spec: cfg.Spec}
			policy, err := policyReconciler(t).expectedPreciseModelServerNetworkPolicy(t.Context(), svc)
			require.NoError(t, err)
			assert.Equal(t, tt.port, policy.Spec.Ingress[1].Ports[0].Port.IntVal)
		})
	}
}

// A user-supplied EndpointPickerConfig is never rewritten, so a socketPort that
// disagrees with the engines would leave the index silently empty.
func TestEPPSocketPortMismatchReported(t *testing.T) {
	svc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			WorkloadSpec: v1alpha2.WorkloadSpec{Template: &corev1.PodSpec{Containers: []corev1.Container{{Name: mainContainerName}}}},
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
				TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
				Config: &v1alpha2.SchedulerConfigSpec{Inline: &runtime.RawExtension{Raw: []byte(`
apiVersion: llm-d.ai/v1
kind: EndpointPickerConfig
plugins:
- type: precise-prefix-cache-producer
  parameters:
    kvEventsConfig:
      podDiscoveryConfig:
        socketPort: 7000
`)}},
			}},
		},
	}
	r := &LLMISVCReconciler{EventRecorder: record.NewFakeRecorder(10)}

	r.updatePreciseRoutingStatus(svc)

	cond := svc.Status.GetCondition(v1alpha2.PreciseRoutingParametersValid)
	require.NotNil(t, cond)
	assert.Equal(t, corev1.ConditionFalse, cond.Status)
	assert.Contains(t, cond.Message, "7000")
}

func policyReconciler(t *testing.T, objects ...client.Object) *LLMISVCReconciler {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, netv1.AddToScheme(scheme))
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	return &LLMISVCReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()}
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

// A tokenizer stanza without a template carries nothing to configure; it must
// not crash the reconciler.
func TestApplyPreciseMatchingParametersToleratesTemplatelessTokenizer(t *testing.T) {
	spec := v1alpha2.LLMInferenceServiceSpec{
		Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
			TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
			Tokenizer:     &v1alpha2.TokenizerSpec{},
		}},
	}

	assert.NotPanics(t, func() { applyPreciseMatchingParameters(&spec, "org/model") })
	assert.Nil(t, spec.Router.Scheduler.Tokenizer.Template)
}

// A default-deny added or removed after the service exists changes whether
// rule 1 belongs in the model-server policy, so it must trigger a reconcile.
func TestForeignNetworkPolicyEnqueuesPreciseServices(t *testing.T) {
	service := func(name, namespace string, precise bool) *v1alpha2.LLMInferenceService {
		svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
		if precise {
			svc.Spec.Router = &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{TokenizerPool: &v1alpha2.TokenizerPoolSpec{}}}
		}
		return svc
	}
	r := policyReconciler(t,
		service("precise", "ns", true),
		service("approximate", "ns", false),
		service("elsewhere", "other", true),
	)
	denyAll := &netv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "deny-all", Namespace: "ns"}}

	requests := r.enqueueOnNetworkPolicyChange(t.Context(), denyAll)

	require.Len(t, requests, 1)
	assert.Equal(t, "precise", requests[0].Name)
	assert.Equal(t, "ns", requests[0].Namespace)
}

// The pool renders prompts for every engine preset. A one-sided bump makes
// every default precise deployment report ParameterMismatch, and a release
// that tokenizes differently silently empties the index.
func TestTokenizerPoolPresetMatchesEngineRelease(t *testing.T) {
	presets, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "config", "llmisvcconfig", "config-llm-*.yaml"))
	require.NoError(t, err)
	engineImage := regexp.MustCompile(`image:\s*(\S*vllm/vllm-openai(?:-cpu)?:\S+)`)

	releaseOf := func(path string) map[string]string {
		raw, err := os.ReadFile(filepath.Clean(path))
		require.NoError(t, err)
		releases := map[string]string{}
		for _, match := range engineImage.FindAllStringSubmatch(string(raw), -1) {
			release, ok := v1alpha2.VLLMRelease(match[1])
			require.True(t, ok, "cannot read the vLLM release of %s in %s", match[1], path)
			releases[release] = match[1]
		}
		return releases
	}

	pool := releaseOf(filepath.Join("..", "..", "..", "..", "config", "llmisvcconfig", "config-llm-tokenizer.yaml"))
	require.Len(t, pool, 1)
	var poolRelease string
	for release := range pool {
		poolRelease = release
	}

	for _, preset := range presets {
		if strings.HasSuffix(preset, "config-llm-tokenizer.yaml") {
			continue
		}
		for release, image := range releaseOf(preset) {
			assert.Equal(t, poolRelease, release, "%s ships %s but the tokenizer pool preset ships vLLM %s", filepath.Base(preset), image, poolRelease)
		}
	}
}

// Assets are ready only once a download has finished: pods existing, or a
// download in progress, proves nothing about whether the assets can be fetched.
func TestTokenizerAssetsReadyNeedsAFinishedDownload(t *testing.T) {
	modelURI, err := apis.ParseURL("hf://org/model")
	require.NoError(t, err)
	svc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"},
		Spec: v1alpha2.LLMInferenceServiceSpec{
			Model:  v1alpha2.LLMModelSpec{URI: *modelURI},
			Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{TokenizerPool: &v1alpha2.TokenizerPoolSpec{}}},
		},
	}
	pod := func(name string, state corev1.ContainerState) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: TokenizerLabels(svc)},
			Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{
				{Name: constants.StorageInitializerContainerName, State: state},
			}},
		}
	}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	finished := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}

	tests := []struct {
		name   string
		pods   []client.Object
		status corev1.ConditionStatus
		reason string
	}{
		{name: "downloads in progress", pods: []client.Object{pod("a", running), pod("b", running)}, status: corev1.ConditionFalse, reason: v1alpha2.TokenizerAssetsPendingReason},
		{name: "one download finished", pods: []client.Object{pod("a", finished), pod("b", running)}, status: corev1.ConditionTrue},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := svc.DeepCopy()
			policyReconciler(t, tt.pods...).updateTokenizerAssetsStatus(t.Context(), svc)

			cond := svc.Status.GetCondition(v1alpha2.TokenizerAssetsReady)
			require.NotNil(t, cond)
			assert.Equal(t, tt.status, cond.Status)
			assert.Equal(t, tt.reason, cond.Reason)
		})
	}
}

// NetworkPolicies are additive: another policy that admits the KV-event port
// from beyond the EPP cannot be revoked, and KV events carry token IDs, so it
// is reported instead.
func TestKVEventsExposingPolicies(t *testing.T) {
	svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns", UID: "uid"}}
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(protocol *corev1.Protocol, first, last int32) netv1.NetworkPolicyPort {
		p := netv1.NetworkPolicyPort{Protocol: protocol, Port: portPtr(first)}
		if last > first {
			p.EndPort = endPortPtr(last)
		}
		return p
	}
	policy := func(selector metav1.LabelSelector, rules ...netv1.NetworkPolicyIngressRule) *netv1.NetworkPolicy {
		return &netv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "foreign", Namespace: "ns"},
			Spec:       netv1.NetworkPolicySpec{PodSelector: selector, Ingress: rules},
		}
	}
	all := metav1.LabelSelector{}
	epp := netv1.NetworkPolicyPeer{PodSelector: &metav1.LabelSelector{MatchLabels: SchedulerLabels(svc)}}
	anyNamespace := netv1.NetworkPolicyPeer{NamespaceSelector: &metav1.LabelSelector{}}
	cidr := netv1.NetworkPolicyPeer{IPBlock: &netv1.IPBlock{CIDR: "10.0.0.0/8"}}
	own := (&LLMISVCReconciler{}).preciseModelServerNetworkPolicyMeta(svc)
	own.Spec.Ingress = []netv1.NetworkPolicyIngressRule{{}}

	tests := []struct {
		name     string
		existing []client.Object
		exposed  bool
	}{
		{name: "no other policy"},
		{name: "default-deny", existing: []client.Object{policy(all)}},
		{name: "allow-all rule", existing: []client.Object{policy(all, netv1.NetworkPolicyIngressRule{})}, exposed: true},
		{name: "any namespace, every port", existing: []client.Object{policy(all, netv1.NetworkPolicyIngressRule{From: []netv1.NetworkPolicyPeer{anyNamespace}})}, exposed: true},
		{name: "CIDR over a range spanning the port", existing: []client.Object{policy(all, netv1.NetworkPolicyIngressRule{
			From: []netv1.NetworkPolicyPeer{cidr}, Ports: []netv1.NetworkPolicyPort{port(&tcp, 5000, 6000)},
		})}, exposed: true},
		{name: "unset protocol means TCP", existing: []client.Object{policy(all, netv1.NetworkPolicyIngressRule{
			Ports: []netv1.NetworkPolicyPort{port(nil, 5557, 5557)},
		})}, exposed: true},
		{name: "other port only", existing: []client.Object{policy(all, netv1.NetworkPolicyIngressRule{
			From: []netv1.NetworkPolicyPeer{anyNamespace}, Ports: []netv1.NetworkPolicyPort{port(&tcp, 8000, 8000)},
		})}},
		{name: "UDP only", existing: []client.Object{policy(all, netv1.NetworkPolicyIngressRule{
			Ports: []netv1.NetworkPolicyPort{port(&udp, 5557, 5557)},
		})}},
		{name: "EPP only", existing: []client.Object{policy(all, netv1.NetworkPolicyIngressRule{
			From: []netv1.NetworkPolicyPeer{epp}, Ports: []netv1.NetworkPolicyPort{port(&tcp, 5557, 5557)},
		})}},
		{name: "policy for other pods", existing: []client.Object{policy(metav1.LabelSelector{MatchLabels: map[string]string{"app": "other"}}, netv1.NetworkPolicyIngressRule{})}},
		{name: "only our own policy", existing: []client.Object{own}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exposing, err := policyReconciler(t, tt.existing...).kvEventsExposingPolicies(t.Context(), svc)

			require.NoError(t, err)
			if tt.exposed {
				assert.Equal(t, []string{"foreign"}, exposing)
				return
			}
			assert.Empty(t, exposing)
		})
	}
}

func TestKVEventsPortExposureCondition(t *testing.T) {
	svc := &v1alpha2.LLMInferenceService{
		ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns", UID: "uid"},
		Spec: v1alpha2.LLMInferenceServiceSpec{Router: &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{
			TokenizerPool: &v1alpha2.TokenizerPoolSpec{},
		}}},
	}
	allowAll := &netv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "allow-all", Namespace: "ns"},
		Spec:       netv1.NetworkPolicySpec{Ingress: []netv1.NetworkPolicyIngressRule{{}}},
	}

	r := policyReconciler(t, svc, allowAll)
	r.EventRecorder = record.NewFakeRecorder(10)
	require.NoError(t, r.updateKVEventsIsolation(t.Context(), svc))

	cond := svc.Status.GetCondition(v1alpha2.KVEventsPortIsolated)
	require.NotNil(t, cond)
	assert.Equal(t, corev1.ConditionFalse, cond.Status)
	assert.Equal(t, v1alpha2.KVEventsPortExposedReason, cond.Reason)
	assert.Contains(t, cond.Message, "allow-all")
	assert.Empty(t, GetFailConditions(svc), "an exposed port is not an outage")

	require.NoError(t, r.Delete(t.Context(), allowAll))
	require.NoError(t, r.updateKVEventsIsolation(t.Context(), svc))
	assert.True(t, svc.Status.GetCondition(v1alpha2.KVEventsPortIsolated).IsTrue())

	svc.Spec.Router.Scheduler.TokenizerPool = nil
	r.updatePreciseRoutingStatus(svc)
	assert.Nil(t, svc.Status.GetCondition(v1alpha2.KVEventsPortIsolated))
}

// Precise routing supports one EPP replica. Admission only sees
// scheduler.replicas; an HPA or kubectl scale on the Deployment is caught here.
func TestWarnPreciseEPPReplicas(t *testing.T) {
	tests := []struct {
		name     string
		precise  bool
		replicas *int32
		warn     bool
	}{
		{name: "one replica", precise: true, replicas: ptr.To[int32](1)},
		{name: "replicas unset", precise: true},
		{name: "scaled out", precise: true, replicas: ptr.To[int32](2), warn: true},
		{name: "approximate routing", replicas: ptr.To[int32](2)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "ns"}}
			svc.Spec.Router = &v1alpha2.RouterSpec{Scheduler: &v1alpha2.SchedulerSpec{}}
			if tt.precise {
				svc.Spec.Router.Scheduler.TokenizerPool = &v1alpha2.TokenizerPoolSpec{}
			}
			scheduler := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: tt.replicas}}
			recorder := record.NewFakeRecorder(1)
			r := &LLMISVCReconciler{EventRecorder: recorder}

			r.warnPreciseEPPReplicas(svc, scheduler)

			if !tt.warn {
				assert.Empty(t, recorder.Events)
				return
			}
			require.Len(t, recorder.Events, 1)
			event := <-recorder.Events
			assert.Contains(t, event, "Warning PreciseMultipleEPPReplicas")
			assert.Contains(t, event, "2")
		})
	}
}
