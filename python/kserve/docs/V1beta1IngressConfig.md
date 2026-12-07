# V1beta1IngressConfig

## Properties
Name | Type | Description | Notes
------------ | ------------- | ------------- | -------------
**additional_ingress_domains** | **list[str]** |  | [optional] 
**disable_http_route_timeout** | **bool** |  | [optional] 
**disable_ingress_creation** | **bool** |  | [optional] 
**disable_istio_virtual_host** | **bool** |  | [optional] 
**domain_template** | **str** |  | [optional] 
**enable_gateway_api** | **bool** |  | [optional] 
**enable_llm_inference_service_tls** | **bool** |  | [optional] 
**http_route_max_shards** | **int** | HTTPRouteMaxShards is the default for how many managed HTTPRoutes an LLMInferenceService inline route may be sharded into. Defaults to 1, so sharding is opt-in; a service overrides it in either direction with serving.kserve.io/httproute-max-shards. | [optional] 
**ingress_class_name** | **str** |  | [optional] 
**ingress_domain** | **str** |  | [optional] 
**ingress_gateway** | **str** |  | [optional] 
**knative_local_gateway_service** | **str** |  | [optional] 
**kserve_ingress_gateway** | **str** |  | [optional] 
**llm_inference_service_tls_cipher_suites** | **str** | LLMInferenceServiceTLSCipherSuites configures TLS 1.2 cipher suites using Go/IANA names; values are translated to OpenSSL names for vLLM. | [optional] 
**llm_inference_service_tls_min_version** | **str** | LLMInferenceServiceTLSMinVersion configures the minimum TLS version for Go-based LLMISVC components. vLLM does not expose a minimum-version option. | [optional] 
**local_gateway** | **str** |  | [optional] 
**local_gateway_service** | **str** |  | [optional] 
**lora_model_routing_strategy** | **str** | LoRAModelRoutingStrategy selects how LLMInferenceService LoRA adapter expansion represents model identities in generated HTTPRoutes: \&quot;exact\&quot; (the default) or \&quot;regex\&quot;, compared case-insensitively. Any other value fails config loading like the other ingress keys. | [optional] 
**model_based_routing_header_name** | **str** |  | [optional] 
**model_based_routing_mode** | **str** |  | [optional] 
**path_template** | **str** |  | [optional] 
**route_rule_naming** | **str** | RouteRuleNaming is \&quot;preset\&quot; (the default) or \&quot;unique\&quot;, which suffixes the LLMInferenceService HTTPRoute rule names per service. An unsupported value sets HTTPRoutesReady&#x3D;False on the services that use it. | [optional] 
**url_scheme** | **str** |  | [optional] 

[[Back to Model list]](../README.md#documentation-for-models) [[Back to API list]](../README.md#documentation-for-api-endpoints) [[Back to README]](../README.md)


