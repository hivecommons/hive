package dashboard

import (
	"path/filepath"
	"strings"
)

// museKeyPresent records only whether the JSON field is a nonempty string.
// The decoder has already validated the JSON; no key value is decoded or kept.
type museKeyPresent bool

func (p *museKeyPresent) UnmarshalJSON(b []byte) error {
	*p = len(b) > 2 && b[0] == '"'
	return nil
}

// Muse Code 1.4.1-R4503.1 stores its Meta credential in providers.meta of
// its version-1 auth.json. `muse login` uses mechanism "oauth" with flat
// display fields; `muse auth set` writes an untagged api_key record.
func museAccountIdentity() accountIdentity {
	// `muse login --help` documents this precedence over the stored login.
	if acct := apiKeyIdentity("META_API_KEY"); !acct.empty() {
		return acct
	}
	configHome := accountIdentityGetenv("XDG_CONFIG_HOME")
	if configHome == "" {
		home := accountIdentityHome()
		if home == "" {
			return accountIdentity{}
		}
		configHome = filepath.Join(home, ".config")
	}
	var record struct {
		SchemaVersion int `json:"schema_version"`
		Providers     struct {
			Meta struct {
				Mechanism string         `json:"mechanism"`
				Email     string         `json:"user_email"`
				FullName  string         `json:"user_full_name"`
				APIKey    museKeyPresent `json:"api_key"`
			} `json:"meta"`
		} `json:"providers"`
	}
	if !readJSONFile(filepath.Join(configHome, "muse", "auth.json"), &record) || record.SchemaVersion != 1 {
		return accountIdentity{}
	}
	meta := record.Providers.Meta
	switch meta.Mechanism {
	case "oauth":
		login := strings.TrimSpace(meta.Email)
		if login == "" {
			login = strings.TrimSpace(meta.FullName)
		}
		return accountIdentity{Login: login}
	case "":
		if meta.APIKey {
			return accountIdentity{Method: accountMethodAPIKey}
		}
	}
	return accountIdentity{}
}
