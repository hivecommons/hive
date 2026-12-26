package dashboard

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// ReleaseChannelStatus is the JSON contract for "what channel does this spoke
// follow". Resolved is the honesty flag: when false the frontend must show the
// unknown state and the observed ImageTag, not a default.
type ReleaseChannelStatus struct {
	// Channel is the resolved release-channel name ("stable"/"candidate"/
	// "edge"), or "" when the spoke tracks a branch tag or a pin.
	Channel string `json:"channel"`
	// Resolved is true only when Channel names a real release channel. false
	// means "this spoke does not follow a release channel" — the dashboard must
	// say so plainly rather than inventing one.
	Resolved bool `json:"resolved"`
	// ImageTag is the tag actually observed on the spoke's own image ref, kept
	// even when it is not a channel so an operator can see what the resolution
	// saw. "" when the image ref carried no tag or could not be read.
	ImageTag string `json:"imageTag,omitempty"`
	// ImageRef is the observed image reference for unresolved refs without a
	// tag, such as digest pins, so the UI can show the pin rather than treating
	// it as unavailable.
	ImageRef string `json:"imageRef,omitempty"`
	// PendingChannel is a just-requested hub intent that has not landed in the
	// Deployment image yet. Channel remains the observed truth while this is set.
	PendingChannel string `json:"pendingChannel,omitempty"`
	// DesiredChannel is the channel the hub's policy says this hive should
	// follow, when the running image tag does not itself name a channel (a
	// hub-managed line can run a moving branch tag such as "v6-latest" between
	// rolls). It is set only when Resolved was achieved FROM the hub policy;
	// Channel then carries the same value. Empty when the image tag resolved on
	// its own or no hub target was available.
	DesiredChannel string `json:"desiredChannel,omitempty"`
	// Branch is the branch this binary was built from — the same value the
	// version menu shows. It lets the panel name what the hive is tracking when
	// its image reference cannot be read, instead of saying only "unknown".
	Branch string `json:"branch,omitempty"`
	// DigestVerdict is the hub's digest-verifiable deployment verdict
	// (#26127), delivered on the heartbeat policy: "verified" when the
	// running digest this spoke reported matches the digest its tracked
	// channel currently resolves to, "drifted" when both are known and
	// differ. Empty for every unknown — no channel, a digest pin, a spoke
	// too old to report its running digest, an unresolved channel, or a hub
	// too old to compute it — and rendered as nothing, never as drift.
	// DigestReason explains a drifted verdict.
	DigestVerdict   string `json:"digestVerdict,omitempty"`
	DigestReason    string `json:"digestReason,omitempty"`
	SelectorEnabled bool   `json:"selectorEnabled"`
	SelectorReason  string `json:"selectorReason,omitempty"`
	SelectorDetail  string `json:"selectorDetail,omitempty"`
	Detail          string `json:"detail"`
}

// buildReleaseChannelStatus resolves the channel a spoke follows from its own
// image ref (authoritative — it is what the kubelet pulls), falling back to the
// hub's tracked channel only for spokes too old to report an image ref. It is a
// thin, testable wrapper over spoke.ResolveReleaseChannel that adds the
// operator-facing detail string.
func buildReleaseChannelStatus(imageRef, trackedChannel string) ReleaseChannelStatus {
	channel, resolved, tag := spoke.ResolveReleaseChannel(imageRef, trackedChannel)
	st := ReleaseChannelStatus{Channel: channel, Resolved: resolved, ImageTag: tag, ImageRef: strings.TrimSpace(imageRef)}
	switch {
	case resolved:
		st.Detail = fmt.Sprintf("Following the %q release channel; updates arrive when that channel is retagged.", channel)
	case strings.TrimSpace(tag) != "":
		st.Detail = fmt.Sprintf("Not following a release channel: this hive's image tag %q is a branch tag or a pinned SHA, so it updates by tracking that tag directly.", tag)
	case strings.TrimSpace(imageRef) != "":
		st.Detail = fmt.Sprintf("Not following a release channel: this hive's image ref %q has no release-channel tag.", strings.TrimSpace(imageRef))
	default:
		st.Detail = "Release channel unknown: this hive's own image reference could not be read, so it cannot say which channel (if any) it follows."
	}
	return st
}

// applyHubDesiredChannel resolves the channel from the hub's upgrade policy
// when the running image tag does not itself name a release channel. A
// hub-managed hive can sit on a moving branch tag (v6-latest) between rolls,
// and that tag says nothing about the channel the hub has it on. Reporting
// "unknown" there contradicted a hub policy that plainly said "edge", and
// disabled the channel selector even though the hub's intent was known.
//
// The observed image tag remains authoritative whenever it names a channel:
// this only fills a gap the tag left. Nothing is invented when the policy has
// no valid channel either.
func applyHubDesiredChannel(st ReleaseChannelStatus, policy *spoke.HeartbeatUpgradePolicy) ReleaseChannelStatus {
	if st.Resolved || policy == nil || !(policy.HubManaged || policy.SpokeManaged) {
		return st
	}
	desired := strings.TrimSpace(policy.Channel)
	if !spoke.IsReleaseChannel(desired) {
		return st
	}
	st.DesiredChannel = desired
	st.Channel = desired
	st.Resolved = true
	if tag := strings.TrimSpace(st.ImageTag); tag != "" {
		st.Detail = fmt.Sprintf("Following the hub's desired %q release channel; this hive's image tag %q does not itself name a channel; the hub pins each spoke-delivered upgrade to the target's per-SHA image.", desired, tag)
	} else {
		st.Detail = fmt.Sprintf("Following the hub's desired %q release channel; this hive's image reference does not itself name a channel.", desired)
	}
	return st
}

// The three (plus one) mutually exclusive outcome states. Named constants keep
// the Go classifier and the frontend switch in step.
const (
	// upgradeAttemptNever — no upgrade has ever been attempted on this hive.
	// MUST be visually distinct from "succeeded": a blank panel is not success.
	upgradeAttemptNever = "never"
	// upgradeAttemptSucceeded — an instructed upgrade actually LANDED (the hive
	// booted on the target image). Recorded on the boot that lands it, so it
	// survives — unlike the in-flight marker, which is cleared on success.
	upgradeAttemptSucceeded = "succeeded"
	// upgradeAttemptFailed — an instructed upgrade exhausted its retry budget.
	upgradeAttemptFailed = "failed"
	// upgradeAttemptInProgress — an instructed upgrade is in flight and has not
	// landed yet (below the attempt budget).
	upgradeAttemptInProgress = "in_progress"
	// upgradeAttemptSuperseded — an in-flight request is no longer live truth:
	// the hive moved past it or it aged out without a completion signal.
	upgradeAttemptSuperseded = "superseded"
)

// UpgradeAttemptStatus is the JSON contract for "what happened on the last
// upgrade attempt". Every field is additive; a spoke too old to populate a
// field degrades to an explicit state rather than a wrong one.
type UpgradeAttemptStatus struct {
	State string `json:"state"`
	// Target is the commit/tag the attempt aimed at.
	Target string `json:"target,omitempty"`
	// At is the RFC3339 time the attempt was requested — shown so staleness is
	// obvious.
	At string `json:"at,omitempty"`
	// CompletedAt is the RFC3339 time a successful attempt was observed to have
	// landed. Only set for the succeeded state.
	CompletedAt string `json:"completedAt,omitempty"`
	// Reason carries the failure cause when one was recorded. Never swallowed:
	// a failed attempt with no recorded reason says so explicitly.
	Reason      string `json:"reason,omitempty"`
	Attempts    int    `json:"attempts,omitempty"`
	MaxAttempts int    `json:"maxAttempts,omitempty"`
	// Superseded is true when the recorded success is history: the hive has
	// since moved to a different commit (a floating-tag pull the hub rolled
	// without a new spoke-side outcome, #7262). Detail says so; the state stays
	// "succeeded" because that attempt did land.
	Superseded bool `json:"superseded,omitempty"`
	// RunningCommit is the commit the hive is running now, for the superseded
	// case, so the reader can see both.
	RunningCommit string `json:"runningCommit,omitempty"`
	// RunningSince is the RFC3339 time the currently running build came up
	// (process start). Set only for the superseded case so the dashboard can
	// age the RUNNING build rather than the stale upgrade it superseded:
	// At/CompletedAt describe the superseded attempt, not what runs.
	RunningSince string `json:"runningSince,omitempty"`
	// RolledExternally is true when the running build was not put there by the
	// spoke upgrader — the operator or hub rolled the Deployment directly (an
	// image bump, `kubectl rollout restart`, a floating-tag pull).
	RolledExternally bool `json:"rolledExternally,omitempty"`
	// Detail always explains the state and, for a failure, WHY.
	Detail string `json:"detail"`
}

// upgradeOutcome is the persisted "last upgrade LANDED" record the spoke writes
// on the boot that completes an upgrade (cmd/hive reconciles the in-flight
// marker against the running commit at startup). The in-flight marker cannot
// carry this: it is removed the moment the new image boots, so without a
// separate record a successful upgrade leaves no trace and collapses into
// "never attempted". Mirrors the shape cmd/hive writes.
type upgradeOutcome struct {
	TargetSHA   string    `json:"target_sha"`
	CurrentSHA  string    `json:"current_sha"`
	RequestedAt time.Time `json:"requested_at"`
	CompletedAt time.Time `json:"completed_at"`
}

// upgradeOutcomePath is where cmd/hive persists the last LANDED upgrade. Var,
// not const, so tests can point it at a fixture instead of the live PVC.
var upgradeOutcomePath = "/data/last-upgrade-outcome"

// readUpgradeOutcome returns the persisted last-successful-upgrade record, or
// nil when none exists (which, combined with an absent in-flight marker, is the
// genuine "never attempted" state).
func readUpgradeOutcome() *upgradeOutcome {
	data, err := os.ReadFile(upgradeOutcomePath)
	if err != nil {
		return nil
	}
	var o upgradeOutcome
	if err := json.Unmarshal(data, &o); err != nil || o.TargetSHA == "" {
		return nil
	}
	return &o
}

// buildUpgradeAttemptStatus classifies the last upgrade attempt from the two
// persisted sources the spoke keeps locally:
//
//   - marker  — readUpgradeMarker() output: present ONLY while an upgrade has
//     not landed (in flight or terminally failed). It always describes the most
//     recent, still-unresolved attempt, so it outranks a past success.
//   - outcome — the persisted last-LANDED record, which survives the success it
//     records.
//
// Ordering: an unresolved attempt (marker) outranks a past success (outcome),
// which outranks "never attempted".
func buildUpgradeAttemptStatus(outcome *upgradeOutcome, marker map[string]any, runningSHA string) UpgradeAttemptStatus {
	if marker != nil {
		st := UpgradeAttemptStatus{}
		st.Target, _ = marker["target"].(string)
		st.Attempts, _ = marker["attempts"].(int)
		st.MaxAttempts, _ = marker["maxAttempts"].(int)
		if s, ok := marker["requestedAt"].(string); ok {
			st.At = s
		}
		if s, ok := marker["lastError"].(string); ok {
			st.Reason = s
		}
		failed, _ := marker["failed"].(bool)
		if failed {
			if upgradeImageBuildingReason(st.Reason) {
				st.State = upgradeAttemptInProgress
				st.Detail = fmt.Sprintf("Upgrade to %s queued — image building.",
					orUnknownSHA(st.Target))
				return st
			}
			st.State = upgradeAttemptFailed
			why := strings.TrimSpace(st.Reason)
			if why == "" {
				st.Detail = fmt.Sprintf("Last upgrade to %s FAILED after %d/%d attempts. No failure reason was recorded — the image never became the running image; check that the spoke can patch its own Deployment (hive-self-upgrade Role) and that the deployment tracks a tag carrying the target SHA.",
					orUnknownSHA(st.Target), st.Attempts, st.MaxAttempts)
			} else {
				st.Detail = fmt.Sprintf("Last upgrade to %s FAILED after %d/%d attempts: %s",
					orUnknownSHA(st.Target), st.Attempts, st.MaxAttempts, why)
			}
			return st
		}
		st.State = upgradeAttemptInProgress
		st.Detail = fmt.Sprintf("Upgrade to %s is in progress (attempt %d of %d) and has not landed yet.",
			orUnknownSHA(st.Target), st.Attempts, st.MaxAttempts)
		if why := strings.TrimSpace(st.Reason); why != "" {
			st.Detail += " Last error: " + why
		}
		return st
	}

	if outcome != nil {
		st := UpgradeAttemptStatus{State: upgradeAttemptSucceeded, Target: outcome.TargetSHA}
		if !outcome.RequestedAt.IsZero() {
			st.At = outcome.RequestedAt.UTC().Format(time.RFC3339)
		}
		if !outcome.CompletedAt.IsZero() {
			st.CompletedAt = outcome.CompletedAt.UTC().Format(time.RFC3339)
		}
		when := st.CompletedAt
		if when == "" {
			when = st.At
		}
		landed := ""
		if when != "" {
			landed = fmt.Sprintf(" (landed %s)", when)
		}
		// The outcome file is written once, when the instructed upgrade lands.
		// A later hub-side roll (a :stable/:edge floating-tag pull) moves the
		// pod without touching it, so "running the target image" must be
		// checked against the commit actually running, not assumed.
		if runningSHA != "" && outcome.TargetSHA != "" && !sameCommitDashboard(runningSHA, outcome.TargetSHA) {
			st.Superseded = true
			st.RolledExternally = true
			st.RunningCommit = shortSHADashboard(runningSHA)
			// Lead with the running commit so this line cannot be read as a
			// second, conflicting "current version" next to the version menu.
			st.Detail = fmt.Sprintf("The hive is running %s. The last spoke-side upgrade (to %s%s) has since been superseded — the hive was rolled externally (by the hub, an operator, or a floating image tag), not by a spoke-side upgrade.",
				st.RunningCommit, orUnknownSHA(outcome.TargetSHA), landed)
			return st
		}
		st.Detail = fmt.Sprintf("Last upgrade to %s SUCCEEDED — the hive is running the target image%s.",
			orUnknownSHA(outcome.TargetSHA), landed)
		return st
	}

	return UpgradeAttemptStatus{
		State:  upgradeAttemptNever,
		Detail: "No upgrade has been attempted on this hive yet. This is not the same as 'up to date': nothing has tried to move it.",
	}
}

// SpokeReleaseStatus is the single object the dashboard fetches to answer #7092:
// which channel the spoke follows, and what happened on the last upgrade
// attempt.
type SpokeReleaseStatus struct {
	Channel ReleaseChannelStatus `json:"channel"`
	Attempt UpgradeAttemptStatus `json:"attempt"`
	// HubReachable is false when the spoke's heartbeat loop has not reached the
	// hub recently, so the dashboard can warn that this view may be stale rather
	// than presenting it as current truth. nil (omitted) when there is no hub
	// heartbeat to judge — e.g. a standalone hive with no hub configured — so
	// such a hive is not told its hub "has not been reached".
	HubReachable *bool `json:"hubReachable,omitempty"`
	// LastHeartbeatAt is the RFC3339 time of the most recent heartbeat attempt,
	// "" when the loop has not run (e.g. no hub configured).
	LastHeartbeatAt string `json:"lastHeartbeatAt,omitempty"`
}

// buildSpokeReleaseStatus assembles the combined surface from what the spoke
// knows locally. imageRef/trackedChannel drive channel resolution; outcome and
// marker drive the attempt classification; heartbeat freshness drives the
// staleness warning.
func buildSpokeReleaseStatus(imageRef, trackedChannel string, outcome *upgradeOutcome, marker map[string]any, runningSHA string, lastBeat time.Time, beatOK bool, staleAfter time.Duration) SpokeReleaseStatus {
	st := SpokeReleaseStatus{
		Channel: buildReleaseChannelStatus(imageRef, trackedChannel),
		Attempt: buildUpgradeAttemptStatus(outcome, marker, runningSHA),
	}
	if beatOK && !lastBeat.IsZero() {
		st.LastHeartbeatAt = lastBeat.UTC().Format(time.RFC3339)
		reachable := time.Since(lastBeat) <= staleAfter
		st.HubReachable = &reachable
	}
	return st
}

// enforceRunningCommitInvariant is the final guard on the Channel card: a
// recorded success naming a commit other than the one running is history, not
// current truth, whichever selector produced it (#11194).
func enforceRunningCommitInvariant(at UpgradeAttemptStatus, runningSHA string) UpgradeAttemptStatus {
	if at.State != upgradeAttemptSucceeded || at.Superseded || runningSHA == "" || at.Target == "" || sameCommitDashboard(runningSHA, at.Target) {
		return at
	}
	at.Superseded = true
	at.RolledExternally = true
	at.RunningCommit = shortSHADashboard(runningSHA)
	at.Detail = fmt.Sprintf("The hive is running %s. The last recorded upgrade (to %s) has since been superseded — the hive was rolled externally (by the hub, an operator, or a floating image tag).",
		at.RunningCommit, orUnknownSHA(at.Target))
	return at
}

// stampRunningSince records when the running build came up on a superseded
// attempt, so the Channel card ages the build that is actually running instead
// of the upgrade it superseded. A superseded note older than the
// running build is history and is left for the secondary line; it is never
// promoted back to the headline. No-op for every other state: there the
// attempt's own timestamps already describe what is running.
func stampRunningSince(at UpgradeAttemptStatus, startedAt time.Time) UpgradeAttemptStatus {
	if !at.Superseded || startedAt.IsZero() {
		return at
	}
	at.RunningSince = startedAt.UTC().Format(time.RFC3339)
	return at
}
