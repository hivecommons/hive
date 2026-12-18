package ailogin

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Sign-in state of every AI tool hivectl can see on the host (#24846 H25),
// beside the browser-link sign-in (#24542) and the relay's own expired-login
// hold (#24538). Only the presence and kind of a login is read: no token,
// key or refresh value is ever returned, logged or printed.

// StatusSchema names the report `hivectl ai-login status` prints.
const StatusSchema = "hive.ai_login.status/v1"

const (
	// StateUnknown: nothing was found, but this tool can keep its login
	// somewhere hivectl cannot read (an OS keyring), so signed out is not claimed.
	StateUnknown = "unknown"

	// KindSubscription is a sign-in through the tool's own account (a
	// subscription or plan); KindAPIKey a key billed per use; KindNone no login.
	KindSubscription = "subscription"
	KindAPIKey       = "api_key"
	KindNone         = "none"
)

// ToolStatus is one tool's sign-in state.
type ToolStatus struct {
	Tool      string `json:"tool"`
	State     string `json:"state"` // signed_in, expiring, expired, signed_out or unknown
	Kind      string `json:"kind"`  // subscription, api_key or none
	Account   string `json:"account,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// StatusReport is what `hivectl ai-login status` prints.
type StatusReport struct {
	Schema string       `json:"schema"`
	Tools  []ToolStatus `json:"tools"`
}

// Host is where the report looks: the login files under Home and the
// environment variables that carry an API key.
type Host struct {
	Home   string
	Getenv func(string) string
	Claude *ClaudeLogin
}

// DefaultHost is the real machine.
func DefaultHost(claude *ClaudeLogin) (Host, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Host{}, err
	}
	return Host{Home: home, Getenv: os.Getenv, Claude: claude}, nil
}

func (h Host) envSet(names ...string) bool {
	for _, name := range names {
		if h.Getenv != nil && h.Getenv(name) != "" {
			return true
		}
	}
	return false
}

// Report returns the sign-in state of Claude Code, Codex and Gemini CLI.
func (h Host) Report() StatusReport {
	return StatusReport{Schema: StatusSchema, Tools: []ToolStatus{h.claudeStatus(), h.codexStatus(), h.geminiStatus()}}
}

func (h Host) claudeStatus() ToolStatus {
	st := ToolStatus{Tool: "claude", State: StateSignedOut, Kind: KindNone}
	if h.Claude != nil {
		login := h.Claude.Status()
		st.State, st.Account, st.ExpiresAt = login.State, login.Account, login.ExpiresAt
		if login.State != StateSignedOut {
			st.Kind = KindSubscription
			return st
		}
	}
	if h.envSet("ANTHROPIC_API_KEY") {
		st.State, st.Kind, st.Detail = "signed_in", KindAPIKey, "ANTHROPIC_API_KEY is set"
	}
	return st
}

// codexAuthFile is the shape of ~/.codex/auth.json, trimmed to what says which
// kind of login it holds.
type codexAuthFile struct {
	OpenAIAPIKey string `json:"OPENAI_API_KEY"`
	Tokens       struct {
		AccessToken string `json:"access_token"`
	} `json:"tokens"`
}

func (h Host) codexStatus() ToolStatus {
	st := ToolStatus{Tool: "codex", State: StateUnknown, Kind: KindNone,
		Detail: "no login file or key found; a keyring-backed sign-in is not visible to hivectl"}
	dir := h.Getenv("CODEX_HOME")
	if dir == "" {
		dir = filepath.Join(h.Home, ".codex")
	}
	var auth codexAuthFile
	if data, err := os.ReadFile(filepath.Join(dir, "auth.json")); err == nil && json.Unmarshal(data, &auth) == nil {
		switch {
		case auth.Tokens.AccessToken != "":
			return ToolStatus{Tool: "codex", State: "signed_in", Kind: KindSubscription}
		case auth.OpenAIAPIKey != "":
			return ToolStatus{Tool: "codex", State: "signed_in", Kind: KindAPIKey, Detail: "API key in auth.json"}
		}
	}
	if h.envSet("OPENAI_API_KEY") {
		return ToolStatus{Tool: "codex", State: "signed_in", Kind: KindAPIKey, Detail: "OPENAI_API_KEY is set"}
	}
	return st
}

// geminiCredsFile is the shape of ~/.gemini/oauth_creds.json, trimmed to presence.
type geminiCredsFile struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

func (h Host) geminiStatus() ToolStatus {
	var creds geminiCredsFile
	if data, err := os.ReadFile(filepath.Join(h.Home, ".gemini", "oauth_creds.json")); err == nil &&
		json.Unmarshal(data, &creds) == nil && (creds.AccessToken != "" || creds.RefreshToken != "") {
		return ToolStatus{Tool: "gemini", State: "signed_in", Kind: KindSubscription}
	}
	if h.envSet("GEMINI_API_KEY", "GOOGLE_API_KEY") {
		return ToolStatus{Tool: "gemini", State: "signed_in", Kind: KindAPIKey, Detail: "an API key variable is set"}
	}
	return ToolStatus{Tool: "gemini", State: StateUnknown, Kind: KindNone,
		Detail: "no login file or key found; a keyring-backed sign-in is not visible to hivectl"}
}
