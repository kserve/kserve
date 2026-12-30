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
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/tracing"
)

func TestInjectSchedulerTracing_NilSpec(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{Name: "main"}
	mutated := injectSchedulerTracing(nil, "ns", "my-svc", container)
	g.Expect(mutated).To(BeFalse())
	g.Expect(container.Args).To(BeEmpty())
	g.Expect(container.Env).To(BeEmpty())
}

func TestInjectSchedulerTracing_EmptySpec(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{Name: "main"}
	mutated := injectSchedulerTracing(&v1alpha2.TracingSpec{}, "test-ns", "my-svc", container)
	g.Expect(mutated).To(BeTrue())

	g.Expect(container.Args).To(ContainElement("--tracing=true"))

	envMap := envToMap(container.Env)
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_SERVICE_NAME", defaultSchedulerServiceName))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_EXPORTER_OTLP_ENDPOINT", ""))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_EXPORTER", ""))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_SAMPLER", ""))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_SAMPLER_ARG", ""))
	g.Expect(envMap).NotTo(HaveKey(tracing.EnvOtelTracesCertificate))
	g.Expect(envMap).To(HaveKey("OTEL_RESOURCE_ATTRIBUTES"))
	g.Expect(envMap["OTEL_RESOURCE_ATTRIBUTES"]).To(ContainSubstring("k8s.namespace.name=test-ns"))
	g.Expect(envMap["OTEL_RESOURCE_ATTRIBUTES"]).To(ContainSubstring("llmisvc.name=my-svc"))
}

func TestInjectSchedulerTracing_CustomFields(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{Name: "main"}
	spec := &v1alpha2.TracingSpec{
		ExporterEndpoint:    ptr.To("https://collector:4317"),
		ExporterCertificate: tracingCertificateTestReference(),
		Sampler:             ptr.To("parentbased_traceidratio"),
		SamplerArg:          ptr.To("0.1"),
		Exporter:            ptr.To("otlp"),
	}
	injectSchedulerTracing(spec, "prod-ns", "llm-prod", container)

	envMap := envToMap(container.Env)
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_SERVICE_NAME", defaultSchedulerServiceName))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_EXPORTER_OTLP_ENDPOINT", "https://collector:4317"))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_SAMPLER", "parentbased_traceidratio"))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_SAMPLER_ARG", "0.1"))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_EXPORTER", "otlp"))
	g.Expect(envMap).To(HaveKeyWithValue(tracing.EnvOtelTracesCertificate, tracingCertificateFilePath))
	g.Expect(envMap).NotTo(HaveKey("OTEL_EXPORTER_OTLP_CERTIFICATE"))
}

func TestInjectSchedulerTracing_DoesNotDuplicateTracingArg(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{
		Name: "main",
		Args: []string{"--tracing=true"},
	}
	injectSchedulerTracing(&v1alpha2.TracingSpec{}, "ns", "svc", container)

	count := 0
	for _, a := range container.Args {
		if a == "--tracing=true" {
			count++
		}
	}
	g.Expect(count).To(Equal(1))
}

func TestInjectSchedulerTracing_PreservesExistingEnv(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{
		Name: "main",
		Env: []corev1.EnvVar{
			{Name: "OTEL_SERVICE_NAME", Value: "user-override"},
		},
	}
	injectSchedulerTracing(&v1alpha2.TracingSpec{}, "ns", "svc", container)

	envMap := envToMap(container.Env)
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_SERVICE_NAME", "user-override"))
}

func TestInjectSchedulerTracing_CommandOverrideCompatibility(t *testing.T) {
	for _, version := range []string{"", "1", "2"} {
		t.Run("version="+version, func(t *testing.T) {
			g := NewGomegaWithT(t)
			command := []string{"epp", "--tracing=false"}
			container := &corev1.Container{Name: "main", Command: command}
			if version != "" {
				container.Env = []corev1.EnvVar{{Name: "KSERVE_TRACING_CONFIG_VERSION", Value: version}}
			}
			injectSchedulerTracing(&v1alpha2.TracingSpec{}, "ns", "svc", container)
			// Legacy controllers appended this flag even when Command supplied it.
			want := []string{"--tracing=true"}
			if version == "1" {
				want = nil
			}
			g.Expect(container.Args).To(Equal(want))
			g.Expect(container.Command).To(Equal(command))
		})
	}
}

func TestInjectServerTracing_NilSpec(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{Name: "main"}
	mutated := injectServerTracing(nil, "ns", "svc", "-decode", container)
	g.Expect(mutated).To(BeFalse())
	g.Expect(container.Args).To(BeEmpty())
	g.Expect(container.Env).To(BeEmpty())
}

func TestInjectServerTracing_EmptySpec_NoEndpoint_Skips(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{Name: "main"}
	mutated := injectServerTracing(&v1alpha2.TracingSpec{}, "test-ns", "my-llm", "-decode", container)
	g.Expect(mutated).To(BeFalse())
	g.Expect(container.Args).To(BeEmpty())
	g.Expect(container.Env).To(BeEmpty())
}

func TestInjectServerTracing_WithEndpoint_Decode(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{Name: "main"}
	mutated := injectServerTracing(&v1alpha2.TracingSpec{
		ExporterEndpoint: ptr.To("http://collector:4317"),
	}, "test-ns", "my-llm", "-decode", container)
	g.Expect(mutated).To(BeTrue())

	g.Expect(container.Args).To(ContainElements("--otlp-traces-endpoint", "http://collector:4317"))
	g.Expect(container.Args).To(ContainElements("--collect-detailed-traces", "all"))

	envMap := envToMap(container.Env)
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_SERVICE_NAME", defaultServerServiceName+"-decode"))
	g.Expect(envMap).To(HaveKey("OTEL_RESOURCE_ATTRIBUTES"))
	g.Expect(envMap["OTEL_RESOURCE_ATTRIBUTES"]).To(ContainSubstring("llmisvc.name=my-llm"))
}

func TestInjectServerTracing_WithEndpoint_Prefill(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{Name: "main"}
	injectServerTracing(&v1alpha2.TracingSpec{
		ExporterEndpoint: ptr.To("http://collector:4317"),
	}, "test-ns", "my-llm", "-prefill", container)

	envMap := envToMap(container.Env)
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_SERVICE_NAME", defaultServerServiceName+"-prefill"))
}

func TestInjectServerTracing_RustFrontendSkipsCLIArgs(t *testing.T) {
	spec := &v1alpha2.TracingSpec{ExporterEndpoint: ptr.To("http://collector:4317")}

	rustEnv := func(value string) []corev1.EnvVar {
		return []corev1.EnvVar{{Name: vllmRustFrontendEnv, Value: value}}
	}

	t.Run("Rust frontend forced on: no CLI args, OTEL env vars kept", func(t *testing.T) {
		g := NewGomegaWithT(t)
		container := &corev1.Container{Name: "main", Env: rustEnv("1")}
		mutated := injectServerTracing(spec, "test-ns", "my-llm", "-decode", container)
		g.Expect(mutated).To(BeTrue())

		g.Expect(container.Args).ToNot(ContainElement("--otlp-traces-endpoint"))
		g.Expect(container.Args).ToNot(ContainElement("--collect-detailed-traces"))
		envMap := envToMap(container.Env)
		g.Expect(envMap).To(HaveKeyWithValue("OTEL_SERVICE_NAME", defaultServerServiceName+"-decode"))
		g.Expect(rustFrontendSelected(container)).To(BeTrue())
	})

	t.Run("any non-zero integer forces the Rust frontend", func(t *testing.T) {
		g := NewGomegaWithT(t)
		container := &corev1.Container{Name: "main", Env: rustEnv("2")}
		g.Expect(injectServerTracing(spec, "test-ns", "my-llm", "-decode", container)).To(BeTrue())
		g.Expect(container.Args).ToNot(ContainElement("--otlp-traces-endpoint"))
		g.Expect(container.Args).ToNot(ContainElement("--collect-detailed-traces"))
	})

	t.Run("explicit 0 keeps the CLI args", func(t *testing.T) {
		g := NewGomegaWithT(t)
		container := &corev1.Container{Name: "main", Env: rustEnv("0")}
		g.Expect(injectServerTracing(spec, "test-ns", "my-llm", "-decode", container)).To(BeTrue())
		g.Expect(container.Args).To(ContainElements("--otlp-traces-endpoint", "http://collector:4317"))
		g.Expect(container.Args).To(ContainElements("--collect-detailed-traces", "all"))
	})

	t.Run("values vLLM rejects keep the CLI args", func(t *testing.T) {
		g := NewGomegaWithT(t)
		for _, value := range []string{"true", "auto"} {
			container := &corev1.Container{Name: "main", Env: rustEnv(value)}
			g.Expect(injectServerTracing(spec, "test-ns", "my-llm", "-decode", container)).To(BeTrue())
			g.Expect(container.Args).To(ContainElement("--collect-detailed-traces"),
				"VLLM_USE_RUST_FRONTEND=%q is not a Rust-frontend selection", value)
		}
	})
}

func TestRustFrontendTracingWarning(t *testing.T) {
	pod := func(rustFrontend string) *corev1.PodSpec {
		return &corev1.PodSpec{Containers: []corev1.Container{
			{Name: "main", Env: []corev1.EnvVar{{Name: vllmRustFrontendEnv, Value: rustFrontend}}},
		}}
	}
	tracing := &v1alpha2.TracingSpec{ExporterEndpoint: ptr.To("http://collector:4317")}

	tests := map[string]struct {
		spec v1alpha2.LLMInferenceServiceSpec
		want string // roles named in the warning, empty for no warning
	}{
		"main workload":   {want: "template", spec: v1alpha2.LLMInferenceServiceSpec{Tracing: tracing, WorkloadSpec: v1alpha2.WorkloadSpec{Template: pod("1")}}},
		"worker only":     {want: "worker", spec: v1alpha2.LLMInferenceServiceSpec{Tracing: tracing, WorkloadSpec: v1alpha2.WorkloadSpec{Template: pod("0"), Worker: pod("1")}}},
		"several roles":   {want: "prefill template, prefill worker, template", spec: v1alpha2.LLMInferenceServiceSpec{Tracing: tracing, WorkloadSpec: v1alpha2.WorkloadSpec{Template: pod("1")}, Prefill: &v1alpha2.WorkloadSpec{Template: pod("1"), Worker: pod("1")}}},
		"Python frontend": {spec: v1alpha2.LLMInferenceServiceSpec{Tracing: tracing, WorkloadSpec: v1alpha2.WorkloadSpec{Template: pod("0")}}},
		"auto":            {spec: v1alpha2.LLMInferenceServiceSpec{Tracing: tracing, WorkloadSpec: v1alpha2.WorkloadSpec{Template: pod("auto")}}},
		"no tracing":      {spec: v1alpha2.LLMInferenceServiceSpec{WorkloadSpec: v1alpha2.WorkloadSpec{Template: pod("1")}}},
		"no endpoint":     {spec: v1alpha2.LLMInferenceServiceSpec{Tracing: &v1alpha2.TracingSpec{}, WorkloadSpec: v1alpha2.WorkloadSpec{Template: pod("1")}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			got := rustFrontendTracingWarning(tc.spec)
			if tc.want == "" {
				g.Expect(got).To(BeEmpty())
				return
			}
			g.Expect(got).To(HavePrefix("vLLM sends no traces from " + tc.want + ": "))
		})
	}
}

func TestInjectTokenizerTracing_RustFrontendEnvKeepsTracingArgs(t *testing.T) {
	g := NewGomegaWithT(t)
	spec := &v1alpha2.TracingSpec{ExporterEndpoint: ptr.To("http://collector:4317")}
	container := &corev1.Container{
		Name: "main",
		Env:  []corev1.EnvVar{{Name: vllmRustFrontendEnv, Value: "1"}},
	}

	g.Expect(injectTokenizerTracing(spec, "test-ns", "my-llm", container)).To(BeTrue())

	g.Expect(container.Args).To(ContainElements("--otlp-traces-endpoint", "http://collector:4317"))
	g.Expect(container.Args).ToNot(ContainElement("--collect-detailed-traces"))
	envMap := envToMap(container.Env)
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_SERVICE_NAME", defaultTokenizerServiceName))
}

func TestInjectServerTracing_CustomEndpoint(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{Name: "main"}
	spec := &v1alpha2.TracingSpec{
		ExporterEndpoint:    ptr.To("https://my-collector:4317"),
		ExporterCertificate: tracingCertificateTestReference(),
		Sampler:             ptr.To("always_on"),
		SamplerArg:          ptr.To("1.0"),
		Exporter:            ptr.To("otlp"),
	}
	injectServerTracing(spec, "prod", "llm-prod", "-decode", container)

	g.Expect(container.Args).To(ContainElements("--otlp-traces-endpoint", "https://my-collector:4317"))

	envMap := envToMap(container.Env)
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_EXPORTER_OTLP_ENDPOINT", "https://my-collector:4317"))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_SAMPLER", "always_on"))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_SAMPLER_ARG", "1.0"))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_EXPORTER", "otlp"))
	g.Expect(envMap).To(HaveKeyWithValue(tracing.EnvOtelTracesCertificate, tracingCertificateFilePath))
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_SERVICE_NAME", defaultServerServiceName+"-decode"))
}

func TestInjectServerTracing_DoesNotDuplicateArgs(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{
		Name: "main",
		Args: []string{"--otlp-traces-endpoint", "http://existing:4317", "--collect-detailed-traces", "model"},
	}
	injectServerTracing(&v1alpha2.TracingSpec{
		ExporterEndpoint: ptr.To("http://new:4317"),
	}, "ns", "svc", "-decode", container)

	count := 0
	for _, a := range container.Args {
		if a == "--otlp-traces-endpoint" {
			count++
		}
	}
	g.Expect(count).To(Equal(1))
	g.Expect(container.Args[1]).To(Equal("http://existing:4317"))
}

func TestInjectServerTracing_PreservesExistingEnv(t *testing.T) {
	g := NewGomegaWithT(t)
	container := &corev1.Container{
		Name: "main",
		Env: []corev1.EnvVar{
			{Name: "OTEL_TRACES_SAMPLER", Value: "user-sampler"},
			{Name: tracing.EnvOtelTracesCertificate, Value: "/custom/ca.crt"},
		},
	}
	injectServerTracing(&v1alpha2.TracingSpec{
		ExporterEndpoint:    ptr.To("https://collector:4317"),
		Sampler:             ptr.To("injected-sampler"),
		ExporterCertificate: tracingCertificateTestReference(),
	}, "ns", "svc", "-decode", container)

	envMap := envToMap(container.Env)
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_TRACES_SAMPLER", "user-sampler"))
	g.Expect(envMap).To(HaveKeyWithValue(tracing.EnvOtelTracesCertificate, "/custom/ca.crt"))
}

func TestInjectServerTracing_CertificateEnvironment(t *testing.T) {
	const genericCertificate = "OTEL_EXPORTER_OTLP_CERTIFICATE"
	secretCert := corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: "tracing-ca"}, Key: "path",
	}}
	for _, tt := range []struct {
		name        string
		certificate *corev1.ConfigMapKeySelector
		existing    []corev1.EnvVar
		wantGeneric *corev1.EnvVar
		wantTrace   *corev1.EnvVar
	}{
		{
			name: "configured certificate", certificate: tracingCertificateTestReference(),
			wantGeneric: &corev1.EnvVar{Name: genericCertificate, Value: tracingCertificateFilePath},
			wantTrace:   &corev1.EnvVar{Name: tracing.EnvOtelTracesCertificate, Value: tracingCertificateFilePath},
		},
		{
			name: "existing traces certificate", certificate: tracingCertificateTestReference(),
			existing:    []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, Value: "/custom/ca.crt"}},
			wantGeneric: &corev1.EnvVar{Name: genericCertificate, Value: "/custom/ca.crt"},
			wantTrace:   &corev1.EnvVar{Name: tracing.EnvOtelTracesCertificate, Value: "/custom/ca.crt"},
		},
		{
			name: "existing traces certificate from secret", certificate: tracingCertificateTestReference(),
			existing:    []corev1.EnvVar{{Name: tracing.EnvOtelTracesCertificate, ValueFrom: &secretCert}},
			wantGeneric: &corev1.EnvVar{Name: genericCertificate, ValueFrom: &secretCert},
			wantTrace:   &corev1.EnvVar{Name: tracing.EnvOtelTracesCertificate, ValueFrom: &secretCert},
		},
		{
			name: "existing generic certificate", certificate: tracingCertificateTestReference(),
			existing:    []corev1.EnvVar{{Name: genericCertificate, Value: "/user/ca.crt"}},
			wantGeneric: &corev1.EnvVar{Name: genericCertificate, Value: "/user/ca.crt"},
			wantTrace:   &corev1.EnvVar{Name: tracing.EnvOtelTracesCertificate, Value: tracingCertificateFilePath},
		},
		{
			name: "existing generic certificate from secret", certificate: tracingCertificateTestReference(),
			existing:    []corev1.EnvVar{{Name: genericCertificate, ValueFrom: &secretCert}},
			wantGeneric: &corev1.EnvVar{Name: genericCertificate, ValueFrom: &secretCert},
			wantTrace:   &corev1.EnvVar{Name: tracing.EnvOtelTracesCertificate, Value: tracingCertificateFilePath},
		},
		{name: "no certificate"},
		{name: "empty reference", certificate: &corev1.ConfigMapKeySelector{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			container := &corev1.Container{Name: "main", Env: tt.existing}
			spec := &v1alpha2.TracingSpec{ExporterEndpoint: ptr.To("https://collector:4317"), ExporterCertificate: tt.certificate}
			injectServerTracing(spec, "ns", "svc", "-decode", container)
			for _, want := range []*corev1.EnvVar{tt.wantGeneric, tt.wantTrace} {
				if want != nil {
					g.Expect(container.Env).To(ContainElement(*want))
				}
			}
			if tt.wantGeneric == nil {
				g.Expect(envToMap(container.Env)).NotTo(HaveKey(genericCertificate))
				g.Expect(envToMap(container.Env)).NotTo(HaveKey(tracing.EnvOtelTracesCertificate))
			}
			before := container.DeepCopy()
			injectServerTracing(spec, "ns", "svc", "-decode", container)
			g.Expect(container).To(Equal(before))
		})
	}
}

func TestInjectServerTracing_CommandOverrideCompatibility(t *testing.T) {
	for _, version := range []string{"", "1", "2"} {
		t.Run("version="+version, func(t *testing.T) {
			g := NewGomegaWithT(t)
			command := []string{"vllm", "serve", "model", "--otlp-traces-endpoint=http://custom:4317"}
			container := &corev1.Container{Name: "main", Command: command}
			if version != "" {
				container.Env = []corev1.EnvVar{{Name: "KSERVE_TRACING_CONFIG_VERSION", Value: version}}
			}
			injectServerTracing(&v1alpha2.TracingSpec{ExporterEndpoint: ptr.To("http://collector:4317")}, "ns", "svc", "-decode", container)
			want := []string{"--collect-detailed-traces", "all"}
			if version != "1" {
				want = append([]string{"--otlp-traces-endpoint", "http://collector:4317"}, want...)
			}
			g.Expect(container.Args).To(Equal(want))
			g.Expect(container.Command).To(Equal(command))
		})
	}
}

func TestInjectServerTracingIntoPodSpec_FindsMainContainer(t *testing.T) {
	g := NewGomegaWithT(t)
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{
			{Name: "sidecar"},
			{Name: "main"},
		},
	}
	mutated := injectServerTracingIntoPodSpec(&v1alpha2.TracingSpec{
		ExporterEndpoint: ptr.To("http://collector:4317"),
	}, "ns", "svc", "-decode", podSpec)
	g.Expect(mutated).To(BeTrue())

	g.Expect(podSpec.Containers[0].Env).To(BeEmpty())
	g.Expect(podSpec.Containers[1].Env).NotTo(BeEmpty())

	envMap := envToMap(podSpec.Containers[1].Env)
	g.Expect(envMap).To(HaveKeyWithValue("OTEL_SERVICE_NAME", defaultServerServiceName+"-decode"))
}

func TestInjectServerTracingIntoPodSpec_MountsCertificateInExporters(t *testing.T) {
	g := NewGomegaWithT(t)
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{Name: "main"}},
		InitContainers: []corev1.Container{{
			Name: constants.LLMISVCRoutingSidecarContainerName,
			Env:  []corev1.EnvVar{{Name: tracingConfigVersionEnvVar, Value: "1"}},
		}},
	}
	spec := &v1alpha2.TracingSpec{
		ExporterEndpoint:    ptr.To("https://collector:4317"),
		ExporterCertificate: tracingCertificateTestReference(),
	}

	g.Expect(injectServerTracingIntoPodSpec(spec, "ns", "svc", "-decode", podSpec)).To(BeTrue())
	g.Expect(podSpec.Volumes).To(ConsistOf(corev1.Volume{
		Name: tracingCertificateVolumeName,
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "otel-ca"},
			Items:                []corev1.KeyToPath{{Key: "ca.crt", Path: tracingCertificateFileName}},
		}},
	}))
	for _, container := range []*corev1.Container{&podSpec.Containers[0], &podSpec.InitContainers[0]} {
		g.Expect(container.VolumeMounts).To(ContainElement(corev1.VolumeMount{
			Name: tracingCertificateVolumeName, MountPath: tracingCertificateMountPath, ReadOnly: true,
		}))
		g.Expect(envToMap(container.Env)).To(HaveKeyWithValue(tracing.EnvOtelTracesCertificate, tracingCertificateFilePath))
	}
	before := podSpec.DeepCopy()
	injectServerTracingIntoPodSpec(spec, "ns", "svc", "-decode", podSpec)
	g.Expect(podSpec).To(Equal(before))
}

func TestInjectServerTracingIntoPodSpec_NoMainContainer(t *testing.T) {
	g := NewGomegaWithT(t)
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{
			{Name: "sidecar"},
		},
	}
	mutated := injectServerTracingIntoPodSpec(&v1alpha2.TracingSpec{}, "ns", "svc", "-decode", podSpec)
	g.Expect(mutated).To(BeFalse())
	g.Expect(podSpec.Containers[0].Env).To(BeEmpty())
}

func TestInjectServerTracingIntoPodSpec_RoutingSidecar(t *testing.T) {
	for _, tt := range []struct {
		name         string
		version      string
		command      []string
		args         []string
		expectedArgs []string
	}{
		{name: "legacy preset", command: []string{"/app/pd-sidecar", "--port=8000"}},
		{name: "unknown version", version: "2"},
		{name: "enabled", version: "1", command: []string{"/app/pd-sidecar", "--port=8000"}, expectedArgs: []string{"--tracing=true"}},
		{name: "command override", version: "1", command: []string{"/app/pd-sidecar", "--tracing=false"}},
		{name: "args override", version: "1", args: []string{"--tracing=false"}, expectedArgs: []string{"--tracing=false"}},
		{name: "split args override", version: "1", args: []string{"--tracing", "false"}, expectedArgs: []string{"--tracing", "false"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			sampler := corev1.EnvVar{Name: "OTEL_TRACES_SAMPLER", ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "tracing"}, Key: "sampler"},
			}}
			pod := &corev1.PodSpec{
				Containers: []corev1.Container{{Name: "main"}, {Name: "unrelated"}},
				InitContainers: []corev1.Container{{Name: "storage-initializer"}, {
					Name: constants.LLMISVCRoutingSidecarContainerName, Command: tt.command, Args: tt.args,
					Env: []corev1.EnvVar{sampler},
				}},
			}
			sidecar := &pod.InitContainers[1]
			if tt.version != "" {
				sidecar.Env = append(sidecar.Env, corev1.EnvVar{Name: "KSERVE_TRACING_CONFIG_VERSION", Value: tt.version})
			}
			original := sidecar.DeepCopy()
			spec := &v1alpha2.TracingSpec{
				ExporterEndpoint: ptr.To("http://collector:4317"), Sampler: ptr.To("always_on"),
			}
			g.Expect(injectServerTracingIntoPodSpec(spec, "ns", "svc", "-decode", pod)).To(BeTrue())
			g.Expect(sidecar.Command).To(Equal(tt.command))
			g.Expect(sidecar.Args).To(Equal(tt.expectedArgs))
			g.Expect(sidecar.Env).To(ContainElement(sampler))
			if tt.version == "1" {
				g.Expect(envToMap(sidecar.Env)).To(HaveKeyWithValue("OTEL_SERVICE_NAME", "routing-sidecar"))
				g.Expect(envToMap(sidecar.Env)).To(HaveKeyWithValue("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4317"))
			} else {
				g.Expect(sidecar).To(Equal(original), "old presets must not roll out on controller upgrade")
			}
			g.Expect(envToMap(pod.Containers[0].Env)).To(HaveKeyWithValue("OTEL_SERVICE_NAME", "inference-server-decode"))
			g.Expect(pod.InitContainers[0].Env).To(BeEmpty())
			g.Expect(pod.Containers[1].Env).To(BeEmpty())
			before := pod.DeepCopy()
			injectServerTracingIntoPodSpec(spec, "ns", "svc", "-decode", pod)
			g.Expect(pod).To(Equal(before))
		})
	}
}

func TestInjectServerTracingIntoPodSpec_RoutingSidecarDisabled(t *testing.T) {
	g := NewGomegaWithT(t)
	pod := &corev1.PodSpec{
		Containers: []corev1.Container{{Name: "main"}},
		InitContainers: []corev1.Container{{
			Name: constants.LLMISVCRoutingSidecarContainerName,
			Env:  []corev1.EnvVar{{Name: "KSERVE_TRACING_CONFIG_VERSION", Value: "1"}},
		}},
	}
	before := pod.DeepCopy()
	g.Expect(injectServerTracingIntoPodSpec(nil, "ns", "svc", "-decode", pod)).To(BeFalse())
	g.Expect(pod).To(Equal(before))
}

func TestOtelResourceAttributeEnvVars(t *testing.T) {
	g := NewGomegaWithT(t)
	envVars := otelResourceAttributeEnvVars("my-namespace", "my-service")

	g.Expect(envVars).To(HaveLen(3))

	g.Expect(envVars[0].Name).To(Equal("OTEL_RESOURCE_ATTRIBUTES_NODE_NAME"))
	g.Expect(envVars[0].ValueFrom.FieldRef.FieldPath).To(Equal("spec.nodeName"))

	g.Expect(envVars[1].Name).To(Equal("OTEL_RESOURCE_ATTRIBUTES_POD_NAME"))
	g.Expect(envVars[1].ValueFrom.FieldRef.FieldPath).To(Equal("metadata.name"))

	g.Expect(envVars[2].Name).To(Equal("OTEL_RESOURCE_ATTRIBUTES"))
	g.Expect(envVars[2].Value).To(ContainSubstring("k8s.namespace.name=my-namespace"))
	g.Expect(envVars[2].Value).To(ContainSubstring("llmisvc.name=my-service"))
	g.Expect(envVars[2].Value).To(ContainSubstring("k8s.node.name=$(OTEL_RESOURCE_ATTRIBUTES_NODE_NAME)"))
	g.Expect(envVars[2].Value).To(ContainSubstring("k8s.pod.name=$(OTEL_RESOURCE_ATTRIBUTES_POD_NAME)"))
}

func envToMap(envVars []corev1.EnvVar) map[string]string {
	m := make(map[string]string, len(envVars))
	for _, e := range envVars {
		m[e.Name] = e.Value
	}
	return m
}

func tracingCertificateTestReference() *corev1.ConfigMapKeySelector {
	return &corev1.ConfigMapKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: "otel-ca"},
		Key:                  "ca.crt",
	}
}
