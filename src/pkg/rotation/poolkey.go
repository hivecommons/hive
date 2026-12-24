package rotation

import (
	"os"
	"path/filepath"

	"github.com/hivecommons/hive/crux/claude"
)

// CredentialPoolKey derives the credential-source identity of one provider's
// quota pool: the path of the credential the usage probe reads
// (hivecommons/hive#26148, RFC #5691 slice 2). Spokes that share a credential
// are definitionally sharing a pool, and on a Kubernetes deployment a shared
// credential is a shared mount, so the credential path is the identity the
// spoke can see without reading the credential itself — the path is reported,
// never the material. "" when no credential source is known for the provider,
// which makes the caller fall back to provider-only aggregation (marked
// low-confidence).
//
// The resolution mirrors each prober's own credential lookup so the pool key
// names the credential the reading was actually taken against. It stats the
// filesystem but never opens or parses the credential.
func CredentialPoolKey(provider string) string {
	switch provider {
	case "anthropic":
		return claudeCredentialPoolPath()
	case "openai":
		return codexAuthFilePath()
	case "github":
		return copilotUserTokenPath
	default:
		return ""
	}
}

// claudeCredentialPoolPath mirrors ClaudeProber's credential resolution: the
// $HOME login when it exists, else the durable shared CLI home's credentials
// (claude.CredentialsPath).
func claudeCredentialPoolPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		if fi, statErr := os.Stat(sharedCLIHomePath); statErr == nil && fi.IsDir() {
			home = sharedCLIHomePath
		} else {
			return ""
		}
	}
	p := filepath.Join(home, ".claude", ".credentials.json")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if _, err := os.Stat(claude.CredentialsPath); err == nil {
		return claude.CredentialsPath
	}
	return p
}
