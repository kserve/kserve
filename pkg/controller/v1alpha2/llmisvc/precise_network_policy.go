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

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"knative.dev/pkg/kmeta"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

// The model-server policy allows the ranges on either side of the KV-event
// port: NetworkPolicy has no "all except one port" form.
const (
	firstTCPPort int32 = 1
	lastTCPPort  int32 = 65535
)

func precisePoolNetworkPolicyName(llmSvc *v1alpha2.LLMInferenceService) string {
	return kmeta.ChildName(llmSvc.GetName(), "-tokenizer-pool")
}

func preciseModelServerNetworkPolicyName(llmSvc *v1alpha2.LLMInferenceService) string {
	return kmeta.ChildName(llmSvc.GetName(), "-kv-events")
}

func (r *LLMISVCReconciler) reconcilePreciseNetworkPolicies(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) error {
	poolPolicy := r.expectedPrecisePoolNetworkPolicy(llmSvc)
	modelPolicy := r.expectedPreciseModelServerNetworkPolicy(llmSvc)

	if !isPreciseRoutingEnabled(llmSvc.Spec) {
		if err := Delete(ctx, r, llmSvc, poolPolicy); err != nil {
			return err
		}
		return Delete(ctx, r, llmSvc, modelPolicy)
	}

	if err := Reconcile(ctx, r, llmSvc, &netv1.NetworkPolicy{}, poolPolicy, semanticNetworkPolicyIsEqual); err != nil {
		return fmt.Errorf("failed to reconcile tokenizer pool NetworkPolicy %s/%s: %w", poolPolicy.Namespace, poolPolicy.Name, err)
	}
	if err := Reconcile(ctx, r, llmSvc, &netv1.NetworkPolicy{}, modelPolicy, semanticNetworkPolicyIsEqual); err != nil {
		return fmt.Errorf("failed to reconcile model-server NetworkPolicy %s/%s: %w", modelPolicy.Namespace, modelPolicy.Name, err)
	}
	return nil
}

func (r *LLMISVCReconciler) expectedPrecisePoolNetworkPolicy(llmSvc *v1alpha2.LLMInferenceService) *netv1.NetworkPolicy {
	labels := TokenizerLabels(llmSvc)
	return &netv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      precisePoolNetworkPolicyName(llmSvc),
			Namespace: llmSvc.Namespace,
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
		},
		Spec: netv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: labels},
			PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress},
			Ingress: []netv1.NetworkPolicyIngressRule{
				{
					From: []netv1.NetworkPolicyPeer{
						{PodSelector: &metav1.LabelSelector{MatchLabels: SchedulerLabels(llmSvc)}},
					},
					Ports: []netv1.NetworkPolicyPort{
						{Protocol: protocolPtr(corev1.ProtocolTCP), Port: portPtr(int32(tokenizerServicePort))},
					},
				},
			},
		},
	}
}

func (r *LLMISVCReconciler) expectedPreciseModelServerNetworkPolicy(llmSvc *v1alpha2.LLMInferenceService) *netv1.NetworkPolicy {
	selector := GetWorkloadLabelSelector(llmSvc.ObjectMeta, &llmSvc.Spec)
	return &netv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      preciseModelServerNetworkPolicyName(llmSvc),
			Namespace: llmSvc.Namespace,
			Labels: map[string]string{
				constants.KubernetesComponentLabelKey: constants.LLMComponentWorkload,
				constants.KubernetesAppNameLabelKey:   llmSvc.Name,
				constants.KubernetesPartOfLabelKey:    constants.LLMInferenceServicePartOfValue,
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(llmSvc, v1alpha2.LLMInferenceServiceGVK),
			},
		},
		Spec: netv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: selector},
			PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress},
			Ingress: []netv1.NetworkPolicyIngressRule{
				{
					// Preserve every existing port. NetworkPolicy has no
					// "all except one port" form, so allow the ranges on
					// either side of the KV-event port.
					Ports: []netv1.NetworkPolicyPort{
						{Protocol: protocolPtr(corev1.ProtocolTCP), Port: portPtr(firstTCPPort), EndPort: endPortPtr(kvEventsSocketPort - 1)},
						{Protocol: protocolPtr(corev1.ProtocolTCP), Port: portPtr(kvEventsSocketPort + 1), EndPort: endPortPtr(lastTCPPort)},
					},
				},
				{
					From: []netv1.NetworkPolicyPeer{
						{PodSelector: &metav1.LabelSelector{MatchLabels: SchedulerLabels(llmSvc)}},
					},
					Ports: []netv1.NetworkPolicyPort{
						{Protocol: protocolPtr(corev1.ProtocolTCP), Port: portPtr(kvEventsSocketPort)},
					},
				},
			},
		},
	}
}

func semanticNetworkPolicyIsEqual(expected, current *netv1.NetworkPolicy) bool {
	return equality.Semantic.DeepDerivative(expected.Spec, current.Spec) &&
		equality.Semantic.DeepDerivative(expected.Labels, current.Labels) &&
		equality.Semantic.DeepDerivative(expected.Annotations, current.Annotations)
}

func protocolPtr(protocol corev1.Protocol) *corev1.Protocol {
	return &protocol
}

func portPtr(port int32) *intstr.IntOrString {
	value := intstr.FromInt32(port)
	return &value
}

func endPortPtr(port int32) *int32 {
	return &port
}
