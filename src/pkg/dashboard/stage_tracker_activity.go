package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
)

// StageTrackerActivity keeps independent observations separate from the lane's
// native stage and next mover. Worker activity requires assignment AND worker;
// CI activity uses the resolved required set when branch protection is known,
// otherwise every check run observed on the head.
type StageTrackerActivity struct {
	Head    string `json:"head"`
	State   string `json:"state"`
	Caption string `json:"caption"`
	// Detail is the longer, plain-language sentence behind Caption: what
	// the state means and what would move it. The chevron clamps Caption;
	// the tooltip carries Detail in full.
	Detail     string     `json:"detail,omitempty"`
	Actor      string     `json:"actor,omitempty"`
	Source     string     `json:"source"`
	ObservedAt *time.Time `json:"observed_at,omitempty"`
	Since      *time.Time `json:"since,omitempty"`
	Blocker    string     `json:"blocker,omitempty"`
	URL        string     `json:"url,omitempty"`
	Active     bool       `json:"active,omitempty"`
	// HeldRuns is set on the CI track while GitHub holds the head's workflow
	// runs for approval (stage_tracker_held_ci.go).
	HeldRuns *StageTrackerHeldRuns `json:"held_runs,omitempty"`
	// askedQuestion is reviewDeciderQuestion of the head's verdict: the only
	// text that may name who is asked. Blocker can be a reviewer's summary.
	askedQuestion string
	// askedRiskHigh: the reviewer marked that question as high risk.
	askedRiskHigh bool
	// noCI: the base's policy was read and requires no check, and the head
	// has no check run and no commit status (stageTrackerHeadHasNoCI).
	noCI bool
	// Check counts on the current head for the CI track (hivecommons/hive#16484):
	// over the required checks when branch protection is known, otherwise
	// over every check run observed on the head. ChecksTotal == 0 means no
	// count could be made ("CI ?/?").
	ChecksPassed  int      `json:"checks_passed,omitempty"`
	ChecksTotal   int      `json:"checks_total,omitempty"`
	ChecksFailed  int      `json:"checks_failed,omitempty"`
	ChecksFailing []string `json:"checks_failing,omitempty"`
	// ChecksPending names the counted checks with no final result yet
	// (running, queued, or not reported), so the chevron can name the last
	// one or two the head waits on (hivecommons/hive#16630).
	ChecksPending []string `json:"checks_pending,omitempty"`
	// ChecksSkipped names the counted checks whose result is skipped or
	// neutral (a job skipped by its own `if:` condition). They are finished
	// and count in ChecksPassed, never in ChecksPending: the merge gate does
	// not block on them (github.CheckConclusionNonBlocking), so the strip
	// never shows one as running or stuck.
	ChecksSkipped []string `json:"checks_skipped,omitempty"`
	// ChecksAdvisory names the counted checks that finished red, cancelled or
	// timed out but that the merge policy never lets block a merge
	// (github.IsIgnorableCICheck: an advisory, continue-on-error job such as
	// the mutation score, a report-only job, the browser suites). Where the
	// required set is not known by name they are finished and count in
	// ChecksPassed, never in ChecksFailed: nobody owes a fix for them, so the
	// head does not read red and no worker is sent to it
	// (hivecommons/hive#27321, hivecommons/docs#975).
	ChecksAdvisory []string `json:"checks_advisory,omitempty"`
	// ChecksStuck names the pending checks that have been queued or in
	// progress longer than trackerCheckStuckAfter: they are not running in
	// any useful sense and will not finish on their own
	// (hivecommons/hive#18769). StuckSince is when the oldest one started.
	ChecksStuck []string   `json:"checks_stuck,omitempty"`
	StuckSince  *time.Time `json:"stuck_since,omitempty"`
	// stallRerun: the hive is re-running the job of a confirmed stall.
	stallRerun bool
	// Perspective counts on the current head for the Review track: Total is
	// the swarm's expected set for this PR (configured perspectives plus any
	// extra one dispatched or reported for the head), Done the ones with a
	// verdict for the current head.
	PerspectivesDone  int `json:"perspectives_done,omitempty"`
	PerspectivesTotal int `json:"perspectives_total,omitempty"`
	// Elapsed is the compact age the board chip prints beside the state
	// word: how long a reviewer has held the PR ("6m") or how long a review
	// has sat queued with nobody on it ("42m"). Empty when there is no
	// measured interval, so the chip says nothing it cannot back up.
	Elapsed string `json:"elapsed,omitempty"`
	// Perspectives lists each perspective's latest verdict on the head
	// (dissent preserved) so the tooltip can explain a settled review
	// (hivecommons/hive#16617).
	Perspectives []StageTrackerPerspective `json:"perspectives,omitempty"`
	// Tide is Prow's merge-bot status on the current head when it is not
	// successful. Prow states the missing merge prerequisites in its
	// description ("Not mergeable. Needs approved, lgtm labels."), so the
	// merge-gate row can name the real blocker instead of saying only
	// "waiting on the merge queue" (hivecommons/hive#25635).
	Tide *StageTrackerTide `json:"tide,omitempty"`
}

// StageTrackerTide is one non-successful Tide commit status on the head.
type StageTrackerTide struct {
	State       string `json:"state"`
	Conclusion  string `json:"conclusion,omitempty"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
}

// Pending reports a Tide status that has not concluded success.
func (t *StageTrackerTide) Pending() bool {
	return t != nil && !(t.State == "completed" && t.Conclusion == "success")
}

// stageTrackerTideOnHead returns the newest Tide status on the head, or nil
// when the head carries none or the only one observed succeeded.
func stageTrackerTideOnHead(a *github.PRCIActivity) *StageTrackerTide {
	newest := stageTrackerNewestPendingTide(a)
	if newest == nil {
		return nil
	}
	return &StageTrackerTide{State: newest.State, Conclusion: newest.Conclusion, Description: strings.TrimSpace(newest.Description), URL: newest.URL}
}

// stageTrackerNewestPendingTide returns the newest Tide check on the PR's
// head, or nil when there is none or it already succeeded. It is the one
// selection rule both the row's tide field and the CI detail read.
func stageTrackerNewestPendingTide(a *github.PRCIActivity) *github.PRActivityCheck {
	if a == nil {
		return nil
	}
	var newest *github.PRActivityCheck
	for i := range a.Checks {
		check := &a.Checks[i]
		if !strings.EqualFold(check.Name, stageTrackerTideContext) || (check.Head != "" && !strings.EqualFold(check.Head, a.Head)) {
			continue
		}
		if newest == nil || (check.Since != nil && (newest.Since == nil || check.Since.After(*newest.Since))) {
			newest = check
		}
	}
	if newest == nil || (newest.State == "completed" && newest.Conclusion == "success") {
		return nil
	}
	return newest
}

// StageTrackerPerspective is one perspective's current verdict on the head
// with its first finding, when it reported one.
type StageTrackerPerspective struct {
	Name    string `json:"name"`
	Verdict string `json:"verdict"`
	Summary string `json:"summary,omitempty"`
}

const trackerActivityFreshWindow = 2 * time.Minute

func trackerUnknownActivity(head, caption string) *StageTrackerActivity {
	return &StageTrackerActivity{Head: head, State: "unknown", Caption: caption, Source: "unavailable"}
}

func stageTrackerCIActivity(pr github.PullRequest, now time.Time) *StageTrackerActivity {
	out := trackerUnknownActivity(pr.HeadSHA, stageTrackerCINoDataCaption(pr.HeadSHA))
	out.Detail = "hive has not yet seen which checks branch protection requires, or any check run or commit status for the PR's current commit."
	a := pr.CIActivity
	if a == nil || pr.HeadSHA == "" || !strings.EqualFold(a.Head, pr.HeadSHA) {
		return out
	}
	// The gates stay on `full`: Tide's words and link are read from it.
	full := a
	out.Tide = stageTrackerTideOnHead(full)
	a = stageTrackerCITestActivity(a)
	a = stageTrackerDropHeldPolicy(a, pr.Labels)
	out.Source, out.ObservedAt = a.Source, a.ObservedAt
	if a.RequiredSource != "" {
		out.Source += "+required-" + a.RequiredSource
	}
	if a.StatusesKnown {
		out.Source += "+github-commit-statuses"
	}
	if !a.RequiredKnown || a.RequiredSource == "" || len(a.RequiredChecks) == 0 || len(a.Required) == 0 {
		stageTrackerCountHeadChecks(out, a, now)
		out.Active = out.State == "running" && !stageTrackerAllChecksStuck(out)
		out.noCI = stageTrackerHeadHasNoCI(full)
		return out
	}
	type requiredObservation struct {
		name   string
		checks []github.PRActivityCheck
	}
	var observations []requiredObservation
	for _, name := range a.Required {
		found := false
		for _, binding := range a.RequiredChecks {
			if binding.Name == name {
				scoped := *a
				scoped.RequiredChecks = []github.PRRequiredCheck{binding}
				checks := scoped.ChecksForRequired(name)
				var runs, statuses []github.PRActivityCheck
				for _, check := range checks {
					if check.Kind == "commit_status" {
						statuses = append(statuses, check)
					} else {
						runs = append(runs, check)
					}
				}
				if len(statuses) > 0 && binding.AppKnown && (binding.AppID == nil || *binding.AppID == -1) {
					observations = append(observations, requiredObservation{name, statuses})
					if len(runs) > 0 {
						observations = append(observations, requiredObservation{name, runs})
					}
				} else {
					observations = append(observations, requiredObservation{name, checks})
				}
				found = true
			}
		}
		if !found {
			stageTrackerCountHeadChecks(out, a, now)
			out.Active = out.State == "running" && !stageTrackerAllChecksStuck(out)
			return out
		}
	}
	out.State, out.Caption = "passing", "CI green"
	// Per required-check name: the leading state across its observations,
	// for the passed / failed counts.
	perName := map[string]string{}
	running, queued, queuedName := false, false, ""
	// Per required-check name: which have a final result, for the running count.
	settled := map[string]bool{}
	for _, name := range a.Required {
		settled[name] = true
	}
	// Required checks with no run at all, or only a pending commit status:
	// on a Prow repository, a presubmit that never ran or has not finished.
	presubmitWaiting := map[string]bool{}
	// Per required-check name: when its queued or running observation began.
	pendingSince := map[string]time.Time{}
	// Required checks with no run on the head while commit statuses were
	// not read: unknown rather than missing, with the no-run caption.
	noRunUnread := map[string]bool{}
	// Required checks that finished skipped or neutral: passed for the
	// tally, as the merge gate treats them.
	skippedNames := map[string]bool{}
	for _, observation := range observations {
		name := observation.name
		check := github.PRActivityCheck{}
		ok := len(observation.checks) > 0
		if ok {
			check = observation.checks[0]
		}
		state := "unknown"
		switch {
		case len(observation.checks) > 1:
			state = "unknown"
		case !ok:
			// No run of that name on the head. With commit statuses read it
			// is missing; without them a status could still provide it, so
			// the word stays unknown — but a settled unknown, never motion
			// (hivecommons/hive#17508), with the no-run caption below.
			if a.StatusesKnown {
				state = "missing"
			} else {
				noRunUnread[name] = true
			}
		case check.State == "queued" || check.State == "waiting" || check.State == "pending" || check.State == "requested":
			state = "queued"
			queued = true
			queuedName = name
		case check.State == "in_progress":
			state = "running"
			running = true
		case check.State == "completed":
			switch {
			case check.Conclusion == "success":
				state = "passing"
			case github.CheckConclusionNonBlocking(check.Conclusion):
				// The merge gate lets a skipped or neutral required check
				// through, as branch protection does: it is a pass here
				// too, never a pending or stuck check.
				state = "passing"
				skippedNames[name] = true
			case github.CheckConclusionIsRed(check.Conclusion):
				state = "failing"
			}
		}
		if state == "missing" || (state == "queued" && len(observation.checks) == 1 && check.Kind == "commit_status") {
			presubmitWaiting[name] = true
		}
		if state != "passing" && state != "failing" {
			settled[name] = false
		}
		// Check runs only: a pending commit status carries when it was
		// posted, not when a job started.
		if (state == "running" || state == "queued") && check.Since != nil && check.Kind != "commit_status" {
			pendingSince[name] = *check.Since
		}
		// A red required check leads, then missing/unknown, then running/queued.
		rank := map[string]int{"passing": 0, "queued": 1, "running": 2, "unknown": 4, "missing": 5, "failing": 6}
		if previous, seen := perName[name]; !seen || rank[state] >= rank[previous] {
			perName[name] = state
		}
		if rank[state] >= rank[out.State] {
			out.State, out.Since, out.URL = state, check.Since, check.URL
			out.ObservedAt = a.ObservedAt
			if check.Kind == "commit_status" {
				out.ObservedAt = a.StatusesObservedAt
			}
			if state != "passing" {
				out.Blocker = name
			}
		}
	}
	statusesMissing := out.State == "passing" && a.NeedsCommitStatusEvidence() && !a.StatusesKnown
	if statusesMissing {
		out.State, out.Blocker = "unknown", "commit statuses not observed"
	}
	// Motion on the head leads every settled word: while any required
	// check still runs or waits for a runner the track is running, however
	// red, unreported or ambiguous its neighbours are — a ring that is not
	// yet full is a running ring, so the chevron stays active with its
	// count (hivecommons/hive#16631). The red names ride in ChecksFailing.
	// Runs held behind the approve-workflows gate keep the waiting state,
	// since only a person's click moves them (hivecommons/hive#16599).
	switch {
	case out.State == "missing" && a.WorkflowApproval != nil && a.WorkflowApproval.Pending > 0:
	case running:
		out.State, out.Blocker = "running", ""
	case queued && out.State != "queued":
		out.State, out.Blocker = "queued", queuedName
	}
	done := 0
	for _, name := range a.Required {
		if settled[name] {
			done++
		}
	}
	total := len(a.Required)
	out.ChecksTotal = total
	var unreported []string
	for _, name := range a.Required {
		switch perName[name] {
		case "passing":
			out.ChecksPassed++
			if skippedNames[name] {
				out.ChecksSkipped = append(out.ChecksSkipped, name)
			}
		case "failing":
			out.ChecksFailed++
			out.ChecksFailing = append(out.ChecksFailing, name)
		case "missing":
			unreported = append(unreported, name)
			out.ChecksPending = append(out.ChecksPending, name)
		default:
			out.ChecksPending = append(out.ChecksPending, name)
		}
	}
	// A required check that has not reported while others on the same
	// head still run or queue is not "missing": the head is mid-pipeline
	// and its workflow is usually just later in the fan-out. The state is
	// the motion; the unreported name rides in Detail (hivecommons/hive#16630).
	// Runs held behind the approve-workflows gate keep the waiting state,
	// since only a person's click moves them.
	if out.State == "running" || out.State == "queued" {
		if since := stageTrackerLatestCheckTime(a); since != nil {
			out.Since = since
		}
	}
	startup := stageTrackerApplyStartupFailures(out, a, unreported, noRunUnread)
	check := stageTrackerCheckName(out.Blocker)
	switch out.State {
	case "passing":
		out.Caption = "CI green · all " + plural(total, "required check") + " passed"
		out.Detail = "Every check that branch protection requires has reported success for the PR's current commit."
		if len(out.ChecksSkipped) > 0 {
			out.Detail = "Every check that branch protection requires has finished on the PR's current commit. " + stageTrackerSkippedChecksSentence(out.ChecksSkipped)
		}
	case "failing":
		if len(startup) > 0 {
			stageTrackerStartupFailureWords(out, startup)
			break
		}
		out.Caption = "CI failing · " + check + " red"
		out.Detail = "Required check " + check + " finished without success (failed, timed out, was cancelled, or needs action) on the PR's current commit. A fix or a re-run has to turn it green before CI can pass."
	case "running":
		out.Caption = "CI running · " + stageTrackerPendingChecksWord(out.ChecksPending)
		out.Detail = fmt.Sprintf("%d of the %s have a final result; the rest are still executing or waiting for a runner on the PR's current commit.", done, plural(total, "required check"))
		if len(unreported) > 0 {
			out.Detail += " " + stageTrackerUnreportedChecksSentence(unreported)
		}
		if out.ChecksFailed > 0 {
			out.Caption += fmt.Sprintf(" · %d failing", out.ChecksFailed)
			out.Detail += fmt.Sprintf(" %s already red: %s.", plural(out.ChecksFailed, "required check"), strings.Join(out.ChecksFailing, ", "))
		}
	case "queued":
		if len(unreported) > 0 {
			out.Blocker = ""
			out.Caption = "CI queued · " + stageTrackerPendingChecksWord(out.ChecksPending)
			out.Detail = fmt.Sprintf("%d of the %s have a final result; the rest are waiting for a runner on the PR's current commit. %s", done, plural(total, "required check"), stageTrackerUnreportedChecksSentence(unreported))
			break
		}
		out.Caption = "CI queued · " + check + " waiting for a runner"
		out.Detail = "Required check " + check + " has been requested for the PR's current commit but has not started executing yet."
	case "missing":
		if wa := a.WorkflowApproval; wa != nil && wa.Pending > 0 {
			// Unreported because GitHub holds the runs behind its
			// approve-workflows gate: a person's click, not a push,
			// moves it (hivecommons/hive#16599).
			out.Blocker = stageTrackerWorkflowApprovalBlocker(wa.Pending)
			out.Caption = fmt.Sprintf("CI waiting · %s %s approval on GitHub", plural(wa.Pending, "workflow run"), pluralVerb(wa.Pending, "needs", "need"))
			out.Detail = fmt.Sprintf("%s for the PR's current commit %s waiting for a maintainer to approve workflows on GitHub (the gate GitHub applies to dependabot and first-time or fork contributors), so required check %s cannot report until someone approves them.", plural(wa.Pending, "workflow run"), pluralVerb(wa.Pending, "is", "are"), check)
			if wa.Actor != "" {
				out.Actor = wa.Actor
			}
			if wa.ObservedAt != nil {
				out.Since = wa.ObservedAt
			}
			if wa.PermissionDenied {
				// The hive tried and GitHub refused: the click is a
				// person's (hivecommons/hive#16603).
				out.Caption = "CI waiting · needs workflow approval on GitHub"
				out.Detail = fmt.Sprintf("Hive tried to approve %s for the PR's current commit, but GitHub refused: the App lacks the actions: write permission. A maintainer has to approve workflows on GitHub before required check %s can report.", plural(wa.Pending, "gated workflow run"), check)
			}
			break
		}
		out.Caption = "CI waiting · required check " + check + " hasn't reported for this head yet"
		out.Detail = "Branch protection requires a check named " + check + ", but no check run or commit status with that name exists for the PR's current commit. Usually the workflow that produces it has not been triggered, and a push, re-run, or label can start it; if the workflow ran and skipped the job that produces it (as some workflows do for a fork pull request), none of those will, and the PR waits on a person."
	case "unknown":
		if statusesMissing {
			out.Caption = "CI unknown · commit statuses not observed for this head"
			out.Detail = "A required check is reported as a commit status rather than a check run, and hive has not yet fetched commit statuses for the PR's current commit."
		} else if noRunUnread[out.Blocker] {
			out.Caption = "CI waiting · required check " + check + " hasn't reported for this head yet"
			out.Detail = "Branch protection requires a check named " + check + ", but no check run with that name exists for the PR's current commit, and hive has not yet read its commit statuses. Usually the workflow that produces it has not been triggered, and a push, re-run, or label can start it; if the workflow ran and skipped the job that produces it (as some workflows do for a fork pull request), none of those will, and the PR waits on a person."
		} else {
			out.Caption = "CI unknown · " + check + " reported but with no conclusion"
			out.Detail = "Required check " + check + " exists for the PR's current commit but hive cannot read a clear result from it (several runs share the name, or the run ended with no conclusion)."
		}
	}
	// Running is active, full stop: the chevron has one fill. The poll's
	// age rides ObservedAt for the tooltip, never a dimmer state
	// (hivecommons/hive#16643).
	out.Active = out.State == "running" || out.State == "queued"
	stageTrackerMarkStuckChecks(out, pendingSince, now)
	stageTrackerAttachTide(out, full, presubmitWaiting)
	return out
}

// stageTrackerCITestActivity is the activity with merge-gate contexts
// removed from the required set, its bindings and the observed checks.
// Prow's `tide` status is pending on every PR until it carries lgtm/approved
// and all presubmits are green, and the DCO gate is a sign-off check: neither
// is a test, so neither counts toward the CI tally, names the check the head
// waits on, or keeps the CI lane lit once the real checks have settled. The
// caller's activity is left untouched; merge eligibility still reads the
// gates from it.
func stageTrackerCITestActivity(a *github.PRCIActivity) *github.PRCIActivity {
	scoped := *a
	scoped.Required = slices.DeleteFunc(slices.Clone(a.Required), github.IsMergeGateContext)
	scoped.RequiredChecks = slices.DeleteFunc(slices.Clone(a.RequiredChecks), func(binding github.PRRequiredCheck) bool {
		return github.IsMergeGateContext(binding.Name)
	})
	scoped.Checks = slices.DeleteFunc(slices.Clone(a.Checks), func(check github.PRActivityCheck) bool {
		return github.IsMergeGateContext(check.Name)
	})
	return &scoped
}

// stageTrackerDropHeldPolicy leaves native-queue-policy out of the tally while
// needs-human keeps it red: no push can turn it green, so the row must not read
// red and no worker may be asked to fix it (hivecommons/hive#25807).
func stageTrackerDropHeldPolicy(a *github.PRCIActivity, labels []string) *github.PRCIActivity {
	scoped := *a
	scoped.Required = slices.DeleteFunc(slices.Clone(a.Required), func(name string) bool { return github.IsHeldPolicyCheck(labels, name) })
	scoped.RequiredChecks = slices.DeleteFunc(slices.Clone(a.RequiredChecks), func(b github.PRRequiredCheck) bool { return github.IsHeldPolicyCheck(labels, b.Name) })
	scoped.Checks = slices.DeleteFunc(slices.Clone(a.Checks), func(c github.PRActivityCheck) bool { return github.IsHeldPolicyCheck(labels, c.Name) })
	return &scoped
}

// stageTrackerTideContext is the commit status Prow's Tide reports. It is
// merge-bot state, not CI: the CI track borrows its words and link only.
const stageTrackerTideContext = "tide"

// stageTrackerAttachTide lays Tide's own words and link over a CI track
// that counts a required check with no run, or only a pending commit status
// (hivecommons/hive#17476): a Prow presubmit that never ran has no check run
// to link to, and Tide's description ("Not mergeable. Jobs … have not
// succeeded.") is what tells it apart from a failing check. The chevron
// links to Tide's target_url only when the leading evidence has no URL of
// its own (a pending Prow job keeps the link to its run).
func stageTrackerAttachTide(out *StageTrackerActivity, a *github.PRCIActivity, waiting map[string]bool) {
	if len(waiting) == 0 || out.State == "passing" {
		return
	}
	tide := stageTrackerNewestPendingTide(a)
	if tide == nil {
		return
	}
	if desc := strings.TrimSpace(tide.Description); desc != "" {
		names := make([]string, 0, len(waiting))
		for _, name := range a.Required {
			if waiting[name] {
				names = append(names, name)
			}
		}
		out.Detail = strings.TrimSpace(out.Detail + fmt.Sprintf(" Tide, Prow's merge bot, reports %q: %s %s a Prow presubmit that has not run or finished on this commit, not a failed check.", desc, strings.Join(names, ", "), pluralVerb(len(names), "is", "are")))
	}
	if out.URL == "" {
		if u := strings.TrimSpace(tide.URL); strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
			out.URL = u
		}
	}
}

// stageTrackerWorkflowApprovalBlockerPrefix leads the CI blocker when the
// unreported checks are workflow runs waiting on GitHub's approve-workflows
// gate; the strip reads the count after the colon.
const stageTrackerWorkflowApprovalBlockerPrefix = "workflow-approval-required:"

func stageTrackerWorkflowApprovalBlocker(n int) string {
	return fmt.Sprintf("%s%d", stageTrackerWorkflowApprovalBlockerPrefix, n)
}

func pluralVerb(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// stageTrackerCountHeadChecks fills the check counts from every check run
// observed on the head when the required set is not known: one entry per
// check name, red if any run of that name is red, green only if its latest
// run succeeded. The state follows the count (hivecommons/hive#16630): red
// when any name is red, running while names still lack a final result,
// passing when every observed name passed (green for merge admission; the
// merge endpoint enforces the required set the tracker cannot read), and
// unknown — "no check results observed" — only when the head has no check
// run at all.
func stageTrackerCountHeadChecks(out *StageTrackerActivity, a *github.PRCIActivity, now time.Time) {
	type tally struct {
		passing, failing bool
		skipped          bool
		run              bool
		since            time.Time
	}
	byName := map[string]*tally{}
	var order []string
	for _, check := range a.Checks {
		if check.Head != "" && !strings.EqualFold(check.Head, a.Head) {
			continue
		}
		t := byName[check.Name]
		if t == nil {
			t = &tally{}
			byName[check.Name] = t
			order = append(order, check.Name)
		}
		at := time.Time{}
		if check.Since != nil {
			at = *check.Since
		}
		completed := check.State == "completed"
		if completed && github.CheckConclusionIsRed(check.Conclusion) {
			t.failing = true
		}
		if !at.Before(t.since) {
			// A latest run that finished skipped or neutral is done, not
			// pending: the merge gate does not block on it, so it counts
			// as passed and can never be called stuck.
			t.skipped = completed && github.CheckConclusionNonBlocking(check.Conclusion)
			t.since, t.passing = at, completed && (check.Conclusion == "success" || t.skipped)
			t.run = check.Kind != "commit_status"
		}
	}
	out.ChecksTotal = len(order)
	pendingSince := map[string]time.Time{}
	for _, name := range order {
		t := byName[name]
		switch {
		case t.failing && github.IsIgnorableCICheck(name):
			// Red, but advisory: the merge gate, the Let hive decide plan
			// (summarizeChecks) and this tally read the one list.
			out.ChecksPassed++
			out.ChecksAdvisory = append(out.ChecksAdvisory, name)
		case t.failing:
			out.ChecksFailed++
			out.ChecksFailing = append(out.ChecksFailing, name)
		case t.passing:
			out.ChecksPassed++
			if t.skipped {
				out.ChecksSkipped = append(out.ChecksSkipped, name)
			}
		default:
			out.ChecksPending = append(out.ChecksPending, name)
			if t.run && !t.since.IsZero() {
				pendingSince[name] = t.since
			}
		}
	}
	// The caller sets Active from the state on return; a head whose every
	// pending check is stuck reports no motion there.
	defer func() { stageTrackerMarkStuckChecks(out, pendingSince, now) }()
	if out.ChecksTotal == 0 {
		return
	}
	out.Since = stageTrackerLatestCheckTime(a)
	observed := plural(out.ChecksTotal, "check") + " observed on the head"
	unknownSet, setWord := "hive has not seen which checks branch protection requires", "required set unknown"
	noRequired := stageTrackerNoRequiredChecks(a)
	if noRequired {
		// The policy was read and names no test check (hivecommons/hive#26488).
		unknownSet, setWord = "branch protection on the base requires no CI check by name", "no required checks"
	}
	// The red checks that are a CI failure: not a merge policy's verdict, and
	// not one the standing merge policy never lets block a merge.
	realRed := stageTrackerRealRedChecks(out.ChecksFailing)
	switch {
	case len(out.ChecksPending) > 0:
		// Motion leads: a ring that is not full is running, however red
		// its neighbours (hivecommons/hive#16631); the red names ride in
		// ChecksFailing and the caption.
		out.State = "running"
		out.Caption = "CI running · " + stageTrackerPendingChecksWord(out.ChecksPending)
		out.Detail = fmt.Sprintf("%d of the %s have a final result; the rest are still executing or waiting for a runner on the PR's current commit. %s, so every check on the head counts.", out.ChecksPassed+out.ChecksFailed, observed, unknownSet)
		if out.ChecksFailed > 0 {
			out.Caption += fmt.Sprintf(" · %d failing", out.ChecksFailed)
			out.Detail += fmt.Sprintf(" %s already red: %s.", plural(out.ChecksFailed, "check"), strings.Join(out.ChecksFailing, ", "))
		}
	case noRequired && len(realRed) > 0:
		// The policy was read and requires nothing by name, so the checks on
		// the head are the whole of CI and a red one is a verdict: CI is red.
		// "Unknown" here let a row read "Review · passed" beside failing
		// checks, with nobody sent to fix them (hivecommons/hive#27321).
		out.State, out.Blocker = "failing", realRed[0]
		out.Caption = "CI red · " + stageTrackerRedChecksWord(realRed) + " red · " + setWord
		out.Detail = fmt.Sprintf("%s of the %s finished without success on the PR's current commit: %s. %s, so every check on the head counts and CI is red until they pass.", plural(len(realRed), "check"), observed, strings.Join(realRed, ", "), stageTrackerSentence(unknownSet))
	case out.ChecksFailed > 0:
		// Fail closed to unknown, never to a verdict, without the required
		// set, but the caption carries the red name. With the set read and
		// empty this is a head whose only red is a policy verdict or a check
		// that never gates a merge.
		out.Blocker = out.ChecksFailing[0]
		out.Caption = "CI unknown · " + stageTrackerCheckName(out.ChecksFailing[0]) + " red · " + setWord
		out.Detail = fmt.Sprintf("%s of the %s finished without success on the PR's current commit, but %s, so it cannot tell whether the red check gates the merge.", plural(out.ChecksFailed, "check"), observed, unknownSet)
	default:
		if stageTrackerUnknownSetAdmissible(a) {
			// Green for merge admission, not a verdict about the required
			// set: the head has check runs, every one of them passed (a
			// skipped or neutral run counts as passed, as the merge gate
			// treats it), and nothing is pending or red. The tracker's
			// decision verbs used to read this head as inconclusive, so an
			// approval or a merge was never offered while the automerge
			// lane — which lets the merge endpoint enforce the required
			// checks it cannot read — would have taken it. Gated on hive
			// holding no required names at all: names whose producer
			// binding is missing (RequiredKnown false with names) keep the
			// unknown refusal, since a passing run of a required name
			// cannot be attributed to the producer that requires it. The
			// caption still names the unknown set, and a head with a
			// failure, a pending check or no check run at all stays
			// refused, as does one whose observed set is known to be
			// partial (stageTrackerUnknownSetAdmissible).
			out.State = "passing"
			out.Caption = fmt.Sprintf("CI green · all %s passed · %s", observed, setWord)
			if n := len(out.ChecksAdvisory); n > 0 {
				out.Caption = fmt.Sprintf("CI green · %d of %s passed, %s advisory · %s", out.ChecksTotal-n, observed, stageTrackerRedChecksWord(out.ChecksAdvisory), setWord)
			}
			out.Detail = fmt.Sprintf("Every check run observed on the PR's current commit succeeded, but %s. The merge gate counts the head green — the merge endpoint enforces the real required checks — so approval and merge decisions are offered on it.", unknownSet)
		} else {
			out.Caption = fmt.Sprintf("CI unknown · all %s passed · %s", observed, setWord)
			out.Detail = fmt.Sprintf("Every check run observed on the PR's current commit succeeded, but %s, so it cannot call CI green.", unknownSet)
		}
	}
	if len(out.ChecksSkipped) > 0 {
		out.Detail += " " + stageTrackerSkippedChecksSentence(out.ChecksSkipped)
	}
	if len(out.ChecksAdvisory) > 0 {
		out.Detail += " " + stageTrackerAdvisoryChecksSentence(out.ChecksAdvisory)
	}
}

// stageTrackerAdvisoryChecksSentence names the checks that finished red,
// cancelled or timed out and never gate a merge, once, for the Detail.
func stageTrackerAdvisoryChecksSentence(names []string) string {
	return fmt.Sprintf("%s did not succeed but %s advisory and never %s a merge, so nobody owes a fix for %s: %s.",
		plural(len(names), "check"), pluralVerb(len(names), "is", "are"), pluralVerb(len(names), "blocks", "block"), pluralVerb(len(names), "it", "them"), strings.Join(names, ", "))
}

// stageTrackerUnknownSetAdmissible reports whether a head whose every
// observed check passed may read green for merge admission although the
// required set is unknown or known to be empty. Only when hive holds no
// required names at all (RequiredKnown false and Required empty: no
// protection, ruleset or config read named one; or the policy was read and
// names no check, stageTrackerNoRequiredChecks), and only when nothing says the observed
// set is partial: a workflow run GitHub holds for approval or refused to
// start produces no check runs, so the checks that did report cannot stand
// for it. The merge endpoint still enforces the real required checks; this
// gate only decides whether approval and merge are offered.
func stageTrackerUnknownSetAdmissible(a *github.PRCIActivity) bool {
	// A policy that was read and requires no check by name is not an unknown
	// set: every observed check passing is CI green (hivecommons/hive#27321).
	if !stageTrackerNoRequiredChecks(a) && (a.RequiredKnown || len(a.Required) > 0) {
		return false
	}
	if wa := a.WorkflowApproval; wa != nil && wa.Pending > 0 {
		return false
	}
	return len(a.WorkflowStartupFailures) == 0
}

// stageTrackerNoRequiredChecks reports a base branch whose policy hive read
// and which requires no CI check by name (merges go through labels, a merge
// bot or a queue). The checks observed on the head are then the one CI truth:
// red when a real check is red, green when all of them passed.
func stageTrackerNoRequiredChecks(a *github.PRCIActivity) bool {
	return a != nil && a.RequiredKnown && a.RequiredSource != "" && len(a.Required) == 0
}

// stageTrackerHeadHasNoCI reports a head no CI runs on: the base's policy was
// read and requires no check, the check runs and commit statuses on the head
// were both read, and there is none. Nothing is then left to wait for, so a
// finished pull request there is not "checking" (hivecommons/hive#27736). A
// read that is missing, or a run GitHub holds or refused to start, is not
// this: the head's CI is then unknown.
func stageTrackerHeadHasNoCI(a *github.PRCIActivity) bool {
	return stageTrackerNoRequiredChecks(stageTrackerCITestActivity(a)) && a.StatusesKnown && len(stageTrackerCITestActivity(a).Checks) == 0 &&
		(a.WorkflowApproval == nil || a.WorkflowApproval.Pending == 0) && !a.WorkflowApprovalUnknown && len(a.WorkflowStartupFailures) == 0
}

// stageTrackerRealRedChecks are the red check names that are a CI failure: a
// merge policy's verdict (github.IsPolicyVerdictCheck) and a check the merge
// policy never lets block a merge (github.IsIgnorableCICheck) are left out.
func stageTrackerRealRedChecks(failing []string) []string {
	var out []string
	for _, name := range failing {
		if n := strings.TrimSpace(name); n != "" && !github.IsPolicyVerdictCheck(n) && !github.IsIgnorableCICheck(n) {
			out = append(out, n)
		}
	}
	return out
}

// stageTrackerRedChecksWord: `'test'`, `'lint', 'test'`, `'lint' and 4 more`.
func stageTrackerRedChecksWord(names []string) string {
	switch {
	case len(names) == 0:
		return ""
	case len(names) <= stageTrackerPendingChecksNamed:
		quoted := make([]string, 0, len(names))
		for _, n := range names {
			quoted = append(quoted, stageTrackerCheckName(n))
		}
		return strings.Join(quoted, ", ")
	}
	return fmt.Sprintf("%s and %d more", stageTrackerCheckName(names[0]), len(names)-1)
}

// stageTrackerSentence capitalises the first letter of a clause.
func stageTrackerSentence(clause string) string {
	if clause == "" {
		return ""
	}
	return strings.ToUpper(clause[:1]) + clause[1:]
}

// stageTrackerLatestCheckTime is the newest timestamp of any check run or
// commit status on the activity's head: the last moment CI was seen moving.
func stageTrackerLatestCheckTime(a *github.PRCIActivity) *time.Time {
	var latest *time.Time
	for _, check := range a.Checks {
		if check.Head != "" && !strings.EqualFold(check.Head, a.Head) {
			continue
		}
		if check.Since != nil && (latest == nil || check.Since.After(*latest)) {
			latest = check.Since
		}
	}
	return latest
}

// stageTrackerCheckName is a CI job / check name as it reads inside
// caption, detail and chevron text: wrapped in single quotes, so a name
// stands apart from the words around it ('test' not reported).
func stageTrackerCheckName(name string) string {
	return "'" + name + "'"
}

// stageTrackerPendingChecksNamed is the most pending check names the
// caption spells out; beyond it the count speaks.
const stageTrackerPendingChecksNamed = 2

// stageTrackerPendingChecksWord: `'test' pending`, `'lint', 'test' pending`,
// or "54 checks pending".
func stageTrackerPendingChecksWord(pending []string) string {
	if n := len(pending); n > 0 && n <= stageTrackerPendingChecksNamed {
		quoted := make([]string, 0, n)
		for _, name := range pending {
			quoted = append(quoted, stageTrackerCheckName(name))
		}
		return strings.Join(quoted, ", ") + " pending"
	}
	return plural(len(pending), "check") + " pending"
}

// stageTrackerSkippedChecksSentence names the checks that finished as
// skipped or neutral, once, for the Detail: they count as passed because
// the merge gate does not block on them.
func stageTrackerSkippedChecksSentence(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, stageTrackerCheckName(name))
	}
	return fmt.Sprintf("%s finished as skipped or neutral (its workflow's own condition left it out); the merge gate does not block on that, so it counts as passed.", strings.Join(quoted, ", "))
}

// stageTrackerUnreportedChecksSentence names the required checks with no
// run on the head, once, for the Detail of a running or queued head.
func stageTrackerUnreportedChecksSentence(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, stageTrackerCheckName(name))
	}
	return fmt.Sprintf("Required %s %s %s not reported for this head yet.", pluralVerb(len(names), "check", "checks"), strings.Join(quoted, ", "), pluralVerb(len(names), "has", "have"))
}

// stageTrackerReviewDispatched reports whether this hive's review planner
// asks reviewers for new heads: review.require_approval and review.fan_out
// both on (planReviewDispatchWith's answeredOnly rule). Without a config
// the tracker keeps assuming it does.
func stageTrackerReviewDispatched(cfg *config.Config) bool {
	return cfg == nil || cfg.Review.ReviewDispatchEnabled()
}

// stageTrackerExpectedPerspectives is the swarm's perspective set for this
// hive: the configured list (built-ins when empty), falling back to the
// built-ins when the configuration cannot be resolved.
func stageTrackerExpectedPerspectives(cfg *config.Config) []review.Perspective {
	var names []string
	var prompts map[string]string
	if cfg != nil {
		names, prompts = cfg.Review.Perspectives, cfg.Review.PerspectivePrompts
	}
	if set, err := review.NewPerspectiveSet(names, prompts); err == nil && set.Len() > 0 {
		return set.List()
	}
	return append([]review.Perspective(nil), review.DefaultPerspectives...)
}

// stageTrackerCountPerspectives fills the Review track's done / total
// perspective counts for the PR's current head: total is the expected set
// plus any extra perspective dispatched or reported for the head; done the
// perspectives with a verdict for the head (the aggregate's, or the latest
// verified bundle verdict).
func stageTrackerCountPerspectives(out *StageTrackerActivity, pr github.PullRequest, bundle *evidence.Bundle, agg *review.Aggregate, dispatch review.DispatchState, qualify func(string) string, expected []review.Perspective) {
	if out == nil || pr.HeadSHA == "" {
		return
	}
	total := map[review.Perspective]bool{}
	done := map[review.Perspective]bool{}
	for _, p := range expected {
		total[p] = true
	}
	if agg != nil && trackerHeadMatches(pr.Repo, pr.Number, pr.HeadSHA, agg.Repo, agg.Number, agg.HeadSHA) {
		for p, v := range agg.Perspectives {
			total[p] = true
			if v != "" {
				done[p] = true
			}
		}
	}
	if bundle != nil && trackerHeadMatches(pr.Repo, pr.Number, pr.HeadSHA, bundle.Repo, bundle.Number, bundle.HeadSHA) {
		for _, verdict := range trackerLatestBundleVerdicts(bundle) {
			if verdict.Perspective == "" {
				continue
			}
			total[review.Perspective(verdict.Perspective)] = true
			if verdict.Verdict != "" {
				done[review.Perspective(verdict.Perspective)] = true
			}
		}
	}
	for _, pending := range dispatch.Pending {
		if pending.Perspective != "" && !pending.Decision && trackerHeadMatches(pr.Repo, pr.Number, pr.HeadSHA, qualify(pending.Repo), pending.Number, pending.HeadSHA) {
			total[pending.Perspective] = true
		}
	}
	out.PerspectivesTotal, out.PerspectivesDone = len(total), 0
	for p := range done {
		if total[p] {
			out.PerspectivesDone++
		}
	}
	// A head that is queued has not started this round, but what an earlier
	// round recorded for THIS head is not zero: a wait record on a head whose
	// perspectives were partly delivered (a scoped delta carry, or reports
	// that landed before the wait) rendered "0/5 · queued", which claimed
	// nothing had been done when most of the set had. Show what was recorded.
	// The one count that must not stand while a reviewer is queued is the
	// whole set: "Review 5/5 · swarm requested" contradicts itself
	// (hivecommons/hive#16540), so that case keeps the deliberate reset.
	if out.State == "unassigned" {
		if out.PerspectivesDone >= out.PerspectivesTotal {
			out.PerspectivesDone = 0
		}
		if out.PerspectivesTotal == 0 {
			out.PerspectivesTotal = len(expected)
		}
	}
}

// stageTrackerReviewPendingState resolves the Review track for a PR the
// stage itself says is under review (050) when no verdict settled it: the
// swarm is in progress, so the track is "reviewing" (active) with the
// count of perspectives that posted for the current head — never
// "unknown", which left review-pending rows with no lit chevron
// (hivecommons/hive#16599). Without a head bundle or aggregate no
// perspective has posted: done is 0, whatever earlier rounds left behind.
//
// reviewerLane is false when this hive dispatches no reviewer for the head
// (no review-capable lane, or the review swarm off: review.require_approval
// or review.fan_out). Then nothing is in progress unless a verdict has
// posted anyway, and the row is left to stageTrackerReviewFallbackState,
// which says a person must review instead of "0/5 · in progress" forever.
func stageTrackerReviewPendingState(out *StageTrackerActivity, stage int, stageSince *time.Time, reviewerLane bool) {
	if out == nil || out.State != "unknown" || stage != trackerNumberReviewPending {
		return
	}
	bundleSeen := strings.Contains(out.Source, "verified-review-bundle")
	if !reviewerLane && !bundleSeen {
		return
	}
	// No zeroing here: stageTrackerCountPerspectives counts done only for
	// this head's verified bundle or aggregate, so a head with no evidence
	// is already 0. Forcing it to 0 with no bundle erased perspectives an
	// aggregate had recorded (a scoped delta carry publishes no bundle) and
	// rendered "0/5" for a head whose set was partly answered.
	total := out.PerspectivesTotal
	done := out.PerspectivesDone
	if total > 0 && done >= total && bundleSeen {
		out.State = "adjudicating"
		out.Caption = fmt.Sprintf("Review %d/%d · verdicts in · aggregating", done, total)
		out.Detail = "Every perspective has posted a verdict for the PR's current commit; hive is combining them into the review decision."
	} else {
		out.State = "reviewing"
		out.Caption = fmt.Sprintf("Review %d/%d · in progress", done, total)
		out.Detail = fmt.Sprintf("The PR is at review pending: %d of %s have posted a verdict for the PR's current commit; the rest are still reviewing or waiting for a reviewer.", done, plural(total, "perspective"))
	}
	out.Active = true
	// The stage label is the observation; its time is when the label
	// landed (stable across rebuilds, so the payload ETag does not move).
	if out.ObservedAt == nil && stageSince != nil {
		at := *stageSince
		out.ObservedAt = &at
	}
	if out.Since == nil && stageSince != nil {
		at := *stageSince
		out.Since = &at
	}
	if out.Source == "" || out.Source == "unavailable" {
		out.Source = "stage-review-pending"
	} else {
		out.Source += "+stage-review-pending"
	}
}

// stageTrackerCarriedReview fills the Review track for a head whose verdict
// a delta re-stamp carried from an earlier head without a review session
// (review.DeltaReviewInfo.Trivial: identical tree, no diff against the base,
// a hive base-sync, a small delta under an approve, or a rebase/re-push that
// left the PR's three-dot diff against its base identical — SamePatch). No
// reviewer ran on this head, so its evidence bundle holds no verdicts; a
// same-patch carry is the one re-stamp that publishes anything for the new
// head (a note on the PR, recorded in DeltaReviewInfo.NotePosted). Without
// this the track fell through to "not started · hive reviewer next" while
// the perspective count read 5/5 from the carried aggregate. The state is
// the carried verdict's; the caption and detail say it was carried and from
// which head. Dashboard and stage_tracker_read share this payload.
func stageTrackerCarriedReview(out *StageTrackerActivity, agg review.Aggregate) {
	if out == nil || agg.Delta == nil {
		return
	}
	from := stageTrackerShortSHA(agg.Delta.PreviousHead)
	if from == "" {
		from = "an earlier head"
	}
	switch agg.Verdict {
	case review.VerdictApprove:
		out.State, out.Caption = "approved", "Review approved · carried from "+from
	case review.VerdictChangesRequested, review.VerdictReject:
		out.State, out.Caption = "changes_requested", "Review findings · carried from "+from+" · awaiting author"
		out.Blocker = stageTrackerFixerExhaustedSummary(&agg)
	case review.VerdictRequiresHuman:
		out.State, out.Caption = "human_decision", "Review findings · carried from "+from+" · needs owner sign-off"
		out.Blocker, out.askedQuestion, out.askedRiskHigh = agg.DecisionQuestion, reviewDeciderQuestion(&agg), agg.DecisionRiskHigh
		if strings.TrimSpace(out.Blocker) == "" && review.FixCycleCapReached(agg) {
			out.Blocker = stageTrackerFixerExhaustedSummary(&agg)
		}
	default:
		return
	}
	source := "delta-restamp"
	if agg.Delta.CleanBaseMerge && agg.Verdict == review.VerdictApprove {
		// A clean merge of the base is not a change to the PR, so the
		// approval still stands on this head. Say where it was earned and
		// that the base merge carried it, not that no reviewer ran.
		to := stageTrackerShortSHA(agg.HeadSHA)
		if to == "" {
			to = "this head"
		}
		out.Caption = "Review approved · carried across a clean base merge"
		out.Detail = fmt.Sprintf("Approved on %s; carried across a clean base merge to %s.", from, to)
		source = "clean-base-merge-carry"
	} else if agg.Delta.SamePatch {
		// The head moved (a rebase or re-push) but the PR's three-dot diff
		// against its base did not change, so the earlier verdict answers this
		// exact change. Say it was carried and that no reviewer read this
		// head, so the row never reads as a fresh review. The note sentence
		// follows the recorded fact (DeltaReviewInfo.NotePosted), never the
		// intent: posting the carry note can fail, and a row claiming a note
		// the PR does not carry would be a false statement.
		out.Detail = fmt.Sprintf("The PR's diff against its base is identical at both heads, so the verdict from %s still answers this commit and no reviewer read it.", from)
		if agg.Delta.NotePosted {
			out.Detail += " A note recording the carry was posted on the PR."
		}
		if note := strings.TrimSpace(agg.Delta.Note); note != "" {
			out.Detail += " (" + note + ")"
		}
		source = "same-patch-carry"
	} else {
		out.Detail = fmt.Sprintf("No reviewer ran on this commit: the verdict from %s was carried onto it without a review session", from)
		if note := strings.TrimSpace(agg.Delta.Note); note != "" {
			out.Detail += " (" + note + ")"
		}
		out.Detail += fmt.Sprintf(". Nothing was published for this commit; the review it carries is the one on %s.", from)
	}
	if out.Source == "" || out.Source == "unavailable" {
		out.Source = source
	} else {
		out.Source += "+" + source
	}
	if out.Since == nil && !agg.RecordedAt.IsZero() {
		out.Since = timePtr(agg.RecordedAt)
	}
}

func trackerHeadMatches(repo string, number int, head, observedRepo string, observedNumber int, observedHead string) bool {
	return number == observedNumber && head != "" && strings.EqualFold(head, observedHead) && strings.EqualFold(repo, observedRepo)
}

func trackerLatestBundleVerdicts(bundle *evidence.Bundle) []evidence.Verdict {
	latest := map[string]evidence.Verdict{}
	for _, verdict := range bundle.Verdicts {
		key := verdict.Perspective + "\x00" + verdict.Backend + "\x00" + verdict.Model
		if previous, ok := latest[key]; !ok || verdict.RecordedAt.After(previous.RecordedAt) ||
			(verdict.RecordedAt.Equal(previous.RecordedAt) && previous.Verdict == "approve" && verdict.Verdict != "approve") {
			latest[key] = verdict
		}
	}
	keys := make([]string, 0, len(latest))
	for key := range latest {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	out := make([]evidence.Verdict, 0, len(keys))
	for _, key := range keys {
		out = append(out, latest[key])
	}
	return out
}

// trackerRequestIsNotes reports that verdict is a change request the review
// aggregate reads as notes and not as a block (review.NonBlockingChangeRequest,
// hivecommons/hive#23644). It applies the same rule to a verdict that is newer
// than agg (hivecommons/hive#27886).
func trackerRequestIsNotes(verdict evidence.Verdict, agg *review.Aggregate) bool {
	if agg == nil || !agg.HiveAuthoredKnown || verdict.Verdict != "changes_requested" {
		return false
	}
	findings := make([]outputschema.Finding, 0, len(verdict.Findings))
	for _, f := range verdict.Findings {
		findings = append(findings, outputschema.Finding{Severity: outputschema.Severity(f.Severity)})
	}
	return review.NonBlockingChangeRequest(review.PerspectiveReport{
		AgentReport:  outputschema.AgentReport{Findings: findings},
		Perspective:  review.Perspective(verdict.Perspective),
		Verdict:      review.VerdictChangesRequested,
		HiveAuthored: agg.HiveAuthored,
	}, agg.BlockAt)
}

// trackerBundleApproves reports whether the verified bundle establishes the
// aggregate's approve. A perspective the aggregate records as carried from the
// previous head by a scoped delta carry (Delta.CarriedPerspectives) needs no
// verdict for THIS head: the delta provably touched nothing it judges, and the
// carried record is what stands in for a report. Without this the row read
// "aggregate approves · evidence not verified" for a head the hive had
// deliberately settled that way.
func trackerBundleApproves(bundle *evidence.Bundle, agg *review.Aggregate) bool {
	latest := trackerLatestBundleVerdicts(bundle)
	if len(agg.Perspectives) == 0 {
		return false
	}
	carried := map[string]bool{}
	if agg.Delta != nil {
		for _, p := range agg.Delta.CarriedPerspectives {
			carried[string(p)] = true
		}
	}
	perspectives := map[string]bool{}
	for _, verdict := range latest {
		if verdict.Verdict != "approve" || verdict.Perspective == "" || verdict.RecordedAt.IsZero() {
			return false
		}
		perspectives[verdict.Perspective] = true
	}
	for perspective, verdict := range agg.Perspectives {
		if verdict != review.Verdict("approve") {
			return false
		}
		if carried[string(perspective)] {
			continue
		}
		if !perspectives[string(perspective)] {
			return false
		}
	}
	return len(perspectives) > 0 || len(carried) > 0
}

// The normal worker map has one seat per PR. Tracks instead inspect each agent,
// so a reviewer and fixer on the same PR cannot overwrite each other's evidence.
func trackerAssignedWorker(status *StatusPayload, repo string, number int, agent string, since, now time.Time) *time.Time {
	if status == nil || agent == "" {
		return nil
	}

	qualify := stageTrackerRepoQualifier(status)
	for _, worker := range status.Agents {
		action := worker.LastAction
		if strings.EqualFold(worker.Name, agent) && worker.Busy == "working" && !worker.Paused && !worker.AwaitingCI && action != nil &&
			action.Current && agentCausedAuditActions[action.Action] && action.Number == number && strings.EqualFold(qualify(action.Repo), repo) {
			if at, err := time.Parse(time.RFC3339Nano, action.At); err == nil && !at.Before(since) && !at.After(now) && now.Sub(at) <= trackerActivityFreshWindow {
				return &at
			}
		}
	}
	return nil
}

func trackerAssignedCodeWorker(status *StatusPayload, repo string, number int, head, agent string, since, now time.Time) *crux.CodeWork {
	if status == nil || agent == "" || head == "" {
		return nil
	}
	qualify := stageTrackerRepoQualifier(status)
	for _, worker := range status.Agents {
		observation := worker.CodeWork
		action := worker.LastAction
		if !strings.EqualFold(worker.Name, agent) || worker.Busy != "working" || worker.Paused || worker.AwaitingCI ||
			action == nil || !action.Current || !agentCausedAuditActions[action.Action] ||
			action.Number != number || !strings.EqualFold(qualify(action.Repo), repo) ||
			observation == nil || observation.Source != crux.CodeWorkSource || observation.Path == "" ||
			!strings.EqualFold(observation.Repo, repo) || !strings.EqualFold(observation.Head, head) ||
			observation.At.IsZero() || observation.At.Before(since) || observation.At.After(now) ||
			observation.KickAt.IsZero() || observation.KickAt.Before(since) || observation.At.Before(observation.KickAt) ||
			observation.ObservedAt.IsZero() || observation.ObservedAt.Before(observation.At) || observation.ObservedAt.After(now) ||
			now.Sub(observation.At) > trackerActivityFreshWindow || now.Sub(observation.ObservedAt) > trackerActivityFreshWindow {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, action.At)
		if err != nil || at.Before(observation.KickAt) || at.After(now) {
			continue
		}
		return observation
	}
	return nil
}

func stageTrackerReviewActivity(pr github.PullRequest, bundle *evidence.Bundle, agg *review.Aggregate, dispatch review.DispatchState, status *StatusPayload, now time.Time, pendingTTL ...time.Duration) *StageTrackerActivity {
	configuredTTL := time.Duration(0)
	if len(pendingTTL) > 0 {
		configuredTTL = pendingTTL[0]
	}
	ttl := review.EffectivePendingReviewTTL(configuredTTL)
	out := trackerUnknownActivity(pr.HeadSHA, stageTrackerReviewNoDataCaption(pr.HeadSHA))
	unverifiedApproval := false
	defer func() {
		if unverifiedApproval && out.State == "unknown" {
			out.State, out.Caption = reviewStateUnverified, "Review · aggregate approves · evidence not verified"
			out.Detail = "The review aggregate approves this head but the verified evidence bundle does not establish it (a perspective is missing or dissents, or merge eligibility is withheld); the approval does not count until the evidence agrees."
		}
	}()
	if agg != nil && !trackerHeadMatches(pr.Repo, pr.Number, pr.HeadSHA, agg.Repo, agg.Number, agg.HeadSHA) {
		agg = nil
	}
	qualify := stageTrackerRepoQualifier(status)
	if bundle != nil && trackerHeadMatches(pr.Repo, pr.Number, pr.HeadSHA, bundle.Repo, bundle.Number, bundle.HeadSHA) {
		out.Source, out.ObservedAt = "verified-review-bundle", timePtr(bundle.UpdatedAt)
		out.Perspectives = trackerReviewPerspectives(bundle)
		for _, verdict := range trackerLatestBundleVerdicts(bundle) {
			if !verdict.RecordedAt.IsZero() && (out.Since == nil || verdict.RecordedAt.After(*out.Since)) {
				at := verdict.RecordedAt
				out.Since = &at
			}
		}
		for _, posted := range bundle.PostedReviews {
			if strings.EqualFold(posted.Head, pr.HeadSHA) {
				out.URL = posted.URL
			}
		}
		if agg != nil && trackerHeadMatches(pr.Repo, pr.Number, pr.HeadSHA, agg.Repo, agg.Number, agg.HeadSHA) && len(bundle.Verdicts) > 0 {
			switch string(agg.Verdict) {
			case "approve":
				if agg.MergeEligible && trackerBundleApproves(bundle, agg) {
					out.State, out.Caption = "approved", "Review approved"
				} else {
					// The aggregate approves but the verified bundle does
					// not back it (a dissenting or missing perspective, or
					// merge eligibility withheld). Not an approval and not
					// "unknown": the statement is that the evidence does
					// not verify it. A later wait or dispatch on the head
					// still takes over below.
					unverifiedApproval = true
				}
			case "changes_requested", "reject":
				out.State, out.Caption = "changes_requested", "Review findings · awaiting author"
				out.Blocker = stageTrackerFixerExhaustedSummary(agg)
			case "requires_human":
				out.State, out.Caption = "human_decision", "Review findings · needs owner sign-off"
				if trackerAggregateSignOffOnly(*agg) {
					out.Caption = "Waiting on a human approver · reviewer verified, needs sign-off"
				}
				out.Blocker, out.askedQuestion, out.askedRiskHigh = agg.DecisionQuestion, reviewDeciderQuestion(agg), agg.DecisionRiskHigh
				if strings.TrimSpace(out.Blocker) == "" && review.FixCycleCapReached(*agg) {
					out.Blocker = stageTrackerFixerExhaustedSummary(agg)
				}
			}
		}
		if out.State == "unknown" && (agg == nil || string(agg.Verdict) != "approve") {
			for _, verdict := range trackerLatestBundleVerdicts(bundle) {
				if trackerRequestIsNotes(verdict, agg) {
					continue
				}
				if verdict.Verdict == "changes_requested" || verdict.Verdict == "reject" {
					out.State, out.Caption = "changes_requested", "Review findings · awaiting author"
					if len(verdict.Findings) > 0 {
						out.Blocker = verdict.Findings[0].Summary
					}
					break
				}
			}
		}
		if detail := stageTrackerReviewVerdictDetail(out, bundle); detail != "" && out.Detail == "" {
			out.Detail = detail
		}
		if out.State != "unknown" && agg != nil {
			var confirmed time.Time
			for _, recent := range dispatch.Recent {
				if recent.Agent != "" && !recent.Decision && !recent.Confirmed.IsZero() && !recent.Confirmed.After(now) &&
					trackerHeadMatches(pr.Repo, pr.Number, pr.HeadSHA, qualify(recent.Repo), recent.Number, recent.HeadSHA) &&
					recent.Confirmed.After(confirmed) {
					for _, receipt := range agg.ReportReceipts {
						if receipt.Agent == recent.Agent && receipt.Perspective == recent.Perspective &&
							receipt.Head == recent.Head && !receipt.Decided && !receipt.ReceivedAt.IsZero() &&
							!receipt.ReceivedAt.Before(recent.Confirmed) && !receipt.ReceivedAt.After(now) {
							confirmed, out.Actor = recent.Confirmed, recent.Agent
						}
					}
				}
			}
			if out.Actor != "" {
				out.Caption += " · " + out.Actor
			}
		}
	}
	if out.State == "unknown" && !unverifiedApproval && agg != nil && agg.Delta != nil && agg.Delta.Trivial {
		stageTrackerCarriedReview(out, *agg)
	}
	for _, wait := range dispatch.Waits {
		if trackerHeadMatches(pr.Repo, pr.Number, pr.HeadSHA, qualify(wait.Repo), wait.Number, wait.HeadSHA) && out.State == "unknown" {
			out.State, out.Caption, out.Source = "unassigned", "Review queued · unassigned", "review-dispatch-wait"
			out.Since, out.ObservedAt, out.Blocker = timePtr(wait.FirstAt), timePtr(wait.LastAt), wait.Reason
		}
	}
	hadApproval := out.State == "approved"
	approvalAt := out.Since
	for _, pending := range dispatch.Pending {
		if !trackerHeadMatches(pr.Repo, pr.Number, pr.HeadSHA, qualify(pending.Repo), pending.Number, pending.HeadSHA) ||
			pending.Dispatched.IsZero() || pending.Dispatched.After(now) ||
			(ttl > 0 && now.Sub(pending.Dispatched) >= ttl) ||
			!dispatch.PendingLiveFor(qualify(pending.Repo), pending.Number, pending.HeadSHA, configuredTTL, now) {
			continue
		}
		if out.State == "human_decision" {
			continue
		}
		settled := false
		if agg != nil && !agg.RecordedAt.After(now) {
			currentAggregate := *agg
			currentAggregate.ReportReceipts = nil
			for _, receipt := range agg.ReportReceipts {
				if !receipt.ReceivedAt.After(now) {
					currentAggregate.ReportReceipts = append(currentAggregate.ReportReceipts, receipt)
				}
			}
			currentPending := pending
			currentPending.Repo = qualify(pending.Repo)
			settled = review.PendingReviewCompleted(currentPending, review.Artifact{Items: []review.Aggregate{currentAggregate}})
		}
		if settled {
			continue
		}
		out.State, out.Caption, out.Actor, out.Source = "assigned", "Review assigned", pending.Agent, "review-dispatch"
		if pending.Agent == "" {
			out.State, out.Caption = "unassigned", "Review queued · unassigned"
		}
		if pending.Decision {
			out.Caption = "Review adjudication assigned"
			if pending.Agent == "" {
				out.Caption = "Review adjudication queued · unassigned"
			}
		}
		out.Since, out.ObservedAt = timePtr(pending.Dispatched), timePtr(dispatch.GeneratedAt)
		workerAt := trackerAssignedWorker(status, pr.Repo, pr.Number, pending.Agent, pending.Dispatched, now)
		out.Active = workerAt != nil
		if out.Active {
			out.State, out.Caption = "reviewing", "Review working"
			out.Source, out.ObservedAt = "review-dispatch+current-worker", workerAt
			if pending.Decision {
				out.State, out.Caption = "adjudicating", "Review adjudication working"
			}
		}
		if out.Actor != "" {
			out.Caption += " · " + out.Actor
		}
		if hadApproval {
			if approvalAt != nil && pending.Dispatched.After(*approvalAt) {
				out.Caption += " · re-review after approval"
			} else {
				out.Caption += " · another assignment not completed"
			}
		}
		if out.Active {
			break
		}
	}
	// A review the ledger leaves queued with nobody on it names how long it
	// has waited once that is no longer ordinary scheduling churn
	// (stage_tracker_review_presence.go).
	stageTrackerReviewQueueAge(out, now)
	return out
}

// stageTrackerApplyReviewerLaneWithhold joins the review queue's farm-facing
// admission result onto the Review track. The native dispatch wait is useful
// worker evidence, but it is not the operator's blocker when the external
// verdict grant cannot admit any reviewer for this repository.
func stageTrackerApplyReviewerLaneWithhold(out *StageTrackerActivity, cfg *config.Config, stage int, entry github.ReviewQueueEntry, found bool) {
	if out == nil || !found || stage != trackerNumberReviewPending ||
		strings.Contains(out.Source, "current-worker") {
		return
	}
	switch out.State {
	case "approved", "changes_requested", "human_decision", "adjudicating", reviewStateUnverified:
		return
	}
	reason := ""
	detail := ""
	switch {
	case !reviewerGrantsCoverRepo(cfg, entry.Repo):
		reason = withheldReasonReviewNotGranted
		detail = withheldReasonLabel(reason)
	case reviewerLaneDispatchPending(entry):
		reason = withheldReasonInFlight
		detail = reviewerLaneDispatchPendingDetail
	default:
		return
	}
	out.Blocker = detail
	out.Detail = detail
	out.Active = false
	if out.Source != "" {
		out.Source += "+"
	}
	out.Source += "reviewer-lane-" + reason
	switch reason {
	case withheldReasonReviewNotGranted:
		out.State = "unassigned"
		out.Caption = "Review queued · reviewer-farm grant does not cover this repository"
	case withheldReasonInFlight:
		out.Caption = "Review queued · native review dispatch is still in flight"
	}
}

func reviewerGrantsCoverRepo(cfg *config.Config, repo string) bool {
	if cfg == nil || !cfg.Review.ExternalVerdicts.Enabled {
		return false
	}
	managed := cfg.ManagedRepos()
	for _, grant := range cfg.Review.ExternalVerdicts.Grants {
		if _, ok := config.ExternalVerdictRepoScope(grant.EffectiveRepos(), repo, managed); ok {
			return true
		}
	}
	return false
}

func stageTrackerApplyCodeActivity(it *StageTrackerItem, dispatch review.DispatchState, status *StatusPayload, now time.Time) {
	activityCaption := it.CodeActivity != nil && it.CodeActivity.Caption != "" &&
		(it.Caption == it.CodeActivity.Caption || strings.HasPrefix(it.Caption, it.CodeActivity.Caption+" · "))
	it.DisplayColumn = 0
	out := trackerUnknownActivity(it.Head, "Code activity unknown")
	qualify := stageTrackerRepoQualifier(status)
	if it.Stage == trackerNumberNeedsAuthor || it.Stage == trackerNumberReturned {
		out.State, out.Caption, out.Actor, out.Source = "waiting_owner", "Waiting for owner · not observed coding", it.Author, "native-author-wait"
		if it.Author != "" {
			out.Caption = "Waiting for @" + it.Author + " · not observed coding"
		}
		out.Since = it.StageSince
		it.DisplayColumn = trackerNumberPRInProgress
	}
	if it.Stage == trackerNumberAdopted {
		out.State, out.Caption, out.Source = "adopted", "Adopted repair · activity unknown", "native-adoption"
		out.Since = it.StageSince
		it.DisplayColumn = trackerNumberPRInProgress
	}
	if it.Stage == trackerNumberFixing {
		out.State, out.Caption, out.Source = "waiting_fixer", "Waiting for fixer · no code work observed", "native-fix-request"
		out.Since = it.StageSince
		it.DisplayColumn = trackerNumberReviewPending
	}
	for _, fix := range dispatch.Fixes {
		if !trackerHeadMatches(it.Repo, it.Number, it.Head, qualify(fix.Repo), fix.Number, fix.HeadSHA) ||
			fix.Dispatched.IsZero() || fix.Dispatched.After(now) || now.Sub(fix.Dispatched) > review.DefaultPendingFixTTL {
			continue
		}
		out.State, out.Caption, out.Actor, out.Source = "assigned", "Fix task assigned · activity unknown", fix.Agent, "fix-dispatch"
		out.Since, out.ObservedAt = timePtr(fix.Dispatched), timePtr(dispatch.GeneratedAt)
		// A dispatch and PR administration are not source-work evidence.
		// Bind an observed successful, worktree-verified edit to the exact
		// actor/repo/head assignment; unsupported instrumentation is unknown.
		if codeWork := trackerAssignedCodeWorker(status, it.Repo, it.Number, it.Head, fix.Agent, fix.Dispatched, now); codeWork != nil {
			out.State, out.Caption, out.Active = codeStateHiveFixing, stageTrackerRemediatingWord+" · "+fix.Agent, true
			out.Source, out.ObservedAt = "fix-dispatch+"+codeWork.Source, timePtr(codeWork.At)
			it.DisplayColumn = trackerNumberPRInProgress
		}
		if status != nil {
			for _, worker := range status.Agents {
				action := worker.LastAction
				if strings.EqualFold(worker.Name, fix.Agent) && worker.Busy == "working" && !worker.Paused && worker.AwaitingCI &&
					action != nil && action.Current && agentCausedAuditActions[action.Action] && action.Number == it.Number && strings.EqualFold(qualify(action.Repo), it.Repo) {
					at, err := time.Parse(time.RFC3339Nano, action.At)
					if err != nil || at.Before(fix.Dispatched) || at.After(now) || now.Sub(at) > trackerActivityFreshWindow {
						continue
					}
					out.State, out.Caption = "waiting_ci", "Fix task idle · agent waiting for CI before coding"
					out.Detail = "The assigned fix agent is holding until CI reports on the PR's current commit; no code edits have been observed yet."
					out.Source, out.ObservedAt = "fix-dispatch+current-worker-ci-wait", &at
					if it.Stage != trackerNumberNeedsAuthor && it.Stage != trackerNumberReturned && it.Stage != trackerNumberAdopted {
						it.DisplayColumn = trackerNumberReviewPending
					}
					break
				}
			}
		}
		break
	}
	if it.Rework != nil && it.Rework.State == reworkStateInProgress && !out.Active {
		out.State, out.Caption, out.Actor, out.Source = "claimed", "Fix task claimed · activity unknown", it.Rework.Actor, "contributor-fix-claim"
		out.Since = it.Rework.Since
	}
	if it.Push != nil && (it.Push.State == pushStatePushed || it.Push.State == pushStateChecking) {
		// Current-head work observed after the push can coexist with checks;
		// a persistent push marker must not hide a later repair.
		workAfterPush := out.Active && (it.Push.State == pushStateChecking || it.Push.Since == nil ||
			(out.ObservedAt != nil && out.ObservedAt.After(*it.Push.Since)))
		if !workAfterPush {
			it.DisplayColumn = trackerNumberReviewPending
			out = &StageTrackerActivity{Head: it.Head, State: "pushed", Caption: "New head pushed · CI and re-review",
				Source: "recorded-push", Since: it.Push.Since}
			if it.Push.State == pushStateChecking {
				out.State, out.Caption, out.Source = "waiting_ci", "CI retry requested · no new commit pushed yet", "recorded-ci-retry"
				out.Detail = "A CI re-run was requested on the PR's current commit; the PR head has not changed, so the tracker waits for the re-run's result."
			}
		}
	}
	// Human decisions and superseded originals remain their native gates.
	if it.Stage == trackerNumberNeedsDecision || it.Stage >= trackerNumberAwaitingMerge || it.Superseded != nil {
		it.DisplayColumn = 0
	}
	if out.State == "waiting_fixer" && (strings.HasPrefix(it.Caption, "Remediation paused") || strings.HasPrefix(it.Caption, "Fixing paused")) {
		detail := strings.TrimPrefix(it.Caption, "Remediation paused")
		if detail == it.Caption {
			detail = strings.TrimPrefix(it.Caption, "Fixing paused")
		}
		out.Blocker = "Fix task blocked" + detail
		out.Source += "+fix-dispatch-status"
	}
	it.CodeActivity = out
	// Replace generic or previously projected activity, not independent
	// native facts such as a foreign bot conflict, hold or rebase episode.
	if it.Stage == trackerNumberFixing && it.Superseded == nil &&
		(it.Caption == "" || strings.HasPrefix(it.Caption, stageTrackerRemediatingWord) || strings.HasPrefix(it.Caption, "Remediation paused") || strings.HasPrefix(it.Caption, "Fixing") || activityCaption || out.Active) {
		it.Caption = out.Caption
		if out.Actor != "" && !out.Active {
			it.Caption += " · " + out.Actor
		}
	}
}

// trackerAggregateSignOffOnly reports a requires_human aggregate whose
// perspectives asked an approver a question and none found code to change:
// the review verified the head and only a person's sign-off is owed
// (hivecommons/hive#16607).
func trackerAggregateSignOffOnly(agg review.Aggregate) bool {
	if !agg.DecisionRequested || strings.TrimSpace(agg.DecisionQuestion) == "" {
		return false
	}
	for _, v := range agg.Perspectives {
		if v == review.VerdictChangesRequested || v == review.VerdictReject {
			return false
		}
	}
	return true
}

// stageTrackerApplyStartupFailures turns a CI track that waits on required
// checks with no run at all into a failing one when a workflow run on the
// head ended startup_failure (hivecommons/hive#22916). Such a run creates no
// check runs, so its required check is absent for good: "hasn't reported
// yet" would hold the PR, and the decision on it, until CI finished — which
// it never will without a fix to the workflow file. The unreported names
// move from pending to failing. Runs held behind the approve-workflows gate
// keep the waiting state: a person's click, not a fix, moves those. It
// returns the startup failures it applied, nil when it changed nothing.
func stageTrackerApplyStartupFailures(out *StageTrackerActivity, a *github.PRCIActivity, unreported []string, noRunUnread map[string]bool) []github.PRWorkflowStartupFailure {
	if len(a.WorkflowStartupFailures) == 0 {
		return nil
	}
	switch {
	case out.State == "missing" && (a.WorkflowApproval == nil || a.WorkflowApproval.Pending <= 0):
	case out.State == "unknown" && noRunUnread[out.Blocker]:
	default:
		return nil
	}
	absent := append([]string(nil), unreported...)
	for _, name := range a.Required {
		if noRunUnread[name] && !slices.Contains(absent, name) {
			absent = append(absent, name)
		}
	}
	if len(absent) == 0 {
		return nil
	}
	out.ChecksPending = slices.DeleteFunc(out.ChecksPending, func(name string) bool { return slices.Contains(absent, name) })
	out.ChecksFailing = append(out.ChecksFailing, absent...)
	out.ChecksFailed += len(absent)
	lead := a.WorkflowStartupFailures[0]
	out.State, out.Blocker = "failing", absent[0]
	if lead.URL != "" {
		out.URL = lead.URL
	}
	if lead.At != nil {
		out.Since = lead.At
	}
	return a.WorkflowStartupFailures
}
