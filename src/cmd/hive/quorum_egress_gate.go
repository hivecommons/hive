package main

import (
	"context"
	"log/slog"
	"net"
	"time"
)

// The isolated Quorum child waits for the egress proxy (#27834). The
// entrypoint's forced-egress rule redirects outbound :443 to the proxy for
// every uid but root and the hive uid, so the Quorum user (#27635) reaches
// Discord only through it. Boot starts Quorum in the dashboard phase, well
// before bootProxy binds the listener, and Quorum logs in to Discord once per
// process: a child started early had its login refused locally and Discord
// stayed unavailable. The answer is to wait, not to exempt the Quorum user
// from the redirect: Quorum parses untrusted input and belongs behind the
// proxy.

const (
	// quorumEgressProxyAddr is the proxy's listen address, the target of the
	// entrypoint's redirect. TestQuorumEgressProxyAddr pins it to both.
	quorumEgressProxyAddr = "127.0.0.1:18443"
	// quorumEgressDialTimeout bounds one connection attempt.
	quorumEgressDialTimeout = time.Second
)

// Variables so tests need not wait in real time.
var (
	// quorumEgressWait bounds the wait. Past it Quorum starts anyway: its
	// :443 traffic is still redirected, so nothing is opened up, and the
	// platforms that do not need :443 keep working.
	quorumEgressWait = 3 * time.Minute
	// quorumEgressPoll spaces the attempts.
	quorumEgressPoll = 250 * time.Millisecond
)

// waitForQuorumEgress returns a quorumproc.Options.BeforeStart that blocks
// until addr accepts a connection, quorumEgressWait passes, or ctx ends (the
// only error).
func waitForQuorumEgress(addr string, logger *slog.Logger) func(context.Context) error {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return func(ctx context.Context) error {
		dialer := net.Dialer{Timeout: quorumEgressDialTimeout}
		start := time.Now()
		waited := false
		for {
			conn, err := dialer.DialContext(ctx, "tcp", addr)
			if err == nil {
				_ = conn.Close()
				if waited {
					logger.Info("[meetings] egress proxy is up; starting quorum", "addr", addr, "waited", time.Since(start).String())
				}
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if time.Since(start) >= quorumEgressWait {
				logger.Error("[meetings] egress proxy is not listening; starting quorum without it, so Discord and other HTTPS services will be unreachable",
					"addr", addr, "waited", time.Since(start).String(), "error", err)
				return nil
			}
			if !waited {
				waited = true
				logger.Info("[meetings] quorum waits for the egress proxy", "addr", addr)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(quorumEgressPoll):
			}
		}
	}
}
