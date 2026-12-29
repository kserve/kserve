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
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/sets"
	"knative.dev/pkg/kmeta"
	"knative.dev/pkg/network"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/yaml"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/utils"
)

const (
	tokenizerDeploymentContainerName = "main"
	tokenizerServicePort             = 8000
	tokenizerPortName                = "render-http"
	imagePullConfigVersionEnvVar     = "KSERVE_PULL_SECRETS_CONFIG_VERSION"

	storageAllowPatternsEnvVar = "STORAGE_ALLOW_PATTERNS"

	// The pool always loads controller-delivered local assets, so Hub lookups
	// are disabled to keep connected and disconnected behavior identical.
	hubOfflineEnvVar          = "HF_HUB_OFFLINE"
	transformersOfflineEnvVar = "TRANSFORMERS_OFFLINE"
	offlineEnabled            = "1"
)

// assetDownloadStuckReasons are the init-container waiting reasons that mean the
// tokenizer assets will not appear without a spec or cluster change.
var assetDownloadStuckReasons = sets.New("CrashLoopBackOff", "Error", "ImagePullBackOff")

// tokenizerPoolAssetPatterns limits the pool's storage-initializer download to
// the files vLLM render needs: tokenizer, chat-template, config and
// remote-code assets, never model weights. Same JSON form as
// tokenizerOnlyDownload, which the storage initializer parses.
var tokenizerPoolAssetPatterns = corev1.EnvVar{
	Name:  storageAllowPatternsEnvVar,
	Value: `["*.json", "*.jsonl", "*.model", "*.txt", "*.jinja", "*.py"]`,
}

// supportsImagePullSecretInheritance reports whether the tokenizer container opts in to
// inheriting image pull secrets by setting KSERVE_PULL_SECRETS_CONFIG_VERSION to "1".
func supportsImagePullSecretInheritance(container *corev1.Container) bool {
	version, _ := utils.GetEnvVarValue(container.Env, imagePullConfigVersionEnvVar)
	return version == "1"
}

func tokenizerDeploymentName(llmSvc *v1alpha2.LLMInferenceService) string {
	return kmeta.ChildName(llmSvc.GetName(), "-tokenizer")
}

func tokenizerServiceName(llmSvc *v1alpha2.LLMInferenceService) string {
	return kmeta.ChildName(llmSvc.GetName(), "-tokenizer")
}

func tokenizerServiceURL(llmSvc *v1alpha2.LLMInferenceService, enableTLS bool) string {
	scheme := "http"
	if enableTLS {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s.%s.svc.%s:%d",
		scheme,
		tokenizerServiceName(llmSvc),
		llmSvc.GetNamespace(),
		network.GetClusterDomainName(),
		tokenizerServicePort,
	)
}

// TokenizerLabels returns labels for tokenizer resources, distinct from SchedulerLabels.
func TokenizerLabels(llmSvc *v1alpha2.LLMInferenceService) map[string]string {
	return map[string]string{
		constants.KubernetesComponentLabelKey: constants.LLMComponentTokenizer,
		constants.KubernetesAppNameLabelKey:   llmSvc.GetName(),
		constants.KubernetesPartOfLabelKey:    constants.LLMInferenceServicePartOfValue,
	}
}

// isTokenizerEnabled returns true if the standalone tokenizer should be deployed.
// The tokenizer is inferred from plugin presence in the scheduler config:
//   - token-producer plugin detected (primary trigger — directly calls the tokenizer)
//   - legacy precise-prefix-cache-scorer plugin detected (migration path — will be decomposed)
//   - spec.router.scheduler.tokenizer is explicitly set (operational override)
func isTokenizerEnabled(spec v1alpha2.LLMInferenceServiceSpec) bool {
	if spec.Router == nil || spec.Router.Scheduler == nil {
		return false
	}
	if spec.Router.Scheduler.Tokenizer != nil || spec.Router.Scheduler.TokenizerPool != nil {
		return true
	}
	return hasTokenProducerPlugin(spec) || hasPrecisePrefixCachePlugin(spec)
}

// isPreciseRoutingEnabled reports whether the tokenizer-pool stanza opts this
// service into precise prefix cache-aware routing.
func isPreciseRoutingEnabled(spec v1alpha2.LLMInferenceServiceSpec) bool {
	return v1alpha2.IsPreciseRoutingEnabled(spec)
}

func tokenizerPoolSpec(spec v1alpha2.LLMInferenceServiceSpec) *v1alpha2.TokenizerPoolSpec {
	if spec.Router == nil || spec.Router.Scheduler == nil {
		return nil
	}
	return spec.Router.Scheduler.TokenizerPool
}

// inlineSchedulerConfigBytes returns the raw EndpointPickerConfig YAML/JSON for
// this LLMInferenceService. The scheduler config can be supplied two ways:
//
//  1. spec.router.scheduler.config.inline — the dedicated, structured field.
//  2. spec.router.scheduler.template.containers[].args — a user-authored pod
//     template that embeds a literal "--config-text <yaml>" argument pair.
//
// Only "--config-text" (inline YAML) is supported for (2), not "--config-file"
// (a path to a mounted file), since file contents aren't available at this point.
func inlineSchedulerConfigBytes(spec v1alpha2.LLMInferenceServiceSpec) ([]byte, bool) {
	if spec.Router == nil || spec.Router.Scheduler == nil {
		return nil, false
	}
	if spec.Router.Scheduler.Config != nil && spec.Router.Scheduler.Config.Inline != nil {
		return spec.Router.Scheduler.Config.Inline.Raw, true
	}
	if spec.Router.Scheduler.Template != nil {
		if pair := configFlagFromContainers(spec.Router.Scheduler.Template.Containers); pair != nil {
			if _, ok := inlineConfigTextFlags[pair[0]]; ok {
				return []byte(pair[1]), true
			}
		}
	}
	return nil, false
}

// hasTokenProducerPlugin checks if the scheduler config contains the token-producer
// plugin, which requires a standalone tokenizer deployment to serve tokenization
// requests over HTTP (vLLM render endpoint).
func hasTokenProducerPlugin(spec v1alpha2.LLMInferenceServiceSpec) bool {
	raw, ok := inlineSchedulerConfigBytes(spec)
	if !ok {
		return false
	}
	u := unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &u.Object); err != nil {
		return false
	}
	return hasPluginType(u.Object, tokenProducerPlugin)
}

// hasPrecisePrefixCachePlugin checks if the scheduler config contains the legacy
// precise-prefix-cache-scorer plugin (migration trigger).
// hasPreciseProducerPlugin reports whether the effective EndpointPickerConfig
// actually carries the precise producer. A user-supplied scheduler config is
// never rewritten, so opting in through the pool stanza does not by itself put
// the precise plugins in front of the EPP.
func hasPreciseProducerPlugin(spec v1alpha2.LLMInferenceServiceSpec) bool {
	raw, ok := inlineSchedulerConfigBytes(spec)
	if !ok {
		return false
	}
	u := unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &u.Object); err != nil {
		return false
	}

	return hasPluginType(u.Object, precisePrefixCacheProducerPlugin) ||
		hasPluginType(u.Object, precisePrefixCacheScorerPlugin)
}

func hasPrecisePrefixCachePlugin(spec v1alpha2.LLMInferenceServiceSpec) bool {
	raw, ok := inlineSchedulerConfigBytes(spec)
	if !ok {
		return false
	}
	u := unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &u.Object); err != nil {
		return false
	}
	return hasPluginType(u.Object, precisePrefixCacheScorerPlugin)
}

// shouldDeleteTokenizer returns true when tokenizer resources should be cleaned up.
func shouldDeleteTokenizer(llmSvc *v1alpha2.LLMInferenceService) bool {
	return utils.GetForceStopRuntime(llmSvc) ||
		llmSvc.Spec.Router == nil ||
		llmSvc.Spec.Router.Scheduler == nil ||
		llmSvc.Spec.Router.Scheduler.Pool.HasRef() ||
		!isTokenizerEnabled(llmSvc.Spec)
}

func (r *LLMISVCReconciler) reconcileTokenizerDeployment(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	expected, err := r.expectedTokenizerDeployment(ctx, llmSvc)
	if err != nil {
		return fmt.Errorf("failed to build expected tokenizer deployment: %w", err)
	}

	if shouldDeleteTokenizer(llmSvc) {
		if utils.GetForceStopRuntime(llmSvc) {
			llmSvc.MarkTokenizerNotReady("Stopped", "Service is stopped")
		} else {
			llmSvc.MarkTokenizerUnset()
		}
		return Delete(ctx, r, llmSvc, expected)
	}

	if err := Reconcile(ctx, r, llmSvc, &appsv1.Deployment{}, expected, semanticDeploymentIsEqual, PreserveDeploymentReplicas(), PreserveDeploymentSelector()); err != nil {
		return fmt.Errorf("failed to reconcile tokenizer deployment %s/%s: %w", expected.GetNamespace(), expected.GetName(), err)
	}

	return r.propagateComponentDeploymentStatus(ctx, expected, llmSvc.MarkTokenizerReady, llmSvc.MarkTokenizerNotReady)
}

func (r *LLMISVCReconciler) reconcileTokenizerService(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	expected := r.expectedTokenizerService(llmSvc)
	if shouldDeleteTokenizer(llmSvc) {
		return Delete(ctx, r, llmSvc, expected)
	}

	return Reconcile(ctx, r, llmSvc, &corev1.Service{}, expected, semanticServiceIsEqual)
}

func (r *LLMISVCReconciler) updateTokenizerAssetsStatus(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) {
	if !isPreciseRoutingEnabled(llmSvc.Spec) {
		llmSvc.MarkTokenizerAssetsUnset()
		return
	}

	uri := llmSvc.Spec.Model.URI.String()
	storageInitializerDisabled := llmSvc.Spec.StorageInitializer != nil &&
		llmSvc.Spec.StorageInitializer.Enabled != nil && !*llmSvc.Spec.StorageInitializer.Enabled
	if storageInitializerDisabled && !strings.HasPrefix(uri, "pvc://") && !strings.HasPrefix(uri, "oci://") {
		llmSvc.MarkTokenizerAssetsNotReady(v1alpha2.StorageInitializerDisabledReason,
			"The tokenizer pool needs tokenizer assets from %q, but spec.storageInitializer.enabled is false", uri)
		return
	}

	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(llmSvc.Namespace), client.MatchingLabels(TokenizerLabels(llmSvc))); err != nil {
		llmSvc.MarkTokenizerAssetsNotReady(v1alpha2.TokenizerAssetsUnknownReason,
			"Unable to list tokenizer pool pods: %s", err)
		return
	}
	downloaded := false
	for _, pod := range pods.Items {
		for _, status := range pod.Status.InitContainerStatuses {
			if status.Name != constants.StorageInitializerContainerName {
				continue
			}
			if terminated := status.State.Terminated; terminated != nil && terminated.ExitCode == 0 {
				downloaded = true
				continue
			}
			if terminated := status.State.Terminated; terminated != nil && terminated.ExitCode != 0 {
				llmSvc.MarkTokenizerAssetsNotReady(v1alpha2.TokenizerAssetsUnavailableReason,
					"The tokenizer asset download failed in pod %s: %s", pod.Name, terminated.Message)
				return
			}
			if waiting := status.State.Waiting; waiting != nil && assetDownloadStuckReasons.Has(waiting.Reason) {
				llmSvc.MarkTokenizerAssetsNotReady(v1alpha2.TokenizerAssetsUnavailableReason,
					"The tokenizer asset download is not ready in pod %s: %s", pod.Name, waiting.Message)
				return
			}
		}
	}

	if !downloaded {
		llmSvc.MarkTokenizerAssetsNotReady(v1alpha2.TokenizerAssetsPendingReason,
			"Waiting for a tokenizer pool pod to finish downloading the tokenizer assets")
		return
	}

	llmSvc.MarkTokenizerAssetsReady()
}

func (r *LLMISVCReconciler) expectedTokenizerDeployment(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (*appsv1.Deployment, error) {
	labels := TokenizerLabels(llmSvc)
	replicas := int32(1)
	pool := tokenizerPoolSpec(llmSvc.Spec)
	if pool != nil && pool.Replicas != nil {
		replicas = *pool.Replicas
	}

	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      tokenizerDeploymentName(llmSvc),
			Namespace: llmSvc.GetNamespace(),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
			Labels: labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			// The tokenizer takes no user-supplied labels, so its selector is the
			// identity labels alone.
			Selector: &metav1.LabelSelector{
				MatchLabels: deploymentSelectorLabels(labels, nil),
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: maps.Clone(labels),
				},
			},
		},
	}

	// If the tokenizer isn't enabled, reconcileTokenizerDeployment only needs `d`'s
	// identity to Delete it -- skip building a pod spec with no container to attach to.
	if shouldDeleteTokenizer(llmSvc) {
		return d, nil
	}

	// The tokenizer downloads and mounts the base-model cache exactly like the
	// main workload, so its pod template must carry the same cache metadata:
	// the internal cache-policy and wait-intent annotations and the
	// base-model cache labels let the pod mutator's gate hold a replacement
	// tokenizer pod (an existing ReplicaSet recreating it after the claim was
	// recreated empty) until the import completes, instead of mounting the
	// incomplete claim.
	propagateLocalModelCacheMetadata(llmSvc, &d.Spec.Template)

	// Build the pod spec from the merged tokenizer template
	if llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil && llmSvc.Spec.Router.Scheduler.Tokenizer != nil &&
		llmSvc.Spec.Router.Scheduler.Tokenizer.Template != nil {
		d.Spec.Template.Spec = *llmSvc.Spec.Router.Scheduler.Tokenizer.Template.DeepCopy()
	}

	if container := utils.GetContainerWithName(&d.Spec.Template.Spec, tokenizerDeploymentContainerName); container != nil {
		if pool != nil {
			if pool.Resources != nil {
				container.Resources = *pool.Resources.DeepCopy()
			}
			utils.AddOrReplaceEnv(container, hubOfflineEnvVar, offlineEnabled)
			utils.AddOrReplaceEnv(container, transformersOfflineEnvVar, offlineEnabled)
		}
		if supportsComponentTracing(container) {
			injectTokenizerTracing(llmSvc.Spec.Tracing, llmSvc.Namespace, llmSvc.Name, container)
		}
	}

	// Fetch the current deployment before resolving the ServiceAccount so
	// tokenizer Pods retain their identity on upgrade. The main workload's
	// ServiceAccount is a fallback at creation only.
	curr := &appsv1.Deployment{}
	currFound := false
	if err := r.Get(ctx, client.ObjectKeyFromObject(d), curr); err != nil {
		if !apierrors.IsNotFound(err) {
			return d, fmt.Errorf("failed to get current tokenizer deployment %s/%s: %w", d.GetNamespace(), d.GetName(), err)
		}
	} else {
		currFound = true
	}

	// The tokenizer downloads model files, so it runs with the
	// ServiceAccount its template names, the one an already-running
	// tokenizer uses, or — at creation only — the main workload's.
	// Resolution: the tokenizer template, then the deployed
	// ServiceAccount, then the main template and the main worker.
	tokenizerServiceAccountName := d.Spec.Template.Spec.ServiceAccountName
	if tokenizerServiceAccountName == "" && currFound {
		tokenizerServiceAccountName = curr.Spec.Template.Spec.ServiceAccountName
	} else if tokenizerServiceAccountName == "" {
		if llmSvc.Spec.Template != nil && llmSvc.Spec.Template.ServiceAccountName != "" {
			tokenizerServiceAccountName = llmSvc.Spec.Template.ServiceAccountName
		} else if llmSvc.Spec.Worker != nil && llmSvc.Spec.Worker.ServiceAccountName != "" {
			tokenizerServiceAccountName = llmSvc.Spec.Worker.ServiceAccountName
		}
	}
	if tokenizerServiceAccountName != "" && tokenizerServiceAccountName != curr.Spec.Template.Spec.ServiceAccountName {
		// Validate the ServiceAccount before assigning a new identity to the
		// tokenizer Deployment. Storage-specific credential lookup runs when
		// the storage initializer is configured.
		tokenizerServiceAccount := &corev1.ServiceAccount{}
		if err := r.Get(ctx, types.NamespacedName{
			Name:      tokenizerServiceAccountName,
			Namespace: llmSvc.Namespace,
		}, tokenizerServiceAccount); err != nil {
			return d, fmt.Errorf("failed to fetch tokenizer service account %s/%s: %w",
				llmSvc.Namespace, tokenizerServiceAccountName, err)
		}
	}
	d.Spec.Template.Spec.ServiceAccountName = tokenizerServiceAccountName

	// ModelScope downloads use the tokenizer Pod's ServiceAccount. Keep the
	// scheduler credentials for existing storage backends so their tokenizer
	// credentials are preserved on upgrade.
	var existingServiceAccount *corev1.ServiceAccount
	if !strings.HasPrefix(llmSvc.Spec.Model.URI.String(), constants.MsURIPrefix) &&
		llmSvc.Spec.Router != nil && llmSvc.Spec.Router.Scheduler != nil &&
		llmSvc.Spec.Router.Scheduler.Template != nil && llmSvc.Spec.Router.Scheduler.Template.ServiceAccountName != "" {
		existingServiceAccount = &corev1.ServiceAccount{}
		err := r.Get(ctx, types.NamespacedName{
			Name:      llmSvc.Spec.Router.Scheduler.Template.ServiceAccountName,
			Namespace: llmSvc.Namespace,
		}, existingServiceAccount)
		if err != nil {
			if !apierrors.IsNotFound(err) {
				return d, fmt.Errorf("failed to fetch scheduler service account %s/%s: %w",
					llmSvc.Namespace, llmSvc.Spec.Router.Scheduler.Template.ServiceAccountName, err)
			}
			existingServiceAccount = nil
		}
	}

	if container := utils.GetContainerWithName(&d.Spec.Template.Spec, tokenizerDeploymentContainerName); container != nil &&
		supportsImagePullSecretInheritance(container) && len(d.Spec.Template.Spec.ImagePullSecrets) == 0 {
		imagePullSecrets, err := r.inheritedTokenizerImagePullSecrets(ctx, llmSvc, &d.Spec.Template.Spec)
		if err != nil {
			return d, err
		}
		d.Spec.Template.Spec.ImagePullSecrets = imagePullSecrets
	}

	config, err := r.loadConfig(ctx)
	if err != nil {
		return d, fmt.Errorf("failed to load config for tokenizer deployment: %w", err)
	}

	modelPath := path.Join(constants.DefaultModelLocalMountPath, "base")
	if err := r.attachModelArtifacts(ctx, existingServiceAccount, llmSvc, curr.Spec.Template.Spec, &d.Spec.Template.Spec, config, tokenizerDeploymentContainerName, modelPath, constants.LLMISVCSchedulerAttachesLoRA); err != nil {
		return d, fmt.Errorf("failed to attach model artifacts to tokenizer deployment: %w", err)
	}
	// The standalone tokenizer's main container only needs tokenizer files.
	init := utils.GetInitContainerWithName(&d.Spec.Template.Spec, constants.StorageInitializerContainerName)
	if init != nil {
		if pool != nil {
			// AddEnvVars keeps an explicit value: a user who widened the
			// patterns to pull an extra asset must not lose it on reconcile.
			utils.AddEnvVars(init, []corev1.EnvVar{*tokenizerPoolAssetPatterns.DeepCopy()})
		} else if len(init.Args) > 0 && strings.HasPrefix(init.Args[0], constants.MsURIPrefix) {
			utils.AddEnvVars(init, []corev1.EnvVar{*tokenizerOnlyDownload.DeepCopy()})
		}
	}

	log.FromContext(ctx).V(2).Info("Expected tokenizer deployment", "deployment", d)
	return d, nil
}

// inheritedTokenizerImagePullSecrets returns the image pull secrets of the scheduler
// template, then those of the main workload template, then those of the ServiceAccount
// the tokenizer Pod runs as (its template ServiceAccount, or the namespace's default one),
// each secret listed once. It returns nil when neither template has a list.
func (r *LLMISVCReconciler) inheritedTokenizerImagePullSecrets(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService, tokenizerPodSpec *corev1.PodSpec) ([]corev1.LocalObjectReference, error) {
	var inherited []corev1.LocalObjectReference
	appendMissing := func(secrets []corev1.LocalObjectReference) {
		for _, secret := range secrets {
			if !slices.ContainsFunc(inherited, func(s corev1.LocalObjectReference) bool { return s.Name == secret.Name }) {
				inherited = append(inherited, secret)
			}
		}
	}
	if schedulerTemplate := llmSvc.Spec.Router.Scheduler.Template; schedulerTemplate != nil {
		appendMissing(schedulerTemplate.ImagePullSecrets)
	}
	if llmSvc.Spec.Template != nil {
		appendMissing(llmSvc.Spec.Template.ImagePullSecrets)
	}
	if len(inherited) == 0 {
		return nil, nil
	}

	serviceAccountName := tokenizerPodSpec.ServiceAccountName
	if serviceAccountName == "" {
		serviceAccountName = constants.LLMISVCDefaultServiceAccountName
	}
	serviceAccount := &corev1.ServiceAccount{}
	if err := r.Get(ctx, types.NamespacedName{Name: serviceAccountName, Namespace: llmSvc.Namespace}, serviceAccount); err != nil {
		if apierrors.IsNotFound(err) {
			return inherited, nil
		}
		return nil, fmt.Errorf("failed to fetch tokenizer service account %s/%s: %w",
			llmSvc.Namespace, serviceAccountName, err)
	}
	// ServiceAccount admission adds the ServiceAccount's image pull secrets only to Pods
	// without a list, so they are carried into the inherited list here.
	appendMissing(serviceAccount.ImagePullSecrets)
	return inherited, nil
}

func (r *LLMISVCReconciler) expectedTokenizerService(llmSvc *v1alpha2.LLMInferenceService) *corev1.Service {
	labels := TokenizerLabels(llmSvc)
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      tokenizerServiceName(llmSvc),
			Namespace: llmSvc.GetNamespace(),
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: labels,
			Ports: []corev1.ServicePort{
				{
					Name:       tokenizerPortName,
					Port:       tokenizerServicePort,
					TargetPort: intstr.FromString(tokenizerPortName),
					Protocol:   corev1.ProtocolTCP,
				},
			},
		},
	}
}
