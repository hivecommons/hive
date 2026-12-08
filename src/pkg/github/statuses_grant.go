package github

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// statusesDeniedCooldown is how long a repository whose commit-status write
// GitHub refused with 403 (or an installation whose grant read showed no
// Commit statuses write) is left alone before the next write is attempted.
// The App receives no Commit statuses grant by default (#22015, #22303), so
// the refusal is a configuration state: retrying it on every queued PR only
// repeats the 403. After the cooldown one write probes again, so a grant an
// owner accepts later is picked up without a restart.
const statusesDeniedCooldown = time.Hour

// statusesInstallationKey marks the whole installation as denied: the boot
// grant check found no Commit statuses write, so every repository is.
const statusesInstallationKey = "*"

// statusesDegradedMsg is the one config warning a run logs when the App
// installation cannot write commit statuses. It names what is degraded and
// what stands in for it. It deliberately does not carry the
// github_app_statuses_permission_missing self-report keyword: the condition
// is a configuration state of this spoke, not a fleet defect.
const statusesDegradedMsg = "GitHub App installation has no Commit statuses write: the prow/lgtm commit status on auto-merge queued PRs and the PR gate statuses are skipped; the lgtm label and a one-time PR comment stand in for the prow/lgtm binding"

// ErrStatusesWriteSkipped is returned by a commit-status write the client did
// not attempt because the installation recently refused it (403) or its grant
// read showed no Commit statuses write.
var ErrStatusesWriteSkipped = errors.New("commit status write skipped: the GitHub App installation has no Commit statuses write")

// statusesGrantMemo remembers commit-status refusals per repository so the
// hive degrades instead of re-issuing a write GitHub will refuse, and logs the
// condition once per run instead of once per attempt. Zero value is ready.
type statusesGrantMemo struct {
	mu          sync.Mutex
	deniedUntil map[string]time.Time
	warned      bool
}

func statusesMemoKey(repo string) string { return strings.ToLower(strings.TrimSpace(repo)) }

// denied reports whether a status write on repo should be skipped at now.
func (m *statusesGrantMemo) denied(repo string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return now.Before(m.deniedUntil[statusesMemoKey(repo)]) || now.Before(m.deniedUntil[statusesInstallationKey])
}

// markDenied records a refusal on repo (statusesInstallationKey for the whole
// installation) and reports whether this is the run's first, the one that
// gets the WARN.
func (m *statusesGrantMemo) markDenied(repo string, now time.Time) (first bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.deniedUntil == nil {
		m.deniedUntil = map[string]time.Time{}
	}
	key := repo
	if key != statusesInstallationKey {
		key = statusesMemoKey(repo)
	}
	m.deniedUntil[key] = now.Add(statusesDeniedCooldown)
	first = !m.warned
	m.warned = true
	return first
}

// allowed records a write that succeeded on repo: the installation holds the
// grant now, so neither repo nor the installation is skipped any longer.
func (m *statusesGrantMemo) allowed(repo string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.deniedUntil, statusesMemoKey(repo))
	delete(m.deniedUntil, statusesInstallationKey)
}

// CheckStatusesGrant reads the installation's Commit statuses grant once at
// boot. Without write it logs the run's config warning naming what is
// degraded and skips commit-status writes until the cooldown lets one probe
// again. A credential with no App installation, or a read that fails, changes
// nothing: the runtime 403 path still applies.
func (c *Client) CheckStatusesGrant(ctx context.Context) {
	if c == nil {
		return
	}
	grant, err := c.ReadPRGateGrant(ctx)
	if err != nil || !grant.Applicable {
		return
	}
	switch strings.ToLower(strings.TrimSpace(grant.Level)) {
	case "write", "admin":
		return
	}
	if c.statusesGrant.markDenied(statusesInstallationKey, time.Now()) && c.logger != nil {
		c.logger.Warn(statusesDegradedMsg, "installation", grant.Installation, "granted", grantLevelLabel(grant.Level))
	}
}

func grantLevelLabel(level string) string {
	if strings.TrimSpace(level) == "" {
		return "none"
	}
	return level
}
