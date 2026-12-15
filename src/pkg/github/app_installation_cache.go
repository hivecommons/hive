package github

import (
	"context"
	"maps"
	"time"
)

// InstallationInfoTTL is how long a GET /app/installations/{id} answer is
// reused by CachedInstallation: the documented ten-minute grant recheck
// (docs/github-app-setup.md). A grant changes only when an owner accepts a
// permission update, and the permission preflight re-reads it on that cadence.
//
// Without it every dashboard probe (stage tracker build, delegated decide,
// workflows handoff, pack preflight) was a JWT call of its own: 182 reads in
// the 12 minutes after a restart on knuckle (hivecommons/hive#22866).
const InstallationInfoTTL = 10 * time.Minute

// CachedInstallation returns the last VerifyInstallation answer for the
// current installation while it is younger than maxAge, and otherwise reads
// the installation again. Every VerifyInstallation refreshes the cache.
func (a *AppAuth) CachedInstallation(ctx context.Context, maxAge time.Duration) (*InstallationInfo, error) {
	a.mu.RLock()
	cached, at, id := a.installation, a.installationAt, a.installationID
	a.mu.RUnlock()
	if cached != nil && cached.InstallationID == id && time.Since(at) < maxAge {
		return cloneInstallationInfo(cached), nil
	}
	return a.VerifyInstallation(ctx)
}

// ForgetInstallation drops the cached installation answer, so the next
// CachedInstallation reads GitHub. Callers that must see a grant change at
// once (an operator's recheck, the scheduled preflight) call it first.
func (a *AppAuth) ForgetInstallation() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.installation, a.installationAt = nil, time.Time{}
	a.mu.Unlock()
}

func (a *AppAuth) rememberInstallation(info *InstallationInfo) {
	a.mu.Lock()
	a.installation, a.installationAt = cloneInstallationInfo(info), time.Now()
	a.mu.Unlock()
}

func cloneInstallationInfo(info *InstallationInfo) *InstallationInfo {
	out := *info
	out.Permissions = maps.Clone(info.Permissions)
	return &out
}
