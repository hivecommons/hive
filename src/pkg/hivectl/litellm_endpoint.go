package hivectl

import (
	"errors"
	"net/url"
	"os"
	"strings"
)

const liteLLMEndpointEnv = "HIVE_LITELLM_ENDPOINT"

// callerLiteLLMEndpoint returns the LiteLLM address set in this process's
// environment, single-quoted for contributor.env, or "" when there is none.
func callerLiteLLMEndpoint() (string, error) {
	endpoint := strings.TrimSpace(os.Getenv(liteLLMEndpointEnv))
	if endpoint == "" {
		return "", nil
	}
	if strings.ContainsAny(endpoint, "'\r\n") {
		return "", errors.New(liteLLMEndpointEnv + " holds a quote or a line break; set it to the server's address only")
	}
	return "'" + endpoint + "'", nil
}

// LiteLLMEndpointNotice names the model server a projected litellm instance
// uses and where its address came from. It is "" for every other backend. Only
// the scheme and the host are shown: an address can carry a credential.
func (s *ProfileStore) LiteLLMEndpointNotice() string {
	env, err := readEnvFile(s.EnvPath())
	if err != nil || env.value("AGENT_BACKEND") != "litellm" {
		return ""
	}
	_, endpoint, _ := relayEnvFileLine(liteLLMEndpointEnv + "=" + env.value(liteLLMEndpointEnv))
	if endpoint == "" {
		return ""
	}
	server := "an address that is not a URL"
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		server = u.Scheme + "://" + u.Host
	}
	source := "saved in contributor.env"
	if strings.TrimSpace(os.Getenv(liteLLMEndpointEnv)) != "" {
		source = "from this environment"
	}
	return "Model server: " + server + " (" + liteLLMEndpointEnv + " " + source + ")"
}
