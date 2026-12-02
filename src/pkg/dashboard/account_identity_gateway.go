package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// gatewayAccountIdentity describes the configured route, not a verified login.
// KeyName is a display label; key values and their references are never returned.
type gatewayAccountIdentity struct {
	Name      string `json:"name"`
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	KeyName   string `json:"key_name,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	Method    string `json:"method,omitempty"`
}

func gatewayBackendAccountIdentity(backend, model string, gov *config.GovernorConfig) *gatewayAccountIdentity {
	backend = strings.TrimSpace(backend)
	if gov == nil || backend == "" {
		return nil
	}
	id := gatewayAccountIdentity{Name: backend, Model: strings.TrimSpace(model)}
	var gw *config.GatewayConfig
	switch backend {
	case config.GatewayKindLiteLLM:
		lc := gov.LiteLLM
		// Use the runtime's shared remote resolver (the dashboard import
		// ratchet excludes crux/inference). The bundled proxy wins over it.
		var source config.LiteLLMRouteSource
		if lc.LocalProxy {
			if id.Model == "" {
				id.Model = lc.DefaultModel
			}
		} else {
			_, id.Model, source = gov.ResolveLiteLLMRemoteRoute(backend, id.Model)
			if source == config.LiteLLMRouteNone {
				break
			}
		}
		// The runtime gets the key from a matching explicit gateway even
		// when its model/endpoint come from the local or legacy block.
		if len(gov.Gateways) > 0 {
			gw = gov.ResolveGateway(backend)
		}
		if gw != nil {
			if source == config.LiteLLMRouteGateway {
				id.Name = gw.Name
			}
			id.KeyName = gw.KeyName
			if gw.APIKeyEnv != "" || gw.APIKeyFile != "" {
				id.Method = accountMethodAPIKey
			}
		} else if lc.APIKeyEnv != "" || lc.APIKeyFile != "" {
			id.Method = accountMethodAPIKey
		}
	case config.GatewayKindVLLM, config.GatewayKindLLMD:
		// Built-in inference routes use their own endpoints without a key;
		// their optional key config is for /v1/models discovery only.
	case config.GatewayKindWatsonx:
		// Match inference.ResolveWatsonxGateway: prefer an entry both
		// named and kinded watsonx, then the first watsonx-kind entry.
		gw = gov.ResolveGateway(backend)
		if gw == nil || !strings.EqualFold(gw.Kind, config.GatewayKindWatsonx) {
			gw = nil
			for i := range gov.Gateways {
				if strings.EqualFold(gov.Gateways[i].Kind, config.GatewayKindWatsonx) {
					gw = &gov.Gateways[i]
					break
				}
			}
		}
	default:
		// OpenRouter uses the same named route as any other gateway.
		// Still identify the conventional backend when it is unconfigured.
		gw = gov.ResolveGateway(backend)
		if gw == nil && backend != config.GatewayKindOpenRouter {
			return nil
		}
	}
	if gw != nil && backend != config.GatewayKindLiteLLM {
		id.Name = gw.Name
		if id.Model == "" {
			id.Model = gw.DefaultModel
		}
		id.KeyName = gw.KeyName
		if strings.EqualFold(gw.Kind, config.GatewayKindWatsonx) {
			id.ProjectID = gw.ProjectID
			// watsonx exchanges an IBM Cloud API key for an IAM bearer.
			id.Method = accountMethodAPIKey
		} else if gw.APIKeyEnv != "" || gw.APIKeyFile != "" {
			id.Method = accountMethodAPIKey
		}
	}
	id.Provider = gatewayUpstreamProvider(id.Model, backend, gov.Rotation.Providers)
	return &id
}

func gatewayUpstreamProvider(model, backend string, configured map[string]config.ProviderRotationConfig) string {
	if provider, name, ok := strings.Cut(model, "/"); ok && provider != "" && name != "" {
		return provider
	}
	// An unqualified alias doesn't say who serves it. Use an explicit
	// backend mapping only when it names one provider unambiguously.
	var provider string
	for name, cfg := range configured {
		for _, mapped := range cfg.Backends {
			if !strings.EqualFold(strings.TrimSpace(mapped), backend) {
				continue
			}
			if provider != "" && provider != name {
				return ""
			}
			provider = name
			break
		}
	}
	return provider
}
