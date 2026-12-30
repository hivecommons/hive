package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// Some model servers (vLLM started with --api-key) accept a key only as a
// bearer token. Claude Code sends one when ANTHROPIC_AUTH_TOKEN is set, so
// every way to start a litellm relay has to pass it on.

// bearerJustfilePart returns the Justfile text from start up to end.
func bearerJustfilePart(t *testing.T, start, end string) string {
	t.Helper()
	src := justfileSource(t)
	from := strings.Index(src, start)
	if from < 0 {
		t.Fatalf("%q not found in the Justfile", start)
	}
	to := strings.Index(src[from:], end)
	if to < 0 {
		t.Fatalf("%q not found after %q in the Justfile", end, start)
	}
	return src[from : from+to]
}

// bearerBash runs script with only PATH and env set.
func bearerBash(t *testing.T, script string, env ...string) string {
	t.Helper()
	cmd := exec.Command("bash", "-c", "set -euo pipefail\n"+script)
	cmd.Dir = "../../.."
	cmd.Env = append([]string{"PATH=/usr/local/bin:/usr/bin:/bin"}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	return string(out)
}

func TestContributeHivePassesBearerTokenToLitellmContainer(t *testing.T) {
	script := bearerJustfilePart(t, "      PROVIDER_ENV_ARGS=()\n", "      # contributor.env has already been sourced") +
		"\nprintf '%s\\n' \"${PROVIDER_ENV_ARGS[@]-}\"\n"
	for backend, want := range map[string]bool{"litellm": true, "claude": false} {
		out := bearerBash(t, script, "BACKEND="+backend, "ANTHROPIC_AUTH_TOKEN=made-up-token")
		if got := strings.Contains(out, "ANTHROPIC_AUTH_TOKEN"); got != want {
			t.Errorf("%s: ANTHROPIC_AUTH_TOKEN passed to the container = %t, want %t", backend, got, want)
		}
		if strings.Contains(out, "made-up-token") {
			t.Errorf("%s: the token's value is in the runtime's arguments", backend)
		}
	}
}

func TestContributeHivePassesBearerTokenToLocalLitellm(t *testing.T) {
	script := "PERM_FLAG=\ncontributor_agent_warn_litellm_key() { :; }\n" +
		bearerJustfilePart(t, "      LITELLM_ENV=\"\"\n", "      elif [[ \"$BACKEND\" == \"pi\" ]]; then") +
		"      fi\nprintf '%s' \"$LITELLM_ENV\"\n"
	got := bearerBash(t, script, "BACKEND=litellm", "HIVE_LITELLM_ENDPOINT=http://vllm.example:8000", "ANTHROPIC_AUTH_TOKEN=made-up-token")
	if want := "ANTHROPIC_BASE_URL=http://vllm.example:8000 ANTHROPIC_AUTH_TOKEN=made-up-token"; got != want {
		t.Errorf("local launch environment = %q, want %q", got, want)
	}
}

func TestContributeK8sShipsBearerTokenForLitellm(t *testing.T) {
	script := "b64() { printf '%s' \"$1\"; }\nadd_cred() { echo \"$1=$2\"; }\nCRED_MISSING=\ncase litellm in\n" +
		bearerJustfilePart(t, "        litellm)\n          if [[ -n \"${HIVE_LITELLM_ENDPOINT:-}\"", "        goose)\n") +
		"esac\nprintf '%s' \"$CRED_MISSING\"\n"
	const endpoint = "HIVE_LITELLM_ENDPOINT=http://vllm.example:8000"
	got := bearerBash(t, script, endpoint, "ANTHROPIC_AUTH_TOKEN=made-up-token")
	if want := endpoint + "\nANTHROPIC_AUTH_TOKEN=made-up-token\n"; got != want {
		t.Errorf("pod credentials with a bearer token = %q, want %q", got, want)
	}
	got = bearerBash(t, script, endpoint, "ANTHROPIC_API_KEY=made-up-key")
	if want := endpoint + "\nANTHROPIC_API_KEY=made-up-key\n"; got != want {
		t.Errorf("pod credentials with an API key = %q, want %q", got, want)
	}
	if got = bearerBash(t, script, endpoint); !strings.Contains(got, "ANTHROPIC_AUTH_TOKEN") {
		t.Errorf("the refusal %q does not name ANTHROPIC_AUTH_TOKEN", got)
	}
}

func TestLitellmKeyWarningAcceptsBearerToken(t *testing.T) {
	const script = "source bin/lib/contributor-agent-env.sh\ncontributor_agent_warn_litellm_key\n"
	if got := bearerBash(t, script, "HIVE_LITELLM_API_KEY=made-up-info-key", "ANTHROPIC_AUTH_TOKEN=made-up-token"); got != "" {
		t.Errorf("warning with a bearer token set = %q, want none", got)
	}
	if got := bearerBash(t, script, "HIVE_LITELLM_API_KEY=made-up-info-key"); !strings.Contains(got, "ANTHROPIC_API_KEY is not set") {
		t.Errorf("warning with no inference key = %q, want it to name ANTHROPIC_API_KEY", got)
	}
}

func TestContributePageGivesVLLMKeyAsBearerToken(t *testing.T) {
	body := renderContributePage(t)
	if !strings.Contains(body, `export ANTHROPIC_AUTH_TOKEN=your-vllm-key`) {
		t.Error("the vLLM choice does not give the key as ANTHROPIC_AUTH_TOKEN")
	}
	if strings.Contains(body, `export ANTHROPIC_API_KEY=sk-your-vllm-key`) {
		t.Error("the vLLM choice gives the key as ANTHROPIC_API_KEY, which vLLM does not read")
	}
}

func TestContributeHivePassesCopilotTokenOnlyToCopilotContainer(t *testing.T) {
	script := bearerJustfilePart(t, "      PROVIDER_ENV_ARGS=()\n", "      # contributor.env has already been sourced") +
		"\nprintf '%s\\n' \"${PROVIDER_ENV_ARGS[@]-}\"\n"
	for backend, want := range map[string]bool{"copilot": true, "claude": false} {
		out := bearerBash(t, script, "BACKEND="+backend, "COPILOT_GITHUB_TOKEN=made-up-copilot-token")
		if got := strings.Contains(out, "COPILOT_GITHUB_TOKEN"); got != want {
			t.Errorf("%s: COPILOT_GITHUB_TOKEN passed to the container = %t, want %t", backend, got, want)
		}
		if strings.Contains(out, "made-up-copilot-token") {
			t.Errorf("%s: the token's value is in the runtime's arguments", backend)
		}
	}
}
