# Copyright 2026 The KServe Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#    http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Inline routes sharded across several managed HTTPRoutes, on a real gateway.

What envtest cannot show: the cap as the installed webhook enforces it, and
how a real gateway serves rules spread over several HTTPRoutes:

* cap at admission: an inline route that needs more HTTPRoutes than the cap
  allows is refused when it is written, not admitted and left without a route.
* boundary tie: two rules that tie on precedence and do different things sit
  at the shard boundary; they must land in one HTTPRoute so list order still
  decides, and the gateway must keep serving the first one.
* LoRA adapters past one HTTPRoute: a preset service whose adapters outgrow
  one HTTPRoute and shrink back. Every model that is served before and after
  an edit must keep answering through it, the pod roll included, and no rule
  but the split one may change HTTPRoute or rule index.
* resharding under traffic: edits that move rules to other shards, back, and
  down to one HTTPRoute again. Each write of a shard lands on its own, so
  requests may fail while an edit is applied; once it is, every rule must be
  served by the rule it names, status must list exactly the stored shards,
  and no shard may be left over.

The rules are built from the rule the controller renders for the service, so
the backend and any rewrite stay whatever the installed presets produce.
"""

import copy
import json
import os
from urllib.parse import urlparse

import pytest
import requests
from kserve import KServeClient, constants
from kubernetes import client

from .diagnostic import collect_diagnostics
from .fixtures import (
    LORA_EXACT_STRATEGY_MAX_ADAPTERS,
    LORA_PVC_STORAGE_NAME,
    create_pvc,
    inject_k8s_proxy,
)
from .logging import log_execution, logger
from .test_llm_inference_service import (
    KSERVE_PLURAL_LLMINFERENCESERVICE,
    MODEL_ROUTING_HEADER,
    TestCase,
    create_llmisvc,
    get_llm_service_url,
    get_llmisvc,
    get_managed_httproutes,
    maybe_delete_llmisvc,
    publisher_model,
    wait_for,
    wait_for_llm_isvc_ready,
)
from ..common.http_retry import post_with_retry
from ..common.utils import KSERVE_NAMESPACE

MAX_SHARDS_ANNOTATION = "serving.kserve.io/httproute-max-shards"
RULE_HEADER = "x-kserve-e2e-rule"
MODEL = "facebook/opt-125m"
PAYLOAD = {"model": MODEL, "prompt": "hi", "max_tokens": 1}
BASE_REFS = [
    "router-with-managed-route",
    "model-fb-opt-125m",
    "workload-llmd-simulator",
]
# One HTTPRoute holds at most 16 rules (Gateway API v1.5).
RULES_PER_ROUTE = 16
# How long an edit may take to be served. An edit elsewhere on the Gateway that
# renames a rule holds back new clusters on Envoy Gateway (see _set_inline_rules)
# for 15 s, 30 s when another edit lands in the hold.
CUTOVER_DEADLINE = 60
# Responses per probed rule once an edit is served; every one must be right.
STABLE_SAMPLES = 50

LORA_STRATEGY_ANNOTATION = "serving.kserve.io/lora-model-routing-strategy"
# Exact routing gives v1-model-routing 8 matches per model and a rule holds 64,
# so more adapters split it, and its two parts cannot share an HTTPRoute. With
# two more, the /v1/messages matches of the last seven adapters move.
LORA_GROWN = LORA_EXACT_STRATEGY_MAX_ADAPTERS + 2
# The rule exact LoRA routing splits. The other rules keep their HTTPRoute and
# rule index across the split, which Envoy Gateway needs: a request can get a
# 503 on a rule index an HTTPRoute has just gained or lost.
LORA_SPLIT_RULE = "v1-model-routing"
# An adapter edit rolls the workload, as the adapters are in its args.
LORA_DEADLINE = 180
# Copied from the response body by _report_model, so the traffic driver keeps it.
SEEN_MODEL_HEADER = "x-kserve-e2e-model"

pytestmark = pytest.mark.llmisvc_serial


def _kserve_client():
    inject_k8s_proxy()
    return KServeClient(
        config_file=os.environ.get("KUBECONFIG", "~/.kube/config"),
        client_configuration=client.Configuration(),
    )


def _rendered_route(kserve_client, llm_service):
    """The single managed HTTPRoute the presets render for the service."""

    def one_route():
        routes = get_managed_httproutes(
            kserve_client, llm_service.metadata.name, llm_service.metadata.namespace
        )
        assert len(routes) == 1, f"expected one managed HTTPRoute, got {len(routes)}"
        assert routes[0]["spec"].get("rules"), "managed HTTPRoute has no rules yet"
        return routes[0]

    return wait_for(one_route, timeout=300, interval=5)


def _filler(template, index):
    """A rule on its own path that no test request hits.

    The path sits one segment below the serving rule's path. The controller
    advertises the shallowest service-backed path as the status URL, so a
    top-level filler path such as /kserve-e2e-filler-00 would become the URL
    the test sends traffic to.
    """
    rule = copy.deepcopy(template)
    rule.pop("name", None)
    base = "/"
    for match in template.get("matches") or []:
        path = match.get("path") or {}
        if path.get("type", "PathPrefix") == "PathPrefix" and path.get("value"):
            base = path["value"]
            break
    rule["matches"] = [
        {
            "path": {
                "type": "PathPrefix",
                "value": f"{base.rstrip('/')}/kserve-e2e-filler-{index:02d}",
            }
        }
    ]
    return rule


def _service_url(kserve_client, llm_service):
    """The completions URL, read before any inline rules are set.

    Once the test owns the route spec, the advertised URL follows whatever
    paths the inline rules carry, so it is captured from the rendered route.
    """
    return get_llm_service_url(kserve_client, llm_service) + "/v1/completions"


def _tagged(template, tag, trailing_slash=None):
    """A copy of the serving rule that adds RULE_HEADER=tag to responses.

    With trailing_slash set, every PathPrefix value other than "/" gets (True)
    or loses (False) its trailing slash.
    """
    rule = copy.deepcopy(template)
    rule.pop("name", None)
    for match in rule.get("matches") or []:
        path = match.get("path")
        if (
            trailing_slash is None
            or not path
            or path.get("type", "PathPrefix") != "PathPrefix"
        ):
            continue
        value = path.get("value", "/")
        if value != "/":
            value = value.rstrip("/")
            path["value"] = value + "/" if trailing_slash else value
    filters = rule.setdefault("filters", [])
    modifier = next(
        (f for f in filters if f.get("type") == "ResponseHeaderModifier"), None
    )
    if modifier is None:
        modifier = {"type": "ResponseHeaderModifier", "responseHeaderModifier": {}}
        filters.append(modifier)
    modifier["responseHeaderModifier"].setdefault("set", []).append(
        {"name": RULE_HEADER, "value": tag}
    )
    return rule


def _set_inline_rules(kserve_client, llm_service, route, rules, annotations=None):
    # Envoy Gateway builds a cluster per rule index and keeps the rule's name in it,
    # so renaming the rule at an index modifies that cluster. Envoy then waits up to
    # 15 s for it to warm and holds back every cluster added meanwhile, for every
    # route on the Gateway. Keeping the preset's names on the leading rules, which
    # stay in shard 0, renames nothing.
    names = [rule.get("name") for rule in route["spec"]["rules"]]
    rules = [
        dict(rule, name=names[i]) if i < len(names) and names[i] else rule
        for i, rule in enumerate(rules)
    ]
    body = {
        "spec": {
            **({"annotations": annotations} if annotations else {}),
            "router": {
                "route": {
                    "http": {
                        "spec": {
                            "parentRefs": route["spec"].get("parentRefs", []),
                            "rules": rules,
                        }
                    }
                }
            },
        }
    }
    kserve_client.api_instance.patch_namespaced_custom_object(
        constants.KSERVE_GROUP,
        llm_service.api_version.split("/")[1],
        llm_service.metadata.namespace,
        KSERVE_PLURAL_LLMINFERENCESERVICE,
        llm_service.metadata.name,
        body,
    )


def _wait_for_shards(kserve_client, llm_service, count, check=None):
    def shards():
        routes = get_managed_httproutes(
            kserve_client, llm_service.metadata.name, llm_service.metadata.namespace
        )
        assert len(routes) == count, (
            f"expected {count} managed HTTPRoutes, got {len(routes)}"
        )
        if check:
            check(routes)
        return routes

    return wait_for(shards, timeout=300, interval=3)


def _shards_holding(routes, tag):
    """The shard indexes that hold a rule setting RULE_HEADER=tag."""
    # Shard 0 has no suffix and "-10" sorts after "-9".
    names = sorted((r["metadata"]["name"] for r in routes), key=lambda n: (len(n), n))
    by_name = {r["metadata"]["name"]: r for r in routes}
    return [
        index
        for index, name in enumerate(names)
        if any(
            h.get("name") == RULE_HEADER and h.get("value") == tag
            for rule in by_name[name]["spec"].get("rules", [])
            for f in rule.get("filters") or []
            for h in (f.get("responseHeaderModifier") or {}).get("set", [])
        )
    ]


def _assert_status(kserve_client, llm_service, routes):
    # v1alpha2: status.router does not survive conversion to v1alpha1.
    status = get_llmisvc(
        kserve_client,
        llm_service.metadata.name,
        llm_service.metadata.namespace,
        "v1alpha2",
    ).get("status", {})
    listed = sorted(
        ref["name"]
        for gateway in (status.get("router") or {}).get("gateways", [])
        for ref in gateway.get("httpRoutes", [])
    )
    stored = sorted(r["metadata"]["name"] for r in routes)
    assert listed == stored, f"status lists {listed}, stored {stored}"


def _served_rule(url):
    """The rule that served a completion; a 404 or 503 is not retried."""
    response = post_with_retry(
        url, json_data=PAYLOAD, timeout=10, retry_status_codes=()
    )
    assert response.status_code == 200, f"{response.status_code} {response.text[:200]}"
    assert response.json().get("choices"), f"no completion: {response.text[:200]}"
    return response.headers.get(RULE_HEADER)


def _completion(url):
    return post_with_retry(
        url,
        json_data={"model": MODEL, "prompt": "hi", "max_tokens": 1},
        timeout=30,
    )


def _with_service(test_case, annotation, body):
    kserve_client = _kserve_client()
    llm_service = test_case.llm_service
    if annotation:
        llm_service.spec.setdefault("annotations", {})[MAX_SHARDS_ANNOTATION] = (
            annotation
        )
    test_failed = False
    try:
        create_llmisvc(kserve_client, llm_service)
        wait_for_llm_isvc_ready(kserve_client, llm_service)
        body(kserve_client, llm_service)
    except Exception:
        test_failed = True
        collect_diagnostics(
            llm_service.metadata.name,
            llm_service.metadata.namespace,
            kserve_client=kserve_client,
        )
        raise
    finally:
        maybe_delete_llmisvc(kserve_client, llm_service, test_failed)


def _cluster_max_shards(kserve_client):
    """httpRouteMaxShards from the cluster's ingress config, 1 when unset.

    Clamped to 1..16 like the controller does, so the test expects the cap the
    controller enforces.
    """
    cm = kserve_client.core_api.read_namespaced_config_map(
        "inferenceservice-config", KSERVE_NAMESPACE
    )
    value = int(json.loads(cm.data["ingress"]).get("httpRouteMaxShards", 1))
    return min(max(value, 1), 16)


@pytest.mark.cluster_cpu
@pytest.mark.cluster_single_node
@pytest.mark.llmd_simulator
@pytest.mark.parametrize("test_case", [TestCase(base_refs=BASE_REFS)], indirect=True)
@log_execution
def test_route_sharding_cap_at_admission(test_case):
    """Rules past the cap are refused at admission and admitted with a higher cap."""
    cap = _cluster_max_shards(_kserve_client())
    if cap >= 16:
        pytest.skip(f"httpRouteMaxShards is {cap}, no annotation can raise it")

    def body(kserve_client, llm_service):
        route = _rendered_route(kserve_client, llm_service)
        url = _service_url(kserve_client, llm_service)
        template = route["spec"]["rules"][0]
        # One rule more than cap HTTPRoutes hold: head opens shard 0, serving
        # closes the last shard.
        head = _tagged(_filler(template, 0), "head")
        fillers = [_filler(template, i) for i in range(1, cap * RULES_PER_ROUTE)]
        rules = [head, *fillers, _tagged(template, "serving")]

        with pytest.raises(client.rest.ApiException) as refused:
            _set_inline_rules(kserve_client, llm_service, route, rules)
        assert refused.value.status == 422, refused.value
        reason = f"httpRouteMaxShards in the inferenceservice-config ConfigMap allows {cap} HTTPRoutes"
        assert reason in refused.value.body, refused.value.body

        _set_inline_rules(
            kserve_client,
            llm_service,
            route,
            rules,
            {MAX_SHARDS_ANNOTATION: str(cap + 1)},
        )
        _wait_for_shards(
            kserve_client,
            llm_service,
            cap + 1,
            lambda routes: _assert_status(kserve_client, llm_service, routes),
        )
        wait_for_llm_isvc_ready(kserve_client, llm_service)

        def served_from_both_ends():
            head_url = f"{url}/kserve-e2e-filler-00"
            assert [_served_rule(head_url), _served_rule(url)] == ["head", "serving"]

        wait_for(served_from_both_ends, timeout=CUTOVER_DEADLINE, interval=1)

    _with_service(test_case, None, body)


@pytest.mark.cluster_cpu
@pytest.mark.cluster_single_node
@pytest.mark.llmd_simulator
@pytest.mark.parametrize("test_case", [TestCase(base_refs=BASE_REFS)], indirect=True)
@log_execution
def test_route_sharding_boundary_tie(test_case):
    """Rules that tie at the shard boundary stay in one HTTPRoute, first wins."""

    def body(kserve_client, llm_service):
        route = _rendered_route(kserve_client, llm_service)
        url = _service_url(kserve_client, llm_service)
        template = route["spec"]["rules"][0]
        fillers = [_filler(template, i) for i in range(RULES_PER_ROUTE - 1)]
        # Rules 15 and 16: plain packing would put them in different shards.
        first = _tagged(template, "first", trailing_slash=False)
        # Identical matches: Envoy Gateway ranks a PathPrefix by its configured
        # length, so "/x/" would outrank "/x" there instead of tying with it.
        second = _tagged(template, "second", trailing_slash=False)
        _set_inline_rules(kserve_client, llm_service, route, [*fillers, first, second])

        def tied_rules_share_a_route(routes):
            holders = {
                r["metadata"]["name"]
                for r in routes
                for rule in r["spec"].get("rules", [])
                for f in rule.get("filters") or []
                for h in (f.get("responseHeaderModifier") or {}).get("set", [])
                if h.get("name") == RULE_HEADER
            }
            assert len(holders) == 1, (
                f"tied rules split across HTTPRoutes {sorted(holders)}"
            )

        _wait_for_shards(kserve_client, llm_service, 2, tied_rules_share_a_route)
        wait_for_llm_isvc_ready(kserve_client, llm_service)

        def first_rule_serves():
            response = _completion(url)
            assert response.status_code == 200, (
                f"{response.status_code} {response.text[:200]}"
            )
            assert response.headers.get(RULE_HEADER) == "first", (
                f"expected the first of the tied rules to serve, got {response.headers.get(RULE_HEADER)!r}"
            )

        wait_for(first_rule_serves, timeout=120, interval=2)
        for _ in range(10):
            first_rule_serves()

    _with_service(test_case, "2", body)


@pytest.mark.cluster_cpu
@pytest.mark.cluster_single_node
@pytest.mark.llmd_simulator
@pytest.mark.traffic
@pytest.mark.parametrize("test_case", [TestCase(base_refs=BASE_REFS)], indirect=True)
@log_execution
def test_route_resharding_under_traffic(test_case, traffic_driver):
    """Rules moved across shards and back are served again once the edit lands."""

    def body(kserve_client, llm_service):
        route = _rendered_route(kserve_client, llm_service)
        url = _service_url(kserve_client, llm_service)
        template = route["spec"]["rules"][0]
        serving = _tagged(template, "serving")
        # Below serving's path: a request that misses tail's rule falls through to
        # serving and shows the wrong tag.
        tail = _tagged(_filler(template, 99), "tail")
        targets = {"serving": url, "tail": f"{url}/kserve-e2e-filler-99"}
        fillers = [_filler(template, i) for i in range(2 * RULES_PER_ROUTE)]
        drivers = {}

        def reshard(step, rules, count, holders):
            for driver in drivers.values():
                driver.mark(step)
            _set_inline_rules(kserve_client, llm_service, route, rules)

            def served():
                routes = get_managed_httproutes(
                    kserve_client,
                    llm_service.metadata.name,
                    llm_service.metadata.namespace,
                )
                assert len(routes) == count, f"{len(routes)} HTTPRoutes, want {count}"
                for tag, shard in holders.items():
                    held = _shards_holding(routes, tag)
                    assert held == [shard], f"rule {tag} in shards {held}, want {shard}"
                _assert_status(kserve_client, llm_service, routes)
                for tag, target in targets.items():
                    seen = [_served_rule(target) for _ in range(10)]
                    assert seen == [tag] * 10, f"{target} served by {seen}"

            wait_for(served, timeout=CUTOVER_DEADLINE, interval=1)
            for driver in drivers.values():
                driver.mark(f"{step}-served")
            for driver in drivers.values():
                driver.collect(STABLE_SAMPLES)

        reshard("first", [serving, *fillers[:4], tail], 1, {"serving": 0, "tail": 0})
        wait_for_llm_isvc_ready(kserve_client, llm_service)
        for tag, target in targets.items():
            drivers[tag] = traffic_driver(
                url=target, payload=PAYLOAD, rate=10, timeout=15.0, warmup=True
            )
            drivers[tag].mark("baseline")
        for driver in drivers.values():
            driver.collect(STABLE_SAMPLES)

        steps = ("forward", "back", "shrink")
        # Fillers ahead push both into shard 2.
        reshard("forward", [*fillers, serving, tail], 3, {"serving": 2, "tail": 2})
        # serving returns to shard 0 while the fillers move forward.
        reshard("back", [serving, *fillers, tail], 3, {"serving": 0, "tail": 2})
        # One HTTPRoute again: tail moves from shard 2, which must be deleted.
        reshard("shrink", [serving, *fillers[:4], tail], 1, {"serving": 0, "tail": 0})

        for tag, driver in drivers.items():
            report = driver.stop()
            for step in steps:
                logger.info(
                    "rule %s, %s: cutover %s, served %s",
                    tag,
                    step,
                    dict(report.phase(step).status_codes),
                    dict(report.phase(f"{step}-served").status_codes),
                )
            for phase in ("baseline", *(f"{step}-served" for step in steps)):
                responses = report.phase(phase)
                wrong = responses.where(
                    lambda r, tag=tag: r.status != 200
                    or r.headers.get(RULE_HEADER) != tag
                )
                assert wrong.count == 0, (
                    f"rule {tag}, {phase}: {wrong.count} responses not a 200 from it: "
                    f"{dict(wrong.header_values(RULE_HEADER))}\n{responses.summary()}"
                )

    _with_service(test_case, "3", body)


def _report_model(response, *args, **kwargs):
    try:
        response.headers[SEEN_MODEL_HEADER] = response.json().get("model") or ""
    except ValueError:
        pass


def _lora_spec(count):
    adapters = [f"adapter-{i:02d}" for i in range(count)]
    modules = [json.dumps({"name": a, "path": f"/mnt/lora/{a}"}) for a in adapters]
    return {
        "model": {
            "lora": {
                "adapters": [
                    {"name": a, "uri": f"pvc://{LORA_PVC_STORAGE_NAME}/adapter"}
                    for a in adapters
                ]
            }
        },
        # The controller adds vLLM's LoRA flags to the args, which the simulator
        # refuses; it reads no flags after "--".
        "template": {
            "containers": [
                {
                    "name": "main",
                    "command": [
                        "/app/llm-d-inference-sim",
                        *("--port", "8000", "--model", MODEL, "--mode", "random"),
                        "--force-dummy-tokenizer",
                        *("--max-loras", str(count), "--max-cpu-loras", str(count)),
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-certfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.crt{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}--ssl-keyfile{{- end }}",
                        "{{ if .GlobalConfig.EnableTLS }}/var/run/kserve/tls/tls.key{{- end }}",
                        "--lora-modules",
                        *modules,
                        "--",
                    ],
                    # The preset's preStop hook runs /bin/sleep, which this image
                    # lacks, so a replaced pod would stop while the gateway still
                    # sends it requests. A second simulator never exits, so it holds
                    # the pod for its grace period instead.
                    "lifecycle": {
                        "preStop": {
                            "exec": {
                                "command": [
                                    "/app/llm-d-inference-sim",
                                    *("--port", "8001", "--model", "drain"),
                                ]
                            }
                        }
                    },
                }
            ]
        },
    }


@pytest.mark.cluster_cpu
@pytest.mark.cluster_single_node
@pytest.mark.llmd_simulator
@pytest.mark.traffic
@pytest.mark.parametrize(
    "test_case",
    [
        TestCase(
            base_refs=BASE_REFS,
            before_test=[
                lambda tc: create_pvc(LORA_PVC_STORAGE_NAME, namespace=tc.namespace)
            ],
        )
    ],
    indirect=True,
)
@log_execution
def test_route_sharding_lora_adapters_past_one_route(test_case, traffic_driver):
    """Models served before and after an adapter edit keep answering through it."""
    namespace = test_case.llm_service.metadata.namespace
    spec = _lora_spec(LORA_EXACT_STRATEGY_MAX_ADAPTERS)
    spec["model"].update(uri=f"pvc://{LORA_PVC_STORAGE_NAME}/base", name=MODEL)
    # The simulator reads nothing from the claim, but LoRA adapters need one.
    spec["storageInitializer"] = {"enabled": True}
    spec["annotations"] = {LORA_STRATEGY_ANNOTATION: "exact"}
    test_case.llm_service.spec.update(spec)

    def body(kserve_client, llm_service):
        url = get_llm_service_url(kserve_client, llm_service)
        root = "{0.scheme}://{0.netloc}".format(urlparse(url))
        kept = f"adapter-{LORA_EXACT_STRATEGY_MAX_ADAPTERS - 1:02d}"
        added = f"adapter-{LORA_GROWN - 1:02d}"
        publisher = f"{root}/publishers/{namespace}/models/{MODEL}/v1/chat/completions"
        # name: (url, model, routed by the model header). Growing moves kept's
        # /v1/messages match to the second HTTPRoute; added's /v1/messages match
        # only exists there.
        targets = {
            "base by header": (f"{root}/v1/chat/completions", MODEL, True),
            "kept by header": (f"{root}/v1/messages", kept, True),
            "kept by path": (f"{url}/v1/chat/completions", kept, False),
            "base by path": (f"{url}/v1/chat/completions", MODEL, False),
            "base by publisher path": (publisher, MODEL, False),
            added: (f"{root}/v1/messages", added, True),
        }
        drivers = {}
        failures = []

        def rule_positions():
            routes = get_managed_httproutes(
                kserve_client, llm_service.metadata.name, namespace
            )
            return {
                rule["name"]: (route["metadata"]["name"], index)
                for route in routes
                for index, rule in enumerate(route["spec"]["rules"])
                if rule.get("name") not in (None, LORA_SPLIT_RULE)
            }

        def request(name):
            target, model, by_header = targets[name]
            header = {MODEL_ROUTING_HEADER: publisher_model(namespace, model)}
            return {
                "url": target,
                "payload": {
                    "model": model,
                    "messages": [{"role": "user", "content": "hi"}],
                    "max_tokens": 1,
                },
                "headers": header if by_header else None,
            }

        def start(name):
            session = requests.Session()
            session.hooks["response"].append(_report_model)
            drivers[name] = traffic_driver(
                **request(name), session=session, rate=10, timeout=15.0, warmup=True
            )

        def edit(step, count, shards):
            before = rule_positions()
            for driver in drivers.values():
                driver.mark(step)
            lora = _lora_spec(count)
            kserve_client.api_instance.patch_namespaced_custom_object(
                constants.KSERVE_GROUP,
                llm_service.api_version.split("/")[1],
                namespace,
                KSERVE_PLURAL_LLMINFERENCESERVICE,
                llm_service.metadata.name,
                {"spec": lora},
            )
            command = lora["template"]["containers"][0]["command"]
            modules = command[command.index("--lora-modules") :]
            # Old pods do not know an added adapter, so it is asked for once the
            # workload has rolled out; a removed one is not asked for at all.
            asked = {*drivers, added} if count == LORA_GROWN else set(drivers)

            def served():
                routes = get_managed_httproutes(
                    kserve_client, llm_service.metadata.name, namespace
                )
                assert len(routes) == shards, f"{len(routes)} HTTPRoutes, want {shards}"
                # The handoff keeps a moved match in the HTTPRoute it leaves
                # until the HTTPRoute it moves to is accepted.
                matches = [
                    json.dumps(m, sort_keys=True)
                    for route in routes
                    for rule in route["spec"]["rules"]
                    for m in rule.get("matches") or []
                ]
                assert len(matches) == len(set(matches)), "handoff not done"
                _assert_status(kserve_client, llm_service, routes)
                workload = kserve_client.app_api.read_namespaced_deployment(
                    f"{llm_service.metadata.name}-kserve", namespace
                )
                main = next(
                    c
                    for c in workload.spec.template.spec.containers
                    if c.name == "main"
                )
                rolled = workload.status
                assert (
                    main.command[-len(modules) :] == modules
                    and rolled.observed_generation == workload.metadata.generation
                    and rolled.updated_replicas
                    == rolled.replicas
                    == rolled.ready_replicas
                ), (
                    f"workload not rolled out: {rolled.updated_replicas}/{rolled.replicas} updated"
                )
                for name in sorted(asked) * 10:
                    req = request(name)
                    response = post_with_retry(
                        req["url"],
                        json_data=req["payload"],
                        headers=req["headers"],
                        timeout=10,
                        retry_status_codes=(),
                    )
                    assert (
                        response.status_code == 200
                        and response.json().get("model") == targets[name][1]
                    ), f"{name}: {response.status_code} {response.text[:200]}"

            wait_for(served, timeout=LORA_DEADLINE, interval=2)
            after = rule_positions()
            moved = {
                name: (was, after.get(name))
                for name, was in before.items()
                if after.get(name) != was
            }
            if moved:
                failures.append(f"{step}: moved (HTTPRoute, rule index): {moved}")
            for driver in drivers.values():
                driver.mark(f"{step}-served")
            for driver in drivers.values():
                driver.collect(STABLE_SAMPLES)

        for name in list(targets)[:-1]:
            start(name)
        for driver in drivers.values():
            driver.collect(STABLE_SAMPLES)
        edit("grow", LORA_GROWN, 2)
        start(added)
        drivers[added].collect(STABLE_SAMPLES)
        reports = {added: drivers.pop(added).stop()}
        edit("shrink", LORA_EXACT_STRATEGY_MAX_ADAPTERS, 1)

        reports.update({name: driver.stop() for name, driver in drivers.items()})
        for name, report in reports.items():
            for phase in sorted(report.marks, key=report.marks.get):
                logger.info(
                    "%s, %s: %s", name, phase, dict(report.phase(phase).status_codes)
                )
            wrong = report.all.where(
                lambda r, model=targets[name][1]: r.status != 200
                or r.headers.get(SEEN_MODEL_HEADER) != model
            )
            if wrong.count:
                failures.append(
                    f"{name}: {wrong.count} not a 200 from {targets[name][1]}"
                )
                logger.info("%s\n%s", name, wrong.summary())
        assert not failures, failures

    _with_service(test_case, "4", body)
