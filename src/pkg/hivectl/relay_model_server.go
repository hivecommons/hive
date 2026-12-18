package hivectl

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Local model server for a relay (#25051 H19, design:
// docs/rfc-24999-local-model-and-budget.md).
//
// The relay container has its own loopback, so a server on the contributor's
// machine is reached through the container runtime's host alias, never host
// networking. The launcher rewrites a loopback host to that alias; the saved
// profile keeps the URL the contributor typed.

var modelServerKeyEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

const (
	envModelServerURL = "HIVE_LOCAL_MODEL_URL"
	envModelServerKey = "HIVE_LOCAL_MODEL_KEY_ENV"
)

// ModelServer is the optional `model_server` block of a relay entry.
type ModelServer struct {
	URL string `yaml:"url,omitempty" json:"url,omitempty"`
	// KeyEnv is the NAME of an environment variable holding the server's API
	// key. A key value is never stored.
	KeyEnv  string               `yaml:"key_env,omitempty" json:"key_env,omitempty"`
	Unknown map[string]yaml.Node `yaml:",inline" json:"-"`
}

// IsZero lets omitzero drop an empty block.
func (m ModelServer) IsZero() bool { return m.URL == "" && m.KeyEnv == "" && len(m.Unknown) == 0 }

// ErrModelServerPublic reports a model server that is not on this machine or a
// private network: a task's code would go to a third party under the name of
// a local model.
var ErrModelServerPublic = errors.New("model server must be on this machine or a private network")

// Validate checks the block. lookup resolves a hostname that is not a literal
// address; nil skips resolution (loading a profile never does DNS).
func (m ModelServer) Validate(lookup func(host string) ([]net.IP, error)) error {
	if m.IsZero() {
		return nil
	}
	if m.URL == "" {
		return errors.New("model_server needs a url")
	}
	if err := validateEnvValue("model server url", m.URL); err != nil {
		return err
	}
	u, err := url.Parse(m.URL)
	if err != nil {
		return fmt.Errorf("model server url %q: %w", m.URL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("model server url %q must use http or https", m.URL)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("model server url %q has no host", m.URL)
	}
	if u.User != nil {
		return fmt.Errorf("model server url %q must not carry credentials; name a key variable with --model-server-key-env", m.URL)
	}
	if err := checkModelServerHost(u.Hostname(), lookup); err != nil {
		return err
	}
	if m.KeyEnv != "" && !modelServerKeyEnvName.MatchString(m.KeyEnv) {
		return fmt.Errorf("model server key variable %q must be an environment variable name, not a value", m.KeyEnv)
	}
	return nil
}

func checkModelServerHost(host string, lookup func(string) ([]net.IP, error)) error {
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ips := []net.IP{}
	if ip := net.ParseIP(host); ip != nil {
		ips = append(ips, ip)
	} else if lookup != nil {
		found, err := lookup(host)
		if err != nil || len(found) == 0 {
			return fmt.Errorf("model server host %q does not resolve: %v", host, err)
		}
		ips = found
	} else {
		return nil
	}
	for _, ip := range ips {
		if !ip.IsLoopback() && !ip.IsPrivate() {
			return fmt.Errorf("%w: %s resolves to %s", ErrModelServerPublic, host, ip)
		}
	}
	return nil
}

// modelServerBackends are the backends the launcher can point at a base URL:
// Claude Code through the gateway route (ANTHROPIC_BASE_URL), Codex and
// OpenCode through OPENAI_BASE_URL.
var modelServerBackends = []string{"claude", "codex", "opencode"}

// RequireModelServerBackend refuses a backend with no base-URL route up
// front, rather than starting the relay and failing later.
func RequireModelServerBackend(backend string) error {
	for _, b := range modelServerBackends {
		if b == backend {
			return nil
		}
	}
	return fmt.Errorf("backend %q has no base-URL route for a model server; use one of %s", backend, strings.Join(modelServerBackends, ", "))
}
