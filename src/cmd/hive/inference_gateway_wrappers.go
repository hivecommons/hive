package main

import (
	"context"
	"log/slog"

	"github.com/hivecommons/hive/crux/inference"
	"github.com/hivecommons/hive/pkg/config"
)

// The boot path's thin delegation wrappers for the inference package's
// gateway and local LiteLLM answers, kept beside main.go's other route
// resolution so the god file does not grow (the file-size ratchet,
// hivecommons/hive#20019).

// resolveWatsonxGateway returns the configured Watsonx gateway when the
// governor's inference routes name one.
func resolveWatsonxGateway(cfg *config.Config) *config.GatewayConfig {
	return inference.ResolveWatsonxGateway(&cfg.Governor.AgentRuntimeGovernorConfig)
}

// resolveGatewayAuth resolves a gateway's auth header and extra headers for
// one agent and backend.
func resolveGatewayAuth(gw *config.GatewayConfig, agentName, backend string, logger *slog.Logger) (string, map[string]string) {
	return inference.ResolveGatewayAuth(gw, agentName, backend, logger)
}

// superviseLocalLiteLLM starts the bundled local LiteLLM proxy supervisor.
func superviseLocalLiteLLM(ctx context.Context, logger *slog.Logger) {
	inference.SuperviseLocalLiteLLM(ctx, logger)
}

// litellmLocalProxyURL is the address the bundled local LiteLLM proxy listens on.
func litellmLocalProxyURL() string {
	return inference.LocalLiteLLMProxyURL()
}
