package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// The model-gateway kind set, kept out of gateways.go so that file can shrink
// against its file-size ratchet baseline (#20019).

// validGatewayKinds is the set of kinds the UI presets map to. An empty kind is
// accepted and treated as custom (the endpoint is what actually routes).
var validGatewayKinds = map[string]bool{
	config.GatewayKindOpenRouter: true,
	config.GatewayKindGroq:       true,
	config.GatewayKindLiteLLM:    true,
	config.GatewayKindVLLM:       true,
	config.GatewayKindLLMD:       true,
	config.GatewayKindWatsonx:    true,
	config.GatewayKindCustom:     true,
}

// gatewayKindNames lists validGatewayKinds' members in the add-gateway form's
// preset order, so the upsert error names the same set the form offers and the
// two cannot drift (the Groq preset was offered by the form while the map —
// and therefore the error's hand-written kind list — rejected it).
func gatewayKindNames() string {
	return strings.Join([]string{
		config.GatewayKindOpenRouter,
		config.GatewayKindGroq,
		config.GatewayKindLiteLLM,
		config.GatewayKindVLLM,
		config.GatewayKindLLMD,
		config.GatewayKindWatsonx,
		config.GatewayKindCustom,
	}, ", ")
}
