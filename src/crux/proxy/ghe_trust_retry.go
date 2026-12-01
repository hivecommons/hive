package proxy

import (
	"context"
	"crypto/x509"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/hivecommons/hive/crux/inferencehealth"
)

const (
	// gheRetryInitialEnv and gheRetryMaxEnv tune the background validation
	// retry for GHE hosts that have not yet validated. Values are Go durations.
	gheRetryInitialEnv = "HIVE_PROXY_GHE_RETRY_INITIAL"
	gheRetryMaxEnv     = "HIVE_PROXY_GHE_RETRY_MAX"

	defaultGHERetryInitial = 5 * time.Second
	defaultGHERetryMax     = 5 * time.Minute
	gheRetryBackoffFactor  = 2

	gheHealthErrorClassPrefix = "ghe_trust_"
	gheHealthNamePrefix       = "ghe:"
)

// GHETrustState is where a registered GHE host stands in CA validation.
type GHETrustState string

const (
	GHETrustValidated GHETrustState = "validated"
	GHETrustPending   GHETrustState = "pending"
	GHETrustFailed    GHETrustState = "failed"
)

// gheHostTrust is the validation record for one registered GHE host that has
// a CA bundle configured. Hosts without a bundle are not tracked.
type gheHostTrust struct {
	State      GHETrustState
	LastError  string
	Attempts   int
	UpdatedAt  time.Time
	bundlePath string
}

// GHEHostStatus is the exported view of a gheHostTrust for status output.
type GHEHostStatus struct {
	Host      string        `json:"host"`
	State     GHETrustState `json:"state"`
	LastError string        `json:"last_error,omitempty"`
	Attempts  int           `json:"attempts"`
	UpdatedAt time.Time     `json:"updated_at"`
}

// gheRetryConfig bounds the retry backoff.
type gheRetryConfig struct {
	initial, max time.Duration
}

func (p *GitHubProxy) gheRetryConfigFromEnv() gheRetryConfig {
	read := func(env string, def time.Duration) time.Duration {
		raw := os.Getenv(env)
		if raw == "" {
			return def
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			p.logger.Warn("proxy: invalid duration; using default", "env", env, "value", raw, "default", def.String())
			return def
		}
		return d
	}
	cfg := gheRetryConfig{initial: read(gheRetryInitialEnv, defaultGHERetryInitial), max: read(gheRetryMaxEnv, defaultGHERetryMax)}
	if cfg.max < cfg.initial {
		cfg.max = cfg.initial
	}
	return cfg
}

// watchGHETrust retries validation of every unvalidated GHE host in the
// background until it succeeds or ctx is cancelled. It returns immediately;
// wait for the goroutines with p.gheWG.
func (p *GitHubProxy) watchGHETrust(ctx context.Context) {
	cfg := p.gheRetryConfigFromEnv()
	for _, st := range p.GHEHostStatuses() {
		if st.State == GHETrustValidated {
			continue
		}
		p.gheWG.Add(1)
		go p.retryGHEHost(ctx, st.Host, cfg)
	}
}

func (p *GitHubProxy) retryGHEHost(ctx context.Context, host string, cfg gheRetryConfig) {
	defer p.gheWG.Done()
	after := p.gheAfter
	if after == nil {
		after = time.After
	}
	delay := cfg.initial
	for {
		select {
		case <-ctx.Done():
			return
		case <-after(delay):
		}
		p.gheMu.RLock()
		path := p.gheTrust[host].bundlePath
		p.gheMu.RUnlock()
		roots, err := p.validateGHEHost(ctx, host, path)
		if ctx.Err() != nil {
			return
		}
		if p.recordGHEAttempt(host, roots, err) {
			return
		}
		delay = min(delay*gheRetryBackoffFactor, cfg.max)
	}
}

// recordGHEAttempt stores a retry's outcome, logging only on a state change,
// and reports whether the host is now validated.
func (p *GitHubProxy) recordGHEAttempt(host string, roots *x509.CertPool, err error) bool {
	p.gheMu.Lock()
	t := p.gheTrust[host]
	prev := t.State
	t.Attempts++
	t.UpdatedAt = time.Now()
	if err != nil {
		t.State, t.LastError = GHETrustFailed, err.Error()
	} else {
		t.State, t.LastError = GHETrustValidated, ""
		p.gheRoots[host] = roots
	}
	attempts := t.Attempts
	p.gheMu.Unlock()
	switch {
	case err == nil:
		p.logger.Info("proxy: GHE host validated; guard enabled without restart", "host", host, "attempts", attempts, "guard_enabled", !p.laneGitHubTunnel)
	case prev != GHETrustFailed:
		p.logger.Warn("proxy: GHE host validation failed; still denying guarded callers, retrying in background", "host", host, "error", err)
	}
	return err == nil
}

// GHEHostStatuses reports the validation state of every tracked GHE host,
// sorted by host.
func (p *GitHubProxy) GHEHostStatuses() []GHEHostStatus {
	if p == nil {
		return nil
	}
	p.gheMu.RLock()
	defer p.gheMu.RUnlock()
	out := make([]GHEHostStatus, 0, len(p.gheTrust))
	for host, t := range p.gheTrust {
		out = append(out, GHEHostStatus{Host: host, State: t.State, LastError: t.LastError, Attempts: t.Attempts, UpdatedAt: t.UpdatedAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// gheHealth reports unvalidated GHE hosts in the gateway-health shape.
func (p *GitHubProxy) gheHealth() []inferencehealth.GatewayStatus {
	var out []inferencehealth.GatewayStatus
	for _, st := range p.GHEHostStatuses() {
		if st.State == GHETrustValidated {
			continue
		}
		out = append(out, inferencehealth.GatewayStatus{
			Name:        gheHealthNamePrefix + st.Host,
			Host:        st.Host,
			ErrorClass:  gheHealthErrorClassPrefix + string(st.State),
			Detail:      st.LastError,
			LastErrorAt: st.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	return out
}

// gheRefusal returns why a CONNECT to host by agentName must be denied, or ""
// when it may proceed. A host with a configured CA bundle that has not
// validated gets no tunnel from any guarded caller; the hive's own control
// plane and the operator rollback keep theirs, as for every other guarded host.
func (p *GitHubProxy) gheRefusal(host, agentName string) string {
	if p.laneGitHubTunnel || !guardedCaller(agentName) {
		return ""
	}
	p.gheMu.RLock()
	t := p.gheTrust[canonicalHost(host)]
	p.gheMu.RUnlock()
	if t == nil || t.State == GHETrustValidated {
		return ""
	}
	return fmt.Sprintf("GHE host %s not yet validated; check %s / reachability (%s)", canonicalHost(host), gheCABundlesEnv, t.describe())
}

func (t *gheHostTrust) describe() string {
	if t.LastError == "" {
		return "validation pending"
	}
	return t.LastError
}
