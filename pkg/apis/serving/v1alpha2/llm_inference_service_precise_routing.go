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

package v1alpha2

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/kserve/kserve/pkg/constants"
)

const (
	// DefaultPreciseRoutingHashSeed seeds vLLM's block hash chain and the EPP
	// token processor's. The engines agree with the EPP only if every one of
	// them carries the same seed, and llm-d leaves aligning them to the
	// deployer, so the controller picks one rather than leaving it unset.
	DefaultPreciseRoutingHashSeed = "42"

	// vllmAdditionalArgsEnvVar carries extra vLLM arguments that presets append
	// to the launch command, so matching parameters can hide there too.
	vllmAdditionalArgsEnvVar = "VLLM_ADDITIONAL_ARGS"
)

// IsPreciseRoutingEnabled reports whether the service opted into precise
// prefix cache-aware routing through the tokenizer-pool stanza.
func IsPreciseRoutingEnabled(spec LLMInferenceServiceSpec) bool {
	return spec.Router != nil && spec.Router.Scheduler != nil && spec.Router.Scheduler.TokenizerPool != nil
}

// HasPreciseReplicaViolation reports whether the service combines precise
// routing with more than one EPP replica. Such configurations are rejected
// when introduced, but existing ones stay editable so upgrades are not wedged.
func HasPreciseReplicaViolation(spec LLMInferenceServiceSpec) bool {
	if !IsPreciseRoutingEnabled(spec) {
		return false
	}
	replicas := spec.Router.Scheduler.Replicas
	return replicas != nil && *replicas > 1
}

// ValidatePreciseRouting validates the tokenizer-pool stanza and the
// cross-workload matching parameters. prev is nil on create.
func ValidatePreciseRouting(prev, spec *LLMInferenceServiceSpec, path *field.Path) field.ErrorList {
	if !IsPreciseRoutingEnabled(*spec) {
		return nil
	}

	var allErrs field.ErrorList
	pool := spec.Router.Scheduler.TokenizerPool
	poolPath := path.Child("router", "scheduler", "tokenizerPool")

	if pool.TokenizationTimeout != nil && pool.TokenizationTimeout.Duration <= 0 {
		allErrs = append(allErrs, field.Invalid(poolPath.Child("tokenizationTimeout"),
			pool.TokenizationTimeout.Duration, "tokenization timeout must be greater than zero"))
	}

	if HasPreciseReplicaViolation(*spec) && (prev == nil || !HasPreciseReplicaViolation(*prev)) {
		allErrs = append(allErrs, field.Forbidden(path.Child("router", "scheduler", "replicas"),
			"precise prefix cache-aware routing requires exactly one EPP replica"))
	}

	allErrs = append(allErrs, validatePreciseMatchingParameters(spec, path)...)
	return allErrs
}

// PreciseRoutingParameters is the single matching-parameter set derived from
// the workload and injected into vLLM, the tokenizer pool, and the EPP.
type PreciseRoutingParameters struct {
	// BlockSize is the EPP's canonical block size: the greatest common divisor
	// of the block sizes workloads pin, or zero when none does.
	BlockSize        int32
	HashSeed         string
	ServedModelNames []string
	TrustRemoteCode  bool
	// Image is the decode workload's image, so an unpinned pool runs the same
	// vLLM release and hashes blocks the same way.
	Image string
	// KVEventsPort is the port the engines publish KV events on, or zero when
	// no role sets one. The EPP subscribes on this port for every pod.
	KVEventsPort int32
	Mismatches   []string
}

// ResolvePreciseRoutingParameters derives one matching-parameter set from all
// workload roles. Explicit values win over the defaults; conflicting explicit
// values are reported in Mismatches.
func ResolvePreciseRoutingParameters(spec LLMInferenceServiceSpec) PreciseRoutingParameters {
	params := PreciseRoutingParameters{
		HashSeed:   DefaultPreciseRoutingHashSeed,
		Mismatches: PreciseRoutingParameterMismatches(spec),
	}
	values := matchingParameterValues(spec)
	params.BlockSize = canonicalBlockSize(values["block size"])
	if value := firstValue(values["hash seed"]); value != "" {
		params.HashSeed = value
	}
	if value := firstValue(values["served model name"]); value != "" {
		params.ServedModelNames = strings.Split(value, ",")
	}
	if value := firstValue(values[kvEventsPortParameter]); value != "" {
		if port, err := strconv.ParseInt(value, 10, 32); err == nil {
			params.KVEventsPort = int32(port)
		}
	}
	images := workloadImages(spec)
	for _, role := range []string{"decode", "prefill", "worker", "prefill worker"} {
		if image, ok := images[role]; ok {
			params.Image = image
			break
		}
	}
	for _, workload := range workloadTemplates(spec) {
		container := mainContainer(workload)
		if container == nil {
			continue
		}
		if ContainerHasFlag(container, "--trust-remote-code") {
			params.TrustRemoteCode = true
		}
	}
	return params
}

const kvEventsPortParameter = "KV-event port"

// renderingFlags change how vLLM turns a request into tokens. The pool and
// every engine must agree on them, or the EPP looks up blocks no engine wrote.
var renderingFlags = []struct {
	flag      string
	parameter string
}{
	{flag: "--tokenizer", parameter: "tokenizer"},
	{flag: "--tokenizer-mode", parameter: "tokenizer mode"},
	{flag: "--chat-template", parameter: "chat template"},
}

var envRefPattern = regexp.MustCompile(`\$\(([A-Za-z_][A-Za-z0-9_]*)\)`)

// KVEventsPort returns the TCP port a vLLM container binds to publish KV
// events, read from the endpoint in its --kv-events-config. $(VAR) references
// are resolved from the container env, as the kubelet resolves them.
func KVEventsPort(container *corev1.Container) (int32, bool) {
	values := ContainerFlagValues(container, "--kv-events-config")
	if len(values) == 0 {
		return 0, false
	}

	raw, ok := expandEnvRefs(container, values[0])
	if !ok {
		return 0, false
	}
	var config struct {
		Endpoint string `json:"endpoint"`
	}
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return 0, false
	}

	return tcpEndpointPort(config.Endpoint)
}

// expandEnvRefs replaces $(VAR) references with values from the container
// env, failing when one has no literal value to resolve to.
func expandEnvRefs(container *corev1.Container, value string) (string, bool) {
	resolved := true
	expanded := envRefPattern.ReplaceAllStringFunc(value, func(ref string) string {
		name := envRefPattern.FindStringSubmatch(ref)[1]
		v, ok := envValue(container, name)
		if !ok {
			resolved = false
		}
		return v
	})

	return expanded, resolved
}

// tcpEndpointPort extracts the port of a ZMQ tcp endpoint such as tcp://*:5557.
func tcpEndpointPort(endpoint string) (int32, bool) {
	address, found := strings.CutPrefix(endpoint, "tcp://")
	if !found {
		return 0, false
	}
	_, portText, err := net.SplitHostPort(address)
	if err != nil {
		return 0, false
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return 0, false
	}

	return int32(port), true
}

// vllmReleasePattern matches the vLLM release at the head of an image tag:
// v0.31.0, 0.31, 0.31.0-cpu. A floating tag such as latest has none.
var vllmReleasePattern = regexp.MustCompile(`^v?(\d+\.\d+(?:\.\d+)?)\b`)

// VLLMRelease extracts the vLLM release an image tag pins, returning false for
// a digest pin, a floating tag, or an untagged reference.
func VLLMRelease(image string) (string, bool) {
	// The tag is what follows the last colon of the final path element, so a
	// registry port (host:5000/repo) is not mistaken for one.
	name := image[strings.LastIndex(image, "/")+1:]
	if strings.Contains(name, "@") {
		return "", false
	}
	colon := strings.LastIndex(name, ":")
	if colon < 0 {
		return "", false
	}
	match := vllmReleasePattern.FindStringSubmatch(name[colon+1:])
	if match == nil {
		return "", false
	}
	return match[1], true
}

// PreciseRoutingPoolMismatches reports tokenizer-pool settings that break
// cache-key agreement with the model servers. Unlike the workload-role
// conflicts these never fail admission: the pool image is a separate build
// with its own tag scheme, so a stale release is something the user corrects,
// and rejecting the service would wedge it instead.
func PreciseRoutingPoolMismatches(spec LLMInferenceServiceSpec) []string {
	if !IsPreciseRoutingEnabled(spec) || spec.Router.Scheduler.Tokenizer == nil {
		return nil
	}
	pool := mainContainer(spec.Router.Scheduler.Tokenizer.Template)
	if pool == nil {
		return nil
	}

	mismatches := poolRenderingMismatches(spec, pool)
	poolRelease, ok := VLLMRelease(pool.Image)
	if !ok {
		sort.Strings(mismatches)
		return mismatches
	}

	for role, image := range workloadImages(spec) {
		release, ok := VLLMRelease(image)
		if !ok || release == poolRelease {
			continue
		}
		mismatches = append(mismatches, fmt.Sprintf(
			"vLLM release differs between the tokenizer pool (%s) and the %s workload (%s)",
			poolRelease, role, release))
	}
	sort.Strings(mismatches)
	return mismatches
}

// poolRenderingMismatches reports rendering flags the pool pins to a value a
// workload role does not use. An unpinned pool mirrors the roles.
func poolRenderingMismatches(spec LLMInferenceServiceSpec, pool *corev1.Container) []string {
	values := matchingParameterValues(spec)

	var mismatches []string
	for _, rendering := range renderingFlags {
		poolValues := ContainerFlagValues(pool, rendering.flag)
		if len(poolValues) == 0 {
			continue
		}

		for role, value := range values[rendering.parameter] {
			if value == poolValues[0] {
				continue
			}
			mismatches = append(mismatches, fmt.Sprintf(
				"%s differs between the tokenizer pool (%s) and the %s workload (%s)",
				rendering.parameter, poolValues[0], role, value))
		}
	}

	return mismatches
}

// workloadImages returns the model-server image of each workload role.
func workloadImages(spec LLMInferenceServiceSpec) map[string]string {
	images := map[string]string{}
	for _, workload := range workloadRoles(spec) {
		if workload.spec == nil {
			continue
		}
		container := mainContainer(workload.spec.Template)
		if container == nil || container.Image == "" {
			continue
		}
		images[workload.name] = container.Image
	}
	return images
}

// PreciseRoutingParameterMismatches returns human-readable descriptions of
// conflicting matching parameters across the workload roles.
func PreciseRoutingParameterMismatches(spec LLMInferenceServiceSpec) []string {
	if !IsPreciseRoutingEnabled(spec) {
		return nil
	}
	values := matchingParameterValues(spec)
	names := []string{"hash seed", "served model name", kvEventsPortParameter}
	for _, rendering := range renderingFlags {
		names = append(names, rendering.parameter)
	}

	var mismatches []string
	for _, name := range names {
		byRole := values[name]
		distinct := make(map[string]struct{}, len(byRole))
		for _, value := range byRole {
			distinct[value] = struct{}{}
		}
		if len(distinct) < 2 {
			continue
		}
		parts := make([]string, 0, len(byRole))
		for role, value := range byRole {
			parts = append(parts, fmt.Sprintf("%s=%s", role, value))
		}
		sort.Strings(parts)
		mismatches = append(mismatches, fmt.Sprintf("%s differs across workload roles (%s)", name, strings.Join(parts, ", ")))
	}
	return mismatches
}

// canonicalBlockSize is the EPP block size that divides every pinned engine
// block size, so the EPP can re-chunk each role's blocks exactly. Zero when no
// role pins one: the EPP default then applies.
func canonicalBlockSize(byRole map[string]string) int32 {
	var size int32
	for _, value := range byRole {
		parsed, ok := ParsePreciseBlockSize(value)
		if !ok {
			continue
		}
		size = gcd(size, parsed)
	}

	return size
}

func gcd(a, b int32) int32 {
	for b != 0 {
		a, b = b, a%b
	}

	return a
}

func firstValue(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return ""
	}
	return values[keys[0]]
}

func validatePreciseMatchingParameters(spec *LLMInferenceServiceSpec, path *field.Path) field.ErrorList {
	mismatches := PreciseRoutingParameterMismatches(*spec)
	if len(mismatches) == 0 {
		return nil
	}
	return field.ErrorList{field.Invalid(path.Child("template"), "matching parameters", strings.Join(mismatches, "; "))}
}

type workloadRole struct {
	name string
	spec *WorkloadSpec
}

func workloadRoles(spec LLMInferenceServiceSpec) []workloadRole {
	roles := []workloadRole{
		{name: "decode", spec: &spec.WorkloadSpec},
		{name: "worker", spec: workloadSpecOrNil(spec.Worker)},
	}
	if spec.Prefill != nil {
		roles = append(roles,
			workloadRole{name: "prefill", spec: spec.Prefill},
			workloadRole{name: "prefill worker", spec: workloadSpecOrNil(spec.Prefill.Worker)},
		)
	}
	return roles
}

func matchingParameterValues(spec LLMInferenceServiceSpec) map[string]map[string]string {
	workloads := workloadRoles(spec)

	valuesByParameter := map[string]map[string]string{
		"block size":          {},
		"hash seed":           {},
		"served model name":   {},
		kvEventsPortParameter: {},
	}
	for _, rendering := range renderingFlags {
		valuesByParameter[rendering.parameter] = map[string]string{}
	}
	for _, workload := range workloads {
		if workload.spec == nil {
			continue
		}
		container := mainContainer(workload.spec.Template)
		if container == nil {
			continue
		}
		if values := ContainerFlagValues(container, "--block-size"); len(values) > 0 {
			valuesByParameter["block size"][workload.name] = values[0]
		}
		if value, ok := envValue(container, "PYTHONHASHSEED"); ok {
			valuesByParameter["hash seed"][workload.name] = value
		}
		if values := ContainerFlagValues(container, "--served-model-name"); len(values) > 0 {
			valuesByParameter["served model name"][workload.name] = strings.Join(values, ",")
		}
		if port, ok := KVEventsPort(container); ok {
			valuesByParameter[kvEventsPortParameter][workload.name] = strconv.Itoa(int(port))
		}
		for _, rendering := range renderingFlags {
			if values := ContainerFlagValues(container, rendering.flag); len(values) > 0 {
				valuesByParameter[rendering.parameter][workload.name] = values[0]
			}
		}
	}
	return valuesByParameter
}

func workloadTemplates(spec LLMInferenceServiceSpec) []*corev1.PodSpec {
	templates := []*corev1.PodSpec{spec.Template, spec.Worker}
	if spec.Prefill != nil {
		templates = append(templates, spec.Prefill.Template, spec.Prefill.Worker)
	}
	return templates
}

// ContainerHasFlag reports whether a vLLM flag is set, with or without a value.
// Presets often embed the vLLM invocation in a shell script passed as a single
// command element, so Command is matched by substring.
func ContainerHasFlag(container *corev1.Container, flag string) bool {
	if len(ContainerFlagValues(container, flag)) > 0 {
		return true
	}
	for _, arg := range container.Command {
		if strings.Contains(arg, flag) {
			return true
		}
	}
	for _, arg := range containerArgv(container) {
		if arg == flag {
			return true
		}
	}
	return false
}

func workloadSpecOrNil(worker *corev1.PodSpec) *WorkloadSpec {
	if worker == nil {
		return nil
	}
	return &WorkloadSpec{Template: worker}
}

func mainContainer(pod *corev1.PodSpec) *corev1.Container {
	if pod == nil {
		return nil
	}
	for i := range pod.Containers {
		if pod.Containers[i].Name == constants.LLMInferenceServiceContainerName {
			return &pod.Containers[i]
		}
	}
	return nil
}

func envValue(container *corev1.Container, name string) (string, bool) {
	for _, env := range container.Env {
		if env.Name == name {
			return env.Value, true
		}
	}
	return "", false
}

// containerArgv is the flag-bearing part of a container: its args plus the
// extra arguments presets pass through VLLM_ADDITIONAL_ARGS.
func containerArgv(container *corev1.Container) []string {
	argv := append([]string{}, container.Args...)
	if extra, ok := envValue(container, vllmAdditionalArgsEnvVar); ok {
		argv = append(argv, strings.Fields(extra)...)
	}
	return argv
}

// ContainerFlagValues returns the values of a vLLM flag from the container
// command, args and VLLM_ADDITIONAL_ARGS. It handles --flag value and --flag=value.
func ContainerFlagValues(container *corev1.Container, flag string) []string {
	argv := append(append([]string{}, container.Command...), containerArgv(container)...)

	var values []string
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == flag:
			for i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				i++
				values = append(values, argv[i])
			}
		case strings.HasPrefix(arg, flag+"="):
			values = append(values, strings.TrimPrefix(arg, flag+"="))
		}
	}
	return values
}

// ParsePreciseBlockSize converts a block-size flag value, returning false when
// it is not a positive integer.
func ParsePreciseBlockSize(value string) (int32, bool) {
	parsed, err := strconv.ParseInt(value, 10, 32)
	if err != nil || parsed <= 0 {
		return 0, false
	}
	return int32(parsed), true
}
