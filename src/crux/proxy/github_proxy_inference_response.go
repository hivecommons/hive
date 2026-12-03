package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
)

// recordInferenceResponseError logs an upstream inference error response and
// records it against the route's gateway health.
func (p *GitHubProxy) recordInferenceResponseError(route *InferenceRoute, agentName, upstreamURL string, resp *http.Response, body []byte) {
	switch {
	case isInferenceAuthStatus(resp.StatusCode):
		// recordInferenceError already emits the operator-action auth warning
		// for a 401. The generic log would file a second fleet report for the
		// same rejection.
	case inferenceRefusedBeforeGateway(resp.StatusCode, body):
		// A load balancer, WAF or ingress in front of the gateway refused the
		// request (hivecommons/hive#21139). The agent's LastError and the
		// gateway health already name the upstream and its Server header;
		// only the operator can change that network access policy.
		p.logger.Warn("inference request refused in front of the gateway",
			"agent", agentName,
			"status", resp.StatusCode,
			"url", upstreamURL,
			"server", resp.Header.Get("Server"),
			"body", truncateBytes(body, 200),
		)
	default:
		p.logger.Error("inference upstream error",
			"agent", agentName,
			"status", resp.StatusCode,
			"url", upstreamURL,
			"server", resp.Header.Get("Server"),
			"body", truncateBytes(body, 500),
		)
	}
	p.recordInferenceError(route, agentName, resp.StatusCode, body)
}

// inferenceRefusedBeforeGateway reports whether a 403 came from something in
// front of the inference gateway rather than the gateway itself. LiteLLM,
// vLLM and llm-d answer errors with a JSON body, so a 403 whose body is a
// non-empty non-JSON page (an AWS ELB, nginx or WAF "403 Forbidden" HTML) never
// reached the gateway. An empty or JSON 403 stays an upstream error: it may be
// the gateway's own entitlement or policy refusal.
func inferenceRefusedBeforeGateway(status int, body []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	b := bytes.TrimSpace(body)
	return len(b) > 0 && !json.Valid(b)
}
