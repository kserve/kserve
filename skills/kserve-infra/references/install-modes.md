# Install modes

Start with [Standard](../assets/helm-values-standard.yaml) for native Deployments. Older versions call this RawDeployment. Check the configured ingress class or Gateway API controller and Gateway references before exposing a service.

Choose [Knative](../assets/helm-values-knative.yaml) when Knative Serving and its networking layer are available and revision-based serving is needed. Verify local and external gateways separately.

These overlays set only the kserve-resources controller default. They do not install networking, cert-manager, runtime definitions or the separate LLMInferenceService charts. Verify webhook certificate issuance and CA injection against the chosen release.
