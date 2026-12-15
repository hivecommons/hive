package config

import (
	"fmt"

	"github.com/hivecommons/hive/crux/upstreamproxy"
)

// NetworkConfig groups outbound-connectivity settings.
type NetworkConfig struct {
	UpstreamProxy UpstreamProxyConfig `yaml:"upstream_proxy,omitempty" json:"upstream_proxy,omitempty"`
	// TunnelEgress is the opt-in operator destination policy for the egress
	// the proxy does not inspect (#21081). Unset keeps today's behaviour.
	TunnelEgress TunnelEgressConfig `yaml:"tunnel_egress,omitempty" json:"tunnel_egress,omitempty"`
}

// TunnelEgressConfig is the OPT-IN allow/deny policy for destinations the
// proxy reaches without inspecting the traffic: CONNECT tunnels, transparent
// TLS passthrough and plain-HTTP forwards (#21081). Both lists empty (the
// default) is exactly the behaviour without the block: every globally
// routable destination stays reachable. Patterns use the upstream_proxy.hosts
// grammar (exact host, "*.domain", ".domain", IP literal, CIDR, or "*") and
// match the host the agent named or the address it resolved to. Deny wins;
// a non-empty Allow refuses everything it does not match. Read at boot.
type TunnelEgressConfig struct {
	Allow []string `yaml:"allow,omitempty" json:"allow,omitempty"`
	Deny  []string `yaml:"deny,omitempty" json:"deny,omitempty"`
}

// Validate rejects a pattern the proxy could not parse, so a typo in a
// security policy stops the config from loading instead of being dropped.
func (c TunnelEgressConfig) Validate() error {
	if _, err := upstreamproxy.ParseHostPatterns(c.Allow); err != nil {
		return fmt.Errorf("network.tunnel_egress.allow: %w", err)
	}
	if _, err := upstreamproxy.ParseHostPatterns(c.Deny); err != nil {
		return fmt.Errorf("network.tunnel_egress.deny: %w", err)
	}
	return nil
}

// UpstreamProxyConfig names a corporate HTTP forward proxy and the hosts
// whose TLS egress (control-plane GitHub clients, in-process git, and every
// agent :443 flow intercepted by the MITM proxy) must be chained through it
// with CONNECT. Env mapping: HIVE_UPSTREAM_PROXY_URL, HIVE_UPSTREAM_PROXY_HOSTS
// (comma-separated), HIVE_NO_PROXY; when none of these nor the file block is
// set, standard HTTPS_PROXY/HTTP_PROXY/NO_PROXY apply to all hosts.
type UpstreamProxyConfig struct {
	// URL is the proxy, e.g. http://proxy.corp.example:3128 (userinfo is
	// sent as Proxy-Authorization: Basic).
	URL string `yaml:"url,omitempty" json:"url,omitempty"`
	// Hosts restricts chaining to matching hosts: exact ("ghe.corp.example"),
	// wildcard ("*.ghe.corp.example", subdomains only), dotted suffix
	// (".corp.example"), IP, CIDR, or "*". Empty means every host not in
	// NoProxy.
	Hosts []string `yaml:"hosts,omitempty" json:"hosts,omitempty"`
	// NoProxy lists hosts (same grammar) that are always dialled directly.
	NoProxy []string `yaml:"no_proxy,omitempty" json:"no_proxy,omitempty"`
	// CAFile is a PEM bundle trusted for chained TLS legs when the proxy
	// re-signs traffic with its own CA (for example a cortex TLS bridge).
	// Env override: HIVE_UPSTREAM_PROXY_CA_FILE.
	CAFile string `yaml:"ca_file,omitempty" json:"ca_file,omitempty"`
}

// UpstreamProxy converts the file block into the selector package's input.
func (c UpstreamProxyConfig) UpstreamProxy() upstreamproxy.Config {
	return upstreamproxy.Config{URL: c.URL, Hosts: c.Hosts, NoProxy: c.NoProxy, CAFile: c.CAFile}
}
