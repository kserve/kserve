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

package v1alpha1

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
	metafuzzer "k8s.io/apimachinery/pkg/apis/meta/fuzzer"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/json"
	"knative.dev/pkg/apis"
	"sigs.k8s.io/controller-runtime/pkg/conversion"
	igwv1 "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	"sigs.k8s.io/randfill"

	pool "github.com/kserve/kserve/pkg/apis/gie/v1alpha2pool"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func TestLLMConversionRoundTrip(t *testing.T) {
	t.Run("LLMInferenceService", func(t *testing.T) {
		checkLLMConversions(t, func() (conversion.Convertible, conversion.Hub) {
			return &LLMInferenceService{}, &v1alpha2.LLMInferenceService{}
		})
	})
	t.Run("LLMInferenceServiceConfig", func(t *testing.T) {
		checkLLMConversions(t, func() (conversion.Convertible, conversion.Hub) {
			return &LLMInferenceServiceConfig{}, &v1alpha2.LLMInferenceServiceConfig{}
		})
	})
}

func checkLLMConversions(t *testing.T, objects func() (conversion.Convertible, conversion.Hub)) {
	t.Helper()
	t.Run("metadata only", func(t *testing.T) {
		spoke, hub := objects()
		restored, decoded := objects()
		require.NoError(t, json.Unmarshal([]byte(`{"metadata":{"labels":{"a":"b"},"annotations":{"c":"d"}}}`), spoke))
		want := conversionFields(t, spoke)
		require.NoError(t, spoke.ConvertTo(hub))
		require.NoError(t, json.Unmarshal(conversionJSON(t, hub), decoded))
		require.NoError(t, restored.ConvertFrom(decoded))
		checkConversion(t, want, conversionFields(t, restored))
	})

	// Snapshot the wire representation before conversion can mutate shared maps.
	// Decode into a fresh object between conversions, as the webhook does.
	for seed := range int64(100) {
		if t.Failed() {
			return // One failing seed per direction is enough to reproduce the loss.
		}
		t.Run(fmt.Sprintf("v1alpha1/%d", seed), func(t *testing.T) {
			src, hub := objects()
			restored, decoded := objects()
			conversionFiller(seed).Fill(src)
			want := conversionFields(t, src)

			require.NoError(t, src.ConvertTo(hub))
			require.NoError(t, json.Unmarshal(conversionJSON(t, hub), decoded))
			require.NoError(t, restored.ConvertFrom(decoded))
			checkConversion(t, want, conversionFields(t, restored))
		})
		t.Run(fmt.Sprintf("v1alpha2/%d", seed), func(t *testing.T) {
			spoke, src := objects()
			decoded, restored := objects()
			conversionFiller(seed).Fill(src)
			want := conversionFields(t, src)

			require.NoError(t, spoke.ConvertFrom(src))
			data := conversionJSON(t, spoke)
			require.NoError(t, json.Unmarshal(data, decoded))
			require.NoError(t, decoded.ConvertTo(restored))
			checkConversion(t, want, conversionFields(t, restored))

			// A symmetric swap passes the round trip. Check the first conversion too.
			// The pool spec changes shape and is checked by the full round trip above.
			var mid map[string]any
			require.NoError(t, json.Unmarshal(data, &mid))
			for _, obj := range []map[string]any{want, mid} {
				unstructured.RemoveNestedField(obj, "spec", "router", "scheduler", "pool", "spec")
				unstructured.RemoveNestedField(obj, "metadata", "annotations", InferencePoolTargetPortsAnnotationKey)
				unstructured.RemoveNestedField(obj, "metadata", "annotations", InferencePoolAppProtocolAnnotationKey)
				if annotations, _, _ := unstructured.NestedMap(obj, "metadata", "annotations"); len(annotations) == 0 {
					unstructured.RemoveNestedField(obj, "metadata", "annotations")
				}
			}
			checkConversion(t, want, mid)
		})
	}
}

func conversionJSON(t *testing.T, obj runtime.Object) []byte {
	t.Helper()
	data, err := json.Marshal(obj)
	require.NoError(t, err)
	return data
}

func conversionFields(t *testing.T, obj runtime.Object) map[string]any {
	t.Helper()
	var fields map[string]any
	require.NoError(t, json.Unmarshal(conversionJSON(t, obj), &fields))
	return fields
}

func checkConversion(t *testing.T, want, got map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("conversion changed fields (-want +got):\n%s", cmp.Diff(want, got))
	}
}

func conversionFiller(seed int64) *randfill.Filler {
	// Depth 15 reaches the PVC reference path in the prefill workload.
	return randfill.NewWithSeed(seed).NilChance(0.3).NumElements(1, 2).MaxDepth(15).
		Funcs(metafuzzer.Funcs(serializer.CodecFactory{})...).
		Funcs(
			// Let randfill allocate the pointer before IntOrString.RandFill runs on it.
			func(v **intstr.IntOrString, c randfill.Continue) { c.FillNoCustom(v) },
			// The scheduler accepts either a ConfigMap reference or inline config.
			// The RawExtension filler always allocates Inline, even when Ref is set.
			func(cfg **SchedulerConfigSpec, c randfill.Continue) {
				c.FillNoCustom(cfg)
				if *cfg != nil && (*cfg).Ref != nil {
					(*cfg).Inline = nil
				}
			},
			func(cfg **v1alpha2.SchedulerConfigSpec, c randfill.Continue) {
				c.FillNoCustom(cfg)
				if *cfg != nil && (*cfg).Ref != nil {
					(*cfg).Inline = nil
				}
			},
			func(r *runtime.RawExtension, c randfill.Continue) {
				r.Raw = []byte(fmt.Sprintf(`{"v":%d}`, c.Int31()))
			},
			func(u *apis.URL, c randfill.Continue) {
				*u = apis.URL{Scheme: "https", Host: fmt.Sprintf("host-%d", c.Int31()), Path: "/model"}
			},
			// Criticality is stored in annotations for the base model and its immediate adapters.
			func(v *Criticality, c randfill.Continue) {
				*v = []Criticality{Standard, Critical, Sheddable}[c.Intn(3)]
			},
			func(l *LoRASpec, c randfill.Continue) {
				c.FillNoCustom(l)
				for i := range l.Adapters {
					if nested := l.Adapters[i].LoRA; nested != nil {
						for j := range nested.Adapters {
							nested.Adapters[j].Criticality = nil
						}
					}
				}
			},
			// The schema requires the selector, an empty one is sent as {}.
			func(p *pool.InferencePoolSpec, c randfill.Continue) {
				c.FillNoCustom(p)
				if p.Selector == nil {
					p.Selector = map[pool.LabelKey]pool.LabelValue{}
				}
			},
			// The schema requires a name and, for a Service, a port.
			func(ref *igwv1.EndpointPickerRef, c randfill.Continue) {
				c.FillNoCustom(ref)
				ref.Name = igwv1.ObjectName(fmt.Sprintf("picker-%d", c.Int31()))
				if ref.Kind == "" || ref.Kind == "Service" {
					ref.Port = &igwv1.Port{Number: igwv1.PortNumber(c.Int31n(65535) + 1)}
				}
			},
			// A pool has no extension, or one with the fields the conversion would otherwise default.
			func(ref *pool.Extension, c randfill.Continue) {
				if c.Bool() {
					return
				}
				c.FillNoCustom(ref)
				ref.Name = pool.ObjectName(fmt.Sprintf("picker-%d", c.Int31()))
				if ref.Kind == nil || *ref.Kind == "" {
					ref.Kind = new(pool.Kind("Service"))
				}
				if ref.FailureMode == nil || *ref.FailureMode == "" {
					ref.FailureMode = new(pool.FailClose)
				}
				if ref.PortNumber == nil || *ref.PortNumber == 0 {
					ref.PortNumber = new(pool.PortNumber(9002))
				}
			},
			// v1alpha1 embeds Knative's AddressStatus. Its addresses have no origin or models.
			func(s *v1alpha2.SourcedAddress, c randfill.Continue) {
				c.FillNoCustom(s)
				s.Models = nil
				s.Origin = nil
			},
		)
}
