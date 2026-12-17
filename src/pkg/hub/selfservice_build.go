package hub

import "time"

// selfServiceBuildView is the build and upgrade state of a self-hosted hive,
// as its latest heartbeat reported it, for the owner's My Hives entry
// (#24914). Hosted rows get the same facts from MyHiveEntry; a self-hosted
// hive has no SaaS record, so everything here comes from the registry entry
// its heartbeats keep. Built by hand like the rest of the view, so a future
// registry field never leaks by default. Every field is optional: an older
// spoke that reports none of them renders the entry without a build line.
type selfServiceBuildView struct {
	Version   string `json:"version,omitempty"`
	GitHash   string `json:"git_hash,omitempty"`
	GitBranch string `json:"git_branch,omitempty"`
	// Channel is the release channel the reported image tag follows
	// (stable, candidate or edge). ImageTag is the tag itself when it is not
	// a channel (a branch tag or a pin), so the entry can still name it.
	Channel     string `json:"channel,omitempty"`
	ImageTag    string `json:"image_tag,omitempty"`
	AutoUpgrade bool   `json:"auto_upgrade,omitempty"`
	// CommitsBehind is how far the running commit sits behind what the
	// hive's own tag can deliver: the channel's commit, or the branch tip.
	// Absent while that is not known yet; BehindRef names the target.
	CommitsBehind *int   `json:"commits_behind,omitempty"`
	BehindRef     string `json:"behind_ref,omitempty"`
	Upgrading     bool   `json:"upgrading,omitempty"`
	UpgradeTarget string `json:"upgrade_target,omitempty"`
	// UpgradePendingRestart is an upgrade the spoke could not patch in place
	// and is finishing with a process restart; RestartReason says why.
	UpgradePendingRestart bool       `json:"upgrade_pending_restart,omitempty"`
	RestartReason         string     `json:"restart_reason,omitempty"`
	UpgradeFailed         bool       `json:"upgrade_failed,omitempty"`
	UpgradeError          string     `json:"upgrade_error,omitempty"`
	UpgradeFailedAt       *time.Time `json:"upgrade_failed_at,omitempty"`
}

// selfServiceBuild returns the build view for the registry entry of hive id,
// or nil when the hive has not heartbeated or reported nothing about its
// build.
func (s *HubServer) selfServiceBuild(id string) *selfServiceBuildView {
	var e RegistryEntry
	found := false
	s.mu.RLock()
	for i := range s.registry.Hives {
		if s.registry.Hives[i].ID == id {
			e = s.registry.Hives[i]
			found = true
			break
		}
	}
	s.mu.RUnlock()
	if !found {
		return nil
	}
	return s.selfServiceBuildFor(&e)
}

// selfServiceBuildFor projects one registry entry. "Behind" is measured the
// way hosted rows measure it (behindTargetFor, commitsBehindTarget), and is
// cache-only, so a list request never waits on GitHub or the registry.
func (s *HubServer) selfServiceBuildFor(e *RegistryEntry) *selfServiceBuildView {
	channel, _, tag := ResolveSpokeReleaseChannel(e.ImageRef, "")
	v := selfServiceBuildView{
		Version:       e.Version,
		GitHash:       shortSHA(e.GitHash),
		GitBranch:     e.GitBranch,
		Channel:       channel,
		AutoUpgrade:   e.SpokeAutoUpgrade,
		Upgrading:     e.Upgrading,
		UpgradeFailed: e.UpgradeFailed,
	}
	if channel == "" {
		v.ImageTag = tag
	}
	if e.Upgrading {
		v.UpgradeTarget = e.UpgradeTarget
		if e.UpgradeRestartFallback != "" {
			v.UpgradePendingRestart = true
			v.RestartReason = e.UpgradeRestartFallback
		}
	}
	if e.UpgradeFailed {
		v.UpgradeError = e.UpgradeError
		if !e.UpgradeFailedAt.IsZero() {
			at := e.UpgradeFailedAt.UTC()
			v.UpgradeFailedAt = &at
		}
	}
	if e.GitHash != "" {
		if bt := s.behindTargetFor(e, ""); bt.SHA != "" {
			v.BehindRef = bt.Ref
			if n, known := commitsBehindTarget(e.GitHash, bt.SHA, s.logger); known {
				v.CommitsBehind = &n
			}
		}
	}
	if v == (selfServiceBuildView{}) {
		return nil
	}
	return &v
}
