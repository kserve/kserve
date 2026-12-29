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
	"slices"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	"knative.dev/pkg/kmeta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
)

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

	if !isPreciseRoutingEnabled(llmSvc.Spec) {
		if err := Delete(ctx, r, llmSvc, poolPolicy); err != nil {
			return err
		}
		return Delete(ctx, r, llmSvc, r.preciseModelServerNetworkPolicyMeta(llmSvc))
	}

	modelPolicy, err := r.expectedPreciseModelServerNetworkPolicy(ctx, llmSvc)
	if err != nil {
		return err
	}

	if err := Reconcile(ctx, r, llmSvc, &netv1.NetworkPolicy{}, poolPolicy, semanticNetworkPolicyIsEqual); err != nil {
		return fmt.Errorf("failed to reconcile tokenizer pool NetworkPolicy %s/%s: %w", poolPolicy.Namespace, poolPolicy.Name, err)
	}
	if err := Reconcile(ctx, r, llmSvc, &netv1.NetworkPolicy{}, modelPolicy, semanticNetworkPolicyIsEqual); err != nil {
		return fmt.Errorf("failed to reconcile model-server NetworkPolicy %s/%s: %w", modelPolicy.Namespace, modelPolicy.Name, err)
	}
	return nil
}

// Depends on the CNI exempting host-to-pod traffic: the pool's readiness probe
// comes from the kubelet, whose node address a NetworkPolicy peer cannot name.
// On a CNI enforcing host policy the probe is dropped and the pool never
// reports Ready.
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

// preciseModelServerNetworkPolicyMeta is the model-server policy without a spec:
// enough to delete it, and the base the expected policy is built on.
func (r *LLMISVCReconciler) preciseModelServerNetworkPolicyMeta(llmSvc *v1alpha2.LLMInferenceService) *netv1.NetworkPolicy {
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
	}
}

// expectedPreciseModelServerNetworkPolicy restricts the KV-event ports to the
// EPP. NetworkPolicy can only allow, so restricting them isolates the pods and
// every other port must be allowed back:
//
//	rule 1: any source -> every port outside the KV-event ranges
//	rule 2: EPP pods   -> the KV-event ranges
//
// Rule 1 is left out when another ingress policy already selects the pods:
// they are isolated already, and rule 1 would widen what that policy allows.
func (r *LLMISVCReconciler) expectedPreciseModelServerNetworkPolicy(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (*netv1.NetworkPolicy, error) {
	isolated, err := r.modelServersIsolated(ctx, llmSvc)
	if err != nil {
		return nil, err
	}

	ranges := kvEventsPortRanges(llmSvc.Spec)
	eppRule := netv1.NetworkPolicyIngressRule{
		From: []netv1.NetworkPolicyPeer{
			{PodSelector: &metav1.LabelSelector{MatchLabels: SchedulerLabels(llmSvc)}},
		},
		Ports: tcpPorts(ranges),
	}
	rules := []netv1.NetworkPolicyIngressRule{eppRule}
	if !isolated {
		rules = append([]netv1.NetworkPolicyIngressRule{{Ports: portsOutside(ranges)}}, rules...)
	}

	policy := r.preciseModelServerNetworkPolicyMeta(llmSvc)
	policy.Spec = netv1.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{MatchLabels: GetWorkloadLabelSelector(llmSvc.ObjectMeta, &llmSvc.Spec)},
		PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress},
		Ingress:     rules,
	}

	return policy, nil
}

// modelServersIsolated reports whether an ingress NetworkPolicy this service
// does not own already selects its model-server pods. Live pods are checked
// along with the labels every model-server pod carries, so a namespace
// default-deny is seen before the first pod exists.
//
// Known limitation: cluster-scoped policies (AdminNetworkPolicy, CNI-specific
// kinds) are not visible here.
func (r *LLMISVCReconciler) modelServersIsolated(ctx context.Context, llmSvc *v1alpha2.LLMInferenceService) (bool, error) {
	policies := &netv1.NetworkPolicyList{}
	if err := r.List(ctx, policies, client.InNamespace(llmSvc.Namespace)); err != nil {
		return false, fmt.Errorf("failed to list NetworkPolicies in %s: %w", llmSvc.Namespace, err)
	}

	selector := GetWorkloadLabelSelector(llmSvc.ObjectMeta, &llmSvc.Spec)
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(llmSvc.Namespace), client.MatchingLabels(selector)); err != nil {
		return false, fmt.Errorf("failed to list model-server pods in %s: %w", llmSvc.Namespace, err)
	}

	predicted := labels.Merge(selector, llmSvc.Spec.Labels)
	labelSets := []labels.Set{predicted}
	for i := range pods.Items {
		labelSets = append(labelSets, pods.Items[i].Labels)
	}

	for i := range policies.Items {
		policy := &policies.Items[i]
		if metav1.IsControlledBy(policy, llmSvc) || policy.Name == preciseModelServerNetworkPolicyName(llmSvc) || !appliesToIngress(policy) {
			continue
		}
		podSelector, err := metav1.LabelSelectorAsSelector(&policy.Spec.PodSelector)
		if err != nil {
			continue
		}
		for _, set := range labelSets {
			if podSelector.Matches(set) {
				return true, nil
			}
		}
	}

	return false, nil
}

// enqueueOnNetworkPolicyChange maps any NetworkPolicy event to the services in
// its namespace that use precise routing: a policy appearing or disappearing
// can isolate their model servers or stop isolating them.
func (r *LLMISVCReconciler) enqueueOnNetworkPolicyChange(ctx context.Context, obj client.Object) []reconcile.Request {
	services := &v1alpha2.LLMInferenceServiceList{}
	if err := r.List(ctx, services, client.InNamespace(obj.GetNamespace())); err != nil {
		log.FromContext(ctx).Error(err, "Failed to list LLMInferenceServices for NetworkPolicy change", "namespace", obj.GetNamespace())
		return nil
	}

	var requests []reconcile.Request
	for i := range services.Items {
		svc := &services.Items[i]
		if !isPreciseRoutingEnabled(svc.Spec) {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(svc)})
	}

	return requests
}

// appliesToIngress follows the API default: an unset policyTypes always
// includes Ingress.
func appliesToIngress(policy *netv1.NetworkPolicy) bool {
	return len(policy.Spec.PolicyTypes) == 0 || slices.Contains(policy.Spec.PolicyTypes, netv1.PolicyTypeIngress)
}

// tcpPorts lists the KV-event ranges as NetworkPolicy ports.
func tcpPorts(ranges []kvEventsPortRange) []netv1.NetworkPolicyPort {
	ports := make([]netv1.NetworkPolicyPort, 0, len(ranges))
	for _, r := range ranges {
		ports = append(ports, portSpan(corev1.ProtocolTCP, r.first, r.last))
	}

	return ports
}

// portsOutside lists every port of every protocol outside the KV-event ranges.
// UDP and SCTP are included because this policy may be the first to select
// these pods: listing TCP alone would silently drop the other two.
func portsOutside(ranges []kvEventsPortRange) []netv1.NetworkPolicyPort {
	ports := []netv1.NetworkPolicyPort{}
	next := firstTCPPort
	for _, r := range ranges {
		if r.first > next {
			ports = append(ports, portSpan(corev1.ProtocolTCP, next, r.first-1))
		}
		next = r.last + 1
	}
	if next <= lastTCPPort {
		ports = append(ports, portSpan(corev1.ProtocolTCP, next, lastTCPPort))
	}

	// ZMQ is TCP-only, so the other protocols keep their whole range.
	for _, protocol := range []corev1.Protocol{corev1.ProtocolUDP, corev1.ProtocolSCTP} {
		ports = append(ports, portSpan(protocol, firstTCPPort, lastTCPPort))
	}

	return ports
}

func portSpan(protocol corev1.Protocol, first, last int32) netv1.NetworkPolicyPort {
	port := netv1.NetworkPolicyPort{Protocol: protocolPtr(protocol), Port: portPtr(first)}
	if last > first {
		port.EndPort = endPortPtr(last)
	}

	return port
}

func semanticNetworkPolicyIsEqual(expected, current *netv1.NetworkPolicy) bool {
	return equality.Semantic.DeepEqual(expected.Spec, current.Spec) &&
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
