package inference

import (
	"fmt"

	"github.com/hivecommons/hive/crux/config"
)

// RouteEndpointResolvable reports whether cmd/hive's route-install decision
// tree (bootProxyWith's setRoute closure) can resolve an upstream endpoint
// for an inference-routable backend, and when it cannot, the operator-facing
// remedy. It mirrors that tree branch by branch:
//
//   - a named model gateway routes only when the gateway carries an endpoint,
//     tested with the tree's raw empty-string compare (built-in backend names
//     never take that branch, even when a gateway shares the name, so
//     "litellm"/"watsonx"/"vllm"/"llm-d" fall through to their own cases
//     below);
//   - the built-in "litellm" backend routes through ResolveLiteLLMRoute;
//   - the built-in "watsonx" backend routes through any watsonx gateway: the
//     tree falls back from an empty endpoint to the region template and from
//     an empty region to the default region, so a gateway of that kind always
//     yields an endpoint;
//   - "vllm" and "llm-d" route through their env-var endpoint lists.
//
// The launch path uses the refusal to keep a CLI from being pointed at the
// translator with no route behind it: every request would then 502 with
// "inference no route" until something else killed the session
// (hivecommons/hive#28487 — a supervisor on backend vllm with
// HIVE_VLLM_ENDPOINT unset cleared its own route at launch and looped for
// good). A backend the tree does not know (a CLI backend, or a name the
// caller never routes) answers resolvable: the predicate only ever refuses
// a launch the tree itself would leave routeless.
//
// vllmEndpoints and llmdEndpoints are the lists cmd/hive parses from
// HIVE_VLLM_ENDPOINT and HIVE_LLMD_ENDPOINT; both are captured once per
// process, so the answer is stable for the process's lifetime.
func RouteEndpointResolvable(gov *config.AgentRuntimeGovernorConfig, backend string, vllmEndpoints, llmdEndpoints []string) (bool, string) {
	if gov == nil {
		return true, ""
	}
	if gw := gov.ResolveGateway(backend); gw != nil && !config.IsInferenceBackend(backend) {
		// Raw empty-string compare, exactly like the tree's `endpoint == ""`:
		// the tree installs even a whitespace-only endpoint as a route, and
		// this predicate refuses only a launch the tree itself would leave
		// routeless.
		if gw.Endpoint != "" {
			return true, ""
		}
		return false, fmt.Sprintf("gateway %q has no endpoint; set it on the dashboard's Model Gateways tab", gw.Name)
	}
	switch backend {
	case config.LegacyLiteLLMGatewayName:
		if _, _, ok := ResolveLiteLLMRoute(gov, backend, ""); ok {
			return true, ""
		}
		return false, "no LiteLLM endpoint is configured; set governor.litellm.endpoint, add a litellm gateway on the Model Gateways tab, or enable the local proxy"
	case config.GatewayKindWatsonx:
		gw := ResolveWatsonxGateway(gov)
		if gw == nil {
			return false, "backend watsonx has no watsonx gateway; add one on the dashboard's Model Gateways tab"
		}
		// The tree always resolves an endpoint once a watsonx gateway exists:
		// an empty endpoint falls back to watsonx.EndpointForRegion(gw.Region),
		// and an empty region to DefaultRegion, so a gateway with neither set
		// still routes (to the default region) exactly as it does without this
		// predicate — refusing here would turn away a working launch.
		return true, ""
	case "vllm":
		if len(vllmEndpoints) > 0 {
			return true, ""
		}
		return false, "no vLLM endpoint is configured; set HIVE_VLLM_ENDPOINT on the hive pod"
	case "llm-d":
		if len(llmdEndpoints) > 0 {
			return true, ""
		}
		return false, "no llm-d endpoint is configured; set HIVE_LLMD_ENDPOINT on the hive pod"
	}
	return true, ""
}
