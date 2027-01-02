# Locate the failing layer

| Symptom | Next check |
| --- | --- |
| Unknown resource kind | Verify context and served CRD version with kserve-infra |
| Predictor pending | Inspect scheduling events for GPU requests or unbound claims |
| Storage initializer fails | Verify URI, service account and artifact permissions with kserve-workload |
| Pod ready, model unavailable | Check protocol and registered name. OpenAI-compatible servers may expose /v1/models instead of V2 readiness |
| Local model ready, external request fails | Compare the advertised host and path with route acceptance and backend references |

A successful readiness check does not measure first-inference latency.
