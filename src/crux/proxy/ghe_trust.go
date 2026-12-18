package proxy

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

const (
	gheHostsEnv     = "HIVE_PROXY_GHE_HOSTS"
	gheCABundlesEnv = "HIVE_PROXY_GHE_CA_BUNDLES"
)

// checkGHEHosts registers explicitly configured hosts and enables the guard
// only where the configured CA verifies a live TLS connection. Bundle keys do
// not register hosts. It runs after upstream selection and before listening.
// A registered host with a bundle that has not validated is tracked and denied
// to guarded callers until the background retry (watchGHETrust) succeeds.
func (p *GitHubProxy) checkGHEHosts() {
	if raw := os.Getenv(gheHostsEnv); raw != "" {
		var hosts []string
		if err := json.Unmarshal([]byte(raw), &hosts); err != nil {
			p.logger.Warn("proxy: invalid GHE host list", "error", err)
		} else {
			for _, host := range hosts {
				host = canonicalHost(host)
				if validGHEHost(host) {
					RegisterGitHubHost(host)
				} else {
					p.logger.Warn("proxy: invalid GHE host", "host", host)
				}
			}
		}
	}
	var bundles map[string]string
	if raw := os.Getenv(gheCABundlesEnv); raw != "" {
		if err := json.Unmarshal([]byte(raw), &bundles); err != nil {
			p.logger.Warn("proxy: invalid GHE CA bundle map", "error", err)
			bundles = nil
		}
	}
	githubHostsMu.RLock()
	var registered []string
	for host := range githubHosts {
		if validGHEHost(host) {
			registered = append(registered, host)
		}
	}
	githubHostsMu.RUnlock()
	for _, host := range registered {
		if _, ok := bundles[host]; !ok {
			p.logger.Warn("proxy: no GHE CA bundle; retaining tunnel", "host", host)
		}
	}
	trust := make(map[string]*gheHostTrust)
	roots := make(map[string]*x509.CertPool)
	for host, path := range bundles {
		// Only canonical keys are accepted: each CA belongs to one exact host.
		if host != canonicalHost(host) || !validGHEHost(host) || !IsGitHubHost(host) {
			p.logger.Warn("proxy: ignoring CA bundle for unregistered or invalid GHE host", "host", host)
			continue
		}
		entry := &gheHostTrust{State: GHETrustPending, bundlePath: path}
		trust[host] = entry
		pool, err := p.validateGHEHost(context.Background(), host, path)
		entry.Attempts++
		entry.UpdatedAt = time.Now()
		if err != nil {
			entry.State, entry.LastError = GHETrustFailed, err.Error()
			p.logger.Warn("proxy: GHE host not validated; denying guarded callers until validation succeeds", "host", host, "error", err)
			continue
		}
		entry.State = GHETrustValidated
		roots[host] = pool
		p.logger.Info("proxy: GHE TLS validation succeeded", "host", host, "guard_enabled", !p.laneGitHubTunnel)
	}
	p.gheMu.Lock()
	p.gheRoots = roots
	p.gheTrust = trust
	p.gheMu.Unlock()
}

// validateGHEHost reads the host's CA bundle and proves a live TLS handshake
// to the host verifies against it. The bundle is re-read on every attempt so a
// corrected file is picked up without a restart.
func (p *GitHubProxy) validateGHEHost(ctx context.Context, host, path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read CA bundle: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("CA bundle contains no valid PEM certificates")
	}
	conn, err := p.dialUpstreamTLSContext(ctx, net.JoinHostPort(host, tlsPort), host, upstreamDialTimeout, roots)
	if err != nil {
		return nil, fmt.Errorf("TLS validation failed: %w", err)
	}
	_ = conn.Close()
	return roots, nil
}

func validGHEHost(host string) bool {
	if host == "" || len(host) > 253 || host == "github.com" || host == "api.github.com" || net.ParseIP(host) != nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func (p *GitHubProxy) gheRootForHost(host string) *x509.CertPool {
	p.gheMu.RLock()
	defer p.gheMu.RUnlock()
	return p.gheRoots[canonicalHost(host)]
}
