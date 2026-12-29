package github

import (
	"context"
	"fmt"
	"sort"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// CommitChecksSummary is the human-facing CI digest for one head: how many
// gating checks exist, how many are green, which are red, and what the DCO
// context said. It feeds the recommend/* label (hivecommons/hive#12528),
// not the merge gate — EvaluateCommitCI stays the gate. Merge-metadata
// contexts (tide, enforce-guardrails, …) and the ignorable CI classes are
// excluded from the counts; the DCO context is reported separately.
type CommitChecksSummary struct {
	Total, Green, Pending int
	Red                   []string
	// Failed names the check runs in Red that completed failure or
	// timed_out: the conclusions the merge-request relay's CI gate refuses
	// on any check (FailOnAnyFailedCheck). A cancelled, action_required,
	// startup_failure or stale run is red but not failed. Sorted.
	Failed []string
	// Cancelled names the entries of Red that are red only because a check
	// run concluded cancelled. Sorted.
	Cancelled []string
	// DCO is 1 when a DCO context succeeded, -1 when one failed, 0 when the
	// head carries none.
	DCO int
	// DCOPending is true when a DCO context is present and has not
	// concluded: the sign-off check is still running. It is false when DCO
	// is 1 or -1 (a conclusion outranks a sibling still running).
	DCOPending bool
	// DCORed names the DCO contexts that concluded failure, sorted; it is
	// empty unless DCO is -1. The summary keeps the sign-off apart from the
	// CI counts, so a caller that refuses on any red check — the queue-merge
	// decision — must add these to Red itself.
	DCORed []string
	// MissingRequired names the required contexts (branch protection or
	// rulesets) with no status and no check run on the head, sorted. Only
	// SummarizeCommitChecksRequired fills it. A PR opened with GITHUB_TOKEN
	// triggers no workflow, so its required checks never report while every
	// check that did run is green (projectbluefin/utah#1074).
	MissingRequired []string
}

// SummarizeCommitChecks reads the combined status and check runs for sha
// and folds them into a CommitChecksSummary. Check runs are deduplicated to
// the latest per (name, app) the way the gate does, so a re-run replaces
// its predecessor rather than counting twice.
func SummarizeCommitChecks(ctx context.Context, client *gh.Client, owner, repo, sha string) (CommitChecksSummary, error) {
	statuses, runs, err := fetchCommitChecks(ctx, client, owner, repo, sha)
	if err != nil {
		return CommitChecksSummary{}, err
	}
	return summarizeChecks(statuses, runs), nil
}

// SummarizeCommitChecksRequired is SummarizeCommitChecks plus
// MissingRequired against required (nil or empty: nothing is named).
func SummarizeCommitChecksRequired(ctx context.Context, client *gh.Client, owner, repo, sha string, required map[string]bool) (CommitChecksSummary, error) {
	statuses, runs, err := fetchCommitChecks(ctx, client, owner, repo, sha)
	if err != nil {
		return CommitChecksSummary{}, err
	}
	counted := statuses
	if len(required) > 0 {
		counted = withoutPersonGatedPending(statuses, required)
	}
	out := summarizeChecks(counted, runs)
	if len(required) > 0 {
		out.MissingRequired = summarizeRequiredChecks(statuses, runs, required).Missing
	}
	return out, nil
}

// okToTestCommand is the comment a maintainer writes to let a build system
// (Prow, Pipelines as Code) run on a pull request from someone it does not
// know. The pending status it leaves until then names the command.
const okToTestCommand = "/ok-to-test"

// withoutPersonGatedPending drops the pending statuses that end with a
// person's comment and not with time: prow/lgtm, which Prow keeps pending
// until someone comments /lgtm on this head, and any status whose description
// says it waits for /ok-to-test. Nothing is running behind them. A context in
// required is always kept, and so is every other state and every other
// pending status. The caller uses it only when the required set is known.
func withoutPersonGatedPending(statuses []*gh.RepoStatus, required map[string]bool) []*gh.RepoStatus {
	out := make([]*gh.RepoStatus, 0, len(statuses))
	for _, s := range statuses {
		name := strings.TrimSpace(s.GetContext())
		personGated := name == prowLgtmStatusContext || strings.Contains(strings.ToLower(s.GetDescription()), okToTestCommand)
		if s.GetState() == "pending" && personGated && !required[name] {
			continue
		}
		out = append(out, s)
	}
	return out
}

// PRRedChecks names the red gating checks on a PR's current head. A merge
// decision reads it before it records any approval: a queue-merge on a head
// whose CI is already failing must refuse and name the check instead of
// claiming the item is queued (hivecommons/hive#25635). Pending checks are
// not red: the merge queue is allowed to wait for them. Merge-metadata
// contexts (tide, …) never count as red, but a DCO sign-off that concluded
// failure does: the merge gate refuses on it like any other red check, so
// leaving it out would queue a head the sweep can never merge.
func (c *Client) PRRedChecks(ctx context.Context, repo string, number int) ([]string, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:merge_decision_red_checks"), owner, name, number)
	if err != nil {
		return nil, err
	}
	head := pr.GetHead().GetSHA()
	if head == "" {
		return nil, fmt.Errorf("reading PR %s#%d: head SHA is unknown", repo, number)
	}
	summary, err := SummarizeCommitChecks(WithRESTCaller(ctx, "hive:merge_decision_red_checks"), c.client, owner, name, head)
	if err != nil {
		return nil, err
	}
	// The DCO sign-off is summarized apart from the CI counts; fold a red
	// one back in so the queue-merge refusal covers it. The fallback name
	// keeps the gate fail-closed should the summary ever set DCO without
	// naming the context.
	red := summary.Red
	if summary.DCO < 0 {
		if len(summary.DCORed) == 0 {
			red = append(red, "DCO")
		} else {
			red = append(red, summary.DCORed...)
		}
	}
	return red, nil
}

// fetchCommitChecks reads every combined-status context and check run on sha.
func fetchCommitChecks(ctx context.Context, client *gh.Client, owner, repo, sha string) ([]*gh.RepoStatus, []*gh.CheckRun, error) {
	if client == nil {
		return nil, nil, ErrNoGitHubClient
	}
	statusOpts := &gh.ListOptions{PerPage: 100}
	var statuses []*gh.RepoStatus
	for {
		status, resp, err := client.Repositories.GetCombinedStatus(ctx, owner, repo, sha, statusOpts)
		if err != nil {
			return nil, nil, err
		}
		statuses = append(statuses, status.Statuses...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		statusOpts.Page = resp.NextPage
	}
	checkOpts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	var runs []*gh.CheckRun
	for {
		checkRuns, resp, err := client.Checks.ListCheckRunsForRef(ctx, owner, repo, sha, checkOpts)
		if err != nil {
			return nil, nil, err
		}
		if checkRuns != nil {
			runs = append(runs, checkRuns.CheckRuns...)
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		checkOpts.Page = resp.NextPage
	}
	return statuses, runs, nil
}

// RequiredChecksSummary is the gate-equivalent reading of one head: only the
// contexts branch protection (or the configured required set) names count.
// Missing lists required contexts with no status and no check run on the
// head; GitHub calls those "expected" — not failed, not passed, not present.
type RequiredChecksSummary struct {
	Required int
	Green    int
	Pending  int
	Red      []string
	Missing  []string
}

// summarizeRequiredChecks folds the head's statuses and check runs against
// the required set the way the merge gate does: latest check run per (name,
// app) wins, a DCO context is satisfied once any sibling DCO context
// succeeded, and contexts outside the set are ignored entirely.
func summarizeRequiredChecks(statuses []*gh.RepoStatus, runs []*gh.CheckRun, required map[string]bool) RequiredChecksSummary {
	out := RequiredChecksSummary{Required: len(required)}
	dcoSatisfied := dcoContextSucceeded(statuses, runs)
	// state per required context: "green", "pending" or "red"; absent = missing.
	state := map[string]string{}
	worse := func(name, st string) {
		cur, ok := state[name]
		switch {
		case !ok, st == "red", cur == "green" && st == "pending":
			state[name] = st
		}
	}
	// The DCO app reports under both a status ("dco") and a check run ("DCO");
	// a required DCO context is satisfied once either succeeded.
	for name := range required {
		if isDCOContext(name) && dcoSatisfied {
			state[name] = "green"
		}
	}
	for _, s := range statuses {
		name := strings.TrimSpace(s.GetContext())
		if !required[name] {
			continue
		}
		if isDCOContext(name) && dcoSatisfied {
			continue
		}
		switch s.GetState() {
		case "success":
			worse(name, "green")
		case "pending":
			worse(name, "pending")
		default:
			worse(name, "red")
		}
	}
	for _, cr := range latestCheckRunsByNameAndApp(runs) {
		name := strings.TrimSpace(cr.GetName())
		if !required[name] {
			continue
		}
		if isDCOContext(name) && dcoSatisfied {
			continue
		}
		switch {
		case cr.GetStatus() != "completed":
			worse(name, "pending")
		case checkRunConclusionRed(cr.GetConclusion()):
			worse(name, "red")
		default:
			worse(name, "green")
		}
	}
	for name := range required {
		switch state[name] {
		case "green":
			out.Green++
		case "pending":
			out.Pending++
		case "red":
			out.Red = append(out.Red, name)
		default:
			out.Missing = append(out.Missing, name)
		}
	}
	sort.Strings(out.Red)
	sort.Strings(out.Missing)
	return out
}

func summarizeChecks(statuses []*gh.RepoStatus, runs []*gh.CheckRun) CommitChecksSummary {
	var out CommitChecksSummary
	if dcoContextSucceeded(statuses, runs) {
		out.DCO = 1
	}
	red, failed := map[string]bool{}, map[string]bool{}
	// redOtherwise is the names red for any reason but a cancelled check run.
	redOtherwise := map[string]bool{}
	dcoRed := map[string]bool{}
	for _, s := range statuses {
		name := strings.TrimSpace(s.GetContext())
		if isDCOContext(name) {
			switch {
			case out.DCO == 0 && (s.GetState() == "failure" || s.GetState() == "error"):
				out.DCO = -1
				dcoRed[name] = true
			case out.DCO == 0 && s.GetState() == "pending":
				out.DCOPending = true
			}
			continue
		}
		if isIgnorableCICheck(name) {
			continue
		}
		out.Total++
		switch s.GetState() {
		case "success":
			out.Green++
		case "pending":
			out.Pending++
		default:
			red[name] = true
			redOtherwise[name] = true
		}
	}
	for _, cr := range latestCheckRunsByNameAndApp(runs) {
		name := strings.TrimSpace(cr.GetName())
		if isDCOContext(name) {
			switch {
			case out.DCO == 0 && cr.GetStatus() == "completed" && checkRunConclusionRed(cr.GetConclusion()):
				out.DCO = -1
				dcoRed[name] = true
			case out.DCO == 0 && cr.GetStatus() != "completed":
				out.DCOPending = true
			}
			continue
		}
		if isIgnorableCICheck(name) {
			continue
		}
		out.Total++
		switch {
		case cr.GetStatus() != "completed":
			out.Pending++
		case checkRunConclusionRed(cr.GetConclusion()):
			red[name] = true
			c := strings.ToLower(strings.TrimSpace(cr.GetConclusion()))
			if c == "failure" || c == "timed_out" {
				failed[name] = true
			}
			if c != "cancelled" {
				redOtherwise[name] = true
			}
		default:
			// success, neutral, skipped: nothing left for a human to fix.
			out.Green++
		}
	}
	if out.DCO != 0 {
		out.DCOPending = false
	}
	for name := range red {
		out.Red = append(out.Red, name)
		if !redOtherwise[name] {
			out.Cancelled = append(out.Cancelled, name)
		}
	}
	sort.Strings(out.Red)
	sort.Strings(out.Cancelled)
	for name := range failed {
		out.Failed = append(out.Failed, name)
	}
	sort.Strings(out.Failed)
	for name := range dcoRed {
		out.DCORed = append(out.DCORed, name)
	}
	sort.Strings(out.DCORed)
	return out
}

// checkRunConclusionRed reports whether a completed check-run conclusion is
// one a human would read as failed.
func checkRunConclusionRed(conclusion string) bool {
	switch strings.ToLower(strings.TrimSpace(conclusion)) {
	case "failure", "timed_out", "cancelled", "action_required", "startup_failure", "stale":
		return true
	}
	return false
}
