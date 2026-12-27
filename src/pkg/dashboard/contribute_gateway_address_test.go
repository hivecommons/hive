package dashboard

import (
	"strings"
	"testing"
)

// These choices run Claude Code with HIVE_LITELLM_ENDPOINT as its
// ANTHROPIC_BASE_URL. Claude Code adds /v1/messages itself, so an address that
// already ends in /v1 asks for /v1/v1/messages.
func TestContributeGatewayAddressesLeaveOutV1(t *testing.T) {
	body := renderContributePage(t)
	for _, address := range []string{
		"https://openrouter.ai/api",
		"http://your-vllm-host:8000",
		"http://your-llm-d-host:8000",
	} {
		if !strings.Contains(body, `export HIVE_LITELLM_ENDPOINT=`+address+`\n`) {
			t.Errorf("the page does not give %s as the address", address)
		}
		if strings.Contains(body, `export HIVE_LITELLM_ENDPOINT=`+address+`/v1`) {
			t.Errorf("the page gives %s/v1, which Claude Code turns into %s/v1/v1/messages", address, address)
		}
	}
}
