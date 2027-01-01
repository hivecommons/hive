package fleetreport

import "strings"

// IsBenignMessage reports whether a raw log message is noise the generic
// repeated-error feed must not report: the read/keepalive i/o timeout rule
// (benignIOTimeout, fleetreport.go) applied to the whole line, GitHub
// rate-limit and pacing refusals (IsGitHubRateLimited), gateway failures
// (IsGitHubUpstreamUnavailable), every benignSubstrings entry, and the
// exact-message exclusions matched in the function body below.
func IsBenignMessage(msg string) bool {
	m := strings.ToLower(msg)
	// A repository's AGENTS.md outgrowing the injection cap is operator
	// content enforcement working as designed (#12129), re-logged on every
	// kick for that repo (#17318). The WARN stays in local logs; "agentsmd:
	// parse failed, skipping injection" remains reportable.
	if strings.TrimSpace(m) == "agentsmd: agents.md exceeded the injection cap; sections dropped whole" {
		return true
	}
	// The bounded rebase loop hands an unresolved conflict to a person after
	// its attempt cap. Repeated polls of that same handoff are expected, not
	// a runtime defect (#16510). Keep other rebase failures reportable.
	if strings.TrimSpace(m) == "rebase attempts exhausted; leaving the conflict to a person" {
		return true
	}
	// A moved held branch requires fresh review: this is the hold guard
	// enforcing merge safety, not a runtime defect (#16100). Match only the
	// successful refusal; provenance, comment and re-hold failures stay reportable.
	if strings.TrimSpace(m) == "hold guard: branch moved while hold-gated — blocking auto-merge, requiring fresh review" {
		return true
	}
	// A sentinel finding flags a PR for a human: the sweep working as designed,
	// not a runtime defect (#16112). Match only the finding notice; "sentinel
	// sweep failed" and non-pacing "sentinel sweep: PR skipped" remain reportable.
	if strings.TrimSpace(m) == "sentinel alert" {
		return true
	}
	// The visibility-only busy condition WARN (src/crux/agent/busy_visibility.go
	// refreshBusyVisibilityLocked) surfaces busy-no-activity / busy-over-ceiling
	// to local logs and the dashboard before busyNoActivityStall restarts the
	// pane (decision B on hivecommons/hive#12787, sibling of #15313). Because
	// the feed keys on the message alone, multiple agents entering the
	// condition within 10 minutes crossed the unclassified repeat threshold
	// (hivecommons/hive#29339). Kicks that keep failing after the restart are
	// reported under kick_failed_repeatedly instead.
	if strings.TrimSpace(m) == "agent busy with no deliverable kick visibility condition" {
		return true
	}
	// The GitHub proxy refusing a request its mode, write-surface or
	// issue-shape policy forbids (recordViolation, crux/proxy) is sandbox
	// enforcement working as designed: the agent gets a denial body, the
	// refusal is counted per agent and audited. The WARN fires once per
	// distinct (agent, method, path), so one agent probing a few forbidden
	// endpoints crossed the repeat threshold (hivecommons/hive#18230). Match
	// only the refusal notice; proxy forwarding and read failures stay
	// reportable.
	if strings.TrimSpace(m) == "proxy request blocked" {
		return true
	}
	// ioscan fail-closed withholding a kick because untrusted issue/PR text
	// tripped the injection policy is the defense working as designed on
	// content, not a classifier outage or hive defect (hivecommons/hive#18459);
	// it is audited and warned once per agent. The classifier-outage variant
	// ("ioscan fail-closed blocked kick", ClassIOScanClassifierUnavail) stays
	// reportable. Strings from pkg/scheduler warnBlockedKick.
	switch strings.TrimSpace(m) {
	case "ioscan fail-closed withheld kick on an injection finding",
		"ioscan fail-closed withheld held-pr coordination kick on an injection finding",
		"ioscan fail-closed withheld kick on a spent classifier call limit",
		"ioscan fail-closed withheld held-pr coordination kick on a spent classifier call limit":
		return true
	}
	// A CI gate refusal is the merge safety policy working as designed, even
	// when a required check remains unsuccessful across repeated polls (#14364).
	// Keep the operator warning, but do not turn it into a runtime defect.
	if strings.TrimSpace(m) == "merge-request watcher: refused to merge, ci not confirmed" {
		return true
	}
	// The open change-request gate (#20067) refusing an approval, label or
	// merge while a writer's change request is open is the gate working as
	// designed: the sweep maps the refusal onto the human-changes-requested
	// skip reason, the PR waits for that reviewer to approve or the review to
	// be dismissed, and the dashboard already shows it in that lane. The WARN
	// fires on every sweep pass for as long as the review stays open, so a PR
	// blocked for ten minutes crossed the unclassified repeat threshold on its
	// own (hivecommons/hive#25535). Both forge gates log it (pkg/github's
	// changes_requested_gate.go and pkg/forge's gitea_review_gate.go). Match
	// only the blocked notice; the failed-review-read variant ("could not
	// read reviews; refusing to approve, label or merge") and the operator
	// override notice stay reportable.
	if strings.TrimSpace(m) == "open change request blocks hive approval, label or merge" {
		return true
	}
	// A human-merge-path PR that does not qualify for the pin-only exception
	// (#16265) is refused by policy: the request is denied, the PR is held for
	// a person, and the companion "DENIED (policy)" line is already benign.
	// Agents re-request the same PR, so the rejection detail crossed the repeat
	// threshold on its own (hivecommons/hive#20169). Match only the rejection
	// notice; hold and changed-file listing failures stay reportable.
	if strings.TrimSpace(m) == "merge-request watcher: pin-only exception rejected" {
		return true
	}
	// Pending expiry is a bounded retry, logged per perspective/PR. A burst
	// across unrelated reviews is not a repeated runtime defect (#13850).
	// Match only the retry notification: "review dispatch exhausted; holding
	// PR for a human" and failures during expiry must remain reportable.
	if strings.TrimSpace(m) == "review pending expired" {
		return true
	}
	// Per-agent quota enforcement is expected backpressure, not a runtime
	// defect. Different agents/windows can cross the repeat threshold even
	// though the proxy already warns only once per agent per window (#14346).
	switch strings.TrimSpace(m) {
	case "agent github api hourly cap reached", "agent github api hourly budget above soft threshold":
		return true
	}
	// The eval cycle withholding kicks from agents out of provider quota
	// (#18112) or behind a clipped spending limit (#15809) is backpressure
	// working as designed: the notice repeats every cycle until the quota
	// resets and a probe kick clears it, so it crossed the repeat threshold on
	// its own (hivecommons/hive#18239). Match only the complete notices;
	// failures to gate, probe or deliver kicks stay reportable.
	switch strings.TrimSpace(m) {
	case "provider quota exhausted: withholding agent kicks",
		"provider spending limit: withholding agent kicks",
		"provider spending limit: withholding all but the probe kick":
		return true
	}
	// The open-PR backpressure gate (gateKickMessagesForOpenPRBackpressure,
	// hivecommons/hive#21371) withholding filing agents' kicks while open
	// hive PRs are at governor.max_open_hive_prs is the gate working as
	// designed: the notice repeats every eval cycle until merges bring the
	// count under the limit, so it crossed the repeat threshold on its own
	// (hivecommons/hive#22724). Match only the complete notice.
	if strings.TrimSpace(m) == "open hive pr backpressure: withholding agent kicks" {
		return true
	}
	// The pr-gate observer dropping a webhook delivery because its bounded
	// in-flight slots are full is backpressure working as designed: a later
	// delivery or the gate sweep re-evaluates the same PR, so nothing is lost
	// (prGateDrops.log, src/pkg/dashboard/api_pr_gate.go). The warning is
	// already rate-limited to one per minute with the suppressed count
	// attached (hivecommons/hive#21951), but a sustained burst of deliveries
	// (a dependabot batch) still crossed the repeat threshold on its own
	// (hivecommons/hive#26187). Match only the complete notice; gate
	// status-post and canary failures stay reportable.
	if strings.TrimSpace(m) == "pr-gate: event dropped, too many in flight; a later event or sweep covers it" {
		return true
	}
	// The pr-request watcher's overlapping-files refusal is the duplicate
	// guard working as designed: another hive agent's open PR already edits
	// the requested file set, so no second PR is opened and the branch stays
	// on the remote (src/pkg/github/pr_request_watcher.go). The outcome is
	// already communicated everywhere it matters — a redirect comment on the
	// blocking PR, a note on the blocked issues, the blocking PR in the
	// agent's result file, and the duplicate_reason audit record — and a hive
	// in surge mode routinely has several agents' requests land on one open
	// PR, so five refusals in ten minutes are coordination, not a defect
	// (hivecommons/hive#24331). Match only the complete notice; other
	// pr-request watcher failures stay reportable.
	if strings.TrimSpace(m) == "pr-request watcher: no pr opened - another hive agent's open pr edits an overlapping set of files; the branch stays on the remote" {
		return true
	}
	// The governor's resume-kick gate refusing a crash-restarted agent
	// (mergeResumeKicks, cmd/hive) is the cadence/budget policy working as
	// designed (#2573, #2627): the held agent is surfaced as a dashboard alert
	// (interval throttle) or under the fleet-wide budget banner, and the
	// notice repeats every eval cycle until the next scheduled slot, so it
	// crossed the repeat threshold on its own (hivecommons/hive#21958). Match
	// only the complete gate notices; kick delivery failures stay reportable.
	switch strings.TrimSpace(m) {
	case "restarted agent not resume-kicked (cadence/budget gate); it idles until its next scheduled slot",
		"restarted agent not resume-kicked (cadence/budget gate); budget exhausted, kicks suspended":
		return true
	}
	// Contributor tier limits are normal policy enforcement on each poll,
	// not runtime failures (#14414). Match the complete notices so failures
	// to enforce or persist a limit remain reportable.
	switch strings.TrimSpace(m) {
	case "[contribute-ws] refusing task: concurrency limit reached",
		"[contribute-ws] refusing task: hourly rate limit reached",
		"[contribute-ws] refusing task: daily rate limit reached":
		return true
	}
	if benignIOTimeout(m, m) || IsGitHubRateLimited(m) || IsGitHubUpstreamUnavailable(m) {
		return true
	}
	for _, s := range benignSubstrings {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}
