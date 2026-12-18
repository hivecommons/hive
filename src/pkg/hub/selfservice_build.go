package hub

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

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
	UpgradePendingRestart bool                       `json:"upgrade_pending_restart,omitempty"`
	RestartReason         string                     `json:"restart_reason,omitempty"`
	UpgradeFailed         bool                       `json:"upgrade_failed,omitempty"`
	UpgradeError          string                     `json:"upgrade_error,omitempty"`
	UpgradeFailedAt       *time.Time                 `json:"upgrade_failed_at,omitempty"`
	UpgradeStartedAt      *time.Time                 `json:"upgrade_started_at,omitempty"`
	UpgradeDrainUntil     *time.Time                 `json:"upgrade_drain_until,omitempty"`
	UpgradeDetails        *selfServiceUpgradeDetails `json:"upgrade_details,omitempty"`
}

type selfServiceUpgradeDetails struct {
	Runtime  string                 `json:"runtime,omitempty"`
	Schedule string                 `json:"schedule,omitempty"`
	History  []spoke.UpgradeAttempt `json:"history,omitempty"`
}

func sanitizeSelfServiceUpgrade(report *spoke.SelfServiceUpgradeReport) *spoke.SelfServiceUpgradeReport {
	if report == nil {
		return nil
	}
	var out spoke.SelfServiceUpgradeReport
	switch report.Runtime {
	case "kubernetes", "podman-quadlet", "docker-compose", "podman", "local":
		out.Runtime = report.Runtime
	}
	switch report.Schedule {
	case "manual", "external":
		out.Schedule = report.Schedule
	}
	if a := report.LastOutcome; a != nil && !a.EndedAt.IsZero() && (a.Outcome == spoke.UpgradeOutcomeDone || a.Outcome == "failed") {
		out.LastOutcome = &spoke.UpgradeAttempt{
			Target: selfServiceHistoryRef(a.Target), From: selfServiceHistoryRef(a.From),
			StartedAt: a.StartedAt.UTC(), EndedAt: a.EndedAt.UTC(), Outcome: a.Outcome,
		}
	}
	if out == (spoke.SelfServiceUpgradeReport{}) {
		return nil
	}
	return &out
}

func selfServiceHistoryRef(ref string) string {
	if len(ref) >= StandardSHALen && len(ref) <= 40 && isHexString(ref) {
		return shortSHA(ref)
	}
	switch ref {
	case "stable", "candidate", "edge":
		return ref
	default:
		return ""
	}
}

// selfServiceAttemptStillCurrent reports whether a reported upgrade attempt
// still describes the running hive: it did not land on its target, and the
// hive has not moved off the commit it started from. Without a running hash
// or a recorded starting commit it cannot tell, and keeps the attempt.
func selfServiceAttemptStillCurrent(a *spoke.UpgradeAttempt, running string) bool {
	running = strings.ToLower(strings.TrimSpace(running))
	if running == "" {
		return true
	}
	sameCommit := func(ref string) bool {
		ref = strings.ToLower(ref)
		if len(ref) < StandardSHALen || !isHexString(ref) {
			return false
		}
		return strings.HasPrefix(running, ref) || strings.HasPrefix(ref, running)
	}
	if sameCommit(a.Target) {
		return false
	}
	if from := strings.ToLower(a.From); len(from) >= StandardSHALen && isHexString(from) {
		return sameCommit(from)
	}
	return true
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
		if !e.UpgradeStartedAt.IsZero() {
			at := e.UpgradeStartedAt.UTC()
			v.UpgradeStartedAt = &at
		}
		if e.UpgradeRestartFallback != "" {
			v.UpgradePendingRestart = true
			v.RestartReason = e.UpgradeRestartFallback
		}
	}
	if !e.UpgradeDrainUntil.IsZero() {
		at := e.UpgradeDrainUntil.UTC()
		v.UpgradeDrainUntil = &at
		if v.UpgradeTarget == "" && e.UpgradeDrain != nil {
			v.UpgradeTarget = selfServiceHistoryRef(e.UpgradeDrain.Target)
		}
	}
	if e.UpgradeFailed {
		v.UpgradeError = e.UpgradeError
		if !e.UpgradeFailedAt.IsZero() {
			at := e.UpgradeFailedAt.UTC()
			v.UpgradeFailedAt = &at
		}
	}
	reportedFailure := false
	if report := e.SelfServiceUpgrade; report != nil {
		v.UpgradeDetails = &selfServiceUpgradeDetails{Runtime: report.Runtime, Schedule: report.Schedule}
		if a := report.LastOutcome; a != nil {
			v.UpgradeDetails.History = append(v.UpgradeDetails.History, *a)
			// A reported failure is history, but it only drives the
			// "upgrade failed" badge while the hive still runs the commit the
			// attempt started from: an external upgrade (image bump, rollout,
			// Compose edit) rewrites neither spoke record, so the row would
			// otherwise stay red forever. Same rule as the registry latch,
			// which clears when the running GitHash moves.
			reportedFailure = a.Outcome == "failed" && selfServiceAttemptStillCurrent(a, e.GitHash)
			if !v.Upgrading && reportedFailure && (v.UpgradeFailedAt == nil || a.EndedAt.After(*v.UpgradeFailedAt)) {
				v.UpgradeFailed = true
				v.UpgradeFailedAt = &a.EndedAt
			}
		}
	}
	// The registry latch records a failure from the running commit too (it
	// clears once GitHash moves), so when the report already carries a current
	// failure they are the same attempt: fold the latch's sanitized cause into
	// that row instead of listing a second one. Timestamps cannot decide this:
	// EndedAt is the spoke's clock and UpgradeFailedAt the hub's.
	if e.UpgradeFailed && !e.UpgradeFailedAt.IsZero() {
		if reportedFailure {
			if h := &v.UpgradeDetails.History[0]; h.Reason == "" {
				h.Reason = e.UpgradeError
			}
		} else {
			if v.UpgradeDetails == nil {
				v.UpgradeDetails = &selfServiceUpgradeDetails{}
			}
			a := spoke.UpgradeAttempt{Outcome: "failed", EndedAt: e.UpgradeFailedAt.UTC(), Reason: e.UpgradeError}
			if len(v.UpgradeDetails.History) > 0 && a.EndedAt.After(v.UpgradeDetails.History[0].EndedAt) {
				v.UpgradeDetails.History = append([]spoke.UpgradeAttempt{a}, v.UpgradeDetails.History...)
			} else {
				v.UpgradeDetails.History = append(v.UpgradeDetails.History, a)
			}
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
