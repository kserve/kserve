/*
Copyright 2021 The KServe Authors.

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

package pod

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/klog/v2"
	netheader "knative.dev/networking/pkg/http/header"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/credentials"
)

const (
	LoggerConfigMapKeyName            = "logger"
	LoggerArgumentLogUrl              = "--log-url"
	LoggerArgumentSourceUri           = "--source-uri"
	LoggerArgumentMode                = "--log-mode"
	LoggerArgumentStorePath           = "--log-store-path"
	LoggerArgumentStoreFormat         = "--log-store-format"
	LoggerArgumentMarshallerUrl       = "--log-marshaller-url"
	LoggerArgumentMarshallerPort      = "--log-marshaller-port"
	LoggerArgumentBatchSize           = "--log-batch-size"
	LoggerArgumentBatchInterval       = "--log-batch-interval"
	LoggerArgumentInferenceService    = "--inference-service"
	LoggerArgumentNamespace           = "--namespace"
	LoggerArgumentEndpoint            = "--endpoint"
	LoggerArgumentComponent           = "--component"
	LoggerArgumentCaCertFile          = "--logger-ca-cert-file"
	LoggerArgumentTlsSkipVerify       = "--logger-tls-skip-verify"
	LoggerArgumentMetadataHeaders     = "--metadata-headers"
	LoggerArgumentMetadataAnnotations = "--metadata-annotations"
	LoggerArgumentLogAllResponses     = "--log-all-responses"
	LoggerDefaultServiceAccountName   = "logger-sa"
)

type AgentConfig struct {
	Image         string `json:"image"`
	CpuRequest    string `json:"cpuRequest"`
	CpuLimit      string `json:"cpuLimit"`
	MemoryRequest string `json:"memoryRequest"`
	MemoryLimit   string `json:"memoryLimit"`
}

type LoggerConfig struct {
	Image           string                     `json:"image"`
	CpuRequest      string                     `json:"cpuRequest"`
	CpuLimit        string                     `json:"cpuLimit"`
	MemoryRequest   string                     `json:"memoryRequest"`
	MemoryLimit     string                     `json:"memoryLimit"`
	DefaultUrl      string                     `json:"defaultUrl"`
	CaBundle        string                     `json:"caBundle"`
	CaCertFile      string                     `json:"caCertFile"`
	TlsSkipVerify   bool                       `json:"tlsSkipVerify"`
	Store           *v1beta1.LoggerStorageSpec `json:"storage"`
	MarshallerURL   string                     `json:"marshallerUrl,omitempty"`
	BatchSize       int                        `json:"batchSize,omitempty"`
	BatchInterval   string                     `json:"batchInterval,omitempty"`
	LogAllResponses bool                       `json:"logAllResponses,omitempty"`
}

type AgentInjector struct {
	credentialBuilder *credentials.CredentialBuilder
	agentConfig       *AgentConfig
	loggerConfig      *LoggerConfig
	batcherConfig     *BatcherConfig
}

// TODO agent config
func getAgentConfigs(configMap *corev1.ConfigMap) (*AgentConfig, error) {
	agentConfig := &AgentConfig{}
	if agentConfigValue, ok := configMap.Data[constants.AgentConfigMapKeyName]; ok {
		err := json.Unmarshal([]byte(agentConfigValue), &agentConfig)
		if err != nil {
			panic(fmt.Errorf("unable to unmarshall agent json string due to %w", err))
		}
	}

	// Ensure that we set proper values
	resourceDefaults := []string{
		agentConfig.MemoryRequest,
		agentConfig.MemoryLimit,
		agentConfig.CpuRequest,
		agentConfig.CpuLimit,
	}
	for _, key := range resourceDefaults {
		_, err := resource.ParseQuantity(key)
		if err != nil {
			return agentConfig, fmt.Errorf("failed to parse resource configuration for %q: %s",
				constants.AgentConfigMapKeyName, err.Error())
		}
	}

	return agentConfig, nil
}

func getLoggerConfigs(pod *corev1.Pod, configMap *corev1.ConfigMap, isvc *v1beta1.InferenceService) (*LoggerConfig, error) {
	loggerConfig := &LoggerConfig{}
	// default to the global inference service configmap
	if loggerConfigValue, ok := configMap.Data[LoggerConfigMapKeyName]; ok {
		err := json.Unmarshal([]byte(loggerConfigValue), &loggerConfig)
		if err != nil {
			panic(fmt.Errorf("Unable to unmarshall logger json string due to %w ", err))
		}
	}
	if isvc != nil && isvc.Spec.Predictor.Logger != nil {
		// if the inference service spec includes a logger spec, use it instead
		log.Info("This Inference Service contains a logging spec. This will be used as the logger configuration.", "name", isvc.Name, "namespace", isvc.Namespace)
		loggerConfig.Store = isvc.Spec.Predictor.Logger.Storage
		if isvc.Spec.Predictor.Logger.MarshallerURL != nil {
			loggerConfig.MarshallerURL = *isvc.Spec.Predictor.Logger.MarshallerURL
		}
		if isvc.Spec.Predictor.Logger.BatchSize != nil {
			loggerConfig.BatchSize = *isvc.Spec.Predictor.Logger.BatchSize
		}
		if isvc.Spec.Predictor.Logger.BatchInterval != nil {
			loggerConfig.BatchInterval = *isvc.Spec.Predictor.Logger.BatchInterval
		}
	} else {
		if isvc == nil {
			log.Info("The Inference Service is not found. The global ConfigMap will be used as the logger configuration", "name", pod.Name, "namespace", pod.Namespace)
		} else {
			log.Info("The Inference Service does not contain a logging spec. The global ConfigMap will be used as the logger configuration", "name", isvc.Name, "namespace", isvc.Namespace)
		}
	}

	log.Info("getLoggerConfig processing configuration", "loggerConfig", loggerConfig)

	// Ensure that we set proper values for CPU/Memory Limit/Request
	resourceDefaults := []string{
		loggerConfig.MemoryRequest,
		loggerConfig.MemoryLimit,
		loggerConfig.CpuRequest,
		loggerConfig.CpuLimit,
	}
	for _, key := range resourceDefaults {
		_, err := resource.ParseQuantity(key)
		if err != nil {
			return loggerConfig, fmt.Errorf("Failed to parse resource configuration for %q: %q", LoggerConfigMapKeyName, err.Error())
		}
	}
	if loggerConfig.Store != nil {
		log.Info("Using inference-service logger store configuration", "Store", loggerConfig.Store)
		if loggerConfig.Store.StorageKey == nil || *loggerConfig.Store.StorageKey == "" {
			storageKey := constants.LoggerDefaultStorageKey
			loggerConfig.Store.StorageKey = &storageKey
		}
		if loggerConfig.Store.ServiceAccountName == nil || *loggerConfig.Store.ServiceAccountName == "" {
			saName := constants.LoggerDefaultServiceAccountName
			loggerConfig.Store.ServiceAccountName = &saName
		}
	}
	return loggerConfig, nil
}

func (ag *AgentInjector) InjectAgent(pod *corev1.Pod) error {
	// Only inject the model agent sidecar if the required annotations are set
	_, injectLogger := pod.Annotations[constants.LoggerInternalAnnotationKey]
	_, injectPuller := pod.Annotations[constants.AgentShouldInjectAnnotationKey]
	_, injectBatcher := pod.Annotations[constants.BatcherInternalAnnotationKey]

	if !injectLogger && !injectPuller && !injectBatcher {
		return nil
	}

	// Don't inject if Container already injected
	for _, container := range pod.Spec.Containers {
		if strings.Compare(container.Name, constants.AgentContainerName) == 0 {
			return nil
		}
	}

	var args []string
	if injectPuller {
		args = append(args, constants.AgentEnableFlag)
		modelConfig, ok := pod.Annotations[constants.AgentModelConfigMountPathAnnotationKey]
		if ok {
			args = append(args, constants.AgentConfigDirArgName)
			args = append(args, modelConfig)
		}

		modelDir, ok := pod.Annotations[constants.AgentModelDirAnnotationKey]
		if ok {
			args = append(args, constants.AgentModelDirArgName)
			args = append(args, modelDir)
		}
	}
	// Only inject if the batcher required annotations are set
	if injectBatcher {
		args = append(args, BatcherEnableFlag)
		maxBatchSize, ok := pod.Annotations[constants.BatcherMaxBatchSizeInternalAnnotationKey]
		if ok {
			args = append(args, BatcherArgumentMaxBatchSize)
			args = append(args, maxBatchSize)
		}

		maxLatency, ok := pod.Annotations[constants.BatcherMaxLatencyInternalAnnotationKey]
		if ok {
			args = append(args, BatcherArgumentMaxLatency)
			args = append(args, maxLatency)
		}
	}
	// Only inject if the logger required annotations are set
	if injectLogger {
		logUrl, ok := pod.Annotations[constants.LoggerSinkUrlInternalAnnotationKey]
		if !ok {
			logUrl = ag.loggerConfig.DefaultUrl
		}

		logMode, ok := pod.Annotations[constants.LoggerModeInternalAnnotationKey]
		if !ok {
			logMode = string(v1beta1.LogAll)
		}

		inferenceServiceName := pod.Labels[constants.InferenceServiceLabel]
		namespace := pod.Namespace
		endpoint := pod.Labels[constants.KServiceEndpointLabel]
		component := pod.Labels[constants.KServiceComponentLabel]
		storagePath := ""
		if ag.loggerConfig.Store != nil {
			if ag.loggerConfig.Store.Path != nil {
				storagePath = *ag.loggerConfig.Store.Path
			}
		}
		storageFormat := ""
		if ag.loggerConfig.Store != nil {
			if ag.loggerConfig.Store.Parameters != nil {
				format, ok := (*ag.loggerConfig.Store.Parameters)[constants.LoggerFormatKey]
				if ok {
					storageFormat = format
				}
			}
		}
		loggerArgs := []string{
			LoggerArgumentLogUrl,
			logUrl,
			LoggerArgumentSourceUri,
			pod.Name,
			LoggerArgumentMode,
			logMode,
			LoggerArgumentInferenceService,
			inferenceServiceName,
			LoggerArgumentNamespace,
			namespace,
			LoggerArgumentEndpoint,
			endpoint,
			LoggerArgumentComponent,
			component,
		}
		if storagePath != "" {
			loggerArgs = append(loggerArgs, LoggerArgumentStorePath)
			loggerArgs = append(loggerArgs, storagePath)
		}
		if storageFormat != "" {
			loggerArgs = append(loggerArgs, LoggerArgumentStoreFormat)
			loggerArgs = append(loggerArgs, storageFormat)
		}
		if ag.loggerConfig.MarshallerURL != "" {
			loggerArgs = append(loggerArgs, LoggerArgumentMarshallerUrl, ag.loggerConfig.MarshallerURL)
		}
		if ag.loggerConfig.BatchSize > 0 {
			loggerArgs = append(loggerArgs, LoggerArgumentBatchSize, strconv.Itoa(ag.loggerConfig.BatchSize))
		}
		if ag.loggerConfig.BatchInterval != "" {
			loggerArgs = append(loggerArgs, LoggerArgumentBatchInterval, ag.loggerConfig.BatchInterval)
		}
		logHeaderMetadata, ok := pod.Annotations[constants.LoggerMetadataHeadersInternalAnnotationKey]
		if ok {
			loggerArgs = append(loggerArgs, LoggerArgumentMetadataHeaders)
			loggerArgs = append(loggerArgs, logHeaderMetadata)
		}
		logMetadataAnnotations, ok := pod.Annotations[constants.LoggerMetadataAnnotationsInternalAnnotationKey]
		if ok {
			annotationKeys := strings.Split(logMetadataAnnotations, ",")
			kvPairs := []string{}
			for _, metadataAnnotation := range annotationKeys {
				val, exists := pod.Annotations[metadataAnnotation]
				if exists {
					kvPairs = append(kvPairs, fmt.Sprintf("%s=%s", metadataAnnotation, val))
				} else {
					klog.Warningf("failed to find matching annotation %s on inference service", metadataAnnotation)
				}
			}
			loggerArgs = append(loggerArgs, LoggerArgumentMetadataAnnotations, strings.Join(kvPairs, ","))
		}
		// The InferenceService value, carried by the annotation, takes precedence over the
		// ConfigMap default so that a component can opt out when the ConfigMap enables it.
		logAllResponses, ok := pod.Annotations[constants.LoggerLogAllResponsesInternalAnnotationKey]
		if !ok && ag.loggerConfig.LogAllResponses {
			logAllResponses, ok = "true", true
		}
		if ok {
			// pflag only honours the value of a bool flag in the --flag=value form.
			loggerArgs = append(loggerArgs, LoggerArgumentLogAllResponses+"="+logAllResponses)
		}
		args = append(args, loggerArgs...)

		// Add TLS cert name if specified. If not specified it will fall back to the arg's default.
		if ag.loggerConfig.CaCertFile != "" {
			args = append(args, LoggerArgumentCaCertFile, ag.loggerConfig.CaCertFile)
		}
		// Whether to skip TLS verification. If not present in the ConfigMap, this will default to `false`
		args = append(args, LoggerArgumentTlsSkipVerify, strconv.FormatBool(ag.loggerConfig.TlsSkipVerify))
	}

	var queueProxyEnvs []corev1.EnvVar
	var agentEnvs []corev1.EnvVar
	queueProxyAvailable := false
	transformerContainerIdx := -1
	predictorContainerIdx := -1
	componentPort := constants.InferenceServiceDefaultHttpPort
	for idx, container := range pod.Spec.Containers {
		if container.Name == "queue-proxy" {
			agentEnvs = make([]corev1.EnvVar, 0, len(container.Env))
			agentEnvs = append(agentEnvs, container.Env...)
			queueProxyEnvs = container.Env
			queueProxyAvailable = true
		}

		if container.Name == constants.TransformerContainerName {
			transformerContainerIdx = idx
		}

		if container.Name == constants.InferenceServiceContainerName {
			predictorContainerIdx = idx
			if len(container.Ports) > 0 {
				componentPort = strconv.Itoa(int(container.Ports[0].ContainerPort))
			}
		}
	}
	// If the transformer container is present, use its port as the component port
	if transformerContainerIdx != -1 {
		transContainer := pod.Spec.Containers[transformerContainerIdx]
		if len(transContainer.Ports) == 0 {
			componentPort = constants.InferenceServiceDefaultHttpPort
		} else {
			componentPort = strconv.Itoa(int(transContainer.Ports[0].ContainerPort))
		}
	}
	args = append(args, constants.AgentComponentPortArgName, componentPort)

	agentReadinessProbePath := "/"
	if !queueProxyAvailable {
		readinessProbe := pod.Spec.Containers[0].ReadinessProbe
		// If the predictor container is present, use its readiness probe. It
		// is not necessarily first: a sidecar may precede it, so look it up
		// by name instead of assuming index 0.
		if predictorContainerIdx != -1 {
			readinessProbe = pod.Spec.Containers[predictorContainerIdx].ReadinessProbe
		}
		// If the transformer container is present, use its readiness probe
		if transformerContainerIdx != -1 {
			readinessProbe = pod.Spec.Containers[transformerContainerIdx].ReadinessProbe
		}

		// Check if the readiness probe exists
		if readinessProbe != nil {
			if readinessProbe.HTTPGet != nil || readinessProbe.TCPSocket != nil {
				// Marshal the readiness probe into JSON format
				readinessProbeJson, err := json.Marshal(readinessProbe)
				if err != nil {
					klog.Errorf("Failed to marshal readiness probe for pod %s/%s: %v", pod.Namespace, pod.Name, err)
					return fmt.Errorf("failed to marshal readiness probe: %w", err)
				}

				// Log successful addition of readiness probe
				klog.Infof("Readiness probe marshaled and added as environment variable for pod %s/%s", pod.Namespace, pod.Name)

				// Append the marshaled readiness probe as an environment variable for the agent container
				agentEnvs = append(agentEnvs, corev1.EnvVar{Name: "SERVING_READINESS_PROBE", Value: string(readinessProbeJson)})

				// Mirror the user-defined httpGet path onto the agent's Kubernetes readiness probe.
				// The agent serves on this path via SERVING_READINESS_PROBE; leaving the probe
				// hardcoded to "/" causes 404s when a custom path is set.
				if readinessProbe.HTTPGet != nil && readinessProbe.HTTPGet.Path != "" {
					agentReadinessProbePath = readinessProbe.HTTPGet.Path
				}
			} else if readinessProbe.Exec != nil {
				// Log the skipping of ExecAction readiness probes
				klog.Infof("Exec readiness probe skipped for pod %s/%s", pod.Namespace, pod.Name)
			}
		}
	} else {
		// Adjust USER_PORT when queueProxy is available
		userPort := ""
		probeIdx := -1
		http2DetectionIdx := -1
		for i, envVar := range queueProxyEnvs {
			switch envVar.Name {
			case "USER_PORT":
				klog.Infof("Adjusting USER_PORT to %s for pod %s/%s", constants.InferenceServiceDefaultAgentPortStr, pod.Namespace, pod.Name)
				userPort = envVar.Value
				queueProxyEnvs[i].Value = constants.InferenceServiceDefaultAgentPortStr
			case "SERVING_READINESS_PROBE":
				probeIdx = i
			case "ENABLE_HTTP2_AUTO_DETECTION":
				http2DetectionIdx = i
			}
		}
		// Probe the agent as well, so queue-proxy is not ready before the port it forwards to is.
		// The agent keeps the original probe (copied above) and checks the user container itself.
		if probeIdx >= 0 && userPort != "" {
			probeJSON, changed, err := retargetReadinessProbe(queueProxyEnvs[probeIdx].Value, userPort)
			switch {
			case err != nil:
				klog.Warningf("Leaving SERVING_READINESS_PROBE on user port %s for pod %s/%s: %v", userPort, pod.Namespace, pod.Name, err)
			case changed:
				klog.Infof("Adjusting SERVING_READINESS_PROBE port to %s for pod %s/%s", constants.InferenceServiceDefaultAgentPortStr, pod.Namespace, pod.Name)
				queueProxyEnvs[probeIdx].Value = probeJSON
				// With autodetect-http2 enabled, queue-proxy first sends a detection request without the
				// probe's headers. The agent answers 400 to it, so the probe would never pass.
				if http2DetectionIdx >= 0 {
					queueProxyEnvs[http2DetectionIdx].Value = "false"
				}
			}
		}
	}

	// Make sure securityContext is initialized and valid
	securityContext := pod.Spec.Containers[0].SecurityContext.DeepCopy()

	agentContainer := &corev1.Container{
		Name:  constants.AgentContainerName,
		Image: ag.agentConfig.Image,
		Args:  args,
		Resources: corev1.ResourceRequirements{
			Limits: map[corev1.ResourceName]resource.Quantity{
				corev1.ResourceCPU:    resource.MustParse(ag.agentConfig.CpuLimit),
				corev1.ResourceMemory: resource.MustParse(ag.agentConfig.MemoryLimit),
			},
			Requests: map[corev1.ResourceName]resource.Quantity{
				corev1.ResourceCPU:    resource.MustParse(ag.agentConfig.CpuRequest),
				corev1.ResourceMemory: resource.MustParse(ag.agentConfig.MemoryRequest),
			},
		},
		Ports: []corev1.ContainerPort{
			{
				Name:          "agent-port",
				ContainerPort: constants.InferenceServiceDefaultAgentPort,
				Protocol:      "TCP",
			},
		},
		SecurityContext: securityContext,
		Env:             agentEnvs,
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					HTTPHeaders: []corev1.HTTPHeader{
						{
							Name:  "K-Network-Probe",
							Value: "queue",
						},
					},
					Port:   intstr.FromInt(constants.InferenceServiceDefaultAgentPort),
					Path:   agentReadinessProbePath,
					Scheme: "HTTP",
				},
			},
		},
	}

	// If the Logger TLS bundle ConfigMap is specified, mount it
	if injectLogger && ag.loggerConfig.CaBundle != "" {
		// Optional. If the ConfigMap is not found, this will not make the Pod fail
		optionalVolume := true
		configMapVolume := corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: ag.loggerConfig.CaBundle,
				},
				Optional: &optionalVolume,
			},
		}

		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
			Name:         constants.LoggerCaBundleVolume,
			VolumeSource: configMapVolume,
		})

		agentContainer.VolumeMounts = append(agentContainer.VolumeMounts, corev1.VolumeMount{
			Name:      constants.LoggerCaBundleVolume,
			MountPath: constants.LoggerCaCertMountPath,
			ReadOnly:  true,
		})
	}

	// Inject credentials
	if err := ag.credentialBuilder.CreateSecretVolumeAndEnv(
		context.Background(),
		pod.Namespace,
		pod.Annotations,
		pod.Spec.ServiceAccountName,
		agentContainer,
		&pod.Spec.Volumes,
	); err != nil {
		return err
	}

	if injectLogger && ag.loggerConfig.Store != nil {
		saName := LoggerDefaultServiceAccountName
		if ag.loggerConfig.Store.ServiceAccountName != nil {
			saName = *ag.loggerConfig.Store.ServiceAccountName
		}
		if err := ag.credentialBuilder.CreateSecretVolumeAndEnv(
			context.Background(),
			pod.Namespace,
			pod.Annotations,
			saName,
			agentContainer,
			&pod.Spec.Volumes,
		); err != nil {
			return err
		}
		log.Info("Successfully created secret volume and env", "secret", saName)
	}

	// Add container to the spec
	pod.Spec.Containers = append(pod.Spec.Containers, *agentContainer)

	if _, ok := pod.Annotations[constants.AgentShouldInjectAnnotationKey]; ok {
		// Mount the modelDir volume to the pod and model agent container
		err := mountModelDir(pod)
		if err != nil {
			return err
		}
		// Mount the modelConfig volume to the pod and model agent container
		err = mountModelConfig(pod)
		if err != nil {
			return err
		}
	}

	return nil
}

// queueProbeValue is the K-Network-Probe value the agent's health handler accepts
// (knative.dev/serving/pkg/queue.Name). The activator probes queue-proxy with the same header.
const queueProbeValue = "queue"

// retargetReadinessProbe points the httpGet/tcpSocket probes on userPort at the agent port.
// value is a single probe or, with multi-container probes enabled, a list of probes.
// A tcpSocket probe becomes an httpGet probe: the agent answers kubelet-style probes from its
// health handler by running the original probe against the user container, whereas a TCP check
// on the agent port would only show that the agent is listening. That handler only accepts
// requests carrying "K-Network-Probe: queue" (it answers 400 otherwise), so the rewritten probe
// always sends that header. The agent serves plain HTTP, so the rewritten probe always uses the
// HTTP scheme; the agent's own copy of the probe keeps the original scheme for the user container.
// Only numeric ports are matched: Knative writes SERVING_READINESS_PROBE with the port already
// resolved to a number (applyReadinessProbeDefaults in knative.dev/serving), so a named port does
// not reach this point. Probes that are not on userPort (exec, other containers) are left as is.
// gRPC probes are out of scope for now: they stay on the user port, so with a gRPC probe queue-proxy
// can still be ready before the agent listens.
func retargetReadinessProbe(value string, userPort string) (string, bool, error) {
	if strings.TrimSpace(value) == "" {
		return "", false, nil
	}
	var probes []*corev1.Probe
	multi := strings.HasPrefix(strings.TrimSpace(value), "[")
	if multi {
		if err := json.Unmarshal([]byte(value), &probes); err != nil {
			return "", false, fmt.Errorf("failed to parse readiness probes: %w", err)
		}
	} else {
		probe := &corev1.Probe{}
		if err := json.Unmarshal([]byte(value), probe); err != nil {
			return "", false, fmt.Errorf("failed to parse readiness probe: %w", err)
		}
		probes = append(probes, probe)
	}

	agentPort := intstr.FromInt(constants.InferenceServiceDefaultAgentPort)
	changed := false
	for _, probe := range probes {
		switch {
		case probe == nil:
		case probe.HTTPGet != nil && probe.HTTPGet.Port.String() == userPort:
			probe.HTTPGet.Port = agentPort
			probe.HTTPGet.Scheme = corev1.URISchemeHTTP
			probe.HTTPGet.HTTPHeaders = withQueueProbeHeader(probe.HTTPGet.HTTPHeaders)
			changed = true
		case probe.TCPSocket != nil && probe.TCPSocket.Port.String() == userPort:
			probe.HTTPGet = &corev1.HTTPGetAction{
				Path:        "/",
				Port:        agentPort,
				Host:        probe.TCPSocket.Host,
				Scheme:      corev1.URISchemeHTTP,
				HTTPHeaders: withQueueProbeHeader(nil),
			}
			probe.TCPSocket = nil
			changed = true
		}
	}
	if !changed {
		return "", false, nil
	}

	var out []byte
	var err error
	if multi {
		out, err = json.Marshal(probes)
	} else {
		out, err = json.Marshal(probes[0])
	}
	if err != nil {
		return "", false, fmt.Errorf("failed to marshal readiness probe: %w", err)
	}
	return string(out), true, nil
}

// withQueueProbeHeader returns headers with a single "K-Network-Probe: queue" entry appended,
// which makes the agent's health handler run its probe against the user container.
func withQueueProbeHeader(headers []corev1.HTTPHeader) []corev1.HTTPHeader {
	out := make([]corev1.HTTPHeader, 0, len(headers)+1)
	for _, header := range headers {
		if !strings.EqualFold(header.Name, netheader.ProbeKey) {
			out = append(out, header)
		}
	}
	return append(out, corev1.HTTPHeader{Name: netheader.ProbeKey, Value: queueProbeValue})
}

func mountModelDir(pod *corev1.Pod) error {
	if _, ok := pod.Annotations[constants.AgentModelDirAnnotationKey]; ok {
		modelDirVolume := corev1.Volume{
			Name: constants.ModelDirVolumeName,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		}
		// Mount the model dir into agent container
		mountVolumeToContainer(constants.AgentContainerName, pod, modelDirVolume, constants.ModelDir)
		// Mount the model dir into model server container
		mountVolumeToContainer(constants.InferenceServiceContainerName, pod, modelDirVolume, constants.ModelDir)
		return nil
	}
	return fmt.Errorf("can not find %v label", constants.AgentModelConfigVolumeNameAnnotationKey)
}

func mountModelConfig(pod *corev1.Pod) error {
	if modelConfigName, ok := pod.Annotations[constants.AgentModelConfigVolumeNameAnnotationKey]; ok {
		modelConfigVolume := corev1.Volume{
			Name: constants.ModelConfigVolumeName,
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: modelConfigName,
					},
				},
			},
		}
		mountVolumeToContainer(constants.AgentContainerName, pod, modelConfigVolume, constants.ModelConfigDir)
		return nil
	}
	return fmt.Errorf("can not find %v label", constants.AgentModelConfigVolumeNameAnnotationKey)
}

func mountVolumeToContainer(containerName string, pod *corev1.Pod, additionalVolume corev1.Volume, mountPath string) {
	pod.Spec.Volumes = appendVolume(pod.Spec.Volumes, additionalVolume)
	mountedContainers := make([]corev1.Container, 0, len(pod.Spec.Containers))
	for _, container := range pod.Spec.Containers {
		if container.Name == containerName {
			if container.VolumeMounts == nil {
				container.VolumeMounts = []corev1.VolumeMount{}
			}
			container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{
				Name:      additionalVolume.Name,
				ReadOnly:  false,
				MountPath: mountPath,
			})
		}
		mountedContainers = append(mountedContainers, container)
	}
	pod.Spec.Containers = mountedContainers
}

func appendVolume(existingVolumes []corev1.Volume, additionalVolume corev1.Volume) []corev1.Volume {
	if existingVolumes == nil {
		existingVolumes = []corev1.Volume{}
	}
	for _, volume := range existingVolumes {
		if volume.Name == additionalVolume.Name {
			return existingVolumes
		}
	}
	existingVolumes = append(existingVolumes, additionalVolume)
	return existingVolumes
}
